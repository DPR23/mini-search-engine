package loader

import (
	"context"
	"os"
	"path/filepath"
	"sort"
	"sync"
	"testing"
)

func write(t *testing.T, root, rel, content string) {
	t.Helper()
	p := filepath.Join(root, rel)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestWalk(t *testing.T) {
	root := t.TempDir()
	write(t, root, "notes/graphs.md", "intro\n# Graph Algorithms\nBFS and DFS.")
	write(t, root, "page.html", "<title>Hello Page</title><p>Body <b>text</b></p>")
	write(t, root, "plain.txt", "just text")
	write(t, root, "code.go", "package main")          // extension not selected
	write(t, root, ".git/config", "secret")            // hidden dir
	write(t, root, "node_modules/x/readme.md", "# no") // skipped dir
	write(t, root, "binary.txt", "abc\x00def")         // binary content

	var mu sync.Mutex
	got := map[string]File{}
	stats, err := Walk(context.Background(), root, Options{}, func(f File) {
		mu.Lock()
		got[f.Path] = f
		mu.Unlock()
	})
	if err != nil {
		t.Fatal(err)
	}
	var paths []string
	for p := range got {
		paths = append(paths, p)
	}
	sort.Strings(paths)
	want := []string{"notes/graphs.md", "page.html", "plain.txt"}
	if len(paths) != len(want) || paths[0] != want[0] || paths[1] != want[1] || paths[2] != want[2] {
		t.Fatalf("files = %v, want %v", paths, want)
	}
	if got["notes/graphs.md"].Title != "Graph Algorithms" {
		t.Errorf("markdown title = %q", got["notes/graphs.md"].Title)
	}
	if f := got["page.html"]; f.Title != "Hello Page" || f.Text != "Body text" {
		t.Errorf("html = %+v", f)
	}
	if got["plain.txt"].Title != "plain.txt" {
		t.Errorf("txt title = %q", got["plain.txt"].Title)
	}
	if stats.Files != 3 || stats.Skipped != 1 {
		t.Errorf("stats = %+v", stats)
	}
}

func TestWalkCustomExtensions(t *testing.T) {
	root := t.TempDir()
	write(t, root, "a.go", "package a")
	write(t, root, "b.md", "# B")
	var n int
	var mu sync.Mutex
	Walk(context.Background(), root, Options{Exts: []string{"go"}}, func(File) { mu.Lock(); n++; mu.Unlock() })
	if n != 1 {
		t.Fatalf("indexed %d files, want 1", n)
	}
}

func TestLooksBinary(t *testing.T) {
	if looksBinary([]byte("héllo wörld")) {
		t.Error("UTF-8 text flagged as binary")
	}
	if !looksBinary([]byte{0xff, 0xfe, 'a'}) {
		t.Error("invalid UTF-8 not flagged")
	}
}
