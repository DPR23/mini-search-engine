package suggest

// BKTree (Burkhard-Keller tree) indexes words by edit distance so we can find
// every word within distance d of a query without comparing against the whole
// vocabulary.
//
// Each child edge is labelled with its distance to the parent. By the triangle
// inequality, if the query is at distance q from a node, any word within d of
// the query must sit under an edge labelled between q-d and q+d, so all other
// subtrees can be skipped.
type BKTree struct {
	root *bkNode
	size int
}

type bkNode struct {
	word     string
	freq     uint32
	children []bkEdge
}

type bkEdge struct {
	dist int
	node *bkNode
}

// Match is a word found within the requested edit distance.
type Match struct {
	Word string
	Dist int
	Freq uint32
}

// Len returns the number of words in the tree.
func (t *BKTree) Len() int { return t.size }

// Add inserts a word. Duplicate words are ignored.
func (t *BKTree) Add(word string, freq uint32) {
	if t.root == nil {
		t.root = &bkNode{word: word, freq: freq}
		t.size = 1
		return
	}
	n := t.root
	for {
		d := Levenshtein(word, n.word)
		if d == 0 {
			return
		}
		var next *bkNode
		for _, e := range n.children {
			if e.dist == d {
				next = e.node
				break
			}
		}
		if next == nil {
			n.children = append(n.children, bkEdge{d, &bkNode{word: word, freq: freq}})
			t.size++
			return
		}
		n = next
	}
}

// Search returns all words within maxDist edits of word.
func (t *BKTree) Search(word string, maxDist int) []Match {
	if t.root == nil {
		return nil
	}
	var out []Match
	stack := []*bkNode{t.root}
	for len(stack) > 0 {
		n := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		d := Levenshtein(word, n.word)
		if d <= maxDist {
			out = append(out, Match{n.word, d, n.freq})
		}
		for _, e := range n.children {
			if e.dist >= d-maxDist && e.dist <= d+maxDist {
				stack = append(stack, e.node)
			}
		}
	}
	return out
}

// Levenshtein returns the minimum number of single-character insertions,
// deletions and substitutions that turn a into b. It uses the classic dynamic
// program with two rows: O(len(a)*len(b)) time, O(len(b)) memory.
//
// The BK-tree calls this thousands of times per lookup, so the common case
// (ASCII words up to 64 bytes) runs on stack-allocated rows with no heap
// allocation; other strings fall back to a rune-based version.
func Levenshtein(a, b string) int {
	if a == b {
		return 0
	}
	if len(a) < len(b) {
		a, b = b, a // keep the rows short
	}
	if len(b) <= 64 && isASCII(a) && isASCII(b) {
		var rows [2][65]int
		prev, cur := rows[0][:len(b)+1], rows[1][:len(b)+1]
		for j := range prev {
			prev[j] = j
		}
		for i := 1; i <= len(a); i++ {
			cur[0] = i
			ca := a[i-1]
			for j := 1; j <= len(b); j++ {
				cost := 1
				if ca == b[j-1] {
					cost = 0
				}
				cur[j] = min(prev[j]+1, cur[j-1]+1, prev[j-1]+cost)
			}
			prev, cur = cur, prev
		}
		return prev[len(b)]
	}
	return levenshteinRunes([]rune(a), []rune(b))
}

func levenshteinRunes(ra, rb []rune) int {
	if len(ra) < len(rb) {
		ra, rb = rb, ra
	}
	prev := make([]int, len(rb)+1)
	cur := make([]int, len(rb)+1)
	for j := range prev {
		prev[j] = j
	}
	for i := 1; i <= len(ra); i++ {
		cur[0] = i
		for j := 1; j <= len(rb); j++ {
			cost := 1
			if ra[i-1] == rb[j-1] {
				cost = 0
			}
			cur[j] = min(prev[j]+1, cur[j-1]+1, prev[j-1]+cost)
		}
		prev, cur = cur, prev
	}
	return prev[len(rb)]
}

func isASCII(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] >= 0x80 {
			return false
		}
	}
	return true
}
