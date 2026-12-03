package index

import (
	"container/heap"
	"math"
	"sort"
	"sync"
	"time"

	"github.com/DPR23/mini-search-engine/internal/textproc"
)

// BM25 parameters. k1 controls how quickly repeated occurrences of a term stop
// adding score (term-frequency saturation); b controls how strongly long
// documents are penalized. These are the commonly used defaults.
const (
	BM25K1 = 1.2
	BM25B  = 0.75
	// TitleBoost adds this multiple of a term's IDF when the term appears in
	// the document title, since title matches are strong relevance signals.
	TitleBoost = 1.0
)

// Hit is one ranked search result.
type Hit struct {
	Doc     DocID      `json:"-"`
	URL     string     `json:"url"`
	Title   string     `json:"title"`
	Score   float64    `json:"score"`
	Snippet []Fragment `json:"snippet"`
}

// Results is a page of ranked hits.
type Results struct {
	Total int           `json:"total"` // number of matching documents
	Hits  []Hit         `json:"hits"`
	Took  time.Duration `json:"-"`
}

// Search parses and runs a query, returning hits [offset, offset+limit).
func (ix *Index) Search(input string, offset, limit int) Results {
	return ix.Run(ParseQuery(input), offset, limit)
}

// Run executes a parsed query.
//
// Algorithm (term-at-a-time scoring):
//  1. If there are phrases, compute the set of documents containing every
//     phrase by intersecting postings lists and checking positions.
//  2. For every query term, walk its postings list and add that term's BM25
//     contribution to an accumulator per document.
//  3. Keep the best offset+limit documents with a size-bounded min-heap:
//     O(M log K) for M matching documents instead of O(M log M) for a full sort.
//  4. Build a highlighted snippet only for the hits on the requested page.
func (ix *Index) Run(q Query, offset, limit int) Results {
	start := time.Now()
	if offset < 0 {
		offset = 0
	}
	if limit <= 0 {
		limit = 10
	}
	ix.mu.RLock()
	defer ix.mu.RUnlock()

	res := Results{}
	n := len(ix.docs)
	if q.Empty() || n == 0 {
		res.Took = time.Since(start)
		return res
	}

	// 1. Phrase filter.
	var required map[DocID]bool
	for _, phrase := range q.Phrases {
		docs := ix.phraseDocs(phrase)
		if required == nil {
			required = docs
		} else {
			for d := range required {
				if !docs[d] {
					delete(required, d)
				}
			}
		}
		if len(required) == 0 {
			res.Took = time.Since(start)
			return res
		}
	}
	excluded := make(map[DocID]bool)
	for _, term := range q.Excluded {
		for _, p := range ix.postings[term] {
			excluded[p.Doc] = true
		}
	}

	// 2. BM25 accumulation into a dense, pooled score array.
	avgdl := float64(ix.totalLen) / float64(n)
	acc := getAccumulator(n)
	defer putAccumulator(acc)
	for _, term := range q.Terms {
		plist := ix.postings[term]
		if len(plist) == 0 {
			continue
		}
		df := float64(len(plist))
		// Lucene-style IDF: always positive, rare terms weigh more.
		idf := math.Log(1 + (float64(n)-df+0.5)/(df+0.5))
		for _, p := range plist {
			if (required != nil && !required[p.Doc]) || excluded[p.Doc] {
				continue
			}
			doc := &ix.docs[p.Doc]
			tf := float64(len(p.Positions))
			norm := BM25K1 * (1 - BM25B + BM25B*float64(doc.Length)/avgdl)
			s := idf * tf * (BM25K1 + 1) / (tf + norm)
			if p.Positions[0] < doc.TitleLen {
				s += TitleBoost * idf
			}
			acc.add(p.Doc, s)
		}
	}
	res.Total = len(acc.touched)

	// 3. Top-K selection.
	top := topK(acc, offset+limit)
	if offset >= len(top) {
		res.Took = time.Since(start)
		return res
	}
	top = top[offset:]

	// 4. Materialize hits with snippets.
	res.Hits = make([]Hit, 0, len(top))
	for _, sd := range top {
		doc := ix.docs[sd.doc]
		res.Hits = append(res.Hits, Hit{
			Doc:     sd.doc,
			URL:     doc.URL,
			Title:   doc.Title,
			Score:   math.Round(sd.score*1000) / 1000,
			Snippet: ix.snippet(sd.doc, q.Terms),
		})
	}
	res.Took = time.Since(start)
	return res
}

// phraseDocs returns the documents in which the phrase tokens occur at the
// same relative positions as in the query. Stopwords are not indexed, but
// positions still count them, so "state of the art" matches "state ... art"
// exactly three words apart.
func (ix *Index) phraseDocs(phrase []textproc.Token) map[DocID]bool {
	lists := make([][]Posting, len(phrase))
	for i, t := range phrase {
		lists[i] = ix.postings[t.Term]
		if len(lists[i]) == 0 {
			return map[DocID]bool{}
		}
	}
	out := make(map[DocID]bool)
	for _, doc := range intersectDocs(lists) {
		// Candidate start positions come from the first term; each later term
		// filters them down with a linear merge over sorted positions.
		first, _ := findPosting(lists[0], doc)
		starts := first.Positions
		for i := 1; i < len(phrase) && len(starts) > 0; i++ {
			p, _ := findPosting(lists[i], doc)
			offset := uint32(phrase[i].Pos - phrase[0].Pos)
			starts = matchOffsets(starts, p.Positions, offset)
		}
		if len(starts) > 0 {
			out[doc] = true
		}
	}
	return out
}

// intersectDocs returns DocIDs present in every postings list. It starts from
// the shortest list and binary-searches the others, which is fast when one
// term is rare: O(s * k * log L) for shortest length s.
func intersectDocs(lists [][]Posting) []DocID {
	sorted := append([][]Posting(nil), lists...)
	sort.Slice(sorted, func(i, j int) bool { return len(sorted[i]) < len(sorted[j]) })
	var out []DocID
	for _, p := range sorted[0] {
		inAll := true
		for _, other := range sorted[1:] {
			if _, ok := findPosting(other, p.Doc); !ok {
				inAll = false
				break
			}
		}
		if inAll {
			out = append(out, p.Doc)
		}
	}
	return out
}

// matchOffsets keeps each start s for which s+offset appears in positions.
// Both slices are sorted, so this is a single O(len(a)+len(b)) merge.
func matchOffsets(starts, positions []uint32, offset uint32) []uint32 {
	var out []uint32
	i, j := 0, 0
	for i < len(starts) && j < len(positions) {
		want := starts[i] + offset
		switch {
		case positions[j] == want:
			out = append(out, starts[i])
			i++
			j++
		case positions[j] < want:
			j++
		default:
			i++
		}
	}
	return out
}

// accumulator holds per-document scores for one query. A dense []float64
// indexed by DocID is much faster than a hash map (no hashing, no rehashing as
// it grows), and "touched" remembers which entries are non-zero so that
// iterating and resetting cost O(matches), not O(corpus). Accumulators are
// recycled through a sync.Pool so steady-state queries allocate almost nothing.
type accumulator struct {
	scores  []float64
	touched []DocID
}

var accumulatorPool = sync.Pool{New: func() any { return new(accumulator) }}

func getAccumulator(n int) *accumulator {
	a := accumulatorPool.Get().(*accumulator)
	if cap(a.scores) < n {
		a.scores = make([]float64, n)
	}
	a.scores = a.scores[:n] // invariant: every entry is zero while pooled
	a.touched = a.touched[:0]
	return a
}

func putAccumulator(a *accumulator) {
	for _, d := range a.touched {
		a.scores[d] = 0
	}
	accumulatorPool.Put(a)
}

// add adds s to doc's score. BM25 contributions are always positive, so a
// zero score means "not seen yet".
func (a *accumulator) add(doc DocID, s float64) {
	if a.scores[doc] == 0 {
		a.touched = append(a.touched, doc)
	}
	a.scores[doc] += s
}

type scoredDoc struct {
	doc   DocID
	score float64
}

// minHeap keeps the K best documents seen so far; the worst of them sits at
// the root so it can be replaced in O(log K).
type minHeap []scoredDoc

func (h minHeap) Len() int { return len(h) }
func (h minHeap) Less(i, j int) bool {
	if h[i].score != h[j].score {
		return h[i].score < h[j].score
	}
	return h[i].doc > h[j].doc // on ties, prefer lower DocIDs (keep them)
}
func (h minHeap) Swap(i, j int) { h[i], h[j] = h[j], h[i] }
func (h *minHeap) Push(x any)   { *h = append(*h, x.(scoredDoc)) }
func (h *minHeap) Pop() any {
	old := *h
	x := old[len(old)-1]
	*h = old[:len(old)-1]
	return x
}

// topK returns the k highest-scoring documents in descending order.
func topK(acc *accumulator, k int) []scoredDoc {
	h := make(minHeap, 0, min(k, len(acc.touched)))
	for _, doc := range acc.touched {
		cand := scoredDoc{doc, acc.scores[doc]}
		if len(h) < k {
			heap.Push(&h, cand)
		} else if (minHeap{cand, h[0]}).Less(1, 0) {
			h[0] = cand
			heap.Fix(&h, 0)
		}
	}
	out := make([]scoredDoc, len(h))
	for i := len(h) - 1; i >= 0; i-- {
		out[i] = heap.Pop(&h).(scoredDoc)
	}
	return out
}
