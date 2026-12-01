package textextract

import (
	"bytes"
	"math"
	"regexp"
	"strconv"
	"strings"
	"unicode/utf16"
	"unicode/utf8"

	"golang.org/x/text/encoding/charmap"
)

// parsePDF adds the text of the pages in their order. An encrypted document is not read.
func parsePDF(doc []byte, out *text) error {
	f, err := openPDF(doc)
	if err != nil {
		return err
	}
	raw := &text{}
	r := &pdfReader{f: f, out: raw, fonts: map[pdfRef]*pdfFont{}, seen: map[pdfRef]bool{}}
	err = r.pages()
	if f.left <= 0 {
		return errPDFBudget
	}
	if addErr := out.add(hyphenated.ReplaceAllString(raw.b.String(), "$1$2")); addErr != nil {
		return addErr
	}
	return err
}

// hyphenated is a word parted at the end of a line.
var hyphenated = regexp.MustCompile(`(\p{L})-\n(\p{Ll})`)

type (
	pdfReader struct {
		f     *pdfFile
		out   *text
		fonts map[pdfRef]*pdfFont
		// seen are the pages and the forms, each is read once.
		seen map[pdfRef]bool

		// Where the text before ended, and how high it was.
		x, y, height float64
	}

	pdfMatrix [6]float64

	// pdfState is what q keeps and Q brings back.
	pdfState struct {
		ctm                       pdfMatrix
		font                      *pdfFont
		size, chars, words, scale float64
		leading, rise             float64
	}

	pdfFont struct {
		// wide: the characters are two bytes long.
		wide      bool
		unicode   map[int]string
		base      map[int]string
		widths    map[int]float64
		width     float64
		codeBytes int
	}
)

func (m pdfMatrix) mul(n pdfMatrix) pdfMatrix {
	return pdfMatrix{
		m[0]*n[0] + m[1]*n[2], m[0]*n[1] + m[1]*n[3],
		m[2]*n[0] + m[3]*n[2], m[2]*n[1] + m[3]*n[3],
		m[4]*n[0] + m[5]*n[2] + n[4], m[4]*n[1] + m[5]*n[3] + n[5],
	}
}

func (r *pdfReader) pages() error {
	for _, o := range r.f.objects {
		if d, ok := o.(pdfDict); ok && d["Type"] == pdfName("Catalog") && d["Pages"] != nil {
			if err := r.page(d["Pages"], nil, 0); err != nil {
				return err
			}
		}
	}
	return nil
}

// page adds the text of a page, or of all pages below an entry of their tree.
func (r *pdfReader) page(node any, resources any, depth int) error {
	if ref, ok := node.(pdfRef); ok {
		if r.seen[ref] {
			return nil
		}
		r.seen[ref] = true
	}
	d := r.f.dict(node)
	if d == nil || depth > maxPDFDepth {
		return nil
	}
	if d["Resources"] != nil {
		resources = d["Resources"]
	}
	if kids := r.f.list(d["Kids"]); kids != nil {
		for _, kid := range kids {
			if !r.f.spend(pdfStep) {
				return nil
			}
			if err := r.page(kid, resources, depth+1); err != nil {
				return err
			}
		}
		return nil
	}

	var content []byte
	parts := r.f.list(d["Contents"])
	if parts == nil {
		parts = []any{d["Contents"]}
	}
	for _, part := range parts {
		if s, ok := r.f.get(part).(pdfStream); ok {
			content = append(append(content, r.f.decode(s)...), '\n')
		}
	}
	if err := r.show(content, r.f.dict(resources), pdfMatrix{1, 0, 0, 1, 0, 0}, 0); err != nil {
		return err
	}
	return r.out.gap('\n')
}

// show runs the operators of a page, or of a form drawn on it.
func (r *pdfReader) show(content []byte, resources pdfDict, ctm pdfMatrix, depth int) error {
	unit := pdfMatrix{1, 0, 0, 1, 0, 0}
	s := pdfState{ctm: ctm, scale: 1}
	var stack []pdfState
	line, at := unit, unit
	fonts, forms := r.f.dict(resources["Font"]), r.f.dict(resources["XObject"])

	var args []any
	number := func(i int) float64 {
		if i = len(args) - i; i < 0 {
			return 0
		}
		n, _ := args[i].(float64)
		return n
	}
	move := func(x, y float64) {
		line = pdfMatrix{1, 0, 0, 1, x, y}.mul(line)
		at = line
	}
	write := func(v any) error {
		str, ok := v.(pdfString)
		if !ok || s.font == nil {
			return nil
		}
		return r.write(&s, &at, string(str))
	}
	shift := func(x float64) {
		at = pdfMatrix{1, 0, 0, 1, x, 0}.mul(at)
	}
	matrix := func() pdfMatrix {
		return pdfMatrix{number(6), number(5), number(4), number(3), number(2), number(1)}
	}

	l := &pdfLexer{content, 0}
	for {
		start := l.pos
		v, ok := l.next(0)
		if !ok || !r.f.spend(pdfStep+l.pos-start) {
			return nil
		}
		word, isWord := v.(pdfWord)
		if !isWord {
			if len(args) < 1024 {
				args = append(args, v)
			}
			continue
		}
		var err error
		switch word {
		case "q":
			if len(stack) < 1024 {
				stack = append(stack, s)
			}
		case "Q":
			if n := len(stack); n > 0 {
				s, stack = stack[n-1], stack[:n-1]
			}
		case "cm":
			s.ctm = matrix().mul(s.ctm)
		case "BT":
			line, at = unit, unit
		case "Tf":
			s.size = number(1)
			if len(args) >= 2 {
				name, _ := args[len(args)-2].(pdfName)
				s.font = r.font(fonts[string(name)])
			}
		case "Tc":
			s.chars = number(1)
		case "Tw":
			s.words = number(1)
		case "Tz":
			s.scale = number(1) / 100
		case "TL":
			s.leading = number(1)
		case "Ts":
			s.rise = number(1)
		case "Td":
			move(number(2), number(1))
		case "TD":
			s.leading = -number(1)
			move(number(2), number(1))
		case "Tm":
			line = matrix()
			at = line
		case "T*":
			move(0, -s.leading)
		case "Tj", "'", "\"":
			if word != "Tj" {
				move(0, -s.leading)
			}
			if word == "\"" {
				s.words, s.chars = number(3), number(2)
			}
			if len(args) > 0 {
				err = write(args[len(args)-1])
			}
		case "TJ":
			if len(args) == 0 {
				break
			}
			list, _ := args[len(args)-1].([]any)
			for _, part := range list {
				if n, isNumber := part.(float64); isNumber {
					shift(-n / 1000 * s.size * s.scale)
				} else if err = write(part); err != nil {
					break
				}
			}
		case "Do":
			if len(args) == 0 || depth >= 8 {
				break
			}
			name, _ := args[len(args)-1].(pdfName)
			ref, _ := forms[string(name)].(pdfRef)
			if r.seen[ref] {
				break
			}
			r.seen[ref] = true
			form, isStream := r.f.get(forms[string(name)]).(pdfStream)
			if !isStream || form.dict["Subtype"] != pdfName("Form") {
				break
			}
			inner := s.ctm
			if m := r.f.list(form.dict["Matrix"]); len(m) == 6 {
				var own pdfMatrix
				for i := range own {
					own[i] = r.f.number(m[i])
				}
				inner = own.mul(inner)
			}
			own := resources
			if form.dict["Resources"] != nil {
				own = r.f.dict(form.dict["Resources"])
			}
			err = r.show(r.f.decode(form), own, inner, depth+1)
		case "ID":
			// A picture within the page.
			end := bytes.Index(l.b[l.pos:], []byte("EI"))
			for end >= 0 && l.pos+end+2 < len(l.b) && !(pdfSpace(l.b[l.pos+end+2]) && pdfSpace(l.b[l.pos+end-1])) {
				next := bytes.Index(l.b[l.pos+end+2:], []byte("EI"))
				if next < 0 {
					end = -1
					break
				}
				end += 2 + next
			}
			if end < 0 {
				return nil
			}
			l.pos += end + 2
		}
		if err != nil {
			return err
		}
		args = args[:0]
	}
}

// write adds a string at a place of the page. White space and the ends of lines are seen only from
// where the characters stand.
func (r *pdfReader) write(s *pdfState, at *pdfMatrix, str string) error {
	font := s.font
	for len(str) > 0 {
		n := min(font.codeBytes, len(str))
		code := 0
		for i := 0; i < n; i++ {
			code = code<<8 | int(str[i])
		}
		str = str[n:]

		m := at.mul(s.ctm)
		height := s.size * math.Hypot(m[2], m[3])
		wide := math.Hypot(m[0], m[1])
		chars := font.text(code)
		if chars != "" && wide > 0 {
			// The way from the end of the text before, along the line and across it.
			dx, dy := m[4]-r.x, m[5]-r.y
			along, across := (dx*m[0]+dy*m[1])/wide, (dy*m[0]-dx*m[1])/wide
			limit := math.Max(math.Abs(height), r.height)
			switch {
			case math.Abs(across) > 0.6*limit:
				if err := r.out.gap('\n'); err != nil {
					return err
				}
			case along > 0.15*limit || along < -0.8*limit:
				if err := r.out.gap(' '); err != nil {
					return err
				}
			}
			if err := r.out.add(chars); err != nil {
				return err
			}
			r.height = math.Abs(height)
		}

		width := font.widthOf(code)/1000*s.size + s.chars
		if code == ' ' && n == 1 {
			width += s.words
		}
		*at = pdfMatrix{1, 0, 0, 1, width * s.scale, 0}.mul(*at)
		if chars != "" {
			m = at.mul(s.ctm)
			r.x, r.y = m[4], m[5]
		}
	}
	return nil
}

func (f *pdfFont) text(code int) string {
	if s, ok := f.unicode[code]; ok {
		return s
	}
	if f.wide {
		return ""
	}
	return f.base[code]
}

func (f *pdfFont) widthOf(code int) float64 {
	if w, ok := f.widths[code]; ok {
		return w
	}
	return f.width
}

// font reads how the characters of a font are written and how wide they are.
func (r *pdfReader) font(v any) *pdfFont {
	ref, isRef := v.(pdfRef)
	if known := r.fonts[ref]; isRef && known != nil {
		return known
	}
	d := r.f.dict(v)
	r.f.spend(256 * pdfStep)
	font := &pdfFont{codeBytes: 1, width: 500, widths: map[int]float64{}, unicode: map[int]string{}}
	if d["Subtype"] == pdfName("Type0") {
		font.wide, font.codeBytes, font.width = true, 2, 1000
		if children := r.f.list(d["DescendantFonts"]); len(children) > 0 {
			r.wideWidths(font, r.f.dict(children[0]))
		}
	} else {
		first := int(r.f.number(d["FirstChar"]))
		widths := r.f.list(d["Widths"])
		r.f.spend(len(widths) * pdfStep)
		for i, w := range widths {
			font.widths[first+i] = r.f.number(w)
		}
		if missing := r.f.number(r.f.dict(d["FontDescriptor"])["MissingWidth"]); missing > 0 {
			font.width = missing
		}
		if d["Subtype"] == pdfName("Type3") {
			// Its widths are in units of its own.
			if m := r.f.list(d["FontMatrix"]); len(m) == 6 {
				for code, w := range font.widths {
					font.widths[code] = w * r.f.number(m[0]) * 1000
				}
			}
		}
		font.base = r.encoding(d["Encoding"])
	}
	if s, ok := r.f.get(d["ToUnicode"]).(pdfStream); ok {
		font.readUnicode(r.f, r.f.decode(s))
	}
	if isRef {
		r.fonts[ref] = font
	}
	return font
}

// wideWidths reads the list W: "first [w w w]" or "first last w".
func (r *pdfReader) wideWidths(font *pdfFont, d pdfDict) {
	if dw, ok := r.f.get(d["DW"]).(float64); ok {
		font.width = dw
	}
	list := r.f.list(d["W"])
	for len(list) >= 2 {
		first := int(r.f.number(list[0]))
		if widths := r.f.list(list[1]); widths != nil {
			r.f.spend(len(widths) * pdfStep)
			for i, w := range widths {
				font.widths[first+i] = r.f.number(w)
			}
			list = list[2:]
			continue
		}
		if len(list) < 3 {
			return
		}
		last, w := int(min(r.f.number(list[1]), 0xffff)), r.f.number(list[2])
		if !r.f.spend(max(0, last-first) * pdfStep) {
			return
		}
		for code := max(0, first); code <= last; code++ {
			font.widths[code] = w
		}
		list = list[3:]
	}
}

// encoding returns the characters of a font with one byte per character.
func (r *pdfReader) encoding(v any) map[int]string {
	table := charmap.Windows1252
	name, _ := r.f.get(v).(pdfName)
	d, _ := r.f.get(v).(pdfDict)
	if base, ok := r.f.get(d["BaseEncoding"]).(pdfName); ok {
		name = base
	}
	if name == "MacRomanEncoding" {
		table = charmap.Macintosh
	}
	res := map[int]string{}
	for code := 32; code < 256; code++ {
		if c := table.DecodeByte(byte(code)); c != utf8.RuneError {
			res[code] = string(c)
		}
	}
	code := 0
	differences := r.f.list(d["Differences"])
	r.f.spend(len(differences) * pdfStep)
	for _, item := range differences {
		switch t := r.f.get(item).(type) {
		case float64:
			code = int(t)
		case pdfName:
			res[code] = glyphText(string(t))
			code++
		}
	}
	return res
}

// glyphs are the names of the characters of Windows-1252 from 32 to 126 and from 160 to 255.
var glyphs = func() map[string]string {
	res := map[string]string{"fi": "fi", "fl": "fl", "ff": "ff", "ffi": "ffi", "ffl": "ffl", "Euro": "€",
		"endash": "-", "emdash": "-", "minus": "-", "quotesingle": "'", "quoteleft": "'", "quoteright": "'",
		"quotedblleft": `"`, "quotedblright": `"`, "quotedblbase": `"`, "quotesinglbase": "'", "bullet": " ",
		"ellipsis": "...", "nbspace": " ", "oe": "œ", "OE": "Œ", "Scaron": "Š", "scaron": "š"}
	code := 32
	for _, name := range strings.Fields(`space exclam quotedbl numbersign dollar percent ampersand quoteright parenleft parenright
		asterisk plus comma hyphen period slash zero one two three four five six seven eight nine colon semicolon less equal
		greater question at A B C D E F G H I J K L M N O P Q R S T U V W X Y Z bracketleft backslash bracketright asciicircum
		underscore grave a b c d e f g h i j k l m n o p q r s t u v w x y z braceleft bar braceright asciitilde
		nbspace exclamdown cent sterling currency yen brokenbar section dieresis copyright ordfeminine guillemotleft logicalnot
		softhyphen registered macron degree plusminus twosuperior threesuperior acute mu paragraph periodcentered cedilla
		onesuperior ordmasculine guillemotright onequarter onehalf threequarters questiondown Agrave Aacute Acircumflex Atilde
		Adieresis Aring AE Ccedilla Egrave Eacute Ecircumflex Edieresis Igrave Iacute Icircumflex Idieresis Eth Ntilde Ograve
		Oacute Ocircumflex Otilde Odieresis multiply Oslash Ugrave Uacute Ucircumflex Udieresis Yacute Thorn germandbls agrave
		aacute acircumflex atilde adieresis aring ae ccedilla egrave eacute ecircumflex edieresis igrave iacute icircumflex
		idieresis eth ntilde ograve oacute ocircumflex otilde odieresis divide oslash ugrave uacute ucircumflex udieresis
		yacute thorn ydieresis`) {
		if _, ok := res[name]; !ok {
			res[name] = string(rune(code))
		}
		if code++; code == 127 {
			code = 160
		}
	}
	return res
}()

// glyphText returns what a glyph stands for, as in "a", "adieresis", "uni00E4", "u1F600" or "a.alt".
func glyphText(name string) string {
	name, _, _ = strings.Cut(name, ".")
	if s, ok := glyphs[name]; ok {
		return s
	}
	if rest, ok := strings.CutPrefix(name, "uni"); ok {
		if len(rest) >= 4 {
			if n, err := strconv.ParseUint(rest[:4], 16, 32); err == nil {
				return string(rune(n))
			}
		}
		return ""
	}
	if rest, ok := strings.CutPrefix(name, "u"); ok && len(rest) >= 4 && len(rest) <= 6 {
		if n, err := strconv.ParseUint(rest, 16, 32); err == nil {
			return string(rune(n))
		}
	}
	return ""
}

// readUnicode reads the table that tells what the codes of a font mean.
func (f *pdfFont) readUnicode(file *pdfFile, table []byte) {
	const maxCodes = 1 << 16
	code := func(v any) (int, bool) {
		s, ok := v.(pdfString)
		n := 0
		for i := 0; i < len(s); i++ {
			n = n<<8 | int(s[i])
		}
		return n, ok && len(s) <= 4
	}
	l := &pdfLexer{table, 0}
	var args []any
	for {
		v, ok := l.next(0)
		if !ok {
			return
		}
		word, isWord := v.(pdfWord)
		if !isWord {
			args = append(args, v)
			continue
		}
		switch word {
		case "endbfchar":
			for ; len(args) >= 2; args = args[2:] {
				from, ok := code(args[0])
				if to, isString := args[1].(pdfString); ok && isString && len(f.unicode) < maxCodes {
					f.unicode[from] = utf16Text(to)
				}
			}
		case "endbfrange":
			for ; len(args) >= 3; args = args[3:] {
				from, ok := code(args[0])
				last, ok2 := code(args[1])
				if !ok || !ok2 {
					continue
				}
				switch to := args[2].(type) {
				case []any:
					for i, v := range to {
						if s, isString := v.(pdfString); isString && from+i <= last && len(f.unicode) < maxCodes {
							f.unicode[from+i] = utf16Text(s)
						}
					}
				case pdfString:
					base := []rune(utf16Text(to))
					for c := from; len(base) > 0 && c <= last && len(f.unicode) < maxCodes && file.spend(pdfStep+len(base)); c++ {
						f.unicode[c] = string(base)
						base[len(base)-1]++
					}
				}
			}
		}
		args = args[:0]
	}
}

func utf16Text(s pdfString) string {
	if len(s) == 1 {
		return string(rune(s[0]))
	}
	units := make([]uint16, 0, len(s)/2)
	for i := 0; i+1 < len(s); i += 2 {
		units = append(units, uint16(s[i])<<8|uint16(s[i+1]))
	}
	return strings.ReplaceAll(string(utf16.Decode(units)), "\x00", "")
}
