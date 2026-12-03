package server

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/DPR23/mini-search-engine/internal/index"
	"github.com/DPR23/mini-search-engine/internal/suggest"
)

func newTestServer(t *testing.T) http.Handler {
	t.Helper()
	ix := index.New()
	ix.Add("https://example.com/bs", "Binary search", "Binary search halves a sorted array each step. Searching is fast.")
	ix.Add("https://example.com/ls", "Linear search", "Linear search scans every element of the array.")
	ix.Add("https://example.com/xss", "<script>alert(1)</script>", "Searching for safety.")
	return New(ix, suggest.New(ix.Vocabulary()), nil).Handler()
}

func get(t *testing.T, h http.Handler, url string, out any) *httptest.ResponseRecorder {
	t.Helper()
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, url, nil))
	if out != nil {
		if err := json.Unmarshal(rec.Body.Bytes(), out); err != nil {
			t.Fatalf("%s: bad JSON %q: %v", url, rec.Body.String(), err)
		}
	}
	return rec
}

func TestSearchEndpoint(t *testing.T) {
	h := newTestServer(t)
	var resp SearchResponse
	rec := get(t, h, "/api/search?q=binary+search&size=5", &resp)
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d", rec.Code)
	}
	if resp.Total < 2 || resp.Hits[0].URL != "https://example.com/bs" || resp.Cached {
		t.Fatalf("unexpected response: %+v", resp)
	}
	if ct := rec.Header().Get("Content-Type"); !strings.HasPrefix(ct, "application/json") {
		t.Errorf("Content-Type = %q", ct)
	}
	// The same query is served from the LRU cache the second time.
	get(t, h, "/api/search?q=binary+search&size=5", &resp)
	if !resp.Cached {
		t.Error("second identical request was not cached")
	}
}

func TestSearchDidYouMean(t *testing.T) {
	h := newTestServer(t)
	var resp SearchResponse
	get(t, h, "/api/search?q=binray+serch", &resp)
	if resp.DidYouMean != "binary search" {
		t.Fatalf("did_you_mean = %q", resp.DidYouMean)
	}
}

func TestSearchValidation(t *testing.T) {
	h := newTestServer(t)
	for _, url := range []string{"/api/search", "/api/search?q=", "/api/search?q=" + strings.Repeat("a", 300)} {
		if rec := get(t, h, url, nil); rec.Code != http.StatusBadRequest {
			t.Errorf("%s: status %d, want 400", url[:min(len(url), 40)], rec.Code)
		}
	}
	// Out-of-range paging is clamped, not an error.
	var resp SearchResponse
	get(t, h, "/api/search?q=search&page=-5&size=9999", &resp)
	if resp.Page != 1 || resp.PageSize != maxPageSize {
		t.Fatalf("page=%d size=%d", resp.Page, resp.PageSize)
	}
}

func TestSuggestEndpoint(t *testing.T) {
	h := newTestServer(t)
	var resp struct{ Suggestions []string }
	get(t, h, "/api/suggest?q=binary+sea", &resp)
	if len(resp.Suggestions) == 0 || !strings.HasPrefix(resp.Suggestions[0], "binary sea") {
		t.Fatalf("suggestions = %v", resp.Suggestions)
	}
	get(t, h, "/api/suggest?q=", &resp)
	if resp.Suggestions == nil || len(resp.Suggestions) != 0 {
		t.Fatalf("empty prefix should return [], got %v", resp.Suggestions)
	}
}

func TestStatsAndStaticFiles(t *testing.T) {
	h := newTestServer(t)
	var stats struct {
		Index index.Stats
	}
	get(t, h, "/api/stats", &stats)
	if stats.Index.Documents != 3 {
		t.Fatalf("documents = %d", stats.Index.Documents)
	}
	rec := get(t, h, "/", nil)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "minisearch") {
		t.Fatalf("index page: %d", rec.Code)
	}
	if csp := rec.Header().Get("Content-Security-Policy"); csp != "default-src 'self'" {
		t.Errorf("CSP = %q", csp)
	}
	if rec := get(t, h, "/app.js", nil); rec.Code != http.StatusOK {
		t.Fatalf("app.js: %d", rec.Code)
	}
}

func TestResultsAreJSONEscaped(t *testing.T) {
	h := newTestServer(t)
	rec := get(t, h, "/api/search?q=safety", nil)
	if strings.Contains(rec.Body.String(), "<script>") {
		t.Fatal("raw <script> in JSON response; expected \\u003c escaping")
	}
}
