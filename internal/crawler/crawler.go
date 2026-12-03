// Package crawler implements a polite, concurrent breadth-first web crawler.
//
// Architecture: one coordinator goroutine owns all crawl state (the FIFO
// frontier, the set of seen URLs, counters), and a fixed pool of worker
// goroutines does the slow network I/O. Workers receive URLs on one channel
// and report links back on another, so the shared state needs no locks;
// "share memory by communicating".
//
// Politeness: robots.txt is fetched once per host and obeyed, and requests to
// the same host are spaced out by a per-host delay (raised to the site's
// Crawl-delay if it asks for more).
package crawler

import (
	"context"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/DPR23/mini-search-engine/internal/htmltext"
)

// DefaultUserAgent identifies the crawler to website owners.
const DefaultUserAgent = "MiniSearchBot/1.0 (+https://github.com/DPR23/mini-search-engine)"

// maxCrawlDelay caps how long we honour a site's Crawl-delay.
const maxCrawlDelay = 10 * time.Second

// Config controls a crawl. Zero values get sensible defaults.
type Config struct {
	Seeds     []string
	MaxPages  int           // maximum number of pages to fetch (default 100)
	MaxDepth  int           // maximum link hops from a seed (default 3)
	Workers   int           // concurrent fetchers (default 8)
	Delay     time.Duration // minimum gap between requests to one host (default 250ms)
	AnyHost   bool          // follow links to other sites (default: stay on seed hosts)
	UserAgent string
	Timeout   time.Duration // per-request timeout (default 10s)
	MaxBytes  int64         // maximum response size (default 2 MiB)
	Client    *http.Client  // optional custom client
	Logf      func(format string, args ...any)
}

// Page is a fetched and parsed HTML page.
type Page struct {
	URL   string
	Title string
	Text  string
	Depth int
}

// Stats summarizes a finished crawl.
type Stats struct {
	Fetched       int64 // HTTP requests made for pages
	Pages         int64 // HTML pages handed to the callback
	Skipped       int64 // non-HTML, non-200, noindex or duplicate (via redirect) responses
	Errors        int64 // network and read errors
	RobotsBlocked int64 // URLs disallowed by robots.txt
	Duration      time.Duration
}

// Crawler crawls the web according to a Config.
type Crawler struct {
	cfg     Config
	client  *http.Client
	limiter *hostLimiter
	hosts   map[string]bool // allowed hosts when !AnyHost

	robotsMu sync.Mutex
	robots   map[string]*robotsEntry

	// emitted holds final URLs already handed to the callback. Two different
	// URLs can redirect to the same page, and workers learn the final URL only
	// after fetching, so this check must happen in the workers.
	emitted sync.Map

	stats struct{ fetched, pages, skipped, errors, blocked atomic.Int64 }
}

type robotsEntry struct {
	once  sync.Once
	rules robotsRules
}

type task struct {
	url   string
	depth int
}

type result struct {
	task
	finalURL string   // after redirects
	links    []string // normalized outgoing links
	fetched  bool     // whether a page request was made (counts toward MaxPages)
}

// New creates a crawler. It returns an error if no seed is a valid URL.
func New(cfg Config) (*Crawler, error) {
	if cfg.MaxPages <= 0 {
		cfg.MaxPages = 100
	}
	if cfg.MaxDepth < 0 {
		cfg.MaxDepth = 0
	} else if cfg.MaxDepth == 0 {
		cfg.MaxDepth = 3
	}
	if cfg.Workers <= 0 {
		cfg.Workers = 8
	}
	if cfg.Delay < 0 {
		cfg.Delay = 0
	} else if cfg.Delay == 0 {
		cfg.Delay = 250 * time.Millisecond
	}
	if cfg.UserAgent == "" {
		cfg.UserAgent = DefaultUserAgent
	}
	if cfg.Timeout <= 0 {
		cfg.Timeout = 10 * time.Second
	}
	if cfg.MaxBytes <= 0 {
		cfg.MaxBytes = 2 << 20
	}
	if cfg.Logf == nil {
		cfg.Logf = func(string, ...any) {}
	}
	client := cfg.Client
	if client == nil {
		client = &http.Client{Timeout: cfg.Timeout}
	}
	c := &Crawler{
		cfg:     cfg,
		client:  client,
		limiter: newHostLimiter(cfg.Delay),
		hosts:   make(map[string]bool),
		robots:  make(map[string]*robotsEntry),
	}
	c.cfg.Seeds = nil
	for _, s := range cfg.Seeds {
		norm, ok := Normalize(nil, s)
		if !ok {
			continue
		}
		u, _ := url.Parse(norm)
		c.hosts[hostKey(u)] = true
		c.cfg.Seeds = append(c.cfg.Seeds, norm)
	}
	if len(c.cfg.Seeds) == 0 {
		return nil, errors.New("crawler: no valid http(s) seed URL")
	}
	return c, nil
}

// Run crawls until MaxPages pages are fetched, the frontier is exhausted or
// ctx is cancelled. onPage is called from worker goroutines, concurrently,
// so it must be safe for concurrent use.
func (c *Crawler) Run(ctx context.Context, onPage func(Page)) Stats {
	start := time.Now()
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()

	tasks := make(chan task)
	results := make(chan result)
	var wg sync.WaitGroup
	for i := 0; i < c.cfg.Workers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for t := range tasks {
				results <- c.process(ctx, t, onPage)
			}
		}()
	}

	// Coordinator: owns the frontier and the seen set.
	seen := make(map[string]bool)
	var frontier []task
	for _, s := range c.cfg.Seeds {
		if !seen[s] {
			seen[s] = true
			frontier = append(frontier, task{s, 0})
		}
	}
	inFlight, fetched := 0, 0
	for {
		// Only offer work while the page budget has room for it; nil channels
		// block forever in select, which disables that case.
		var send chan task
		var next task
		if len(frontier) > 0 && fetched+inFlight < c.cfg.MaxPages {
			send, next = tasks, frontier[0]
		}
		if send == nil && inFlight == 0 {
			break
		}
		select {
		case send <- next:
			frontier = frontier[1:]
			inFlight++
		case r := <-results:
			inFlight--
			if r.fetched {
				fetched++
			}
			if r.finalURL != "" {
				seen[r.finalURL] = true
			}
			if r.depth >= c.cfg.MaxDepth {
				continue
			}
			for _, link := range r.links {
				if !seen[link] {
					seen[link] = true
					frontier = append(frontier, task{link, r.depth + 1})
				}
			}
		case <-ctx.Done():
			frontier = nil
			// Drain in-flight results so workers can exit.
			for inFlight > 0 {
				<-results
				inFlight--
			}
		}
	}
	close(tasks)
	wg.Wait()

	return Stats{
		Fetched:       c.stats.fetched.Load(),
		Pages:         c.stats.pages.Load(),
		Skipped:       c.stats.skipped.Load(),
		Errors:        c.stats.errors.Load(),
		RobotsBlocked: c.stats.blocked.Load(),
		Duration:      time.Since(start),
	}
}

// process fetches one URL (a worker's unit of work).
func (c *Crawler) process(ctx context.Context, t task, onPage func(Page)) result {
	res := result{task: t}
	u, err := url.Parse(t.url)
	if err != nil {
		return res
	}
	rules := c.robotsFor(ctx, u)
	if !rules.Allowed(u.RequestURI()) {
		c.stats.blocked.Add(1)
		c.cfg.Logf("robots.txt blocks %s", t.url)
		return res
	}
	if rules.crawlDelay > c.cfg.Delay {
		c.limiter.SetDelay(u.Host, min(rules.crawlDelay, maxCrawlDelay))
	}
	if err := c.limiter.Wait(ctx, u.Host); err != nil {
		return res
	}

	res.fetched = true
	c.stats.fetched.Add(1)
	body, finalURL, err := c.fetchHTML(ctx, t.url)
	if err != nil {
		if errors.Is(err, errNotHTML) {
			c.stats.skipped.Add(1)
		} else {
			c.stats.errors.Add(1)
			c.cfg.Logf("fetch %s: %v", t.url, err)
		}
		return res
	}
	res.finalURL = finalURL
	if _, dup := c.emitted.LoadOrStore(finalURL, true); dup {
		c.stats.skipped.Add(1)
		return res
	}

	page := htmltext.Parse(body)
	if page.NoIndex {
		c.stats.skipped.Add(1)
	} else {
		c.stats.pages.Add(1)
		title := page.Title
		if title == "" {
			title = finalURL
		}
		onPage(Page{URL: finalURL, Title: title, Text: page.Text, Depth: t.depth})
	}
	if page.NoFollow {
		return res
	}
	base, _ := url.Parse(finalURL)
	for _, href := range page.Links {
		if link, ok := c.acceptLink(base, href); ok {
			res.links = append(res.links, link)
		}
	}
	return res
}

func (c *Crawler) acceptLink(base *url.URL, href string) (string, bool) {
	norm, ok := Normalize(base, href)
	if !ok {
		return "", false
	}
	u, err := url.Parse(norm)
	if err != nil || hasSkippedExtension(u) {
		return "", false
	}
	if !c.cfg.AnyHost && !c.hosts[hostKey(u)] {
		return "", false
	}
	return norm, true
}

var errNotHTML = errors.New("not an HTML page")

// fetchHTML GETs a URL and returns its body if it is a 200 OK HTML response.
func (c *Crawler) fetchHTML(ctx context.Context, rawURL string) (body, finalURL string, err error) {
	ctx, cancel := context.WithTimeout(ctx, c.cfg.Timeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return "", "", err
	}
	req.Header.Set("User-Agent", c.cfg.UserAgent)
	req.Header.Set("Accept", "text/html,application/xhtml+xml")
	resp, err := c.client.Do(req)
	if err != nil {
		return "", "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10)) // allow connection reuse
		return "", "", fmt.Errorf("%w: status %d", errNotHTML, resp.StatusCode)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, c.cfg.MaxBytes))
	if err != nil {
		return "", "", err
	}
	ct := resp.Header.Get("Content-Type")
	if ct == "" {
		ct = http.DetectContentType(data)
	}
	mt, _, _ := mime.ParseMediaType(ct)
	if mt != "text/html" && mt != "application/xhtml+xml" {
		return "", "", errNotHTML
	}
	final, ok := Normalize(nil, resp.Request.URL.String())
	if !ok {
		final = rawURL
	}
	return strings.ToValidUTF8(string(data), "�"), final, nil
}

// robotsFor returns the robots.txt rules for u's host, fetching them at most
// once per host even when many workers ask at the same time (sync.Once).
func (c *Crawler) robotsFor(ctx context.Context, u *url.URL) robotsRules {
	key := u.Scheme + "://" + u.Host
	c.robotsMu.Lock()
	e, ok := c.robots[key]
	if !ok {
		e = &robotsEntry{}
		c.robots[key] = e
	}
	c.robotsMu.Unlock()
	e.once.Do(func() { e.rules = c.fetchRobots(ctx, u) })
	return e.rules
}

// fetchRobots downloads and parses robots.txt. Following RFC 9309, a missing
// file (4xx) allows everything, while a server error or network failure means
// we cannot know the rules and must not crawl the site.
func (c *Crawler) fetchRobots(ctx context.Context, u *url.URL) robotsRules {
	if err := c.limiter.Wait(ctx, u.Host); err != nil {
		return robotsRules{disallowAll: true}
	}
	ctx, cancel := context.WithTimeout(ctx, c.cfg.Timeout)
	defer cancel()
	robotsURL := u.Scheme + "://" + u.Host + "/robots.txt"
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, robotsURL, nil)
	if err != nil {
		return robotsRules{disallowAll: true}
	}
	req.Header.Set("User-Agent", c.cfg.UserAgent)
	resp, err := c.client.Do(req)
	if err != nil {
		c.cfg.Logf("robots.txt %s: %v (skipping host)", robotsURL, err)
		return robotsRules{disallowAll: true}
	}
	defer resp.Body.Close()
	switch {
	case resp.StatusCode >= 500:
		return robotsRules{disallowAll: true}
	case resp.StatusCode >= 400:
		return allowAll
	case resp.StatusCode != http.StatusOK:
		return allowAll
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, 512<<10))
	if err != nil {
		return robotsRules{disallowAll: true}
	}
	return parseRobots(string(data), userAgentToken(c.cfg.UserAgent))
}

// userAgentToken returns the product token ("MiniSearchBot") that robots.txt
// groups are matched against.
func userAgentToken(ua string) string {
	token, _, _ := strings.Cut(ua, "/")
	return strings.TrimSpace(token)
}

// hostLimiter spaces out requests per host. Each caller reserves the next free
// time slot for its host under the lock, then sleeps outside it, so workers
// hitting different hosts never wait on each other.
type hostLimiter struct {
	mu    sync.Mutex
	def   time.Duration
	delay map[string]time.Duration
	next  map[string]time.Time
}

func newHostLimiter(def time.Duration) *hostLimiter {
	return &hostLimiter{def: def, delay: make(map[string]time.Duration), next: make(map[string]time.Time)}
}

func (l *hostLimiter) SetDelay(host string, d time.Duration) {
	l.mu.Lock()
	l.delay[host] = d
	l.mu.Unlock()
}

func (l *hostLimiter) Wait(ctx context.Context, host string) error {
	l.mu.Lock()
	d, ok := l.delay[host]
	if !ok {
		d = l.def
	}
	now := time.Now()
	slot := l.next[host]
	if slot.Before(now) {
		slot = now
	}
	l.next[host] = slot.Add(d)
	l.mu.Unlock()

	wait := time.Until(slot)
	if wait <= 0 {
		return ctx.Err()
	}
	timer := time.NewTimer(wait)
	defer timer.Stop()
	select {
	case <-timer.C:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}
