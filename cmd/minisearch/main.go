// Command minisearch crawls or loads documents, builds a search index, and
// serves it over HTTP.
//
//	minisearch crawl  -seed https://go.dev/doc/ -max-pages 300 -out go.idx
//	minisearch index  -dir ./docs -ext .md,.txt -out docs.idx
//	minisearch search -index go.idx "goroutine leak"
//	minisearch serve  -index go.idx -addr :8080
//	minisearch stats  -index go.idx
//	minisearch bench  -index go.idx -queries 2000
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log"
	"math/rand"
	"net/http"
	"os"
	"os/signal"
	"runtime"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/DPR23/mini-search-engine/internal/crawler"
	"github.com/DPR23/mini-search-engine/internal/index"
	"github.com/DPR23/mini-search-engine/internal/loader"
	"github.com/DPR23/mini-search-engine/internal/server"
	"github.com/DPR23/mini-search-engine/internal/suggest"
)

const defaultIndex = "minisearch.idx"

const usage = `minisearch: a small search engine written from scratch in Go

Usage:
  minisearch <command> [flags]

Commands:
  crawl    crawl websites and build an index
  index    index files from a local directory
  search   run a query from the command line
  serve    start the web UI and JSON API
  stats    print index statistics
  bench    measure query latency and throughput

Run "minisearch <command> -h" for the flags of a command.
`

func main() {
	log.SetFlags(0)
	if len(os.Args) < 2 {
		fmt.Fprint(os.Stderr, usage)
		os.Exit(2)
	}
	cmds := map[string]func([]string) error{
		"crawl": cmdCrawl, "index": cmdIndex, "search": cmdSearch,
		"serve": cmdServe, "stats": cmdStats, "bench": cmdBench,
	}
	cmd, ok := cmds[os.Args[1]]
	if !ok {
		if os.Args[1] != "-h" && os.Args[1] != "--help" && os.Args[1] != "help" {
			fmt.Fprintf(os.Stderr, "unknown command %q\n\n", os.Args[1])
		}
		fmt.Fprint(os.Stderr, usage)
		os.Exit(2)
	}
	if err := cmd(os.Args[2:]); err != nil {
		log.Fatalf("minisearch %s: %v", os.Args[1], err)
	}
}

// signalContext is cancelled on Ctrl-C so long jobs can stop and save.
func signalContext() (context.Context, context.CancelFunc) {
	return signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
}

func cmdCrawl(args []string) error {
	fs := flag.NewFlagSet("crawl", flag.ExitOnError)
	seeds := fs.String("seed", "", "comma-separated seed URLs (required)")
	maxPages := fs.Int("max-pages", 200, "maximum pages to fetch")
	depth := fs.Int("depth", 3, "maximum link depth from a seed")
	workers := fs.Int("workers", 8, "concurrent fetchers")
	delay := fs.Duration("delay", 250*time.Millisecond, "minimum delay between requests to one host")
	anyHost := fs.Bool("any-host", false, "follow links to other websites")
	out := fs.String("out", defaultIndex, "output index file")
	verbose := fs.Bool("v", false, "log every fetch error and robots.txt block")
	fs.Parse(args)
	if *seeds == "" {
		fs.Usage()
		return errors.New("-seed is required")
	}

	ix := index.New()
	cfg := crawler.Config{
		Seeds: strings.Split(*seeds, ","), MaxPages: *maxPages, MaxDepth: *depth,
		Workers: *workers, Delay: *delay, AnyHost: *anyHost,
	}
	if *verbose {
		cfg.Logf = log.Printf
	}
	c, err := crawler.New(cfg)
	if err != nil {
		return err
	}
	ctx, stop := signalContext()
	defer stop()

	var n atomic.Int64
	log.Printf("crawling %s (max %d pages, depth %d, %d workers); Ctrl-C stops and saves", *seeds, *maxPages, *depth, *workers)
	stats := c.Run(ctx, func(p crawler.Page) {
		ix.Add(p.URL, p.Title, p.Text)
		if k := n.Add(1); k%25 == 0 {
			log.Printf("  %d pages indexed", k)
		}
	})
	log.Printf("crawl finished in %s: %d fetched, %d indexed, %d skipped, %d errors, %d blocked by robots.txt",
		stats.Duration.Round(time.Millisecond), stats.Fetched, stats.Pages, stats.Skipped, stats.Errors, stats.RobotsBlocked)
	return save(ix, *out)
}

func cmdIndex(args []string) error {
	fs := flag.NewFlagSet("index", flag.ExitOnError)
	dir := fs.String("dir", "", "directory to index (required)")
	exts := fs.String("ext", strings.Join(loader.DefaultExts, ","), "comma-separated file extensions")
	workers := fs.Int("workers", runtime.NumCPU(), "concurrent readers")
	out := fs.String("out", defaultIndex, "output index file")
	fs.Parse(args)
	if *dir == "" {
		fs.Usage()
		return errors.New("-dir is required")
	}
	ctx, stop := signalContext()
	defer stop()

	ix := index.New()
	start := time.Now()
	stats, err := loader.Walk(ctx, *dir, loader.Options{Exts: strings.Split(*exts, ","), Workers: *workers},
		func(f loader.File) { ix.Add(f.Path, f.Title, f.Text) })
	if err != nil && !errors.Is(err, context.Canceled) {
		return err
	}
	el := time.Since(start)
	log.Printf("indexed %d files (%.1f MB) in %s (%.0f docs/s, %.1f MB/s); skipped %d",
		stats.Files, mb(stats.Bytes), el.Round(time.Millisecond),
		float64(stats.Files)/el.Seconds(), mb(stats.Bytes)/el.Seconds(), stats.Skipped)
	return save(ix, *out)
}

func save(ix *index.Index, path string) error {
	start := time.Now()
	if err := ix.Save(path); err != nil {
		return err
	}
	info, err := os.Stat(path)
	if err != nil {
		return err
	}
	s := ix.Stats()
	log.Printf("saved %s: %d docs, %d terms, %.1f MB in %s", path, s.Documents, s.Terms, mb(info.Size()), time.Since(start).Round(time.Millisecond))
	return nil
}

func load(path string) (*index.Index, error) {
	start := time.Now()
	ix, err := index.Load(path)
	if err != nil {
		return nil, fmt.Errorf("loading %s: %w (build one with \"minisearch crawl\" or \"minisearch index\")", path, err)
	}
	log.Printf("loaded %s: %d docs in %s", path, ix.Len(), time.Since(start).Round(time.Millisecond))
	return ix, nil
}

func cmdSearch(args []string) error {
	fs := flag.NewFlagSet("search", flag.ExitOnError)
	path := fs.String("index", defaultIndex, "index file")
	n := fs.Int("n", 10, "number of results")
	fs.Parse(args)
	query := strings.Join(fs.Args(), " ")
	if query == "" {
		return errors.New("usage: minisearch search [-index file] [-n 10] <query>")
	}
	ix, err := load(*path)
	if err != nil {
		return err
	}
	res := ix.Search(query, 0, *n)
	bold, reset := "", ""
	if fi, err := os.Stdout.Stat(); err == nil && fi.Mode()&os.ModeCharDevice != 0 {
		bold, reset = "\033[1;33m", "\033[0m"
	}
	fmt.Printf("%d results (%s)\n\n", res.Total, res.Took.Round(time.Microsecond))
	for i, h := range res.Hits {
		fmt.Printf("%2d. %s  [%.2f]\n    %s\n    ", i+1, h.Title, h.Score, h.URL)
		for _, f := range h.Snippet {
			if f.Highlight {
				fmt.Print(bold + f.Text + reset)
			} else {
				fmt.Print(f.Text)
			}
		}
		fmt.Print("\n\n")
	}
	if res.Total == 0 {
		sug := suggest.New(ix.Vocabulary())
		if fix, ok := sug.CorrectQuery(query, func(string) bool { return false }); ok {
			fmt.Printf("Did you mean: %s\n", fix)
		}
	}
	return nil
}

func cmdServe(args []string) error {
	fs := flag.NewFlagSet("serve", flag.ExitOnError)
	path := fs.String("index", defaultIndex, "index file")
	addr := fs.String("addr", "localhost:8080", "listen address")
	quiet := fs.Bool("quiet", false, "disable access logs")
	fs.Parse(args)
	ix, err := load(*path)
	if err != nil {
		return err
	}
	start := time.Now()
	sug := suggest.New(ix.Vocabulary())
	log.Printf("built autocomplete + spelling index in %s", time.Since(start).Round(time.Millisecond))

	var logger *log.Logger
	if !*quiet {
		logger = log.New(os.Stderr, "", log.LstdFlags)
	}
	srv := &http.Server{
		Addr:              *addr,
		Handler:           server.New(ix, sug, logger).Handler(),
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       10 * time.Second,
		WriteTimeout:      10 * time.Second,
		IdleTimeout:       60 * time.Second,
	}
	ctx, stop := signalContext()
	defer stop()
	errc := make(chan error, 1)
	go func() { errc <- srv.ListenAndServe() }()
	log.Printf("serving on http://%s", *addr)
	select {
	case err := <-errc:
		return err
	case <-ctx.Done():
		log.Print("shutting down")
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		return srv.Shutdown(shutdownCtx)
	}
}

func cmdStats(args []string) error {
	fs := flag.NewFlagSet("stats", flag.ExitOnError)
	path := fs.String("index", defaultIndex, "index file")
	fs.Parse(args)
	ix, err := load(*path)
	if err != nil {
		return err
	}
	s := ix.Stats()
	fmt.Printf("documents          %d\n", s.Documents)
	fmt.Printf("unique terms       %d\n", s.Terms)
	fmt.Printf("postings           %d\n", s.Postings)
	fmt.Printf("term positions     %d\n", s.Positions)
	fmt.Printf("avg doc length     %.1f terms\n", s.AvgDocLen)
	fmt.Printf("vocabulary         %d words\n", s.Vocabulary)
	fmt.Printf("postings (raw)     %.2f MB as fixed 32-bit ints\n", mb(int64(s.PostingsRawB)))
	fmt.Printf("postings (coded)   %.2f MB with delta+varint (%.1fx smaller)\n",
		mb(int64(s.PostingsCodedB)), float64(s.PostingsRawB)/float64(max(s.PostingsCodedB, 1)))
	return nil
}

func cmdBench(args []string) error {
	fs := flag.NewFlagSet("bench", flag.ExitOnError)
	path := fs.String("index", defaultIndex, "index file")
	queries := fs.Int("queries", 2000, "number of queries")
	conc := fs.Int("concurrency", runtime.NumCPU(), "goroutines for the throughput test")
	seed := fs.Int64("seed", 42, "random seed for query generation")
	fs.Parse(args)
	ix, err := load(*path)
	if err != nil {
		return err
	}
	qs := benchQueries(ix.Vocabulary(), *queries, *seed)
	if len(qs) == 0 {
		return errors.New("index vocabulary is too small to generate queries")
	}

	// Latency: one query at a time.
	lat := make([]time.Duration, len(qs))
	for i, q := range qs {
		start := time.Now()
		ix.Search(q, 0, 10)
		lat[i] = time.Since(start)
	}
	sort.Slice(lat, func(i, j int) bool { return lat[i] < lat[j] })
	var sum time.Duration
	for _, d := range lat {
		sum += d
	}
	pct := func(p float64) time.Duration { return lat[min(len(lat)-1, int(p*float64(len(lat))))] }

	// Throughput: many goroutines share the index (read lock only).
	var next atomic.Int64
	var wg sync.WaitGroup
	start := time.Now()
	for g := 0; g < *conc; g++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for {
				i := next.Add(1) - 1
				if i >= int64(len(qs)) {
					return
				}
				ix.Search(qs[i], 0, 10)
			}
		}()
	}
	wg.Wait()
	el := time.Since(start)

	fmt.Printf("%d queries (1-3 words, top-10 with snippets) over %d documents\n", len(qs), ix.Len())
	fmt.Printf("latency  mean %s  p50 %s  p95 %s  p99 %s  max %s\n",
		round(sum/time.Duration(len(lat))), round(pct(.50)), round(pct(.95)), round(pct(.99)), round(lat[len(lat)-1]))
	fmt.Printf("throughput  %.0f queries/s with %d goroutines\n", float64(len(qs))/el.Seconds(), *conc)
	return nil
}

// benchQueries builds random 1-3 word queries from reasonably common words,
// so most queries match something (like real user queries do).
func benchQueries(vocab map[string]uint32, n int, seed int64) []string {
	var words []string
	for w, f := range vocab {
		if f >= 5 && len(w) >= 3 {
			words = append(words, w)
		}
	}
	if len(words) == 0 {
		return nil
	}
	sort.Strings(words)
	r := rand.New(rand.NewSource(seed))
	qs := make([]string, n)
	for i := range qs {
		k := 1 + r.Intn(3)
		parts := make([]string, k)
		for j := range parts {
			parts[j] = words[r.Intn(len(words))]
		}
		qs[i] = strings.Join(parts, " ")
	}
	return qs
}

func round(d time.Duration) time.Duration {
	switch {
	case d < time.Millisecond:
		return d.Round(time.Microsecond)
	default:
		return d.Round(10 * time.Microsecond)
	}
}

func mb(b int64) float64 { return float64(b) / (1 << 20) }
