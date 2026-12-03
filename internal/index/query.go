package index

import (
	"strings"
	"unicode"

	"github.com/DPR23/mini-search-engine/internal/textproc"
)

// Query is a parsed search query.
//
// Supported syntax:
//
//	binary search          documents with either word, ranked by BM25
//	"binary search"        the exact phrase (word order and adjacency matter)
//	search -linear         exclude documents containing "linear"
type Query struct {
	Terms    []string           // unique normalized terms that contribute to the score
	Phrases  [][]textproc.Token // each phrase must appear verbatim
	Excluded []string           // normalized terms that must not appear
	Words    []string           // raw positive words, for spelling suggestions
}

// Empty reports whether the query has nothing to match.
func (q Query) Empty() bool { return len(q.Terms) == 0 }

// ParseQuery parses user input into a Query.
func ParseQuery(input string) Query {
	var q Query
	seen := make(map[string]bool)
	addTerms := func(tokens []textproc.Token) {
		for _, t := range tokens {
			if !seen[t.Term] {
				seen[t.Term] = true
				q.Terms = append(q.Terms, t.Term)
			}
		}
	}
	addWords := func(text string) {
		for _, w := range textproc.Words(text) {
			if !textproc.IsStopword(w) {
				q.Words = append(q.Words, w)
			}
		}
	}

	for i := 0; i < len(input); {
		c := input[i]
		switch {
		case c == '"':
			end := strings.IndexByte(input[i+1:], '"')
			var phrase string
			if end < 0 {
				phrase, i = input[i+1:], len(input)
			} else {
				phrase, i = input[i+1:i+1+end], i+end+2
			}
			tokens := textproc.Analyze(phrase)
			if len(tokens) > 0 {
				q.Phrases = append(q.Phrases, tokens)
				addTerms(tokens)
				addWords(phrase)
			}
		case unicode.IsSpace(rune(c)):
			i++
		default:
			j := i
			for j < len(input) && input[j] != '"' && !unicode.IsSpace(rune(input[j])) {
				j++
			}
			chunk := input[i:j]
			i = j
			if len(chunk) > 1 && chunk[0] == '-' {
				for _, t := range textproc.Analyze(chunk[1:]) {
					q.Excluded = append(q.Excluded, t.Term)
				}
				continue
			}
			addTerms(textproc.Analyze(chunk))
			addWords(chunk)
		}
	}
	return q
}
