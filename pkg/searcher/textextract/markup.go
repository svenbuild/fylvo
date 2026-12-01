package textextract

import (
	"archive/zip"
	"bytes"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"path"
	"sort"
	"strconv"
	"strings"

	"golang.org/x/net/html"
)

const (
	// maxUnpacked is how much of a zipped document is unpacked in all.
	maxUnpacked = 64 << 20
	maxParts    = 2000
)

var htmlBlocks = map[string]bool{}

func init() {
	for _, name := range strings.Fields(`address article aside blockquote br caption dd div dl dt fieldset figcaption figure
		footer form h1 h2 h3 h4 h5 h6 header hr legend li main nav ol option p pre section table td th title tr ul`) {
		htmlBlocks[name] = true
	}
}

func parseHTML(doc []byte, out *text) error {
	content, err := decodePlain(doc)
	if err != nil {
		return err
	}
	z := html.NewTokenizer(strings.NewReader(content))
	hidden := ""
	for {
		kind := z.Next()
		switch kind {
		case html.ErrorToken:
			return nil
		case html.TextToken:
			if hidden == "" {
				if err := addWords(out, string(z.Text())); err != nil {
					return err
				}
			}
		case html.StartTagToken, html.EndTagToken, html.SelfClosingTagToken:
			raw, _ := z.TagName()
			name := string(raw)
			switch {
			case hidden != "":
				if kind == html.EndTagToken && name == hidden {
					hidden = ""
				}
			case kind == html.StartTagToken && (name == "script" || name == "style" || name == "template"):
				hidden = name
			case htmlBlocks[name]:
				if err := out.gap('\n'); err != nil {
					return err
				}
			}
		}
	}
}

// addWords adds a text whose white space means nothing.
func addWords(out *text, s string) error {
	words := strings.Fields(s)
	if strings.TrimLeft(s, " \t\r\n") != s {
		if err := out.gap(' '); err != nil {
			return err
		}
	}
	if err := out.add(strings.Join(words, " ")); err != nil {
		return err
	}
	if len(words) > 0 && strings.TrimRight(s, " \t\r\n") != s {
		return out.gap(' ')
	}
	return nil
}

// zipped reads the parts of a document that is a ZIP archive.
type zipped struct {
	*zip.Reader
	left int64
}

func openZip(doc []byte) (*zipped, error) {
	z, err := zip.NewReader(bytes.NewReader(doc), int64(len(doc)))
	if err != nil {
		return nil, fmt.Errorf("%w: %s", ErrUnsupported, err)
	}
	return &zipped{z, maxUnpacked}, nil
}

// parts returns the files in a folder whose name begins with prefix and a number, in their order.
func (z *zipped) parts(prefix string) []*zip.File {
	numbers := map[*zip.File]int{}
	var res []*zip.File
	for _, f := range z.File {
		rest, ok := strings.CutPrefix(f.Name, prefix)
		n, err := strconv.Atoi(strings.TrimSuffix(rest, ".xml"))
		if ok && err == nil && path.Ext(rest) == ".xml" && len(res) < maxParts {
			numbers[f] = n
			res = append(res, f)
		}
	}
	sort.SliceStable(res, func(i, j int) bool { return numbers[res[i]] < numbers[res[j]] })
	return res
}

func (z *zipped) part(name string) []*zip.File {
	for _, f := range z.File {
		if f.Name == name {
			return []*zip.File{f}
		}
	}
	return nil
}

// walk calls the functions for the elements and texts of XML parts. Entities and links that lead out
// of a part are not followed (encoding/xml knows none).
func (z *zipped) walk(parts []*zip.File, start func(xml.StartElement) error, end func(name string) error, chars func(string) error) error {
	for _, part := range parts {
		if err := z.walkOne(part, start, end, chars); err != nil {
			return err
		}
	}
	return nil
}

func (z *zipped) walkOne(part *zip.File, start func(xml.StartElement) error, end func(name string) error, chars func(string) error) error {
	r, err := part.Open()
	if err != nil {
		return nil
	}
	defer r.Close()

	limited := &io.LimitedReader{R: r, N: z.left}
	d := xml.NewDecoder(limited)
	d.Strict = false
	for {
		token, err := d.RawToken()
		z.left = limited.N
		if err != nil {
			// What was read of a broken or too large part stays.
			if z.left <= 0 {
				return errFull
			}
			return nil
		}
		switch t := token.(type) {
		case xml.StartElement:
			err = start(t)
		case xml.EndElement:
			err = end(t.Name.Local)
		case xml.CharData:
			err = chars(string(t))
		}
		if err != nil {
			return err
		}
	}
}

// office adds the text of parts in which only the element textName holds text. breaks are the
// elements that end a line, spaces those that stand for white space.
func (z *zipped) office(out *text, parts []*zip.File, textName string, breaks, spaces []string) error {
	in := false
	has := func(list []string, name string) bool {
		for _, n := range list {
			if n == name {
				return true
			}
		}
		return false
	}
	return z.walk(parts, func(e xml.StartElement) error {
		in = e.Name.Local == textName
		if has(spaces, e.Name.Local) {
			return out.gap(' ')
		}
		return nil
	}, func(name string) error {
		in = false
		if has(breaks, name) {
			return out.gap('\n')
		}
		return nil
	}, func(s string) error {
		if in {
			return out.add(s)
		}
		return nil
	})
}

func parseDocx(doc []byte, out *text) error {
	z, err := openZip(doc)
	if err != nil {
		return err
	}
	parts := z.part("word/document.xml")
	for _, name := range []string{"footnotes", "endnotes", "comments"} {
		parts = append(parts, z.part("word/"+name+".xml")...)
	}
	parts = append(parts, z.parts("word/header")...)
	parts = append(parts, z.parts("word/footer")...)
	return z.office(out, parts, "t", []string{"p", "br", "cr"}, []string{"tab"})
}

func parsePptx(doc []byte, out *text) error {
	z, err := openZip(doc)
	if err != nil {
		return err
	}
	parts := append(z.parts("ppt/slides/slide"), z.parts("ppt/notesSlides/notesSlide")...)
	return z.office(out, parts, "t", []string{"p", "br"}, nil)
}

// parseXlsx reads the cells as they stand in the tables, so that the words of a row stay together.
func parseXlsx(doc []byte, out *text) error {
	z, err := openZip(doc)
	if err != nil {
		return err
	}

	// The texts of the cells are kept in a part of their own.
	var shared []string
	var one strings.Builder
	in, size := false, 0
	err = z.walk(z.part("xl/sharedStrings.xml"), func(e xml.StartElement) error {
		in = e.Name.Local == "t"
		return nil
	}, func(name string) error {
		in = false
		if name == "si" {
			shared = append(shared, one.String())
			one.Reset()
		}
		return nil
	}, func(s string) error {
		if size += len(s); in && size <= 4*MaxText {
			one.WriteString(s)
		}
		return nil
	})
	if err != nil && !errors.Is(err, errFull) {
		return err
	}

	byNumber, value := false, false
	return z.walk(z.parts("xl/worksheets/sheet"), func(e xml.StartElement) error {
		switch e.Name.Local {
		case "c":
			byNumber = false
			for _, a := range e.Attr {
				byNumber = byNumber || a.Name.Local == "t" && a.Value == "s"
			}
			return out.gap('\t')
		case "v", "t":
			value = true
		}
		return nil
	}, func(name string) error {
		value = false
		if name == "row" {
			return out.gap('\n')
		}
		return nil
	}, func(s string) error {
		if !value {
			return nil
		}
		if byNumber {
			n, err := strconv.Atoi(strings.TrimSpace(s))
			if err != nil || n < 0 || n >= len(shared) {
				return nil
			}
			s = shared[n]
		}
		return out.add(s)
	})
}

func parseOpenDocument(doc []byte, out *text) error {
	z, err := openZip(doc)
	if err != nil {
		return err
	}
	// An encrypted document names its ciphers in the list of its parts.
	for _, f := range z.part("META-INF/manifest.xml") {
		r, err := f.Open()
		if err != nil {
			return nil
		}
		manifest, _ := io.ReadAll(io.LimitReader(r, 1<<20))
		r.Close()
		if bytes.Contains(manifest, []byte("encryption-data")) {
			return ErrUnsupported
		}
	}

	// Only the body, and in it only what is in paragraphs.
	depth := 0
	return z.walk(z.part("content.xml"), func(e xml.StartElement) error {
		switch e.Name.Local {
		case "p", "h":
			depth++
		case "s", "tab":
			return out.gap(' ')
		case "line-break":
			return out.gap('\n')
		}
		return nil
	}, func(name string) error {
		switch name {
		case "p", "h":
			depth = max(0, depth-1)
			return out.gap('\n')
		}
		return nil
	}, func(s string) error {
		if depth > 0 {
			return out.add(s)
		}
		return nil
	})
}
