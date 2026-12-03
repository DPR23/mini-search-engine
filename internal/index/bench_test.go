package index

import (
	"fmt"
	"math/rand"
	"strings"
	"testing"
)

// syntheticCorpus builds n documents whose word frequencies follow a Zipf
// distribution, like natural language: a few words are very common and most
// are rare. That makes benchmark postings lists realistically skewed.
func syntheticCorpus(n, wordsPerDoc int) ([]string, []string) {
	r := rand.New(rand.NewSource(1))
	vocab := make([]string, 20000)
	for i := range vocab {
		vocab[i] = fmt.Sprintf("w%dx", i)
	}
	zipf := rand.NewZipf(r, 1.1, 1, uint64(len(vocab)-1))
	docs := make([]string, n)
	for i := range docs {
		var b strings.Builder
		for j := 0; j < wordsPerDoc; j++ {
			b.WriteString(vocab[zipf.Uint64()])
			b.WriteByte(' ')
		}
		docs[i] = b.String()
	}
	return docs, vocab
}

func BenchmarkAdd(b *testing.B) {
	docs, _ := syntheticCorpus(1000, 500)
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		ix := New()
		for j, d := range docs {
			ix.Add(fmt.Sprint(j), "title", d)
		}
	}
	b.ReportMetric(float64(len(docs)*b.N)/b.Elapsed().Seconds(), "docs/s")
}

func benchIndex(b *testing.B) (*Index, []string) {
	b.Helper()
	docs, vocab := syntheticCorpus(10000, 300)
	ix := New()
	for i, d := range docs {
		ix.Add(fmt.Sprint(i), "", d)
	}
	r := rand.New(rand.NewSource(2))
	queries := make([]string, 256)
	for i := range queries {
		// Mix common (low index) and rarer (higher index) words.
		queries[i] = vocab[r.Intn(50)] + " " + vocab[r.Intn(2000)]
	}
	return ix, queries
}

func BenchmarkSearch(b *testing.B) {
	ix, queries := benchIndex(b)
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		ix.Search(queries[i%len(queries)], 0, 10)
	}
}

func BenchmarkSearchParallel(b *testing.B) {
	ix, queries := benchIndex(b)
	b.ResetTimer()
	b.RunParallel(func(pb *testing.PB) {
		i := 0
		for pb.Next() {
			ix.Search(queries[i%len(queries)], 0, 10)
			i++
		}
	})
}

func BenchmarkPhraseSearch(b *testing.B) {
	ix, queries := benchIndex(b)
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		ix.Search(`"`+queries[i%len(queries)]+`"`, 0, 10)
	}
}

func BenchmarkSaveLoad(b *testing.B) {
	ix, _ := benchIndex(b)
	var sb strings.Builder
	ix.WriteTo(&sb)
	data := sb.String()
	b.SetBytes(int64(len(data)))
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if _, err := Read(strings.NewReader(data)); err != nil {
			b.Fatal(err)
		}
	}
}
