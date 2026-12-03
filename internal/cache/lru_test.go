package cache

import (
	"fmt"
	"sync"
	"testing"
)

func TestLRUEvictsLeastRecentlyUsed(t *testing.T) {
	c := New[string, int](2)
	c.Put("a", 1)
	c.Put("b", 2)
	if v, ok := c.Get("a"); !ok || v != 1 { // "a" is now most recent
		t.Fatal("missing a")
	}
	c.Put("c", 3) // evicts "b"
	if _, ok := c.Get("b"); ok {
		t.Fatal("b should have been evicted")
	}
	for k, want := range map[string]int{"a": 1, "c": 3} {
		if v, ok := c.Get(k); !ok || v != want {
			t.Fatalf("Get(%s) = %d,%v", k, v, ok)
		}
	}
	c.Put("a", 10) // update in place
	if v, _ := c.Get("a"); v != 10 || c.Len() != 2 {
		t.Fatalf("update failed: v=%d len=%d", v, c.Len())
	}
	if hits, misses := c.Stats(); hits != 4 || misses != 1 {
		t.Fatalf("hits=%d misses=%d", hits, misses)
	}
}

func TestLRUConcurrent(t *testing.T) {
	c := New[int, string](64)
	var wg sync.WaitGroup
	for g := 0; g < 8; g++ {
		wg.Add(1)
		go func(g int) {
			defer wg.Done()
			for i := 0; i < 1000; i++ {
				c.Put(i%100, fmt.Sprint(i))
				c.Get((i + g) % 100)
			}
		}(g)
	}
	wg.Wait()
	if c.Len() > 64 {
		t.Fatalf("Len = %d exceeds capacity", c.Len())
	}
}
