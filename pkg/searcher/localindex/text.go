package localindex

import (
	"strings"
	"unicode"
	"unicode/utf8"

	"golang.org/x/text/unicode/norm"
)

const (
	// minTerm is the length of the shortest word a trigram index can find.
	minTerm    = 3
	maxTerms   = 10
	maxQuery   = 500
	sharpS     = rune(0xdf)
	softHyphen = rune(0xad)

	excerptBefore = 70
	excerptAfter  = 200
)

// fold makes texts comparable: lower case, without accents, the sharp s as ss, ligatures as letters,
// white space as one space. The second result holds, for each byte of the folded text and for its
// end, the position in s.
func fold(s string) (string, []int32) {
	out := make([]byte, 0, len(s)+16)
	pos := make([]int32, 0, len(s)+16)
	add := func(r rune, at int) {
		n := len(out)
		out = utf8.AppendRune(out, r)
		for range len(out) - n {
			pos = append(pos, int32(at))
		}
	}
	one := func(r rune, at int) {
		switch {
		case unicode.IsSpace(r):
			if len(out) == 0 || out[len(out)-1] != ' ' {
				add(' ', at)
			}
		case unicode.Is(unicode.Mn, r), r == softHyphen, r == 0, r == utf8.RuneError:
		default:
			if r = unicode.ToLower(r); r == sharpS {
				add('s', at)
				r = 's'
			}
			add(r, at)
		}
	}
	for i, r := range s {
		if r >= utf8.RuneSelf {
			if parts := norm.NFKD.PropertiesString(s[i:]).Decomposition(); parts != nil {
				for _, p := range string(parts) {
					one(p, i)
				}
				continue
			}
		}
		one(r, i)
	}
	return string(out), append(pos, int32(len(s)))
}

// terms returns the folded words of a query; what is in quotation marks is one word. Words that are
// too short for the index are left out.
func terms(query string) []string {
	if len(query) > maxQuery {
		query = strings.ToValidUTF8(query[:maxQuery], "")
	}
	var res []string
	for i, part := range strings.Split(query, `"`) {
		words := []string{part}
		if i%2 == 0 {
			words = strings.Fields(part)
		}
		for _, w := range words {
			w, _ = fold(w)
			if w = strings.TrimSpace(w); utf8.RuneCountInString(w) >= minTerm && len(res) < maxTerms {
				res = append(res, w)
			}
		}
	}
	return res
}

// umlautless writes ae, oe and ue as the index has the umlauts they can stand for.
var umlautless = strings.NewReplacer("ae", "a", "oe", "o", "ue", "u")

// spellings returns the ways a word of a query can be written in the index.
func spellings(term string) []string {
	if other := umlautless.Replace(term); other != term && utf8.RuneCountInString(other) >= minTerm {
		return []string{term, other}
	}
	return []string{term}
}

// matchOf makes the FTS5 expression of a query, "" if nothing can be searched for.
func matchOf(query string) string {
	var all []string
	for _, t := range terms(query) {
		var ways []string
		for _, s := range spellings(t) {
			ways = append(ways, `"`+s+`"`)
		}
		all = append(all, "("+strings.Join(ways, " OR ")+")")
	}
	return strings.Join(all, " AND ")
}

// noMarks keeps marks that are part of a text apart from those of the excerpt.
var noMarks = strings.NewReplacer("<em>", "", "</em>", "")

func excerpt(text string, terms []string) string {
	folded, pos := fold(text)
	first, words := -1, []string{}
	for _, t := range terms {
		for _, s := range spellings(t) {
			words = append(words, s)
			if i := strings.Index(folded, s); first < 0 && i >= 0 {
				first = i
			}
		}
	}
	first = max(first, 0)

	// The window, from a position where a character begins to another one. Between two bytes with
	// the same position is the middle of a character.
	start, end := max(0, first-excerptBefore), min(len(folded), first+excerptAfter)
	for start > 0 && pos[start] == pos[start-1] {
		start--
	}
	for end < len(folded) && end > 0 && pos[end] == pos[end-1] {
		end++
	}

	var b strings.Builder
	write := func(from, to int) {
		b.WriteString(noMarks.Replace(text[pos[from]:pos[to]]))
	}
	at := start
	for at < end {
		next, length := -1, 0
		for _, w := range words {
			if i := strings.Index(folded[at:end], w); i >= 0 && (next < 0 || at+i < next || at+i == next && len(w) > length) {
				next, length = at+i, len(w)
			}
		}
		if next < 0 {
			break
		}
		write(at, next)
		b.WriteString("<em>")
		write(next, next+length)
		b.WriteString("</em>")
		at = next + length
	}
	if at < end {
		write(at, end)
	}
	res := strings.Join(strings.Fields(b.String()), " ")
	if start > 0 {
		res = "..." + res
	}
	if end < len(folded) {
		res += "..."
	}
	return res
}
