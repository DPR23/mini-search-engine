package suggest

import (
	"sort"
	"strings"

	"github.com/DPR23/mini-search-engine/internal/textproc"
)

// MinSpellFreq is the minimum corpus frequency for a word to be offered as a
// spelling correction. One-off words are often typos themselves.
const MinSpellFreq = 2

// Suggester combines autocomplete and spelling correction over the corpus
// vocabulary.
type Suggester struct {
	trie *Trie
	bk   *BKTree
}

// New builds a Suggester from a word -> frequency table.
func New(vocab map[string]uint32) *Suggester {
	words := make([]string, 0, len(vocab))
	for w := range vocab {
		words = append(words, w)
	}
	// Deterministic build order -> deterministic tree shape and results.
	sort.Strings(words)
	s := &Suggester{trie: NewTrie(), bk: &BKTree{}}
	for _, w := range words {
		f := vocab[w]
		s.trie.Insert(w, f)
		if f >= MinSpellFreq && len(w) >= 3 {
			s.bk.Add(w, f)
		}
	}
	return s
}

// Complete returns up to k completions for the last word of input, keeping
// the earlier words. "binary sea" -> ["binary search", "binary sea", ...].
func (s *Suggester) Complete(input string, k int) []string {
	input = strings.ToLower(input)
	if strings.TrimSpace(input) == "" || strings.HasSuffix(input, " ") {
		return nil
	}
	cut := strings.LastIndexAny(input, " \t\"-") + 1
	head, last := input[:cut], input[cut:]
	if last == "" {
		return nil
	}
	var out []string
	for _, sg := range s.trie.TopK(last, k) {
		out = append(out, head+sg.Word)
	}
	return out
}

// Correct returns the most likely intended word for a (lowercase) word that
// is not in the vocabulary: the closest word by edit distance, preferring
// more frequent words on ties. Short words allow 1 edit, longer ones 2.
func (s *Suggester) Correct(word string) (string, bool) {
	if len(word) < 3 {
		return "", false
	}
	maxDist := 1
	if len(word) > 4 {
		maxDist = 2
	}
	matches := s.bk.Search(word, maxDist)
	if len(matches) == 0 {
		return "", false
	}
	sort.Slice(matches, func(i, j int) bool {
		a, b := matches[i], matches[j]
		if a.Dist != b.Dist {
			return a.Dist < b.Dist
		}
		if a.Freq != b.Freq {
			return a.Freq > b.Freq
		}
		return a.Word < b.Word
	})
	if matches[0].Dist == 0 {
		return "", false
	}
	return matches[0].Word, true
}

// CorrectQuery rewrites misspelled words in a query, leaving everything else
// (quotes, minus signs, spacing) intact. known reports whether a word already
// matches documents; known words are never "corrected".
func (s *Suggester) CorrectQuery(query string, known func(word string) bool) (string, bool) {
	var b strings.Builder
	changed := false
	last := 0
	for _, sp := range textproc.Spans(query) {
		word := strings.ToLower(query[sp.Start:sp.End])
		if textproc.IsStopword(word) || known(word) {
			continue
		}
		if fix, ok := s.Correct(word); ok {
			b.WriteString(query[last:sp.Start])
			b.WriteString(fix)
			last = sp.End
			changed = true
		}
	}
	if !changed {
		return "", false
	}
	b.WriteString(query[last:])
	return b.String(), true
}
