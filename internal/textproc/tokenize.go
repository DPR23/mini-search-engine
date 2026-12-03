// Package textproc turns raw text into normalized search terms.
//
// The pipeline is: split into words -> lowercase -> drop stopwords -> stem.
// The same pipeline is used for documents and for queries, so that a query
// word like "running" matches a document word like "runs" (both become "run").
package textproc

import (
	"strings"
	"unicode"
	"unicode/utf8"
)

// MaxTokenLen is the longest word we index. Longer "words" are almost always
// noise (base64 blobs, minified code, hashes) and would bloat the vocabulary.
const MaxTokenLen = 40

// Span is the byte range [Start, End) of one word inside the original text.
type Span struct {
	Start, End int
}

// Token is a normalized term plus its position in the word stream.
// Positions count every word, including stopwords, so that relative distances
// between words are preserved for phrase queries.
type Token struct {
	Term string
	Pos  int
}

func isWordRune(r rune) bool {
	if r < utf8.RuneSelf {
		return ('a' <= r && r <= 'z') || ('A' <= r && r <= 'Z') || ('0' <= r && r <= '9')
	}
	return unicode.IsLetter(r) || unicode.IsDigit(r)
}

// Spans returns the byte ranges of all words in text. A word is a maximal run
// of letters and digits. It runs in O(n) and does not allocate per word.
func Spans(text string) []Span {
	return SpansN(text, -1)
}

// SpansN is like Spans but stops after the first limit words (limit < 0 means
// no limit). Snippet generation uses it to avoid scanning a whole document
// when it only needs the words up to the end of the snippet window.
func SpansN(text string, limit int) []Span {
	capacity := len(text) / 6
	if limit >= 0 && limit < capacity {
		capacity = limit
	}
	spans := make([]Span, 0, capacity)
	start := -1
	for i := 0; i < len(text); {
		if len(spans) == limit {
			return spans
		}
		c := text[i]
		r, size := rune(c), 1
		if c >= utf8.RuneSelf { // fast path for ASCII
			r, size = utf8.DecodeRuneInString(text[i:])
		}
		if isWordRune(r) {
			if start < 0 {
				start = i
			}
		} else if start >= 0 {
			spans = append(spans, Span{start, i})
			start = -1
		}
		i += size
	}
	if start >= 0 && len(spans) != limit {
		spans = append(spans, Span{start, len(text)})
	}
	return spans
}

// Words splits text into lowercase words without removing stopwords or stemming.
func Words(text string) []string {
	spans := Spans(text)
	out := make([]string, 0, len(spans))
	for _, s := range spans {
		out = append(out, strings.ToLower(text[s.Start:s.End]))
	}
	return out
}

// Normalize maps one lowercase word to its index term. It returns ok=false for
// words that should not be indexed (stopwords and over-long tokens).
func Normalize(word string) (term string, ok bool) {
	if len(word) > MaxTokenLen || IsStopword(word) {
		return "", false
	}
	return Stem(word), true
}

// Analyze runs the full pipeline over text and returns the indexable tokens
// together with their word positions.
func Analyze(text string) []Token {
	spans := Spans(text)
	tokens := make([]Token, 0, len(spans))
	for pos, s := range spans {
		word := strings.ToLower(text[s.Start:s.End])
		if term, ok := Normalize(word); ok {
			tokens = append(tokens, Token{Term: term, Pos: pos})
		}
	}
	return tokens
}
