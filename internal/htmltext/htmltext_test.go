package htmltext

import (
	"reflect"
	"testing"
)

func TestParse(t *testing.T) {
	doc := `<!DOCTYPE html>
<html><head>
  <title>Binary Search &amp; Friends</title>
  <meta name="robots" content="index, follow">
  <style>body { color: red } a < b</style>
  <script>if (a < b && c > d) { document.write("<p>not text</p>") }</script>
</head>
<body>
  <!-- a comment with <a href="/hidden">link</a> -->
  <h1>Searching</h1><p>Halve the   interval&nbsp;each step.</p>
  <a href="/one">One</a> <A HREF='two.html' class=x>Two</A>
  <a href=three>Three</a> <a rel="nofollow" href="/ads">Ad</a>
  <p>3 < 5 is true</p>
  <SCRIPT type="text/javascript">var hidden = 1;</SCRIPT>
</body></html>`
	p := Parse(doc)
	if p.Title != "Binary Search & Friends" {
		t.Errorf("Title = %q", p.Title)
	}
	wantText := "Searching Halve the interval each step. One Two Three Ad 3 < 5 is true"
	if p.Text != wantText {
		t.Errorf("Text = %q\nwant  %q", p.Text, wantText)
	}
	if want := []string{"/one", "two.html", "three"}; !reflect.DeepEqual(p.Links, want) {
		t.Errorf("Links = %q, want %q", p.Links, want)
	}
	if p.NoIndex || p.NoFollow {
		t.Error("robots meta misread")
	}
}

func TestParseRobotsMeta(t *testing.T) {
	p := Parse(`<meta name="ROBOTS" content="NOINDEX, NOFOLLOW"><p>secret</p>`)
	if !p.NoIndex || !p.NoFollow {
		t.Fatalf("got %+v", p)
	}
}

func TestParseMalformed(t *testing.T) {
	// Unclosed tags, attributes and comments must not panic or loop forever.
	for _, doc := range []string{
		"<", "<a", `<a href="x`, "<!--", "<script>never closed", "<<<>>>", "</", "<p>ok</p",
		"<title>unclosed title", "a <b>bold</b> word", "<1notatag>",
	} {
		Parse(doc)
	}
	if got := Parse("a <b>bold</b> word").Text; got != "a bold word" {
		t.Errorf("Text = %q", got)
	}
}
