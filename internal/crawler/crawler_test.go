package crawler

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// testSite serves a small website with links, robots.txt rules and edge cases.
func testSite(t *testing.T, robots string) (*httptest.Server, *atomic.Int64) {
	t.Helper()
	var hits atomic.Int64
	pages := map[string]string{
		"/":               `<title>Home</title><a href="/a">A</a> <a href="/b">B</a> <a href="/a#top">A again</a> <a href="/private/secret">S</a> <a href="http://other.example/x">ext</a> <a href="mailto:x@y.z">mail</a> <a href="/logo.png">img</a> <a href="/missing">404</a> <a href="/noindex">ni</a>`,
		"/a":              `<title>Page A</title><p>alpha content</p><a href="c">C</a><a href="/">home</a>`,
		"/c":              `<title>Page C</title><a href="/d">D</a>`,
		"/d":              `<title>Page D</title><a href="/e">E</a>`,
		"/e":              `<title>Page E</title>too deep`,
		"/noindex":        `<meta name="robots" content="noindex"><a href="/from-noindex">x</a>`,
		"/from-noindex":   `<title>Linked from noindex</title>`,
		"/private/secret": `<title>Secret</title>`,
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/robots.txt" {
			if robots == "500" {
				w.WriteHeader(http.StatusInternalServerError)
				return
			}
			fmt.Fprint(w, robots)
			return
		}
		hits.Add(1)
		if r.URL.Path == "/b" {
			w.Header().Set("Content-Type", "text/plain")
			fmt.Fprint(w, "plain text is skipped")
			return
		}
		body, ok := pages[r.URL.Path]
		if !ok {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		fmt.Fprint(w, body)
	}))
	t.Cleanup(srv.Close)
	return srv, &hits
}

func crawl(t *testing.T, cfg Config) ([]string, Stats) {
	t.Helper()
	c, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	var got []string
	stats := c.Run(context.Background(), func(p Page) {
		u, _ := url.Parse(p.URL)
		mu.Lock()
		got = append(got, u.Path)
		mu.Unlock()
	})
	sort.Strings(got)
	return got, stats
}

func TestCrawlFollowsRulesAndLimits(t *testing.T) {
	srv, _ := testSite(t, "User-agent: *\nDisallow: /private\n")
	got, stats := crawl(t, Config{
		Seeds: []string{srv.URL + "/"}, MaxDepth: 3, MaxPages: 100, Workers: 4, Delay: time.Microsecond,
	})
	// /b is plain text, /private is blocked by robots.txt, /e is depth 4,
	// /noindex is fetched but not indexed (its links are still followed).
	want := []string{"/", "/a", "/c", "/d", "/from-noindex"}
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("pages = %v, want %v", got, want)
	}
	if stats.RobotsBlocked != 1 {
		t.Errorf("RobotsBlocked = %d, want 1", stats.RobotsBlocked)
	}
	if stats.Pages != int64(len(want)) {
		t.Errorf("Pages = %d", stats.Pages)
	}
	// /b (plain text), /missing (404) and /noindex are skipped.
	if stats.Skipped != 3 {
		t.Errorf("Skipped = %d, want 3", stats.Skipped)
	}
}

func TestCrawlStopsAtMaxPages(t *testing.T) {
	srv, hits := testSite(t, "")
	_, stats := crawl(t, Config{Seeds: []string{srv.URL}, MaxPages: 3, Workers: 8, Delay: time.Microsecond})
	if stats.Fetched != 3 || hits.Load() != 3 {
		t.Fatalf("fetched %d (server saw %d), want exactly 3", stats.Fetched, hits.Load())
	}
}

func TestCrawlSkipsHostWhenRobotsErrors(t *testing.T) {
	srv, hits := testSite(t, "500")
	got, _ := crawl(t, Config{Seeds: []string{srv.URL}, Delay: time.Microsecond})
	if len(got) != 0 || hits.Load() != 0 {
		t.Fatalf("crawled %v despite robots.txt 5xx", got)
	}
}

func TestCrawlCancellation(t *testing.T) {
	srv, _ := testSite(t, "")
	c, err := New(Config{Seeds: []string{srv.URL}, Delay: time.Second, Workers: 2})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	start := time.Now()
	c.Run(ctx, func(Page) {})
	if time.Since(start) > 2*time.Second {
		t.Fatal("crawl did not stop promptly after cancellation")
	}
}

func TestNewRejectsBadSeeds(t *testing.T) {
	if _, err := New(Config{Seeds: []string{"ftp://x", "not a url", ""}}); err == nil {
		t.Fatal("expected error for invalid seeds")
	}
}

func TestNormalize(t *testing.T) {
	base, _ := url.Parse("https://Example.com/docs/guide/")
	cases := map[string]string{
		"intro.html":                      "https://example.com/docs/guide/intro.html",
		"../api#section":                  "https://example.com/docs/api",
		"/":                               "https://example.com/",
		"HTTPS://EXAMPLE.COM:443":         "https://example.com/",
		"http://example.com:80/a?b=2&a=1": "http://example.com/a?a=1&b=2",
		"http://user:pw@example.com/x":    "http://example.com/x",
		"//cdn.example.com/lib":           "https://cdn.example.com/lib",
	}
	for in, want := range cases {
		if got, ok := Normalize(base, in); !ok || got != want {
			t.Errorf("Normalize(%q) = %q, %v; want %q", in, got, ok, want)
		}
	}
	for _, bad := range []string{"", "#top", "mailto:a@b.c", "javascript:void(0)", "ftp://x/y"} {
		if got, ok := Normalize(base, bad); ok {
			t.Errorf("Normalize(%q) = %q, want rejected", bad, got)
		}
	}
}

func TestRobotsRules(t *testing.T) {
	body := `
# comments are ignored
User-agent: *
Disallow: /
Crawl-delay: 1

User-agent: OtherBot
Disallow: /other

User-agent: MiniSearchBot
User-agent: AnotherBot
Disallow: /private
Allow: /private/public
Disallow: /*.pdf$
Disallow: /tmp*/cache
Crawl-delay: 2.5
`
	r := parseRobots(body, "MiniSearchBot")
	cases := map[string]bool{
		"/":                    true,  // specific group overrides "*"
		"/private":             false, // prefix match
		"/private/x":           false,
		"/private/public/page": true, // longer Allow wins
		"/docs/file.pdf":       false,
		"/docs/file.pdf?dl=1":  true, // $ anchors to the end
		"/tmp123/cache/x":      false,
		"/other":               true,
	}
	for path, want := range cases {
		if got := r.Allowed(path); got != want {
			t.Errorf("Allowed(%q) = %v, want %v", path, got, want)
		}
	}
	if r.crawlDelay != 2500*time.Millisecond {
		t.Errorf("crawlDelay = %v", r.crawlDelay)
	}
	if w := parseRobots(body, "UnknownBot"); w.Allowed("/anything") || w.crawlDelay != time.Second {
		t.Error("unknown bots should get the * group")
	}
	if !parseRobots("", "x").Allowed("/") {
		t.Error("empty robots.txt should allow everything")
	}
	if !parseRobots("User-agent: *\nDisallow:\n", "x").Allowed("/") {
		t.Error("empty Disallow should allow everything")
	}
}

func TestHostLimiterSpacesRequestsPerHost(t *testing.T) {
	l := newHostLimiter(40 * time.Millisecond)
	ctx := context.Background()
	start := time.Now()
	for i := 0; i < 3; i++ {
		if err := l.Wait(ctx, "a.example"); err != nil {
			t.Fatal(err)
		}
	}
	if el := time.Since(start); el < 80*time.Millisecond {
		t.Fatalf("3 requests to one host took %v, want >= 80ms", el)
	}
	start = time.Now()
	l.Wait(ctx, "b.example")
	l.Wait(ctx, "c.example")
	if el := time.Since(start); el > 30*time.Millisecond {
		t.Fatalf("first requests to new hosts waited %v", el)
	}
}

func TestCrawlFollowsRedirectsAndIndexesFinalURL(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("/robots.txt", http.NotFound)
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `<title>Home</title><a href="/moved">old link</a> <a href="/new">new link</a>`)
	})
	mux.HandleFunc("/moved", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "/new", http.StatusMovedPermanently)
	})
	mux.HandleFunc("/new", func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `<title>New</title>`)
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()

	got, _ := crawl(t, Config{Seeds: []string{srv.URL}, Workers: 1, Delay: time.Microsecond})
	// "/moved" resolves to "/new", which must be indexed once under its final URL.
	if strings.Join(got, ",") != "/,/new" {
		t.Fatalf("pages = %v, want [/ /new]", got)
	}
}
