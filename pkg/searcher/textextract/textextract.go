// Package textextract takes the text out of documents for the search index, without other programs
// (Fylvo). Plain text is read here; everything that has to be parsed is parsed in a process of its
// own with limits (see process.go), so a broken or hostile document harms nothing but itself.
package textextract

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"unicode/utf8"

	"golang.org/x/text/encoding/charmap"
	"golang.org/x/text/encoding/unicode"
)

const (
	// MaxText is how much of a text is indexed, in bytes.
	MaxText = 512 << 10
	// maxDocument is the size of the largest document that is parsed.
	maxDocument = 32 << 20
)

var (
	ErrUnsupported = errors.New("the document holds no readable text")
	errTooLarge    = fmt.Errorf("document too large: %w", ErrUnsupported)
)

// parsers are the kinds of documents that need a process of their own.
var parsers = map[string]func(doc []byte, out *text) error{
	"html": parseHTML, "htm": parseHTML, "xhtml": parseHTML,
	"docx": parseDocx, "xlsx": parseXlsx, "pptx": parsePptx,
	"odt": parseOpenDocument, "ods": parseOpenDocument, "odp": parseOpenDocument,
	"pdf": parsePDF,
}

var plainExts = func() map[string]bool {
	res := map[string]bool{}
	for _, ext := range strings.Fields(`txt text md markdown rst adoc org tex bib log csv tsv srt vtt
		json jsonl xml yaml yml toml ini conf cfg properties
		c h cc cpp cxx hh hpp cs java kt kts scala groovy gradle go rs swift m py rb php pl lua r jl dart
		js mjs cjs jsx ts tsx vue svelte css scss sass less sql graphql proto
		sh bash zsh fish bat cmd ps1 cmake nix tf diff patch`) {
		res[ext] = true
	}
	return res
}()

// Supports tells if files with this extension (lower case, without a dot) can hold text.
func Supports(ext string) bool {
	return plainExts[ext] || parsers[ext] != nil
}

// Extract returns the text of a document, at most MaxText bytes of it. ErrUnsupported: there is
// nothing to read in it.
func Extract(ctx context.Context, ext string, doc io.Reader) (string, error) {
	if plainExts[ext] {
		raw, err := io.ReadAll(io.LimitReader(doc, MaxText))
		if err != nil {
			return "", err
		}
		res, err := decodePlain(raw)
		// Other encodings need fewer bytes for the same text.
		if len(res) > MaxText {
			res = strings.ToValidUTF8(res[:MaxText], "")
		}
		return res, err
	}
	if parsers[ext] == nil {
		return "", ErrUnsupported
	}
	return extractInProcess(ctx, ext, doc)
}

// decodePlain reads UTF-8, UTF-16 with a byte order mark, and what else it is as Windows-1252.
func decodePlain(raw []byte) (string, error) {
	if bytes.HasPrefix(raw, []byte{0xff, 0xfe}) || bytes.HasPrefix(raw, []byte{0xfe, 0xff}) {
		raw, _ = unicode.UTF16(unicode.LittleEndian, unicode.UseBOM).NewDecoder().Bytes(raw)
	}
	if bytes.IndexByte(raw, 0) >= 0 {
		return "", ErrUnsupported
	}
	raw = bytes.TrimPrefix(raw, []byte("\xef\xbb\xbf"))

	// The limit may have cut the last character.
	whole := raw
	for i := 1; i < utf8.UTFMax && i <= len(raw); i++ {
		if last := raw[len(raw)-i:]; utf8.RuneStart(last[0]) && !utf8.FullRune(last) {
			whole = raw[:len(raw)-i]
		}
	}
	if utf8.Valid(whole) {
		return string(whole), nil
	}
	decoded, err := charmap.Windows1252.NewDecoder().Bytes(raw)
	return strings.ToValidUTF8(string(decoded), ""), err
}

// parse runs the parser of a document. It is called in the process of its own.
func parse(ext string, doc []byte) (string, error) {
	p := parsers[ext]
	if p == nil {
		return "", ErrUnsupported
	}
	out := &text{}
	if err := p(doc, out); err != nil && !errors.Is(err, errFull) {
		return "", err
	}
	return strings.TrimSpace(strings.ToValidUTF8(out.b.String(), "")), nil
}

// errFull ends a parser when there is enough text.
var errFull = errors.New("text limit reached")

// text collects what a parser finds.
type text struct {
	b    strings.Builder
	last byte
}

func (t *text) add(s string) error {
	if s == "" {
		return nil
	}
	if room := MaxText - t.b.Len(); len(s) > room {
		t.b.WriteString(s[:max(0, room)])
		return errFull
	}
	t.b.WriteString(s)
	t.last = s[len(s)-1]
	return nil
}

// gap adds a space or a line break unless there is white space already.
func (t *text) gap(sep byte) error {
	if t.last == 0 || t.last == '\n' || t.last == sep {
		return nil
	}
	return t.add(string(sep))
}
