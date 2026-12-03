package suggest

import (
	"fmt"
	"math/rand"
	"reflect"
	"sort"
	"strings"
	"testing"
)

func TestTrieTopK(t *testing.T) {
	tr := NewTrie()
	for w, f := range map[string]uint32{
		"search": 50, "seattle": 10, "sea": 30, "season": 30, "sort": 99, "searching": 5,
	} {
		tr.Insert(w, f)
	}
	got := tr.TopK("sea", 10)
	want := []Suggestion{{"search", 50}, {"sea", 30}, {"season", 30}, {"seattle", 10}, {"searching", 5}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("TopK = %v\nwant   %v", got, want)
	}
	if got := tr.TopK("sea", 2); !reflect.DeepEqual(got, want[:2]) {
		t.Fatalf("TopK(k=2) = %v", got)
	}
	if got := tr.TopK("xyz", 5); got != nil {
		t.Fatalf("missing prefix returned %v", got)
	}
	if tr.Len() != 6 || tr.Freq("sort") != 99 || tr.Freq("so") != 0 {
		t.Fatal("Len/Freq wrong")
	}
}

// The best-first search must agree with the brute-force answer.
func TestTrieTopKMatchesBruteForce(t *testing.T) {
	r := rand.New(rand.NewSource(7))
	tr := NewTrie()
	vocab := map[string]uint32{}
	letters := "abcde"
	for i := 0; i < 3000; i++ {
		n := 1 + r.Intn(6)
		var b strings.Builder
		for j := 0; j < n; j++ {
			b.WriteByte(letters[r.Intn(len(letters))])
		}
		w := b.String()
		if _, ok := vocab[w]; ok {
			continue
		}
		f := uint32(1 + r.Intn(50))
		vocab[w] = f
		tr.Insert(w, f)
	}
	for _, prefix := range []string{"", "a", "ab", "cde", "eeee"} {
		var all []Suggestion
		for w, f := range vocab {
			if strings.HasPrefix(w, prefix) {
				all = append(all, Suggestion{w, f})
			}
		}
		sort.Slice(all, func(i, j int) bool {
			if all[i].Freq != all[j].Freq {
				return all[i].Freq > all[j].Freq
			}
			return all[i].Word < all[j].Word
		})
		if len(all) > 8 {
			all = all[:8]
		}
		if got := tr.TopK(prefix, 8); !reflect.DeepEqual(got, all) && len(all) > 0 {
			t.Fatalf("prefix %q:\n got  %v\n want %v", prefix, got, all)
		}
	}
}

func TestLevenshtein(t *testing.T) {
	cases := []struct {
		a, b string
		d    int
	}{
		{"", "", 0}, {"abc", "", 3}, {"kitten", "sitting", 3}, {"flaw", "lawn", 2},
		{"search", "serach", 2}, {"go", "go", 0}, {"café", "cafe", 1},
	}
	for _, c := range cases {
		if d := Levenshtein(c.a, c.b); d != c.d {
			t.Errorf("Levenshtein(%q,%q) = %d, want %d", c.a, c.b, d, c.d)
		}
		if d := Levenshtein(c.b, c.a); d != c.d {
			t.Errorf("not symmetric for %q,%q", c.a, c.b)
		}
	}
}

func TestBKTreeMatchesLinearScan(t *testing.T) {
	r := rand.New(rand.NewSource(3))
	var words []string
	tree := &BKTree{}
	for i := 0; i < 2000; i++ {
		w := fmt.Sprintf("%c%c%c%c", 'a'+r.Intn(6), 'a'+r.Intn(6), 'a'+r.Intn(6), 'a'+r.Intn(6))
		words = append(words, w)
		tree.Add(w, 1)
	}
	for _, q := range []string{"abcd", "ffff", "aaa", "bcdef"} {
		got := map[string]bool{}
		for _, m := range tree.Search(q, 1) {
			got[m.Word] = true
		}
		want := map[string]bool{}
		for _, w := range words {
			if Levenshtein(q, w) <= 1 {
				want[w] = true
			}
		}
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("query %q: BK-tree found %d, linear scan %d", q, len(got), len(want))
		}
	}
}

func newTestSuggester() *Suggester {
	return New(map[string]uint32{
		"search": 120, "searching": 40, "season": 15, "binary": 80, "tree": 60,
		"three": 5, "algorithm": 70, "algorithms": 30, "rare": 1,
	})
}

func TestComplete(t *testing.T) {
	s := newTestSuggester()
	got := s.Complete("Binary Sea", 3)
	want := []string{"binary search", "binary searching", "binary season"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("Complete = %v, want %v", got, want)
	}
	if got := s.Complete("binary ", 3); got != nil {
		t.Fatalf("trailing space should not complete, got %v", got)
	}
	if got := s.Complete(`"alg`, 1); !reflect.DeepEqual(got, []string{`"algorithm`}) {
		t.Fatalf("quoted prefix: got %v", got)
	}
}

func TestCorrect(t *testing.T) {
	s := newTestSuggester()
	cases := map[string]string{"serch": "search", "algoritm": "algorithm", "tre": "tree", "binray": "binary"}
	for in, want := range cases {
		if got, ok := s.Correct(in); !ok || got != want {
			t.Errorf("Correct(%q) = %q,%v want %q", in, got, ok, want)
		}
	}
	if _, ok := s.Correct("search"); ok {
		t.Error("correct word should not be changed")
	}
	if _, ok := s.Correct("rara"); ok {
		t.Error("should not suggest words below MinSpellFreq")
	}
}

func TestCorrectQueryPreservesSyntax(t *testing.T) {
	s := newTestSuggester()
	known := func(w string) bool { return w == "tree" || w == "binary" }
	got, ok := s.CorrectQuery(`"binary serch" -algoritm tree`, known)
	if !ok || got != `"binary search" -algorithm tree` {
		t.Fatalf("CorrectQuery = %q, %v", got, ok)
	}
	if _, ok := s.CorrectQuery("binary tree", known); ok {
		t.Fatal("query of known words should not be corrected")
	}
}
