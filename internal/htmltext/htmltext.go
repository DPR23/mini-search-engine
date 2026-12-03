// Package htmltext extracts the title, visible text and links from HTML.
//
// It is a small single-pass tokenizer written with the standard library only.
// It is deliberately forgiving: real-world HTML is often malformed, and for
// search we only need readable text and hrefs, not a full DOM.
package htmltext

import (
	"html"
	"strings"
	"unicode"
)

// Page is what we extract from one HTML document.
type Page struct {
	Title    string
	Text     string   // visible text, whitespace-collapsed
	Links    []string // raw href values of <a> tags, in document order
	NoIndex  bool     // <meta name="robots" content="noindex">
	NoFollow bool     // <meta name="robots" content="nofollow">
}

// rawTextTags hold content that is not visible text and must be skipped
// wholesale (their bodies may contain "<" characters that are not tags).
var rawTextTags = map[string]bool{
	"script": true, "style": true, "noscript": true, "template": true, "svg": true,
}

// Parse extracts a Page from an HTML document.
func Parse(doc string) Page {
	var p Page
	var text, title strings.Builder
	inTitle := false

	for i := 0; i < len(doc); {
		lt := strings.IndexByte(doc[i:], '<')
		if lt < 0 {
			lt = len(doc) - i
		}
		if lt > 0 {
			chunk := doc[i : i+lt]
			if inTitle {
				title.WriteString(chunk)
			} else {
				text.WriteString(chunk)
			}
			i += lt
			continue
		}
		// doc[i] == '<'
		switch {
		case strings.HasPrefix(doc[i:], "<!--"):
			end := strings.Index(doc[i+4:], "-->")
			if end < 0 {
				i = len(doc)
			} else {
				i += 4 + end + 3
			}
			continue
		case strings.HasPrefix(doc[i:], "<!") || strings.HasPrefix(doc[i:], "<?"):
			i = skipPast(doc, i, '>')
			continue
		}

		name, attrs, closing, next := parseTag(doc, i)
		if name == "" {
			// A stray '<' that does not start a tag is literal text.
			text.WriteByte('<')
			i++
			continue
		}
		i = next
		// Every tag boundary separates words ("<p>a</p><p>b</p>" -> "a b").
		text.WriteByte(' ')

		switch {
		case closing && name == "title":
			inTitle = false
		case closing:
		case name == "title":
			inTitle = true
		case rawTextTags[name]:
			i = skipRawText(doc, i, name)
		case name == "a":
			if href, ok := attrs["href"]; ok && !strings.Contains(attrs["rel"], "nofollow") {
				p.Links = append(p.Links, strings.TrimSpace(href))
			}
		case name == "meta" && strings.EqualFold(attrs["name"], "robots"):
			c := strings.ToLower(attrs["content"])
			p.NoIndex = p.NoIndex || strings.Contains(c, "noindex") || strings.Contains(c, "none")
			p.NoFollow = p.NoFollow || strings.Contains(c, "nofollow") || strings.Contains(c, "none")
		}
	}
	p.Title = collapse(html.UnescapeString(title.String()))
	p.Text = collapse(html.UnescapeString(text.String()))
	return p
}

// parseTag parses the tag starting at doc[i] == '<'. It returns the lowercase
// tag name (empty if this is not a tag), its attributes, whether it is a
// closing tag, and the index just past the closing '>'.
func parseTag(doc string, i int) (name string, attrs map[string]string, closing bool, next int) {
	j := i + 1
	if j < len(doc) && doc[j] == '/' {
		closing = true
		j++
	}
	start := j
	for j < len(doc) && (isAlnum(doc[j]) || doc[j] == '-' || doc[j] == ':') {
		j++
	}
	if j == start || !isLetter(doc[start]) {
		return "", nil, false, i + 1
	}
	name = strings.ToLower(doc[start:j])
	attrs = make(map[string]string)

	for j < len(doc) {
		for j < len(doc) && (isSpace(doc[j]) || doc[j] == '/') {
			j++
		}
		if j >= len(doc) {
			break
		}
		if doc[j] == '>' {
			return name, attrs, closing, j + 1
		}
		// Attribute name.
		ks := j
		for j < len(doc) && !isSpace(doc[j]) && doc[j] != '=' && doc[j] != '>' && doc[j] != '/' {
			j++
		}
		key := strings.ToLower(doc[ks:j])
		for j < len(doc) && isSpace(doc[j]) {
			j++
		}
		val := ""
		if j < len(doc) && doc[j] == '=' {
			j++
			for j < len(doc) && isSpace(doc[j]) {
				j++
			}
			if j < len(doc) && (doc[j] == '"' || doc[j] == '\'') {
				q := doc[j]
				end := strings.IndexByte(doc[j+1:], q)
				if end < 0 {
					val, j = doc[j+1:], len(doc)
				} else {
					val, j = doc[j+1:j+1+end], j+1+end+1
				}
			} else {
				vs := j
				for j < len(doc) && !isSpace(doc[j]) && doc[j] != '>' {
					j++
				}
				val = doc[vs:j]
			}
		}
		if key != "" {
			if _, exists := attrs[key]; !exists {
				attrs[key] = html.UnescapeString(val)
			}
		}
	}
	return name, attrs, closing, len(doc)
}

// skipRawText skips to just after the matching </name> tag. The comparison is
// case-insensitive without lowercasing the document, which keeps it O(n) and
// keeps byte offsets valid for any Unicode content.
func skipRawText(doc string, i int, name string) int {
	for {
		k := strings.Index(doc[i:], "</")
		if k < 0 {
			return len(doc)
		}
		j := i + k + 2
		if j+len(name) <= len(doc) && strings.EqualFold(doc[j:j+len(name)], name) {
			return skipPast(doc, j, '>')
		}
		i = j
	}
}

func skipPast(doc string, i int, c byte) int {
	end := strings.IndexByte(doc[i:], c)
	if end < 0 {
		return len(doc)
	}
	return i + end + 1
}

// collapse trims and squeezes all whitespace runs to single spaces.
func collapse(s string) string {
	return strings.Join(strings.FieldsFunc(s, unicode.IsSpace), " ")
}

func isSpace(c byte) bool  { return c == ' ' || c == '\t' || c == '\n' || c == '\r' || c == '\f' }
func isLetter(c byte) bool { return (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') }
func isAlnum(c byte) bool  { return isLetter(c) || (c >= '0' && c <= '9') }
