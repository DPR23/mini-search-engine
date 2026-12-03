// Package loader reads documents from a local directory tree so they can be
// indexed without crawling the web (for example docs, notes or source code).
package loader

import (
	"bytes"
	"context"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"unicode/utf8"

	"github.com/DPR23/mini-search-engine/internal/htmltext"
)

// DefaultExts are the file types indexed when none are given.
var DefaultExts = []string{".txt", ".md", ".html", ".htm"}

// skipDirs are never descended into.
var skipDirs = map[string]bool{"node_modules": true, "vendor": true, "testdata": true}

// File is one loaded document.
type File struct {
	Path  string // relative to the root, with forward slashes
	Title string
	Text  string
}

// Options configures Walk.
type Options struct {
	Exts     []string // file extensions to include (default DefaultExts)
	Workers  int      // concurrent readers (default 8)
	MaxBytes int64    // skip files larger than this (default 1 MiB)
}

// Stats counts what Walk did.
type Stats struct {
	Files   int64
	Bytes   int64
	Skipped int64
}

// Walk finds matching files under root and calls onFile for each one from a
// pool of worker goroutines (onFile must be safe for concurrent use).
func Walk(ctx context.Context, root string, opts Options, onFile func(File)) (Stats, error) {
	if len(opts.Exts) == 0 {
		opts.Exts = DefaultExts
	}
	if opts.Workers <= 0 {
		opts.Workers = 8
	}
	if opts.MaxBytes <= 0 {
		opts.MaxBytes = 1 << 20
	}
	exts := make(map[string]bool)
	for _, e := range opts.Exts {
		e = strings.ToLower(strings.TrimSpace(e))
		if e != "" && !strings.HasPrefix(e, ".") {
			e = "." + e
		}
		exts[e] = true
	}

	var files, bytesRead, skipped atomic.Int64
	paths := make(chan string)
	var wg sync.WaitGroup
	for i := 0; i < opts.Workers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for p := range paths {
				f, n, ok := load(root, p)
				if !ok {
					skipped.Add(1)
					continue
				}
				files.Add(1)
				bytesRead.Add(n)
				onFile(f)
			}
		}()
	}

	walkErr := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		name := d.Name()
		if d.IsDir() {
			if p != root && (strings.HasPrefix(name, ".") || skipDirs[name]) {
				return filepath.SkipDir
			}
			return nil
		}
		if !d.Type().IsRegular() || !exts[strings.ToLower(filepath.Ext(name))] {
			return nil
		}
		if info, err := d.Info(); err != nil || info.Size() > opts.MaxBytes {
			skipped.Add(1)
			return nil
		}
		paths <- p
		return nil
	})
	close(paths)
	wg.Wait()
	return Stats{Files: files.Load(), Bytes: bytesRead.Load(), Skipped: skipped.Load()}, walkErr
}

func load(root, p string) (File, int64, bool) {
	data, err := os.ReadFile(p)
	if err != nil || looksBinary(data) {
		return File{}, 0, false
	}
	rel, err := filepath.Rel(root, p)
	if err != nil {
		rel = p
	}
	rel = filepath.ToSlash(rel)
	text := string(data)
	title := ""
	switch strings.ToLower(filepath.Ext(p)) {
	case ".html", ".htm":
		page := htmltext.Parse(text)
		title, text = page.Title, page.Text
	case ".md", ".markdown":
		title = markdownTitle(text)
	}
	if title == "" {
		title = rel
	}
	return File{Path: rel, Title: title, Text: text}, int64(len(data)), true
}

// markdownTitle returns the text of the first "# " heading, if any.
func markdownTitle(s string) string {
	for _, line := range strings.SplitN(s, "\n", 50) {
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, "# ") {
			return strings.TrimSpace(line[2:])
		}
	}
	return ""
}

// looksBinary treats files with NUL bytes or invalid UTF-8 as binary.
func looksBinary(data []byte) bool {
	head := data
	if len(head) > 8<<10 {
		head = head[:8<<10]
	}
	return bytes.IndexByte(head, 0) >= 0 || !utf8.Valid(head[:validPrefix(head)])
}

// validPrefix trims a possibly cut-off multi-byte rune at the end of head.
func validPrefix(head []byte) int {
	n := len(head)
	for i := 0; i < utf8.UTFMax && n > 0; i++ {
		if utf8.RuneStart(head[n-1]) {
			if !utf8.FullRune(head[n-1:]) {
				return n - 1
			}
			return len(head)
		}
		n--
	}
	return len(head)
}
