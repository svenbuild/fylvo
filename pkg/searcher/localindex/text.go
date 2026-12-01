package localindex

import (
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/samber/lo"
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
	// maxOriginal limits what one character of the folded text shows of the original, with its marks.
	maxOriginal = 32

	// maxUmlauts is in how many places every spelling of a word is tried.
	maxUmlauts = 4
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

// terms returns the words of a query, each in all its spellings; what is in quotation marks is one
// word. Words that are too short for the index are left out.
func terms(query string) [][]string {
	if len(query) > maxQuery {
		query = strings.ToValidUTF8(query[:maxQuery], "")
	}
	var res [][]string
	// The wide quotation mark is an ordinary one for fold, too.
	for i, part := range strings.Split(strings.ReplaceAll(query, "\uff02", `"`), `"`) {
		words := []string{part}
		if i%2 == 0 {
			words = strings.Fields(part)
		}
		for _, w := range words {
			if ways := spellings(w); len(ways) > 0 && len(res) < maxTerms {
				res = append(res, ways)
			}
		}
	}
	return res
}

var (
	writtenOut = strings.NewReplacer("ä", "ae", "ö", "oe", "ü", "ue", "Ä", "ae", "Ö", "oe", "Ü", "ue")
	umlauts    = regexp.MustCompile("[aou]e")
)

// spellings returns the ways a word of a query can be written in the index, the folded word first.
// An umlaut is a, o or u there, or ae, oe or ue if the text has it like that, and what looks like a
// written out one in the query need not be one ("Steuererklaerung").
func spellings(word string) []string {
	folded := func(s string) string {
		s, _ = fold(s)
		return strings.TrimSpace(s)
	}
	typed := folded(word)
	if utf8.RuneCountInString(typed) < minTerm {
		return nil
	}
	long := folded(writtenOut.Replace(norm.NFC.String(word)))
	at := umlauts.FindAllStringIndex(long, -1)
	res := []string{typed, long, umlauts.ReplaceAllStringFunc(long, func(s string) string { return s[:1] })}
	if len(at) <= maxUmlauts {
		for i := range 1 << len(at) {
			way, from := "", 0
			for j, place := range at {
				way += long[from : place[1]-(i>>j&1)]
				from = place[1]
			}
			res = append(res, way+long[from:])
		}
	}
	return lo.Filter(lo.Uniq(res), func(s string, _ int) bool { return utf8.RuneCountInString(s) >= minTerm })
}

// matchOf makes the FTS5 expression of a query, "" if nothing can be searched for.
func matchOf(query string) string {
	var all []string
	for _, t := range terms(query) {
		ways := lo.Map(t, func(s string, _ int) string { return `"` + strings.ReplaceAll(s, `"`, `""`) + `"` })
		all = append(all, "("+strings.Join(ways, " OR ")+")")
	}
	return strings.Join(all, " AND ")
}

// noMarks keeps marks that are part of a text apart from those of the excerpt.
var noMarks = strings.NewReplacer("<em>", "", "</em>", "")

func excerpt(text string, terms [][]string) string {
	folded, pos := fold(text)
	first, words := -1, []string{}
	for _, t := range terms {
		for _, s := range t {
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
		var part strings.Builder
		for from < to {
			next := from + 1
			for next < to && pos[next] == pos[from] {
				next++
			}
			piece := text[pos[from]:pos[next]]
			part.WriteString(strings.ToValidUTF8(piece[:min(len(piece), maxOriginal)], ""))
			from = next
		}
		b.WriteString(noMarks.Replace(part.String()))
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
