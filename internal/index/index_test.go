package index

import (
	"bytes"
	"errors"
	"fmt"
	"math/rand"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
)

func newTestIndex(t testing.TB) *Index {
	t.Helper()
	ix := New()
	docs := []struct{ url, title, body string }{
		{"/bsearch", "Binary search", "Binary search finds an item in a sorted array by repeatedly halving the search interval. It runs in logarithmic time."},
		{"/lsearch", "Linear search", "Linear search checks every element one by one. It is simple but slow on large arrays compared with binary search."},
		{"/sorting", "Sorting algorithms", "Merge sort and quick sort are efficient sorting algorithms. A sorted array enables binary lookups."},
		{"/trees", "Binary trees", "A binary tree is a tree where each node has at most two children. Binary search trees keep keys ordered."},
		{"/cooking", "Pasta recipe", "Boil water, add salt, cook the pasta for nine minutes and serve with sauce."},
	}
	for _, d := range docs {
		if _, ok := ix.Add(d.url, d.title, d.body); !ok {
			t.Fatalf("Add(%s) reported duplicate", d.url)
		}
	}
	return ix
}

func urls(res Results) []string {
	var out []string
	for _, h := range res.Hits {
		out = append(out, h.URL)
	}
	return out
}

func TestAddRejectsDuplicateURL(t *testing.T) {
	ix := New()
	if _, ok := ix.Add("/a", "A", "hello"); !ok {
		t.Fatal("first add failed")
	}
	if _, ok := ix.Add("/a", "A again", "hello"); ok {
		t.Fatal("duplicate URL was accepted")
	}
	if ix.Len() != 1 {
		t.Fatalf("Len = %d, want 1", ix.Len())
	}
}

func TestSearchRanksMostRelevantFirst(t *testing.T) {
	ix := newTestIndex(t)
	res := ix.Search("binary search", 0, 10)
	if len(res.Hits) == 0 || res.Hits[0].URL != "/bsearch" {
		t.Fatalf("top hit = %v, want /bsearch first", urls(res))
	}
	for _, u := range urls(res) {
		if u == "/cooking" {
			t.Fatal("irrelevant document matched")
		}
	}
	for i := 1; i < len(res.Hits); i++ {
		if res.Hits[i].Score > res.Hits[i-1].Score {
			t.Fatalf("hits not sorted by score: %v", res.Hits)
		}
	}
}

func TestSearchUsesStemming(t *testing.T) {
	ix := newTestIndex(t)
	res := ix.Search("searching", 0, 10)
	if res.Total < 3 {
		t.Fatalf("stemmed query matched %d docs, want >= 3", res.Total)
	}
}

func TestPhraseQuery(t *testing.T) {
	ix := newTestIndex(t)
	// "binary search" appears as a phrase in /bsearch, /lsearch and /trees
	// ("Binary search trees"), but /sorting only has "binary lookups".
	got := urls(ix.Search(`"binary search"`, 0, 10))
	for _, u := range got {
		if u == "/sorting" {
			t.Fatalf("phrase matched non-adjacent words: %v", got)
		}
	}
	if len(got) != 3 {
		t.Fatalf("phrase hits = %v, want 3 docs", got)
	}
	// Word order matters.
	if res := ix.Search(`"search binary"`, 0, 10); res.Total != 0 {
		t.Fatalf("reversed phrase matched %v", urls(res))
	}
}

func TestPhraseAcrossStopwords(t *testing.T) {
	ix := New()
	ix.Add("/a", "", "This is the state of the art in retrieval.")
	ix.Add("/b", "", "The art state is different.")
	got := urls(ix.Search(`"state of the art"`, 0, 10))
	if !reflect.DeepEqual(got, []string{"/a"}) {
		t.Fatalf("got %v, want [/a]", got)
	}
}

func TestPhraseDoesNotCrossTitleBoundary(t *testing.T) {
	ix := New()
	ix.Add("/a", "Quick", "brown fox")
	if res := ix.Search(`"quick brown"`, 0, 10); res.Total != 0 {
		t.Fatal("phrase matched across title and body")
	}
}

func TestExclusion(t *testing.T) {
	ix := newTestIndex(t)
	for _, u := range urls(ix.Search("search -linear", 0, 10)) {
		if u == "/lsearch" {
			t.Fatal("excluded document returned")
		}
	}
}

func TestTitleMatchBoostsScore(t *testing.T) {
	ix := New()
	ix.Add("/body", "Notes", "graphs graphs and more notes about things")
	ix.Add("/title", "Graphs", "notes about things and more notes here")
	res := ix.Search("graphs", 0, 10)
	if res.Hits[0].URL != "/title" {
		t.Fatalf("title match should rank first, got %v", urls(res))
	}
}

func TestPagination(t *testing.T) {
	ix := New()
	for i := 0; i < 25; i++ {
		ix.Add(fmt.Sprintf("/%d", i), "", strings.Repeat("go ", i+1)+"filler text")
	}
	all := urls(ix.Search("go", 0, 25))
	var paged []string
	for off := 0; off < 25; off += 10 {
		paged = append(paged, urls(ix.Search("go", off, 10))...)
	}
	if !reflect.DeepEqual(all, paged) {
		t.Fatalf("pagination mismatch\nall:   %v\npaged: %v", all, paged)
	}
	if res := ix.Search("go", 100, 10); len(res.Hits) != 0 || res.Total != 25 {
		t.Fatalf("offset past end: %d hits, total %d", len(res.Hits), res.Total)
	}
}

func TestEmptyAndStopwordOnlyQueries(t *testing.T) {
	ix := newTestIndex(t)
	for _, q := range []string{"", "   ", "the and of", `""`, "-binary"} {
		if res := ix.Search(q, 0, 10); res.Total != 0 {
			t.Errorf("query %q matched %d docs", q, res.Total)
		}
	}
}

func TestSnippetHighlightsMatches(t *testing.T) {
	ix := newTestIndex(t)
	res := ix.Search("logarithmic", 0, 1)
	if len(res.Hits) != 1 {
		t.Fatalf("hits = %d", len(res.Hits))
	}
	var text strings.Builder
	highlighted := []string{}
	for _, f := range res.Hits[0].Snippet {
		text.WriteString(f.Text)
		if f.Highlight {
			highlighted = append(highlighted, f.Text)
		}
	}
	if !reflect.DeepEqual(highlighted, []string{"logarithmic"}) {
		t.Fatalf("highlighted = %v", highlighted)
	}
	if !strings.Contains(text.String(), "runs in logarithmic time") {
		t.Fatalf("snippet text = %q", text.String())
	}
}

func TestSnippetPicksDenseWindow(t *testing.T) {
	ix := New()
	body := "alpha " + strings.Repeat("filler ", 200) + "graph traversal uses graph search " + strings.Repeat("padding ", 200)
	ix.Add("/x", "", body)
	res := ix.Search("graph search", 0, 1)
	var text string
	for _, f := range res.Hits[0].Snippet {
		text += f.Text
	}
	if !strings.Contains(text, "graph traversal uses graph search") || !strings.HasPrefix(text, "…") {
		t.Fatalf("snippet did not center on matches: %q", text)
	}
}

func TestSaveLoadRoundTrip(t *testing.T) {
	ix := newTestIndex(t)
	path := filepath.Join(t.TempDir(), "test.idx")
	if err := ix.Save(path); err != nil {
		t.Fatal(err)
	}
	loaded, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(ix.docs, loaded.docs) || !reflect.DeepEqual(ix.postings, loaded.postings) ||
		!reflect.DeepEqual(ix.words, loaded.words) || ix.totalLen != loaded.totalLen {
		t.Fatal("loaded index differs from original")
	}
	for _, q := range []string{"binary search", `"sorted array"`, "pasta -binary"} {
		if a, b := ix.Search(q, 0, 10), loaded.Search(q, 0, 10); !reflect.DeepEqual(a.Hits, b.Hits) {
			t.Fatalf("query %q differs after reload", q)
		}
	}
}

func TestLoadDetectsCorruption(t *testing.T) {
	var buf bytes.Buffer
	if _, err := newTestIndex(t).WriteTo(&buf); err != nil {
		t.Fatal(err)
	}
	data := buf.Bytes()
	data[len(data)/2] ^= 0xFF
	if _, err := Read(bytes.NewReader(data)); !errors.Is(err, ErrCorrupt) {
		t.Fatalf("err = %v, want ErrCorrupt", err)
	}
	if _, err := Read(bytes.NewReader(data[:10])); !errors.Is(err, ErrCorrupt) {
		t.Fatalf("truncated file: err = %v, want ErrCorrupt", err)
	}
}

func TestStatsCompression(t *testing.T) {
	s := newTestIndex(t).Stats()
	if s.Documents != 5 || s.Terms == 0 || s.PostingsCodedB >= s.PostingsRawB {
		t.Fatalf("unexpected stats: %+v", s)
	}
}

func TestConcurrentAddAndSearch(t *testing.T) {
	ix := New()
	var wg sync.WaitGroup
	for w := 0; w < 8; w++ {
		wg.Add(1)
		go func(w int) {
			defer wg.Done()
			for i := 0; i < 50; i++ {
				ix.Add(fmt.Sprintf("/%d/%d", w, i), "doc", "concurrent indexing test with goroutines")
				ix.Search("concurrent goroutines", 0, 5)
			}
		}(w)
	}
	wg.Wait()
	if ix.Len() != 400 {
		t.Fatalf("Len = %d, want 400", ix.Len())
	}
	// Every postings list must stay sorted by DocID.
	for term, plist := range ix.postings {
		for i := 1; i < len(plist); i++ {
			if plist[i].Doc <= plist[i-1].Doc {
				t.Fatalf("postings for %q not sorted", term)
			}
		}
	}
}

func TestTopKMatchesFullSort(t *testing.T) {
	r := rand.New(rand.NewSource(1))
	scores := make(map[DocID]float64)
	acc := getAccumulator(1000)
	defer putAccumulator(acc)
	for i := 0; i < 1000; i++ {
		s := float64(1 + r.Intn(100)) // many ties on purpose
		scores[DocID(i)] = s
		acc.add(DocID(i), s)
	}
	top := topK(acc, 20)
	if len(top) != 20 {
		t.Fatalf("len = %d", len(top))
	}
	for i := 1; i < len(top); i++ {
		a, b := top[i-1], top[i]
		if a.score < b.score || (a.score == b.score && a.doc > b.doc) {
			t.Fatalf("not ordered at %d: %v %v", i, a, b)
		}
	}
	// No document outside the top 20 may beat the 20th.
	last := top[len(top)-1]
	in := map[DocID]bool{}
	for _, s := range top {
		in[s.doc] = true
	}
	for d, s := range scores {
		if !in[d] && (s > last.score || (s == last.score && d < last.doc)) {
			t.Fatalf("doc %d (%.0f) should be in top-k", d, s)
		}
	}
}

func TestMatchOffsets(t *testing.T) {
	got := matchOffsets([]uint32{1, 5, 9, 20}, []uint32{2, 6, 7, 21, 30}, 1)
	if !reflect.DeepEqual(got, []uint32{1, 5, 20}) {
		t.Fatalf("got %v", got)
	}
}
