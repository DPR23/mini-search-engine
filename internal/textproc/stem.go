package textproc

// This file implements the Porter stemming algorithm (M.F. Porter, 1980,
// "An algorithm for suffix stripping"), following the reference C
// implementation, including its two small departures from the paper
// ("bli" -> "ble" and "logi" -> "log" in step 2).
//
// A stemmer reduces related words to a common root: "connection",
// "connected" and "connecting" all become "connect". The root does not have
// to be a real word ("happy" -> "happi"); it only has to be consistent.

type stemmer struct {
	b []byte // the word being stemmed
	k int    // index of the last letter of the current word
	j int    // general offset set by ends()
}

// Stem returns the Porter stem of a lowercase ASCII word. Words that are
// short or contain non a-z characters are returned unchanged.
func Stem(word string) string {
	if len(word) <= 2 {
		return word
	}
	for i := 0; i < len(word); i++ {
		if c := word[i]; c < 'a' || c > 'z' {
			return word
		}
	}
	z := &stemmer{b: []byte(word), k: len(word) - 1}
	z.step1ab()
	if z.k > 0 {
		z.step1c()
		z.step2()
		z.step3()
		z.step4()
		z.step5()
	}
	return string(z.b[:z.k+1])
}

// cons reports whether b[i] is a consonant. 'y' is a consonant unless it
// follows a consonant.
func (z *stemmer) cons(i int) bool {
	switch z.b[i] {
	case 'a', 'e', 'i', 'o', 'u':
		return false
	case 'y':
		if i == 0 {
			return true
		}
		return !z.cons(i - 1)
	}
	return true
}

// m measures the number of vowel-consonant sequences in b[0..j].
// With c = consonant run and v = vowel run, every word has the form
// [c](vc){m}[v], and m is that count:
//
//	tr, ee, tree       -> m=0
//	trouble, oats      -> m=1
//	troubles, private  -> m=2
func (z *stemmer) m() int {
	n, i := 0, 0
	for {
		if i > z.j {
			return n
		}
		if !z.cons(i) {
			break
		}
		i++
	}
	i++
	for {
		for {
			if i > z.j {
				return n
			}
			if z.cons(i) {
				break
			}
			i++
		}
		i++
		n++
		for {
			if i > z.j {
				return n
			}
			if !z.cons(i) {
				break
			}
			i++
		}
		i++
	}
}

// vowelInStem reports whether b[0..j] contains a vowel.
func (z *stemmer) vowelInStem() bool {
	for i := 0; i <= z.j; i++ {
		if !z.cons(i) {
			return true
		}
	}
	return false
}

// doublec reports whether b[j-1..j] is a double consonant.
func (z *stemmer) doublec(j int) bool {
	if j < 1 || z.b[j] != z.b[j-1] {
		return false
	}
	return z.cons(j)
}

// cvc reports whether b[i-2..i] is consonant-vowel-consonant and the final
// consonant is not w, x or y. Used to restore an 'e' (hop(e), cav(e)).
func (z *stemmer) cvc(i int) bool {
	if i < 2 || !z.cons(i) || z.cons(i-1) || !z.cons(i-2) {
		return false
	}
	switch z.b[i] {
	case 'w', 'x', 'y':
		return false
	}
	return true
}

// ends reports whether b[0..k] ends with s, and if so sets j to the index
// just before the suffix.
func (z *stemmer) ends(s string) bool {
	l := len(s)
	if l > z.k+1 {
		return false
	}
	if string(z.b[z.k-l+1:z.k+1]) != s {
		return false
	}
	z.j = z.k - l
	return true
}

// setto replaces b[j+1..k] with s and adjusts k.
func (z *stemmer) setto(s string) {
	z.b = append(z.b[:z.j+1], s...)
	z.k = z.j + len(s)
}

// r replaces the suffix with s only if the remaining stem has m > 0.
func (z *stemmer) r(s string) {
	if z.m() > 0 {
		z.setto(s)
	}
}

// step1ab removes plurals and -ed or -ing.
//
//	caresses -> caress   ponies -> poni   cats -> cat
//	feed -> feed         agreed -> agree  plastered -> plaster
//	motoring -> motor    hopping -> hop   filing -> file
func (z *stemmer) step1ab() {
	if z.b[z.k] == 's' {
		switch {
		case z.ends("sses"):
			z.k -= 2
		case z.ends("ies"):
			z.setto("i")
		case z.b[z.k-1] != 's':
			z.k--
		}
	}
	if z.ends("eed") {
		if z.m() > 0 {
			z.k--
		}
	} else if (z.ends("ed") || z.ends("ing")) && z.vowelInStem() {
		z.k = z.j
		switch {
		case z.ends("at"):
			z.setto("ate")
		case z.ends("bl"):
			z.setto("ble")
		case z.ends("iz"):
			z.setto("ize")
		case z.doublec(z.k):
			z.k--
			switch z.b[z.k] {
			case 'l', 's', 'z':
				z.k++
			}
		case z.m() == 1 && z.cvc(z.k):
			z.setto("e")
		}
	}
}

// step1c turns a terminal y into i when there is another vowel in the stem.
func (z *stemmer) step1c() {
	if z.ends("y") && z.vowelInStem() {
		z.b[z.k] = 'i'
	}
}

// step2 maps double suffixes to single ones (-ization -> -ize, ...).
func (z *stemmer) step2() {
	switch z.b[z.k-1] {
	case 'a':
		if z.ends("ational") {
			z.r("ate")
		} else if z.ends("tional") {
			z.r("tion")
		}
	case 'c':
		if z.ends("enci") {
			z.r("ence")
		} else if z.ends("anci") {
			z.r("ance")
		}
	case 'e':
		if z.ends("izer") {
			z.r("ize")
		}
	case 'l':
		if z.ends("bli") {
			z.r("ble")
		} else if z.ends("alli") {
			z.r("al")
		} else if z.ends("entli") {
			z.r("ent")
		} else if z.ends("eli") {
			z.r("e")
		} else if z.ends("ousli") {
			z.r("ous")
		}
	case 'o':
		if z.ends("ization") {
			z.r("ize")
		} else if z.ends("ation") {
			z.r("ate")
		} else if z.ends("ator") {
			z.r("ate")
		}
	case 's':
		if z.ends("alism") {
			z.r("al")
		} else if z.ends("iveness") {
			z.r("ive")
		} else if z.ends("fulness") {
			z.r("ful")
		} else if z.ends("ousness") {
			z.r("ous")
		}
	case 't':
		if z.ends("aliti") {
			z.r("al")
		} else if z.ends("iviti") {
			z.r("ive")
		} else if z.ends("biliti") {
			z.r("ble")
		}
	case 'g':
		if z.ends("logi") {
			z.r("log")
		}
	}
}

// step3 handles -ic-, -full, -ness etc.
func (z *stemmer) step3() {
	switch z.b[z.k] {
	case 'e':
		if z.ends("icate") {
			z.r("ic")
		} else if z.ends("ative") {
			z.r("")
		} else if z.ends("alize") {
			z.r("al")
		}
	case 'i':
		if z.ends("iciti") {
			z.r("ic")
		}
	case 'l':
		if z.ends("ical") {
			z.r("ic")
		} else if z.ends("ful") {
			z.r("")
		}
	case 's':
		if z.ends("ness") {
			z.r("")
		}
	}
}

// step4 removes -ant, -ence etc. when the stem has m > 1.
func (z *stemmer) step4() {
	matched := false
	switch z.b[z.k-1] {
	case 'a':
		matched = z.ends("al")
	case 'c':
		matched = z.ends("ance") || z.ends("ence")
	case 'e':
		matched = z.ends("er")
	case 'i':
		matched = z.ends("ic")
	case 'l':
		matched = z.ends("able") || z.ends("ible")
	case 'n':
		matched = z.ends("ant") || z.ends("ement") || z.ends("ment") || z.ends("ent")
	case 'o':
		if z.ends("ion") && z.j >= 0 && (z.b[z.j] == 's' || z.b[z.j] == 't') {
			matched = true
		} else {
			matched = z.ends("ou")
		}
	case 's':
		matched = z.ends("ism")
	case 't':
		matched = z.ends("ate") || z.ends("iti")
	case 'u':
		matched = z.ends("ous")
	case 'v':
		matched = z.ends("ive")
	case 'z':
		matched = z.ends("ize")
	}
	if matched && z.m() > 1 {
		z.k = z.j
	}
}

// step5 removes a final -e and reduces -ll to -l when m > 1.
func (z *stemmer) step5() {
	z.j = z.k
	if z.b[z.k] == 'e' {
		a := z.m()
		if a > 1 || (a == 1 && !z.cvc(z.k-1)) {
			z.k--
		}
	}
	if z.b[z.k] == 'l' && z.doublec(z.k) && z.m() > 1 {
		z.k--
	}
}
