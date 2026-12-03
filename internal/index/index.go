// Package index implements an in-memory positional inverted index with BM25
// ranking, phrase queries, snippets and a compact on-disk format.
//
// An inverted index maps each term to the list of documents that contain it
// (its "postings list"), the way the index at the back of a book maps a word
// to page numbers. Answering a query then only touches the postings of the
// query terms instead of scanning every document.
package index

import (
	"sort"
	"sync"
	"unicode/utf8"

	"github.com/DPR23/mini-search-engine/internal/textproc"
)

// DocID identifies a document. IDs are assigned densely in insertion order,
// which keeps every postings list sorted by DocID for free.
type DocID = uint32

// StoredBodyLimit caps how much of each document's text is kept for snippets.
// Ranking always uses the full text; only the snippet window is limited.
const StoredBodyLimit = 32 << 10

// Document is the stored metadata for one indexed page or file.
type Document struct {
	URL   string
	Title string
	Body  string // text kept for snippets (at most StoredBodyLimit bytes)
	// Length is the number of indexed terms (title + body), used by BM25 to
	// normalize for document length.
	Length uint32
	// TitleLen is the word position where the body starts. Positions below
	// it belong to the title, which lets us detect title matches straight
	// from the postings without storing a separate title index.
	TitleLen uint32
}

// Posting records that a term occurs in a document, and where.
// The term frequency (tf) is len(Positions).
type Posting struct {
	Doc       DocID
	Positions []uint32 // ascending word positions
}

// Index is safe for concurrent use: many readers can search while writers add
// documents (sync.RWMutex).
type Index struct {
	mu       sync.RWMutex
	docs     []Document
	byURL    map[string]DocID
	postings map[string][]Posting
	words    map[string]uint32 // surface word -> occurrences, for autocomplete & spelling
	totalLen uint64
}

// New returns an empty index.
func New() *Index {
	return &Index{
		byURL:    make(map[string]DocID),
		postings: make(map[string][]Posting),
		words:    make(map[string]uint32),
	}
}

// Add indexes one document. It returns the new DocID and true, or false if a
// document with the same URL is already indexed.
//
// The expensive work (tokenizing, stemming, grouping positions) happens before
// taking the write lock, so concurrent crawler workers spend very little time
// serialized on the lock.
func (ix *Index) Add(url, title, body string) (DocID, bool) {
	titleTokens := textproc.Analyze(title)
	bodyTokens := textproc.Analyze(body)
	// Body positions start after the title plus a one-word gap, so a phrase
	// can never match across the title/body boundary.
	titleLen := uint32(len(textproc.Spans(title)) + 1)

	termPositions := make(map[string][]uint32, len(titleTokens)+len(bodyTokens)/2)
	for _, t := range titleTokens {
		termPositions[t.Term] = append(termPositions[t.Term], uint32(t.Pos))
	}
	for _, t := range bodyTokens {
		termPositions[t.Term] = append(termPositions[t.Term], titleLen+uint32(t.Pos))
	}
	surface := countSurfaceWords(title + " " + body)
	length := uint32(len(titleTokens) + len(bodyTokens))
	doc := Document{
		URL:      url,
		Title:    title,
		Body:     truncateUTF8(body, StoredBodyLimit),
		Length:   length,
		TitleLen: titleLen,
	}

	ix.mu.Lock()
	defer ix.mu.Unlock()
	if _, dup := ix.byURL[url]; dup {
		return 0, false
	}
	id := DocID(len(ix.docs))
	ix.docs = append(ix.docs, doc)
	ix.byURL[url] = id
	for term, pos := range termPositions {
		ix.postings[term] = append(ix.postings[term], Posting{Doc: id, Positions: pos})
	}
	for w, n := range surface {
		ix.words[w] += n
	}
	ix.totalLen += uint64(length)
	return id, true
}

// countSurfaceWords counts lowercase words worth suggesting to users:
// non-stopwords that contain at least one letter.
func countSurfaceWords(text string) map[string]uint32 {
	counts := make(map[string]uint32)
	for _, w := range textproc.Words(text) {
		if len(w) < 2 || len(w) > textproc.MaxTokenLen || textproc.IsStopword(w) || !hasLetter(w) {
			continue
		}
		counts[w]++
	}
	return counts
}

func hasLetter(s string) bool {
	for _, r := range s {
		if r < '0' || r > '9' {
			return true
		}
	}
	return false
}

func truncateUTF8(s string, n int) string {
	if len(s) <= n {
		return s
	}
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n]
}

// Len returns the number of indexed documents.
func (ix *Index) Len() int {
	ix.mu.RLock()
	defer ix.mu.RUnlock()
	return len(ix.docs)
}

// Doc returns the stored document for id.
func (ix *Index) Doc(id DocID) (Document, bool) {
	ix.mu.RLock()
	defer ix.mu.RUnlock()
	if int(id) >= len(ix.docs) {
		return Document{}, false
	}
	return ix.docs[id], true
}

// DocFreq returns how many documents contain the (already normalized) term.
func (ix *Index) DocFreq(term string) int {
	ix.mu.RLock()
	defer ix.mu.RUnlock()
	return len(ix.postings[term])
}

// Vocabulary returns a copy of the surface-word frequency table. It is used to
// build the autocomplete trie and the spelling-correction BK-tree.
func (ix *Index) Vocabulary() map[string]uint32 {
	ix.mu.RLock()
	defer ix.mu.RUnlock()
	out := make(map[string]uint32, len(ix.words))
	for w, n := range ix.words {
		out[w] = n
	}
	return out
}

// Stats summarizes the index.
type Stats struct {
	Documents      int     `json:"documents"`
	Terms          int     `json:"terms"`
	Postings       int     `json:"postings"`
	Positions      uint64  `json:"positions"`
	AvgDocLen      float64 `json:"avg_doc_len"`
	Vocabulary     int     `json:"vocabulary"`
	PostingsRawB   uint64  `json:"postings_raw_bytes"`   // with fixed 32-bit integers
	PostingsCodedB uint64  `json:"postings_coded_bytes"` // with delta + varint encoding
}

// Stats computes summary statistics, including how much delta+varint encoding
// shrinks the postings compared with storing fixed-width 32-bit integers.
func (ix *Index) Stats() Stats {
	ix.mu.RLock()
	defer ix.mu.RUnlock()
	s := Stats{Documents: len(ix.docs), Terms: len(ix.postings), Vocabulary: len(ix.words)}
	if len(ix.docs) > 0 {
		s.AvgDocLen = float64(ix.totalLen) / float64(len(ix.docs))
	}
	for _, plist := range ix.postings {
		s.Postings += len(plist)
		var prevDoc DocID
		for i, p := range plist {
			s.Positions += uint64(len(p.Positions))
			s.PostingsRawB += 8 + 4*uint64(len(p.Positions))
			delta := p.Doc
			if i > 0 {
				delta = p.Doc - prevDoc
			}
			prevDoc = p.Doc
			s.PostingsCodedB += uint64(uvarintLen(uint64(delta)) + uvarintLen(uint64(len(p.Positions))))
			var prevPos uint32
			for _, pos := range p.Positions {
				s.PostingsCodedB += uint64(uvarintLen(uint64(pos - prevPos)))
				prevPos = pos
			}
		}
	}
	return s
}

func uvarintLen(x uint64) int {
	n := 1
	for x >= 0x80 {
		x >>= 7
		n++
	}
	return n
}

// sortedTerms returns all terms in lexical order (callers must hold the lock).
func (ix *Index) sortedTerms() []string {
	terms := make([]string, 0, len(ix.postings))
	for t := range ix.postings {
		terms = append(terms, t)
	}
	sort.Strings(terms)
	return terms
}

// findPosting binary-searches a postings list for doc (lists are sorted by DocID).
func findPosting(plist []Posting, doc DocID) (Posting, bool) {
	i := sort.Search(len(plist), func(i int) bool { return plist[i].Doc >= doc })
	if i < len(plist) && plist[i].Doc == doc {
		return plist[i], true
	}
	return Posting{}, false
}
