# minisearch

[![CI](https://github.com/DPR23/mini-search-engine/actions/workflows/ci.yml/badge.svg)](https://github.com/DPR23/mini-search-engine/actions/workflows/ci.yml)
![Go](https://img.shields.io/badge/Go-1.22%2B-00ADD8?logo=go)
![Dependencies](https://img.shields.io/badge/dependencies-none-brightgreen)
![License](https://img.shields.io/badge/license-MIT-blue)

A full-text search engine built from scratch in Go: a polite concurrent web crawler, a positional
inverted index with **BM25** ranking, phrase queries, a compressed on-disk index format,
trie-based **autocomplete**, BK-tree **spelling correction**, and a web UI.
**Standard library only, no external dependencies.**

![Search results with highlighted snippets](docs/screenshot-results.png)

## Features

| Area | What it does |
|---|---|
| **Crawler** | Concurrent BFS with a coordinator + worker-pool design, `robots.txt` (RFC 9309) incl. `Crawl-delay`, per-host rate limiting, URL canonicalization, depth/page budgets, graceful Ctrl-C |
| **Text analysis** | Unicode tokenizer, stopword removal, **Porter stemmer** implemented from the original paper |
| **Index** | Positional inverted index, safe for concurrent reads and writes (`sync.RWMutex`), title-aware positions |
| **Ranking** | **BM25** (k1 = 1.2, b = 0.75) with a title boost, **top-k selection with a min-heap** |
| **Query language** | Free text, `"exact phrases"` (positional matching that respects stopword gaps), `-exclusions` |
| **Snippets** | Sliding-window search for the densest passage, computed from postings without re-analyzing the document |
| **Storage** | Binary format with **delta + varint compression** (3.2× smaller postings), CRC32-C checksum, atomic writes |
| **Autocomplete** | Trie with per-node max-frequency, giving **best-first top-k** completions |
| **Spelling** | "Did you mean" via a **BK-tree** over Levenshtein distance |
| **Serving** | JSON API, **LRU result cache**, security headers, graceful shutdown, embedded web UI with keyboard navigation and dark mode |

![Autocomplete](docs/screenshot-autocomplete.png)

## Quick start

Requires Go 1.22+.

```bash
git clone https://github.com/DPR23/mini-search-engine.git
cd mini-search-engine
make build

# Option A: search the Go standard library (no network needed, ~3 seconds to index)
./bin/minisearch index -dir "$(go env GOROOT)/src" -ext .go -out gosrc.idx
./bin/minisearch serve -index gosrc.idx            # open http://localhost:8080

# Option B: crawl a website
./bin/minisearch crawl -seed https://go.dev/doc/ -max-pages 300 -out godev.idx
./bin/minisearch serve -index godev.idx

# Query from the terminal
./bin/minisearch search -index gosrc.idx '"binary search" -test'
```

`make demo` runs Option A end to end.

## How it works

```mermaid
flowchart LR
    seeds([Seed URLs]) --> crawler["Crawler<br/>coordinator + worker pool"]
    crawler -- "robots.txt, per-host rate limit" --> web((Web))
    folder([Local folder]) --> loader["Loader<br/>worker pool"]
    crawler --> parser["HTML parser"]
    parser --> analyzer["Analyzer<br/>tokenize, stopwords, Porter stem"]
    loader --> analyzer
    analyzer --> index[("Positional<br/>inverted index")]
    index <-- "delta + varint, CRC32-C" --> file[("Index file")]
    index --> engine["Query engine<br/>BM25, phrases, top-k heap, snippets"]
    index --> vocab["Vocabulary"]
    vocab --> trie["Trie<br/>autocomplete"]
    vocab --> bk["BK-tree<br/>spelling"]
    engine --> api["HTTP API<br/>+ LRU cache"]
    trie --> api
    bk --> api
    api --> ui["Web UI"]
```

1. **Ingest.** The crawler's coordinator goroutine owns the frontier queue and the seen-URL set, while
   N workers do network I/O. Because they communicate over channels, the crawl state needs no locks.
   Each host's `robots.txt` is fetched exactly once (`sync.Once`), and requests to the same host are
   spaced out by a slot-reservation rate limiter.
2. **Analyze.** Text is split into words, lowercased, stripped of stopwords and stemmed, so that
   *searching*, *searches* and *searched* all become `search`. Word positions are kept, including the
   gaps left by stopwords, so phrase queries stay exact.
3. **Index.** Every term maps to a postings list of `(docID, positions)`, sorted by docID because IDs
   are assigned in insertion order. Tokenizing happens outside the write lock, so concurrent crawler
   workers barely contend.
4. **Query.** Phrase constraints are resolved first (shortest-list-first intersection, then a linear
   merge over positions). Then each term's BM25 contribution is accumulated into a pooled dense score
   array, and a size-k min-heap picks the winners in O(M log k).
5. **Serve.** The API caches whole responses in an O(1) LRU. Snippets are returned as structured
   fragments rather than HTML, so the UI renders highlights with `textContent` and results can never
   inject markup.

See **[docs/DESIGN.md](docs/DESIGN.md)** for the algorithms, complexity analysis and trade-offs.

## Benchmarks

Measured on a 2-vCPU cloud VM (Intel Xeon @ 2.1 GHz) with the Go 1.24 standard library source as
the corpus. Reproduce with `make bench-gosrc`.

| Metric | Result |
|---|---|
| Corpus | 5,213 Go files, 50.6 MB |
| Index build | 2.2–2.5 s (about 2,000–2,400 files/s, 20+ MB/s) |
| Unique terms / postings / positions | 141,576 / 1.13 M / 6.43 M |
| Postings size | 33.2 MB as fixed 32-bit ints → **10.2 MB** with delta + varint (**3.2× smaller**) |
| Index load from disk | ~0.7 s for a 50 MB file (checksum verified) |
| Query latency, 2,000 random 1–3 word queries, top 10 with snippets | **p50 0.46 ms**, p95 1.31 ms, p99 2.10 ms |
| Throughput | **~3,100 queries/s** on 2 cores |

### Profiling-driven optimization

The first version spent about 40% of query time growing a per-query `map[docID]float64`, and about 25%
tokenizing whole documents just to cut a snippet. Guided by `pprof`, three changes:

1. **Dense, pooled score accumulator.** BM25 scores go into a `[]float64` indexed by docID plus a
   "touched" list, recycled through `sync.Pool`. There is no hashing or rehashing, and resetting costs
   O(matches).
2. **Bounded snippet scanning.** Match positions come straight from the postings, so the document is
   only tokenized up to the end of the chosen window. An ASCII fast path skips UTF-8 decoding.
3. **Allocation-free edit distance.** For ASCII words, Levenshtein runs on stack-allocated rows. The
   BK-tree calls it thousands of times per lookup.

| | Before | After | Change |
|---|---|---|---|
| Synthetic benchmark, 10k docs (`go test -bench Search`) | 1.03 ms, 605 KB allocated per query | 0.26 ms, 51 KB | **3.9× faster, 12× less memory** |
| Real corpus latency p50 / p99 | 1.09 / 3.86 ms | 0.46 / 2.10 ms | 2.4× / 1.8× faster |
| Real corpus throughput | 1,637 queries/s | 3,130 queries/s | 1.9× |
| Spelling correction per misspelled word | 7.6 ms | 4.5 ms | 1.7× faster |

## CLI

| Command | Purpose | Key flags |
|---|---|---|
| `crawl` | Crawl websites into an index | `-seed`, `-max-pages`, `-depth`, `-workers`, `-delay`, `-any-host`, `-out` |
| `index` | Index a local directory | `-dir`, `-ext .md,.txt,.html`, `-out` |
| `search` | Query from the terminal | `-index`, `-n` |
| `serve` | Web UI + JSON API | `-index`, `-addr` |
| `stats` | Index statistics and compression ratio | `-index` |
| `bench` | Latency percentiles and throughput | `-index`, `-queries`, `-concurrency` |

## HTTP API

| Endpoint | Description |
|---|---|
| `GET /api/search?q=…&page=1&size=10` | Ranked hits with highlighted snippet fragments, total count, timing and `did_you_mean` |
| `GET /api/suggest?q=…&n=8` | Autocomplete for the last word of the query |
| `GET /api/stats` | Index and cache statistics |
| `GET /healthz` | Liveness check |

```jsonc
// GET /api/search?q=binary+serch&size=1   (real response, snippet shortened)
{
  "query": "binary serch", "total": 532, "page": 1, "page_size": 1,
  "took_ms": 7.415, "cached": false, "did_you_mean": "binary search",
  "hits": [{
    "url": "encoding/binary/example_test.go", "title": "encoding/binary/example_test.go", "score": 7.179,
    "snippet": [{"text": "… the LICENSE file. package "}, {"text": "binary", "hl": true}, {"text": "_test import ( …"}]
  }]
}
```

## Project layout

```
cmd/minisearch/       CLI entry point (crawl, index, search, serve, stats, bench)
internal/crawler/     concurrent crawler, robots.txt parser, URL canonicalization, rate limiter
internal/htmltext/    single-pass HTML tokenizer: title, visible text, links, robots meta
internal/textproc/    tokenizer, stopwords, Porter stemmer
internal/index/       inverted index, BM25, phrase matching, snippets, binary codec
internal/suggest/     trie autocomplete, BK-tree + Levenshtein spelling correction
internal/cache/       generic thread-safe LRU cache
internal/loader/      local directory ingestion
internal/server/      HTTP API, middleware, embedded web UI (web/)
```

## Testing

```bash
make test     # go test -race ./...   (53 tests, 91% statement coverage on internal packages)
make bench    # micro-benchmarks for indexing, search, phrase search and (de)serialization
```

Some of the tests worth a look:

- The trie's best-first top-k and the BK-tree search are each **checked against brute force** on
  thousands of random words.
- The crawler is tested against local `httptest` sites with robots rules, redirects, non-HTML
  content, `noindex` pages, depth limits, page budgets and cancellation.
- The index file format is tested for exact round-trips and for **detecting corruption** (flipped
  bytes, truncation).
- Concurrency tests run 8 writers and readers at once under the race detector and check that
  postings stay sorted.

## Roadmap

- **Document-at-a-time scoring with WAND / MaxScore**, to skip documents that cannot reach the top k
  on very large corpora
- **Incremental updates and deletes** using immutable segments plus background merging, like Lucene
- **Memory-mapped index** for near-instant startup
- **PageRank** from the crawl's link graph as a query-independent ranking signal
- **Sharding with scatter-gather** queries for horizontal scaling
- **SymSpell** (deletion-based) spelling correction for sub-millisecond suggestions

## License

[MIT](LICENSE)
