package index

import (
	"bufio"
	"encoding/binary"
	"errors"
	"fmt"
	"hash/crc32"
	"io"
	"os"
	"path/filepath"
	"sort"
)

// On-disk format (all integers are unsigned varints unless noted):
//
//	magic "MSEIDX" | version
//	numDocs   { url | title | body | length | titleLen }*
//	numTerms  { term | df { docDelta | tf | posDelta* }* }*     terms sorted
//	numWords  { word | freq }*
//	crc32c (4 bytes, little endian) of everything above
//
// Postings are delta-encoded: DocIDs within a list and positions within a
// posting are stored as gaps from the previous value. Gaps are small numbers,
// and varints store small numbers in 1-2 bytes instead of 4, which is the same
// idea real engines such as Lucene use to keep indexes compact.

const (
	magic   = "MSEIDX"
	version = 1
	// Defensive limits so a corrupt or malicious file cannot make us allocate
	// unbounded memory.
	maxStringLen = 64 << 20
	maxCount     = 1 << 30
)

var crcTable = crc32.MakeTable(crc32.Castagnoli)

// ErrCorrupt is returned when an index file fails validation.
var ErrCorrupt = errors.New("index file is corrupt")

type encoder struct {
	w   *bufio.Writer
	buf [binary.MaxVarintLen64]byte
	err error
}

func (e *encoder) uvarint(x uint64) {
	if e.err != nil {
		return
	}
	n := binary.PutUvarint(e.buf[:], x)
	_, e.err = e.w.Write(e.buf[:n])
}

func (e *encoder) str(s string) {
	e.uvarint(uint64(len(s)))
	if e.err == nil {
		_, e.err = e.w.WriteString(s)
	}
}

// WriteTo serializes the index. It implements io.WriterTo.
func (ix *Index) WriteTo(w io.Writer) (int64, error) {
	ix.mu.RLock()
	defer ix.mu.RUnlock()

	crc := crc32.New(crcTable)
	cw := &countingWriter{w: io.MultiWriter(w, crc)}
	e := &encoder{w: bufio.NewWriterSize(cw, 1<<16)}

	_, e.err = e.w.WriteString(magic)
	e.uvarint(version)

	e.uvarint(uint64(len(ix.docs)))
	for _, d := range ix.docs {
		e.str(d.URL)
		e.str(d.Title)
		e.str(d.Body)
		e.uvarint(uint64(d.Length))
		e.uvarint(uint64(d.TitleLen))
	}

	terms := ix.sortedTerms()
	e.uvarint(uint64(len(terms)))
	for _, term := range terms {
		plist := ix.postings[term]
		e.str(term)
		e.uvarint(uint64(len(plist)))
		var prevDoc DocID
		for _, p := range plist {
			e.uvarint(uint64(p.Doc - prevDoc))
			prevDoc = p.Doc
			e.uvarint(uint64(len(p.Positions)))
			var prevPos uint32
			for _, pos := range p.Positions {
				e.uvarint(uint64(pos - prevPos))
				prevPos = pos
			}
		}
	}

	words := make([]string, 0, len(ix.words))
	for w := range ix.words {
		words = append(words, w)
	}
	sort.Strings(words)
	e.uvarint(uint64(len(words)))
	for _, w := range words {
		e.str(w)
		e.uvarint(uint64(ix.words[w]))
	}

	if e.err == nil {
		e.err = e.w.Flush()
	}
	if e.err != nil {
		return cw.n, e.err
	}
	// The checksum covers everything before it; write it to w only.
	var sum [4]byte
	binary.LittleEndian.PutUint32(sum[:], crc.Sum32())
	n, err := w.Write(sum[:])
	return cw.n + int64(n), err
}

type countingWriter struct {
	w io.Writer
	n int64
}

func (c *countingWriter) Write(p []byte) (int, error) {
	n, err := c.w.Write(p)
	c.n += int64(n)
	return n, err
}

// decoder parses an in-memory index file with a moving cursor.
type decoder struct {
	buf []byte
	err error
}

func (d *decoder) fail(msg string) {
	if d.err == nil {
		d.err = fmt.Errorf("%w: %s", ErrCorrupt, msg)
	}
}

func (d *decoder) uvarint() uint64 {
	if d.err != nil {
		return 0
	}
	x, n := binary.Uvarint(d.buf)
	if n <= 0 {
		d.fail("bad varint")
		return 0
	}
	d.buf = d.buf[n:]
	return x
}

func (d *decoder) count() int {
	n := d.uvarint()
	if n > maxCount {
		d.fail("count too large")
		return 0
	}
	return int(n)
}

func (d *decoder) str() string {
	n := d.uvarint()
	if d.err != nil {
		return ""
	}
	if n > maxStringLen || n > uint64(len(d.buf)) {
		d.fail("string length out of range")
		return ""
	}
	s := string(d.buf[:n])
	d.buf = d.buf[n:]
	return s
}

// Read deserializes an index written by WriteTo. The checksum is verified
// before parsing, so corruption is reported instead of producing a bad index.
func Read(r io.Reader) (*Index, error) {
	data, err := io.ReadAll(r)
	if err != nil {
		return nil, err
	}
	if len(data) < len(magic)+4 || string(data[:len(magic)]) != magic {
		return nil, fmt.Errorf("%w: bad magic header", ErrCorrupt)
	}
	body, sum := data[:len(data)-4], data[len(data)-4:]
	if crc32.Checksum(body, crcTable) != binary.LittleEndian.Uint32(sum) {
		return nil, fmt.Errorf("%w: checksum mismatch", ErrCorrupt)
	}
	d := &decoder{buf: body[len(magic):]}
	if v := d.uvarint(); d.err == nil && v != version {
		return nil, fmt.Errorf("unsupported index version %d", v)
	}

	ix := New()
	numDocs := d.count()
	ix.docs = make([]Document, 0, min(numDocs, len(d.buf)))
	for i := 0; i < numDocs && d.err == nil; i++ {
		doc := Document{URL: d.str(), Title: d.str(), Body: d.str()}
		doc.Length = uint32(d.uvarint())
		doc.TitleLen = uint32(d.uvarint())
		ix.docs = append(ix.docs, doc)
		ix.byURL[doc.URL] = DocID(i)
		ix.totalLen += uint64(doc.Length)
	}

	numTerms := d.count()
	for i := 0; i < numTerms && d.err == nil; i++ {
		term := d.str()
		df := d.count()
		if df > numDocs {
			d.fail("document frequency exceeds document count")
			break
		}
		plist := make([]Posting, 0, df)
		var doc DocID
		for j := 0; j < df && d.err == nil; j++ {
			doc += DocID(d.uvarint())
			tf := d.count()
			if int(doc) >= numDocs || tf > len(d.buf) {
				d.fail("posting out of range")
				break
			}
			pos := make([]uint32, tf)
			var p uint32
			for k := range pos {
				p += uint32(d.uvarint())
				pos[k] = p
			}
			plist = append(plist, Posting{Doc: doc, Positions: pos})
		}
		ix.postings[term] = plist
	}

	numWords := d.count()
	for i := 0; i < numWords && d.err == nil; i++ {
		w := d.str()
		ix.words[w] = uint32(d.uvarint())
	}
	if d.err != nil {
		return nil, d.err
	}
	if len(d.buf) != 0 {
		return nil, fmt.Errorf("%w: trailing data", ErrCorrupt)
	}
	return ix, nil
}

// Save writes the index to path atomically: it writes a temporary file in the
// same directory and renames it, so a crash never leaves a half-written index.
func (ix *Index) Save(path string) error {
	dir := filepath.Dir(path)
	tmp, err := os.CreateTemp(dir, ".index-*.tmp")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name()) // no-op after a successful rename
	if _, err := ix.WriteTo(tmp); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Chmod(0o644); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), path)
}

// Load reads an index file from disk.
func Load(path string) (*Index, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return Read(f)
}
