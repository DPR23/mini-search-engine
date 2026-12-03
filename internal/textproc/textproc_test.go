package textproc

import (
	"reflect"
	"testing"
)

func TestStem(t *testing.T) {
	// Expected outputs come from Porter's reference implementation.
	cases := map[string]string{
		"caresses": "caress", "ponies": "poni", "ties": "ti", "caress": "caress",
		"cats": "cat", "feed": "feed", "agreed": "agre", "plastered": "plaster",
		"bled": "bled", "motoring": "motor", "sing": "sing", "conflated": "conflat",
		"troubled": "troubl", "sized": "size", "hopping": "hop", "tanned": "tan",
		"falling": "fall", "hissing": "hiss", "fizzed": "fizz", "failing": "fail",
		"filing": "file", "happy": "happi", "sky": "sky", "relational": "relat",
		"conditional": "condit", "rational": "ration", "valenci": "valenc",
		"hesitanci": "hesit", "digitizer": "digit", "conformabli": "conform",
		"radicalli": "radic", "differentli": "differ", "vileli": "vile",
		"analogousli": "analog", "vietnamization": "vietnam",
		"predication": "predic", "operator": "oper", "feudalism": "feudal",
		"decisiveness": "decis", "hopefulness": "hope", "callousness": "callous",
		"formaliti": "formal", "sensitiviti": "sensit", "sensibiliti": "sensibl",
		"triplicate": "triplic", "formative": "form", "formalize": "formal",
		"electriciti": "electr", "electrical": "electr", "hopeful": "hope",
		"goodness": "good", "revival": "reviv", "allowance": "allow",
		"inference": "infer", "airliner": "airlin", "gyroscopic": "gyroscop",
		"adjustable": "adjust", "defensible": "defens", "irritant": "irrit",
		"replacement": "replac", "adjustment": "adjust", "dependent": "depend",
		"adoption": "adopt", "homologou": "homolog", "communism": "commun",
		"activate": "activ", "angulariti": "angular", "homologous": "homolog",
		"effective": "effect", "bowdlerize": "bowdler", "probate": "probat",
		"rate": "rate", "cease": "ceas", "controll": "control", "roll": "roll",
		"generalizations": "gener", "oscillators": "oscil",
		"connection": "connect", "connected": "connect", "connecting": "connect",
		"searching": "search", "searches": "search", "engines": "engin",
		// Unchanged: too short or not plain a-z.
		"go": "go", "x86": "x86", "naïve": "naïve",
	}
	for in, want := range cases {
		if got := Stem(in); got != want {
			t.Errorf("Stem(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestWords(t *testing.T) {
	got := Words("Hello, World! It's 2026 -- café_au-lait\tGo1.24")
	want := []string{"hello", "world", "it", "s", "2026", "café", "au", "lait", "go1", "24"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("Words = %q, want %q", got, want)
	}
}

func TestSpansCoverOriginalText(t *testing.T) {
	text := "  Binary search, then sort!"
	var words []string
	for _, s := range Spans(text) {
		words = append(words, text[s.Start:s.End])
	}
	want := []string{"Binary", "search", "then", "sort"}
	if !reflect.DeepEqual(words, want) {
		t.Fatalf("got %q, want %q", words, want)
	}
}

func TestAnalyzeKeepsPositionsAcrossStopwords(t *testing.T) {
	got := Analyze("The state of the art in searching")
	want := []Token{{"state", 1}, {"art", 4}, {"search", 6}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("Analyze = %v, want %v", got, want)
	}
}

func TestNormalizeRejectsLongTokens(t *testing.T) {
	long := "a" + string(make([]byte, MaxTokenLen))
	if _, ok := Normalize(long); ok {
		t.Fatal("expected over-long token to be rejected")
	}
	if _, ok := Normalize("the"); ok {
		t.Fatal("expected stopword to be rejected")
	}
}

func BenchmarkAnalyze(b *testing.B) {
	text := "Search engines build an inverted index that maps every term to the " +
		"documents containing it, then rank matches with scoring functions like BM25. "
	for i := 0; i < 4; i++ {
		text += text
	}
	b.SetBytes(int64(len(text)))
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		Analyze(text)
	}
}
