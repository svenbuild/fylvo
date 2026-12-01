package textextract

import (
	"bytes"
	"compress/flate"
	"encoding/ascii85"
	"encoding/hex"
	"fmt"
	"io"
	"strconv"
)

// A small reader for the objects of a PDF, as far as the text needs them. It does not use the table
// of the objects but looks for them in the file, so it does not matter if the table is broken.

type (
	pdfName   string
	pdfString string
	pdfRef    int
	pdfDict   map[string]any
	pdfStream struct {
		dict pdfDict
		raw  []byte
	}
	// pdfWord is an operator of a page, or a word like obj and endobj.
	pdfWord string

	pdfFile struct {
		objects map[int]any
		// left is what is left of pdfBudget.
		left int64
	}
)

const (
	maxPDFDepth = 64
	// pdfBudget is the work for one document: a byte that is unpacked or looked at costs one, an
	// operator or one of its values pdfStep.
	pdfBudget = 4 * maxUnpacked
	pdfStep   = 16
)

var errPDFBudget = fmt.Errorf("too much work: %w", ErrUnsupported)

// spend takes from the budget and tells if there is anything left. What goes on after that does
// little, and the text is not used.
func (f *pdfFile) spend(n int) bool {
	f.left -= int64(n)
	return f.left > 0
}

// pdfLexer reads values: numbers as float64, arrays as []any.
type pdfLexer struct {
	b   []byte
	pos int
}

func pdfSpace(c byte) bool {
	return c == ' ' || c == '\n' || c == '\r' || c == '\t' || c == '\f' || c == 0
}

func pdfDelimiter(c byte) bool {
	return bytes.IndexByte([]byte("()<>[]{}/%"), c) >= 0
}

func (l *pdfLexer) skipSpace() {
	for l.pos < len(l.b) {
		if c := l.b[l.pos]; c == '%' {
			for l.pos < len(l.b) && l.b[l.pos] != '\n' && l.b[l.pos] != '\r' {
				l.pos++
			}
		} else if !pdfSpace(c) {
			return
		} else {
			l.pos++
		}
	}
}

func (l *pdfLexer) regular() string {
	start := l.pos
	for l.pos < len(l.b) && !pdfSpace(l.b[l.pos]) && !pdfDelimiter(l.b[l.pos]) {
		l.pos++
	}
	return string(l.b[start:l.pos])
}

// next returns the next value or word; false at the end.
func (l *pdfLexer) next(depth int) (any, bool) {
	l.skipSpace()
	if l.pos >= len(l.b) || depth > maxPDFDepth {
		l.pos = len(l.b)
		return nil, false
	}
	c := l.b[l.pos]
	switch {
	case c == '/':
		l.pos++
		return pdfName(unescapeName(l.regular())), true
	case c == '(':
		return l.literal(), true
	case c == '<' && l.pos+1 < len(l.b) && l.b[l.pos+1] == '<':
		l.pos += 2
		d := pdfDict{}
		for {
			key, ok := l.next(depth + 1)
			name, isName := key.(pdfName)
			if !ok || !isName {
				return d, true
			}
			value, ok := l.value(depth + 1)
			if !ok || value == pdfWord(">>") {
				return d, true
			}
			d[string(name)] = value
		}
	case c == '<':
		end := bytes.IndexByte(l.b[l.pos:], '>')
		if end < 0 {
			end = len(l.b) - l.pos
		}
		raw := l.b[l.pos+1 : l.pos+end]
		l.pos = min(len(l.b), l.pos+end+1)
		return pdfString(unhex(raw)), true
	case c == '[':
		l.pos++
		list := []any{}
		for {
			v, ok := l.value(depth + 1)
			if !ok || v == pdfWord("]") {
				return list, true
			}
			list = append(list, v)
		}
	case c == '>' && l.pos+1 < len(l.b) && l.b[l.pos+1] == '>':
		l.pos += 2
		return pdfWord(">>"), true
	case pdfDelimiter(c):
		l.pos++
		return pdfWord(c), true
	}
	word := l.regular()
	if c < 'A' {
		if n, err := strconv.ParseFloat(word, 64); err == nil {
			return n, true
		}
	}
	return pdfWord(word), true
}

// value is next, with a reference to an object as one value. It looks ahead at words only: what is
// in a list would be read twice in each level of it.
func (l *pdfLexer) value(depth int) (any, bool) {
	v, ok := l.next(depth)
	if n, isNumber := v.(float64); ok && isNumber && n >= 0 && n == float64(int(n)) {
		back := l.pos
		l.skipSpace()
		if _, err := strconv.Atoi(l.regular()); err == nil {
			l.skipSpace()
			if l.regular() == "R" {
				return pdfRef(n), true
			}
		}
		l.pos = back
	}
	return v, ok
}

func (l *pdfLexer) literal() pdfString {
	var out []byte
	depth := 0
	for ; l.pos < len(l.b); l.pos++ {
		c := l.b[l.pos]
		switch c {
		case '(':
			if depth++; depth == 1 {
				continue
			}
		case ')':
			if depth--; depth == 0 {
				l.pos++
				return pdfString(out)
			}
		case '\\':
			if l.pos++; l.pos >= len(l.b) {
				return pdfString(out)
			}
			c = l.b[l.pos]
			switch {
			case c >= '0' && c <= '7':
				n := 0
				for i := 0; i < 3 && l.pos < len(l.b) && l.b[l.pos] >= '0' && l.b[l.pos] <= '7'; i++ {
					n = n*8 + int(l.b[l.pos]-'0')
					l.pos++
				}
				l.pos--
				c = byte(n)
			case c == '\r' || c == '\n':
				if c == '\r' && l.pos+1 < len(l.b) && l.b[l.pos+1] == '\n' {
					l.pos++
				}
				continue
			default:
				if i := bytes.IndexByte([]byte("nrtbf"), c); i >= 0 {
					c = "\n\r\t\b\f"[i]
				}
			}
		}
		out = append(out, c)
	}
	return pdfString(out)
}

func unescapeName(s string) string {
	for i := 0; i+2 < len(s); i++ {
		if s[i] == '#' {
			if n, err := strconv.ParseUint(s[i+1:i+3], 16, 8); err == nil {
				s = s[:i] + string([]byte{byte(n)}) + s[i+3:]
			}
		}
	}
	return s
}

func unhex(raw []byte) []byte {
	digits := make([]byte, 0, len(raw)+1)
	for _, c := range raw {
		if !pdfSpace(c) {
			digits = append(digits, c)
		}
	}
	if len(digits)%2 == 1 {
		digits = append(digits, '0')
	}
	out := make([]byte, len(digits)/2)
	n, _ := hex.Decode(out, digits)
	return out[:n]
}

// openPDF finds the objects of a document. Of an object that is there several times the last one
// counts, it belongs to the last change of the document.
func openPDF(doc []byte) (*pdfFile, error) {
	if !bytes.Contains(doc[:min(len(doc), 1024)], []byte("%PDF-")) {
		return nil, fmt.Errorf("%w: no PDF", ErrUnsupported)
	}
	f := &pdfFile{objects: map[int]any{}, left: pdfBudget}
	trailer := -1
	for pos := 0; pos < len(doc); {
		i := bytes.Index(doc[pos:], []byte("obj"))
		if trailer < pos {
			if trailer = bytes.Index(doc[pos:], []byte("trailer")); trailer < 0 {
				trailer = len(doc)
			} else {
				trailer += pos
			}
		}
		if trailer < len(doc) && (i < 0 || trailer < pos+i) {
			pos = trailer + len("trailer")
			l := &pdfLexer{doc, pos}
			start := pos
			if d, _ := l.next(0); encrypted(d) {
				return nil, fmt.Errorf("%w: encrypted", ErrUnsupported)
			}
			if !f.spend(l.pos - start) {
				return nil, errPDFBudget
			}
			continue
		}
		if i < 0 {
			break
		}
		number, ok := objectNumber(doc[:pos+i])
		pos += i + len("obj")
		f.spend(i)
		if !ok {
			continue
		}
		l := &pdfLexer{doc, pos}
		v, _ := l.value(0)
		if d, isDict := v.(pdfDict); isDict {
			back := l.pos
			l.skipSpace()
			word := l.regular()
			f.spend(l.pos - back)
			if word == "stream" {
				v = pdfStream{d, f.streamBytes(l, d)}
			} else {
				l.pos = back
			}
			if d["Type"] == pdfName("XRef") && encrypted(d) {
				return nil, fmt.Errorf("%w: encrypted", ErrUnsupported)
			}
		}
		f.objects[number] = v
		if s, isStream := v.(pdfStream); isStream && s.dict["Type"] == pdfName("ObjStm") {
			f.unpackObjects(s)
		}
		if !f.spend(l.pos - pos) {
			return nil, errPDFBudget
		}
		pos = max(pos, l.pos)
	}
	return f, nil
}

func encrypted(d any) bool {
	dict, _ := d.(pdfDict)
	return dict["Encrypt"] != nil
}

// objectNumber reads the number before "obj", as in "12 0 obj".
func objectNumber(before []byte) (int, bool) {
	fields := bytes.Fields(before[max(0, len(before)-24):])
	if len(fields) < 2 || len(before) == 0 || !pdfSpace(before[len(before)-1]) {
		return 0, false
	}
	if _, err := strconv.Atoi(string(fields[len(fields)-1])); err != nil {
		return 0, false
	}
	// The number can stand directly behind the end of the last object.
	raw := fields[len(fields)-2]
	start := len(raw)
	for start > 0 && raw[start-1] >= '0' && raw[start-1] <= '9' {
		start--
	}
	n, err := strconv.Atoi(string(raw[start:]))
	return n, err == nil
}

// streamBytes returns what follows the word "stream" and moves the lexer behind it.
func (f *pdfFile) streamBytes(l *pdfLexer, d pdfDict) []byte {
	start := l.pos
	if start < len(l.b) && l.b[start] == '\r' {
		start++
	}
	if start < len(l.b) && l.b[start] == '\n' {
		start++
	}
	// The length is right if the end of the stream follows it.
	if n, ok := f.get(d["Length"]).(float64); ok && n >= 0 && n <= float64(len(l.b)-start) {
		end := start + int(n)
		if bytes.HasPrefix(bytes.TrimLeft(l.b[end:min(len(l.b), end+16)], "\r\n \t"), []byte("endstream")) {
			l.pos = end
			return l.b[start:end]
		}
	}
	end := len(l.b)
	if i := bytes.Index(l.b[start:], []byte("endstream")); i >= 0 {
		end = start + i
	}
	l.pos = end
	return l.b[start:end]
}

// unpackObjects reads the objects kept in a stream.
func (f *pdfFile) unpackObjects(s pdfStream) {
	count, _ := s.dict["N"].(float64)
	first, _ := s.dict["First"].(float64)
	b := f.decode(s)
	if first < 0 || int(first) > len(b) {
		return
	}
	head := &pdfLexer{b[:int(first)], 0}
	for i := 0; i < int(count); i++ {
		number, _ := head.next(0)
		offset, ok := head.next(0)
		n, isNumber := number.(float64)
		at, isOffset := offset.(float64)
		if !ok || !isNumber || !isOffset || at < 0 || int(first+at) >= len(b) {
			return
		}
		l := &pdfLexer{b, int(first + at)}
		f.objects[int(n)], _ = l.value(0)
		if !f.spend(l.pos - int(first+at)) {
			return
		}
	}
}

// get follows a reference.
func (f *pdfFile) get(v any) any {
	for i := 0; i < 8; i++ {
		ref, ok := v.(pdfRef)
		if !ok {
			return v
		}
		v = f.objects[int(ref)]
	}
	return nil
}

func (f *pdfFile) dict(v any) pdfDict {
	switch t := f.get(v).(type) {
	case pdfDict:
		return t
	case pdfStream:
		return t.dict
	}
	return nil
}

func (f *pdfFile) list(v any) []any {
	l, _ := f.get(v).([]any)
	return l
}

func (f *pdfFile) number(v any) float64 {
	n, _ := f.get(v).(float64)
	return n
}

// decode unpacks a stream. Of a broken one the part before the fault is returned.
func (f *pdfFile) decode(s pdfStream) []byte {
	filters := f.list(s.dict["Filter"])
	if name, ok := f.get(s.dict["Filter"]).(pdfName); ok {
		filters = []any{name}
	}
	b := s.raw
	if !f.spend(len(b)) {
		return nil
	}
	for _, filter := range filters {
		var r io.Reader
		switch f.get(filter) {
		case pdfName("FlateDecode"), pdfName("Fl"):
			// The first two bytes are the head of the zlib format.
			r = flate.NewReader(bytes.NewReader(b[min(2, len(b)):]))
		case pdfName("ASCII85Decode"), pdfName("A85"):
			if i := bytes.IndexByte(b, '~'); i >= 0 {
				b = b[:i]
			}
			r = ascii85.NewDecoder(bytes.NewReader(b))
		case pdfName("ASCIIHexDecode"), pdfName("AHx"):
			if i := bytes.IndexByte(b, '>'); i >= 0 {
				b = b[:i]
			}
			b = unhex(b)
			continue
		default:
			return nil
		}
		// One byte too many is needed to see that it is too much.
		b, _ = io.ReadAll(io.LimitReader(r, min(f.left, maxUnpacked)+1))
		if len(b) > maxUnpacked || !f.spend(len(b)) {
			f.left = 0
			return nil
		}
	}
	params := f.dict(s.dict["DecodeParms"])
	if list := f.list(s.dict["DecodeParms"]); len(list) > 0 {
		params = f.dict(list[len(list)-1])
	}
	if f.number(params["Predictor"]) >= 10 {
		return unpredict(b, max(1, int(min(f.number(params["Columns"]), 1<<20))))
	}
	return b
}

// unpredict undoes the PNG filters of rows with one byte per column.
func unpredict(b []byte, columns int) []byte {
	out := make([]byte, 0, len(b))
	above := make([]byte, columns)
	for len(b) > 0 {
		kind := b[0]
		row := append([]byte(nil), b[1:min(len(b), columns+1)]...)
		b = b[min(len(b), columns+1):]
		for i := range row {
			var left, corner byte
			if i > 0 {
				left, corner = row[i-1], above[i-1]
			}
			switch kind {
			case 1:
				row[i] += left
			case 2:
				row[i] += above[i]
			case 3:
				row[i] += byte((int(left) + int(above[i])) / 2)
			case 4:
				row[i] += paeth(int(left), int(above[i]), int(corner))
			}
		}
		out = append(out, row...)
		copy(above, row)
	}
	return out
}

func paeth(a, b, c int) byte {
	pa, pb, pc := abs(b-c), abs(a-c), abs(a+b-2*c)
	switch {
	case pa <= pb && pa <= pc:
		return byte(a)
	case pb <= pc:
		return byte(b)
	}
	return byte(c)
}

func abs(n int) int {
	return max(n, -n)
}
