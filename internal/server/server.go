// Package server exposes the search engine over HTTP: a JSON API and a small
// embedded web UI.
package server

import (
	"embed"
	"encoding/json"
	"io/fs"
	"log"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/DPR23/mini-search-engine/internal/cache"
	"github.com/DPR23/mini-search-engine/internal/index"
	"github.com/DPR23/mini-search-engine/internal/suggest"
	"github.com/DPR23/mini-search-engine/internal/textproc"
)

//go:embed web
var webFS embed.FS

const (
	maxQueryLen = 256
	maxPageSize = 50
	maxPage     = 100
)

// SearchResponse is the JSON body of GET /api/search.
type SearchResponse struct {
	Query      string      `json:"query"`
	Total      int         `json:"total"`
	Page       int         `json:"page"`
	PageSize   int         `json:"page_size"`
	TookMs     float64     `json:"took_ms"`
	Cached     bool        `json:"cached"`
	DidYouMean string      `json:"did_you_mean,omitempty"`
	Hits       []index.Hit `json:"hits"`
}

// Server serves search requests over a read-only index.
type Server struct {
	idx   *index.Index
	sug   *suggest.Suggester
	cache *cache.LRU[string, SearchResponse]
	log   *log.Logger
}

// New returns a server. The index must not be modified while serving, which
// is what makes caching whole responses safe.
func New(idx *index.Index, sug *suggest.Suggester, logger *log.Logger) *Server {
	return &Server{idx: idx, sug: sug, cache: cache.New[string, SearchResponse](1024), log: logger}
}

// Handler returns the HTTP handler with all routes and middleware.
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/search", s.handleSearch)
	mux.HandleFunc("GET /api/suggest", s.handleSuggest)
	mux.HandleFunc("GET /api/stats", s.handleStats)
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) { w.Write([]byte("ok")) })
	static, _ := fs.Sub(webFS, "web")
	mux.Handle("GET /", http.FileServerFS(static))
	return s.middleware(mux)
}

func (s *Server) handleSearch(w http.ResponseWriter, r *http.Request) {
	start := time.Now()
	q := strings.TrimSpace(r.URL.Query().Get("q"))
	if q == "" {
		writeError(w, http.StatusBadRequest, "missing query parameter q")
		return
	}
	if len(q) > maxQueryLen {
		writeError(w, http.StatusBadRequest, "query too long")
		return
	}
	page := clamp(intParam(r, "page", 1), 1, maxPage)
	size := clamp(intParam(r, "size", 10), 1, maxPageSize)

	key := q + "\x00" + strconv.Itoa(page) + "\x00" + strconv.Itoa(size)
	if resp, ok := s.cache.Get(key); ok {
		resp.Cached = true
		resp.TookMs = ms(time.Since(start))
		writeJSON(w, http.StatusOK, resp)
		return
	}

	res := s.idx.Search(q, (page-1)*size, size)
	resp := SearchResponse{Query: q, Total: res.Total, Page: page, PageSize: size, Hits: res.Hits}
	if resp.Hits == nil {
		resp.Hits = []index.Hit{}
	}
	if s.sug != nil {
		known := func(word string) bool {
			term, ok := textproc.Normalize(word)
			return ok && s.idx.DocFreq(term) > 0
		}
		if fix, ok := s.sug.CorrectQuery(q, known); ok {
			resp.DidYouMean = fix
		}
	}
	resp.TookMs = ms(time.Since(start))
	s.cache.Put(key, resp)
	writeJSON(w, http.StatusOK, resp)
}

func (s *Server) handleSuggest(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query().Get("q")
	out := []string{}
	if s.sug != nil && len(q) <= maxQueryLen {
		if got := s.sug.Complete(q, clamp(intParam(r, "n", 8), 1, 20)); got != nil {
			out = got
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"query": q, "suggestions": out})
}

func (s *Server) handleStats(w http.ResponseWriter, _ *http.Request) {
	hits, misses := s.cache.Stats()
	writeJSON(w, http.StatusOK, map[string]any{
		"index": s.idx.Stats(),
		"cache": map[string]any{"entries": s.cache.Len(), "hits": hits, "misses": misses},
	})
}

// statusRecorder captures the response status for logging.
type statusRecorder struct {
	http.ResponseWriter
	status int
}

func (r *statusRecorder) WriteHeader(code int) {
	r.status = code
	r.ResponseWriter.WriteHeader(code)
}

// middleware adds security headers, panic recovery and access logging.
func (s *Server) middleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		rec := &statusRecorder{ResponseWriter: w, status: http.StatusOK}
		h := w.Header()
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("Referrer-Policy", "no-referrer")
		h.Set("Content-Security-Policy", "default-src 'self'")
		defer func() {
			if err := recover(); err != nil {
				if s.log != nil {
					s.log.Printf("panic serving %s: %v", r.URL.Path, err)
				}
				writeError(rec, http.StatusInternalServerError, "internal error")
			}
			if s.log != nil {
				s.log.Printf("%s %s %d %s", r.Method, r.URL.RequestURI(), rec.status, time.Since(start).Round(time.Microsecond))
			}
		}()
		next.ServeHTTP(rec, r)
	})
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(v)
}

func writeError(w http.ResponseWriter, status int, msg string) {
	writeJSON(w, status, map[string]string{"error": msg})
}

func intParam(r *http.Request, name string, def int) int {
	if v, err := strconv.Atoi(r.URL.Query().Get(name)); err == nil {
		return v
	}
	return def
}

func clamp(v, lo, hi int) int { return max(lo, min(v, hi)) }

func ms(d time.Duration) float64 { return float64(d.Microseconds()) / 1000 }
