// Package suggest provides query autocomplete (a trie) and spelling
// correction (a BK-tree over edit distance).
package suggest

import (
	"container/heap"
	"sort"
)

// Suggestion is a completed word and how often it occurs in the corpus.
type Suggestion struct {
	Word string `json:"word"`
	Freq uint32 `json:"freq"`
}

type trieEdge struct {
	b    byte
	node *trieNode
}

type trieNode struct {
	children []trieEdge // sorted by byte, binary-searched
	freq     uint32     // > 0 if a word ends at this node
	maxFreq  uint32     // highest freq of any word in this subtree
}

// Trie is a prefix tree that answers "the k most frequent words starting with
// this prefix".
//
// Every node stores the maximum frequency found anywhere in its subtree. That
// turns top-k lookup into a best-first search: we always expand the subtree
// with the highest possible frequency next, so we visit only the parts of the
// tree that can contribute to the answer instead of collecting every word
// under the prefix and sorting them.
type Trie struct {
	root *trieNode
	size int
}

// NewTrie returns an empty trie.
func NewTrie() *Trie { return &Trie{root: &trieNode{}} }

// Len returns the number of words in the trie.
func (t *Trie) Len() int { return t.size }

func (n *trieNode) child(b byte) *trieNode {
	i := sort.Search(len(n.children), func(i int) bool { return n.children[i].b >= b })
	if i < len(n.children) && n.children[i].b == b {
		return n.children[i].node
	}
	return nil
}

func (n *trieNode) childOrCreate(b byte) *trieNode {
	i := sort.Search(len(n.children), func(i int) bool { return n.children[i].b >= b })
	if i < len(n.children) && n.children[i].b == b {
		return n.children[i].node
	}
	c := &trieNode{}
	n.children = append(n.children, trieEdge{})
	copy(n.children[i+1:], n.children[i:])
	n.children[i] = trieEdge{b, c}
	return c
}

// Insert adds word with the given frequency. Inserting an existing word adds
// to its frequency. Cost: O(len(word) * log(alphabet)).
func (t *Trie) Insert(word string, freq uint32) {
	if word == "" || freq == 0 {
		return
	}
	path := []*trieNode{t.root}
	n := t.root
	for i := 0; i < len(word); i++ {
		n = n.childOrCreate(word[i])
		path = append(path, n)
	}
	if n.freq == 0 {
		t.size++
	}
	n.freq += freq
	for _, p := range path {
		if n.freq > p.maxFreq {
			p.maxFreq = n.freq
		}
	}
}

// Freq returns the frequency of an exact word (0 if absent).
func (t *Trie) Freq(word string) uint32 {
	n := t.root
	for i := 0; i < len(word) && n != nil; i++ {
		n = n.child(word[i])
	}
	if n == nil {
		return 0
	}
	return n.freq
}

// TopK returns up to k words with the given prefix, most frequent first
// (ties broken alphabetically).
func (t *Trie) TopK(prefix string, k int) []Suggestion {
	n := t.root
	for i := 0; i < len(prefix) && n != nil; i++ {
		n = n.child(prefix[i])
	}
	if n == nil || k <= 0 {
		return nil
	}
	pq := &trieQueue{{node: n, word: prefix, priority: n.maxFreq}}
	var out []Suggestion
	for pq.Len() > 0 && len(out) < k {
		it := heap.Pop(pq).(trieItem)
		if it.isWord {
			out = append(out, Suggestion{it.word, it.priority})
			continue
		}
		if it.node.freq > 0 {
			heap.Push(pq, trieItem{word: it.word, priority: it.node.freq, isWord: true})
		}
		for _, e := range it.node.children {
			heap.Push(pq, trieItem{node: e.node, word: it.word + string(e.b), priority: e.node.maxFreq})
		}
	}
	return out
}

// trieItem is either a whole subtree (priority = best freq inside it) or a
// finished word (priority = its exact freq).
type trieItem struct {
	node     *trieNode
	word     string
	priority uint32
	isWord   bool
}

type trieQueue []trieItem

func (q trieQueue) Len() int { return len(q) }
func (q trieQueue) Less(i, j int) bool {
	if q[i].priority != q[j].priority {
		return q[i].priority > q[j].priority
	}
	// A subtree's prefix sorts before every word inside it, so ordering by
	// string yields alphabetical order among equal frequencies.
	return q[i].word < q[j].word
}
func (q trieQueue) Swap(i, j int) { q[i], q[j] = q[j], q[i] }
func (q *trieQueue) Push(x any)   { *q = append(*q, x.(trieItem)) }
func (q *trieQueue) Pop() any {
	old := *q
	x := old[len(old)-1]
	*q = old[:len(old)-1]
	return x
}
