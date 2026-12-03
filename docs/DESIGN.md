# minisearch design

This document explains how each part of minisearch works, why it was built that way, and what
would change at larger scale.

- [Goals](#goals)
- [Data model](#data-model)
- [Text analysis](#text-analysis)
- [Indexing](#indexing)
- [Ranking with BM25](#ranking-with-bm25)
- [Query processing](#query-processing)
- [Snippets](#snippets)
- [On-disk format](#on-disk-format)
- [Autocomplete](#autocomplete)
- [Spelling correction](#spelling-correction)
- [Crawler](#crawler)
- [Serving](#serving)
- [Complexity summary](#complexity-summary)
- [Scaling up](#scaling-up)
- [Testing strategy](#testing-strategy)

## Goals

- Implement the core ideas of a real search engine end to end: crawling, analysis, indexing,
  ranking, query features, suggestions and serving.
- Use only the Go standard library, so every algorithm is visible in this repository.
- Be measurably fast on a realistic corpus, and back every performance claim with a benchmark.

Non-goals: distributed operation, real-time updates while serving, and multi-language analysis.
The [Scaling up](#scaling-up) section describes how those would be added.

## Data model

```go
type Document struct {
    URL, Title, Body string // Body is capped at 32 KB, only used for snippets
    Length   uint32         // number of indexed terms, for BM25 length normalization
    TitleLen uint32         // word position where the body starts
}

type Posting struct {
    Doc       DocID    // uint32, assigned densely in insertion order
    Positions []uint32 // ascending word positions; tf = len(Positions)
}

postings map[string][]Posting // term -> postings list, sorted by DocID
```

**Title and body share one position space.** Title words get positions `0..t-1`, and body words
start at `TitleLen = t + 1`. The one-word gap means a phrase can never match across the boundary.
"Does this term appear in the title?" becomes `Positions[0] < TitleLen`, an O(1) check, so there is
no second index for titles.

**DocIDs are dense and increasing.** Each new document gets `len(docs)` while the write lock is
held, and its postings are appended under the same lock. So every postings list is sorted by DocID
without any sorting. That property is what makes binary search, intersection and delta encoding
possible.

## Text analysis

`textproc.Analyze` runs the same pipeline for documents and queries. If the two pipelines ever
differed, queries would silently miss matches.

1. **Tokenize.** A word is a maximal run of Unicode letters or digits. The tokenizer runs in one pass
   in O(n), with a fast path for ASCII bytes.
2. **Lowercase.**
3. **Drop stopwords** (about 120 common English words). They occur in almost every document, so they
   add little to ranking but a lot of postings.
4. **Stem** with the Porter algorithm, so *connection, connected, connecting* all become `connect`.

Positions count every word, including stopwords. As a result, `"state of the art"` is stored as
`state@0, art@3`, and phrase matching checks that the two terms are exactly 3 apart.

**Trade-offs.** Stemming improves recall but costs some precision: *university* and *universe*
both stem to `univers`. Lemmatization would be more accurate but needs a dictionary and
part-of-speech information. Porter is the classic, deterministic, dictionary-free choice. The
implementation follows Porter's reference C code and is tested against outputs from that code.

## Indexing

`Index.Add` does the expensive work (tokenizing, stemming, grouping positions by term) **before**
taking the write lock. Inside the lock it only appends to slices and maps. That keeps the critical
section short, so 8 crawler workers can index at the same time with little contention. Searches
take the read lock, so many queries run in parallel.

A second table counts **surface words** (unstemmed, lowercase) across the corpus. It feeds
autocomplete and spelling correction, because users should see `searching`, not the stem `search`.

## Ranking with BM25

For a query Q and a document D:

```
score(D, Q) = Σ over terms t in Q of
              IDF(t) · tf · (k1 + 1) / (tf + k1 · (1 − b + b · |D| / avgdl))
              + TitleBoost · IDF(t)   if t appears in D's title

IDF(t) = ln(1 + (N − df + 0.5) / (df + 0.5))
```

- **tf** is how often the term appears in the document. Its effect *saturates*: the 10th
  occurrence adds far less than the 2nd. `k1 = 1.2` controls how fast that happens. Plain TF-IDF
  has no saturation, so keyword stuffing would keep raising the score.
- **|D| / avgdl** normalizes for document length. A long document contains more words by chance,
  so it is penalized. `b = 0.75` sets how strongly.
- **IDF** rewards rare terms: a match on `goroutine` means more than a match on `function`. The
  `1 +` inside the log (the Lucene variant) keeps IDF positive even for terms that appear in more
  than half of all documents.
- **Title boost.** A query term in the title is a strong signal that the page is *about* that term.

## Query processing

**Syntax.** Free terms use OR semantics: a document matching any term is a candidate, and BM25
naturally ranks documents that match more terms higher. `"phrases"` and `-exclusions` act as
filters.

**Algorithm (term-at-a-time).**

1. **Phrases.** Intersect the postings lists of the phrase's terms, starting with the shortest list
   and binary-searching the others: O(s · k · log L) for shortest length s. For each surviving
   document, the start positions of the first term are filtered by each later term at its offset,
   using a linear merge over two sorted lists, O(p1 + p2).
2. **Accumulate.** For each query term, walk its postings and add its BM25 contribution into a
   dense `[]float64` indexed by DocID. A `touched` list records which entries are non-zero.
3. **Select top k** with a min-heap of size k = offset + limit. The heap's root is the worst of the
   current best k, so each candidate costs O(log k): O(M log k) overall instead of O(M log M) for a
   full sort. Ties are broken by DocID, so results are deterministic.
4. **Materialize** snippets only for the hits on the requested page.

**Why a dense accumulator?** The first version used a `map[DocID]float64`. Profiling showed
about 40% of query time going to map inserts and rehashing. A dense array needs no hashing. The
`touched` list keeps iteration and reset at O(matches) rather than O(corpus), and `sync.Pool`
reuses arrays across queries, so a steady stream of queries barely allocates. The cost is
O(N) memory per in-flight query: 8 bytes × N documents, which is 80 MB at 10 M documents. At that
size, document-at-a-time processing (below) is the better design.

**Term-at-a-time vs document-at-a-time.** Term-at-a-time (TAAT, used here) is simple and
cache-friendly. Document-at-a-time (DAAT) walks all postings lists in parallel by DocID and scores
each document once. DAAT enables **WAND** and **MaxScore**: each term's maximum possible score is
stored, and documents that cannot beat the current k-th best score are skipped. Large engines rely
on this, and it is the main item on the roadmap.

## Snippets

Goal: show the passage of about 30 words that covers the most distinct query terms.

- The match positions for the document come **from the postings**, found by binary search in each
  term's list, so the document is not re-analyzed. The tokenizer is deterministic, so word position
  `i` in the postings is word span `i` of the stored body.
- A sliding window over the sorted match positions maximizes (distinct terms, total matches) in
  O(m) time.
- The body is tokenized only up to the end of the chosen window (`SpansN`), not the whole 32 KB.
- The result is a list of `{text, hl}` fragments, not HTML. Clients render highlights themselves,
  which removes a whole class of XSS bugs.

## On-disk format

```
"MSEIDX" | version
numDocs   { url | title | body | length | titleLen }*
numTerms  { term | df { docGap | tf | positionGap* }* }*     (terms sorted)
numWords  { word | freq }*
CRC32-C   (4 bytes)
```

- **Delta + varint encoding.** Postings store the *gap* from the previous DocID or position, not
  the absolute value. Gaps are small, and a varint stores values under 128 in one byte. On the Go
  standard library corpus this shrinks postings from 33.2 MB (fixed 32-bit integers) to 10.2 MB.
  Production engines go further with block codecs (PForDelta, SIMD-BP128) that decode faster.
- **Integrity.** A CRC32-C checksum covers the whole file. `Read` verifies it *before* parsing,
  then parses with bounds checks, so a corrupt file returns `ErrCorrupt` instead of a panic or a
  silently wrong index. Tests flip bytes and truncate files to check this.
- **Atomic save.** The index is written to a temporary file in the same directory, `fsync`ed and
  renamed over the target. A crash can never leave a half-written index behind.
- **Trade-off.** Loading parses the whole file into memory (about 0.7 s for 50 MB). A memory-mapped
  format with offsets would start almost instantly and let the OS page postings in on demand.

## Autocomplete

A trie of surface words, where every node also stores `maxFreq`: the highest frequency of any
word in its subtree.

`TopK(prefix, k)` walks to the prefix node, then runs a **best-first search** with a max-heap:

- A subtree enters the heap with priority = its `maxFreq`, an upper bound for every word inside it.
- A finished word enters with priority = its exact frequency.
- When a word reaches the top of the heap, no remaining item can beat it, so it is emitted.

This returns the exact top k in frequency order while visiting only the branches that can
contribute. Collecting every word under the prefix and sorting is O(subtree), which is slow for
short prefixes like `s`.

Alternatives: storing a precomputed top-k list at every node answers in O(len(prefix)) but costs
k entries per node, which for about 1 M nodes is tens of megabytes. A sorted word array with binary
search for the prefix range is compact, but needs a range-maximum structure to stay fast.

## Spelling correction

A **BK-tree** over Levenshtein edit distance. Every child edge is labelled with its distance to the
parent. If the query is at distance d from a node, then by the triangle inequality any word within
distance n of the query must hang under an edge labelled `d−n … d+n`. All other subtrees are
pruned.

- Words that occur fewer than 2 times are left out, because one-off words are often typos
  themselves.
- Short words allow 1 edit, longer words allow 2. The winner is the lowest distance, then the
  highest frequency.
- Levenshtein uses the two-row dynamic program. For ASCII words up to 64 bytes it runs on
  stack-allocated rows with no heap allocation, which made lookups 1.7× faster.
- **Why not Damerau distance (which counts swaps)?** The common "optimal string alignment"
  variant violates the triangle inequality, so a BK-tree using it could silently miss correct
  answers.
- A query is only "corrected" for words that match no document. Corrections rewrite just those
  words, so quotes and minus signs survive.

**Limitation.** About 4.5 ms per misspelled word on a 140 K-word vocabulary. **SymSpell**
precomputes every deletion of every word within distance 2 into a hash table, which brings lookups
down to microseconds at the cost of memory. That is the next step if spelling latency matters.

## Crawler

```
              tasks (unbuffered)            results
coordinator ───────────────────▶ workers ───────────▶ coordinator
 owns: FIFO frontier,           robots.txt, rate limit,
       seen set, counters       fetch, parse, emit page
```

- **One owner for crawl state.** Only the coordinator goroutine touches the frontier and the
  seen-URL set, so they need no locks. Workers only do I/O. This is Go's "share memory by
  communicating".
- **Backpressure and budget.** The coordinator offers a task only while
  `fetched + inFlight < MaxPages`, by using a nil channel in `select` to disable the send. The page
  budget is therefore exact, not approximate.
- **Termination detection.** The crawl ends when the frontier is empty (or the budget is used up)
  *and* no task is in flight. Checking only "is the frontier empty?" would stop too early, because
  an in-flight page can still discover new links.
- **BFS by depth.** A FIFO frontier means pages closer to the seeds are crawled first. Links found
  at `MaxDepth` are not followed.
- **Politeness.**
  - `robots.txt` is fetched once per host. Many workers may ask at the same moment, and `sync.Once`
    makes them all wait for a single fetch.
  - Rules follow RFC 9309: the most specific user-agent group applies, the longest matching rule
    wins, `Allow` beats `Disallow` on a tie, and `*` and `$` wildcards are supported. A missing file
    (4xx) allows everything. A server error or network failure means the rules are unknown, so the
    host is not crawled at all.
  - **Per-host rate limiting** works by slot reservation: under a lock, a worker reserves the next
    free time slot for that host, then sleeps *outside* the lock. Requests to different hosts never
    wait on each other. A site's `Crawl-delay` raises the delay, capped at 10 s.
- **Canonical URLs.** Fragments and credentials are removed, scheme and host lowercased, default
  ports dropped, query parameters sorted, and binary file extensions skipped.
- **Redirects.** Two URLs can redirect to the same page, and a worker only learns the final URL
  after fetching. A concurrent set (`sync.Map.LoadOrStore`) makes sure each final URL is emitted
  once. A test caught this bug.
- **Robustness.** Request timeouts, a response size cap, `Content-Type` checks (with sniffing as a
  fallback), invalid UTF-8 replaced, `noindex` and `nofollow` respected, and Ctrl-C cancels
  in-flight work and still saves the partial index.

**HTML parsing.** `htmltext` is a forgiving single-pass tokenizer. It skips comments and the
contents of `script`, `style` and `svg` (matching their closing tags without lowercasing the whole
document, which would be O(n²) and could shift byte offsets for some Unicode text), collects
`<a href>` links, and decodes entities. A full HTML5 parser such as `golang.org/x/net/html` handles
more edge cases. Writing a small one keeps the project dependency-free, and search only needs text
and links.

## Serving

- **LRU cache** for whole responses: a hash map plus a doubly linked list, O(1) for get and put,
  1,024 entries. Caching is safe because the served index is read-only. With live updates, the
  cache would need invalidation, for example by including an index version in the key.
- **Input limits.** Queries are capped at 256 bytes, page size at 50 and page number at 100.
  Out-of-range values are clamped, not rejected.
- **Security.** Strict `Content-Security-Policy: default-src 'self'` (no inline scripts),
  `nosniff`, the UI inserts all text with `textContent`, and JSON encoding escapes `<`.
- **Operations.** Server timeouts, panic recovery middleware, access logs, `/healthz`, and graceful
  shutdown on SIGINT and SIGTERM.

## Complexity summary

| Operation | Time | Notes |
|---|---|---|
| Analyze text of length n | O(n) | Stemming is O(word length) per word |
| Add document with u unique terms | O(n + u) | Only the appends happen under the write lock |
| Score query terms with M total postings | O(M) | Dense accumulator, no hashing |
| Top-k selection over m matches | O(m log k) | Size-k min-heap |
| Phrase check | O(s · k · log L + positions) | Shortest list first, then linear merges |
| Snippet | O(m log m + window end) | Positions come from the postings |
| Autocomplete top-k | ~O(p + k · σ · log h) | Best-first search; σ = alphabet size, h = heap size |
| Spelling correction | Sublinear in vocabulary in practice | BK-tree pruning; worst case O(V · L²) |
| LRU get / put | O(1) | |
| Save / load index | O(index size) | Load verifies the checksum first |

## Scaling up

What would change, roughly in order, as the corpus grows from thousands to billions of documents:

1. **DAAT with WAND / MaxScore.** Score fewer documents by skipping those that cannot reach the
   top k. Add **skip pointers** to postings for fast intersection.
2. **Immutable segments.** Write new documents to small segments, merge them in the background,
   and handle deletes with tombstones (Lucene's model). This enables live updates without a global
   write lock.
3. **Memory-mapped, block-compressed postings** so the index can be larger than RAM.
4. **Sharding.** Partition documents across machines. A query goes to every shard
   (scatter-gather), each returns its top k, and a broker merges them. Replicate shards for
   throughput and availability.
5. **Distributed crawling.** Use per-host queues with a priority scheduler (as in Mercator), a
   Bloom filter or RocksDB for the seen set, near-duplicate detection with SimHash, and recrawl
   scheduling based on how often pages change.
6. **Better ranking.** Add PageRank from the link graph, click signals, and a learning-to-rank
   model on top of BM25 features.

## Testing strategy

- **Reference outputs.** The Porter stemmer is checked against the reference implementation.
- **Brute-force oracles.** Trie top-k, BK-tree search and heap top-k are each compared with
  brute-force answers on thousands of random inputs.
- **Hermetic integration tests.** The crawler runs against in-process `httptest` servers covering
  robots rules, redirects, 404s, non-HTML responses, `noindex`, depth, page budgets, robots 5xx and
  cancellation. No network access is needed.
- **Failure injection.** Index files are corrupted and truncated, and the loader must return
  `ErrCorrupt`.
- **Concurrency.** Everything runs under `-race`. The index test runs 8 concurrent writers and
  readers and then checks that every postings list is still sorted.
- **Benchmarks.** `go test -bench` for indexing, search, phrase search and deserialization, plus
  `minisearch bench` for latency percentiles on a real corpus.
