package index

import (
	"sort"
	"strings"
	"unicode"

	"github.com/DPR23/mini-search-engine/internal/textproc"
)

// SnippetWords is the length of the snippet window, in words.
const SnippetWords = 30

// Fragment is a piece of snippet text. Highlighted fragments are query matches.
// Returning structured fragments (rather than HTML with <mark> tags) lets every
// client render highlights safely, with no risk of HTML injection.
type Fragment struct {
	Text      string `json:"text"`
	Highlight bool   `json:"hl,omitempty"`
}

// snippet picks the window of the document body that covers the most distinct
// query terms and returns it as highlighted fragments.
//
// It does not re-analyze the document: match locations come straight from the
// positional postings, and the tokenizer is deterministic, so word position i
// in the postings is span i of the stored body. The caller holds the read lock.
func (ix *Index) snippet(doc DocID, terms []string) []Fragment {
	d := &ix.docs[doc]

	// Map body word index -> which query term matched there.
	matchTerm := make(map[int]int)
	for ti, term := range terms {
		p, ok := findPosting(ix.postings[term], doc)
		if !ok {
			continue
		}
		for _, pos := range p.Positions {
			if pos >= d.TitleLen { // skip title occurrences
				matchTerm[int(pos-d.TitleLen)] = ti
			}
		}
	}
	matches := make([]int, 0, len(matchTerm))
	for w := range matchTerm {
		matches = append(matches, w)
	}
	sort.Ints(matches)

	start := bestWindow(matches, matchTerm, len(terms))
	spans := textproc.SpansN(d.Body, start+SnippetWords)
	if start >= len(spans) && len(matches) > 0 {
		// The best window lies beyond the stored (truncated) body. We scanned
		// the whole stored body, so len(spans) is its word count: retry with
		// the matches that are inside it.
		cut := sort.SearchInts(matches, len(spans))
		start = bestWindow(matches[:cut], matchTerm, len(terms))
		spans = textproc.SpansN(d.Body, start+SnippetWords)
	}
	if len(spans) == 0 {
		return nil
	}
	end := min(start+SnippetWords, len(spans))

	var frags []Fragment
	var plain strings.Builder
	if start > 0 {
		plain.WriteString("… ")
	}
	flush := func() {
		if plain.Len() > 0 {
			frags = append(frags, Fragment{Text: plain.String()})
			plain.Reset()
		}
	}
	for i := start; i < end; i++ {
		if i > start {
			plain.WriteString(collapseSpace(d.Body[spans[i-1].End:spans[i].Start]))
		}
		word := d.Body[spans[i].Start:spans[i].End]
		if _, hit := matchTerm[i]; hit {
			flush()
			frags = append(frags, Fragment{Text: word, Highlight: true})
		} else {
			plain.WriteString(word)
		}
	}
	if spans[end-1].End < len(strings.TrimRightFunc(d.Body, unicode.IsSpace)) {
		plain.WriteString(" …")
	}
	flush()
	return frags
}

// bestWindow slides a SnippetWords-wide window over the sorted match positions
// and returns where the snippet should start: the window covering the most
// distinct query terms (then the most matches), with a little leading context.
func bestWindow(matches []int, matchTerm map[int]int, numTerms int) int {
	if len(matches) == 0 {
		return 0
	}
	counts := make([]int, numTerms)
	distinct, bestDistinct, bestTotal, bestL := 0, -1, -1, 0
	l := 0
	for r, w := range matches {
		if counts[matchTerm[w]] == 0 {
			distinct++
		}
		counts[matchTerm[w]]++
		for w-matches[l] >= SnippetWords {
			t := matchTerm[matches[l]]
			counts[t]--
			if counts[t] == 0 {
				distinct--
			}
			l++
		}
		if total := r - l + 1; distinct > bestDistinct || (distinct == bestDistinct && total > bestTotal) {
			bestDistinct, bestTotal, bestL = distinct, total, l
		}
	}
	return max(matches[bestL]-4, 0)
}

// collapseSpace turns any run of whitespace or control characters into a
// single space, so code indentation and newlines read cleanly in a snippet.
func collapseSpace(s string) string {
	var b strings.Builder
	space := false
	for _, r := range s {
		if unicode.IsSpace(r) || unicode.IsControl(r) {
			space = true
			continue
		}
		if space {
			b.WriteByte(' ')
			space = false
		}
		b.WriteRune(r)
	}
	if space {
		b.WriteByte(' ')
	}
	return b.String()
}
