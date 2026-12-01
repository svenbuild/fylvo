package textextract

import (
	"archive/zip"
	"bytes"
	"compress/zlib"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// The test program is the process of its own, too, as the server is.
func TestMain(m *testing.M) {
	if len(os.Args) == 3 && os.Args[1] == Command {
		hostile(os.Args[2])
		os.Exit(Main(os.Args[2], os.Stdin, os.Stdout))
	}
	os.Exit(m.Run())
}

// hostile adds documents that do what a fault of a parser could lead to.
func hostile(ext string) {
	switch ext {
	case "test-loop":
		parsers[ext] = func([]byte, *text) error {
			for {
			}
		}
	case "test-memory":
		parsers[ext] = func([]byte, *text) error {
			var all [][]byte
			for {
				all = append(all, bytes.Repeat([]byte{1}, 16<<20))
			}
		}
	case "test-stack":
		parsers[ext] = func([]byte, *text) error {
			var deeper func(n int) int
			deeper = func(n int) int { return deeper(n+1) + 1 }
			deeper(0)
			return nil
		}
	case "test-panic":
		parsers[ext] = func([]byte, *text) error { panic("broken") }
	case "test-file":
		parsers[ext] = func([]byte, *text) error {
			f, err := os.CreateTemp("", "fylvo-extract-*")
			if err != nil {
				return err
			}
			defer os.Remove(f.Name())
			_, err = f.WriteString("written")
			return err
		}
	case "test-env":
		parsers[ext] = func(_ []byte, out *text) error { return out.add(strings.Join(os.Environ(), " ")) }
	}
}

func extract(t *testing.T, ext string, doc []byte) string {
	res, err := Extract(context.Background(), ext, bytes.NewReader(doc))
	require.NoError(t, err, ext)
	return res
}

func zipOf(t *testing.T, parts map[string]string) []byte {
	var b bytes.Buffer
	z := zip.NewWriter(&b)
	for name, content := range parts {
		w, err := z.Create(name)
		require.NoError(t, err)
		_, err = io.WriteString(w, content)
		require.NoError(t, err)
	}
	require.NoError(t, z.Close())
	return b.Bytes()
}

func TestPlain(t *testing.T) {
	for want, raw := range map[string]string{
		"Grüsse":  "Grüsse",
		"Mit BOM": "\xef\xbb\xbfMit BOM",
		"Müll":    "M\xfcll",
		"Zwölf":   "\xff\xfeZ\x00w\x00\xf6\x00l\x00f\x00",
		"Elf":     "\xfe\xff\x00E\x00l\x00f",
		"":        "",
	} {
		require.Equal(t, want, extract(t, "txt", []byte(raw)))
	}
	_, err := Extract(context.Background(), "txt", strings.NewReader("\x7fELF\x00\x01"))
	require.ErrorIs(t, err, ErrUnsupported)

	// Too long: the beginning counts, also if the limit cuts a character.
	res := extract(t, "log", []byte("x"+strings.Repeat("ü", MaxText)))
	require.Equal(t, "x"+strings.Repeat("ü", (MaxText-1)/2), res)
	res = extract(t, "log", bytes.Repeat([]byte{0x80}, MaxText))
	require.Equal(t, strings.Repeat("€", MaxText/3), res)
	res = extract(t, "log", []byte("\xff\xfe"+strings.Repeat("\xac\x20", MaxText)))
	require.Equal(t, strings.Repeat("€", MaxText/3), res)
}

func TestMarkup(t *testing.T) {
	require.Equal(t, "Titel\nEin Satz mit fettem Wort & mehr.\nZeile",
		extract(t, "html", []byte("<html><head><title>Titel</title><style>p{}</style><script>var a='</p>';</script></head>"+
			"<body><p>Ein\n Satz   mit <b>fett</b>em Wort &amp; mehr.</p><br><div>Zeile</div></body></html>")))

	docx := zipOf(t, map[string]string{
		"word/document.xml": `<w:document xmlns:w="w"><w:body><w:p><w:r><w:t>Auf</w:t></w:r><w:r><w:t>zug</w:t><w:tab/><w:t>neu</w:t></w:r></w:p>` +
			`<w:p><w:r><w:delText>weg</w:delText><w:instrText>HYPERLINK</w:instrText><w:t>Ende &lt;</w:t></w:r></w:p></w:body></w:document>`,
		"word/header1.xml":   `<w:hdr xmlns:w="w"><w:p><w:r><w:t>Kopf</w:t></w:r></w:p></w:hdr>`,
		"word/footnotes.xml": `<w:footnotes xmlns:w="w"><w:p><w:r><w:t>Fussnote</w:t></w:r></w:p></w:footnotes>`,
	})
	require.Equal(t, "Aufzug neu\nEnde <\nFussnote\nKopf", extract(t, "docx", docx))

	xlsx := zipOf(t, map[string]string{
		"xl/sharedStrings.xml":     `<sst><si><t>Artikel</t></si><si><r><t>Schrauben</t></r><r><t>zieher</t></r></si></sst>`,
		"xl/worksheets/sheet2.xml": `<worksheet><sheetData><row><c t="inlineStr"><is><t>direkt</t></is></c><c t="s"><v>99</v></c></row></sheetData></worksheet>`,
		"xl/worksheets/sheet1.xml": `<worksheet><sheetData><row><c t="s"><v>0</v></c><c><v>17.5</v></c></row>` +
			`<row><c t="s"><v>1</v></c><c><f>SUM(A1)</f><v>3</v></c></row></sheetData></worksheet>`,
	})
	require.Equal(t, "Artikel\t17.5\nSchraubenzieher\t3\ndirekt", extract(t, "xlsx", xlsx))

	slide := func(s string) string {
		return `<p:sld xmlns:a="a" xmlns:p="p"><a:p><a:r><a:t>` + s + `</a:t></a:r></a:p></p:sld>`
	}
	pptx := zipOf(t, map[string]string{"ppt/slides/slide10.xml": slide("zehn"), "ppt/slides/slide2.xml": slide("zwei"),
		"ppt/notesSlides/notesSlide1.xml": slide("Notiz"), "ppt/slides/_rels/slide2.xml.rels": slide("nein")})
	require.Equal(t, "zwei\nzehn\nNotiz", extract(t, "pptx", pptx))

	content := `<office:document-content xmlns:office="o" xmlns:text="t" xmlns:style="s"><style:x>nein</style:x><office:body>` +
		`<text:h>Titel</text:h><text:p>Zwei<text:s/>Wörter<text:line-break/><text:span>neu</text:span></text:p></office:body></office:document-content>`
	for _, ext := range []string{"odt", "ods", "odp"} {
		require.Equal(t, "Titel\nZwei Wörter\nneu", extract(t, ext, zipOf(t, map[string]string{"content.xml": content})))
	}
	_, err := Extract(context.Background(), "odt", bytes.NewReader(zipOf(t, map[string]string{
		"content.xml": content, "META-INF/manifest.xml": `<manifest:encryption-data/>`})))
	require.ErrorIs(t, err, ErrUnsupported)
}

// Documents made by other programs (see testdata/README.md).
func TestRealDocuments(t *testing.T) {
	for _, ext := range []string{"pdf", "docx", "odt", "pptx"} {
		raw, err := os.ReadFile(filepath.Join("testdata", "sample."+ext))
		require.NoError(t, err)
		res := strings.Join(strings.Fields(extract(t, ext, raw)), " ")
		for _, want := range []string{"Stromrechnung für März", "Die Müller Strassenbau GmbH berechnet für die Wartung der Aufzugsanlage",
			"Artikel Menge", "Schraubenzieher", "Öffentliche Verkehrsmittel", "Erstens & zweitens", "Effizienz der Flüssigkeit",
			"Haftpflichtversicherungsgesellschaft"} {
			require.Contains(t, res, want, ext)
		}
		require.NotContains(t, res, "geheim", ext)
	}
}

func deflate(s string) string {
	var b bytes.Buffer
	w := zlib.NewWriter(&b)
	_, _ = io.WriteString(w, s)
	_ = w.Close()
	return b.String()
}

func pdfOf(page, font, extra string) []byte {
	return []byte("%PDF-1.4\n1 0 obj<</Type/Catalog/Pages 2 0 R>>endobj\n2 0 obj<</Type/Pages/Kids[3 0 R]/Count 1>>endobj\n" +
		"3 0 obj<</Type/Page/Parent 2 0 R/Resources<</Font<</F1 4 0 R>>/XObject<</X 8 0 R>>>>/Contents 5 0 R>>endobj\n" +
		"4 0 obj" + font + "endobj\n5 0 obj<</Length 6 0 R>>stream\n" + page + "\nendstream endobj\n" + extra + "trailer<</Root 1 0 R>>\n%%EOF")
}

func TestPDF(t *testing.T) {
	const simple = "<</Type/Font/Subtype/Type1/BaseFont/Helvetica/FirstChar 32/Widths[250]/Encoding/WinAnsiEncoding/FontDescriptor<</MissingWidth 500>>>>"

	// Words and lines from where the characters stand; escapes; a hyphen at the end of a line.
	page := "BT /F1 10 Tf 1 0 0 1 50 700 Tm (Stra\\337e \\(M\\374ller\\)) Tj 0 -12 TD [(Auf)-20(zug)-400(neu)] TJ T* (Rech-) Tj 0 -12 Td (nung) Tj " +
		"0 -12 TD <4B6F7066> Tj T* (Ende) ' ET BT /F1 10 Tf 200 628 Td (rechts) Tj ET"
	require.Equal(t, "Stra\xc3\x9fe (Müller)\nAufzug neu\nRechnung\nKopf\nEnde rechts", extract(t, "pdf", pdfOf(page, simple, "")))

	// A font with names for its characters.
	named := "<</Type/Font/Subtype/Type1/Encoding<</Differences[1/adieresis/fi/uni00DF/space/Euro/one.alt 65/Z]>>>>"
	require.Equal(t, "äfi\xc3\x9f €1Z", extract(t, "pdf", pdfOf("BT /F1 10 Tf (\x01\x02\x03\x04\x05\x06A) Tj ET", named, "")))

	// A font with two bytes per character and a table of what they mean, in an object stream; a form.
	// A reference is two numbers and a word, all other numbers are none.
	f, err := openPDF([]byte("%PDF-1.4 1 0 obj[1 2 3 0 R 4 5 6 0 R]endobj 2 0 obj 7 endobj 3 0 obj<</A 1 0 R/B 8/C 9 0 Rx>>endobj"))
	require.NoError(t, err)
	require.Equal(t, map[int]any{1: []any{1., 2., pdfRef(3), 4., 5., pdfRef(6)}, 2: 7., 3: pdfDict{"A": pdfRef(1), "B": 8., "C": 9.}}, f.objects)

	wide := "<</Type/Font/Subtype/Type0/Encoding/Identity-H/DescendantFonts[9 0 R]/ToUnicode 7 0 R>>"
	cmap := deflate("1 beginbfchar <0001> <00480061> endbfchar 2 beginbfrange <0002> <0003> <0061> <0010> <0011> [<00FC> <D83DDE00>] endbfrange")
	first := "9 0 "
	inner := first + "<</DW 1000/W[1[1000 500] 3 3 500]>>"
	extra := fmt.Sprintf("7 0 obj<</Length %d/Filter/FlateDecode>>stream\n%s\nendstream\nendobj\n", len(cmap), cmap) +
		fmt.Sprintf("10 0 obj<</Type/ObjStm/N 1/First %d/Filter/FlateDecode>>stream\r\n%s\nendstream\nendobj\n", len(first), deflate(inner)) +
		"8 0 obj<</Subtype/Form/Matrix[1 0 0 1 0 -50]>>stream\nBT /F1 10 Tf <00020003> Tj ET\nendstream\nendobj\n"
	require.Equal(t, "Haü😀\nab", extract(t, "pdf", pdfOf("q 1 0 0 1 10 10 cm BT /F1 10 Tf <000100100011> Tj ET /X Do Q", wide, extra)))

	// A picture within a page is skipped, a changed object replaces the one before.
	require.Equal(t, "vor\nnach", extract(t, "pdf", pdfOf("BT /F1 10 Tf (vor) Tj ET BI /W 1 ID (nein) Tj EI BT /F1 10 Tf 0 -20 Td (nach) Tj ET", simple, "")))
	require.Equal(t, "neu", extract(t, "pdf", pdfOf("BT /F1 10 Tf (alt) Tj ET", simple,
		"5 0 obj<<>>stream\nBT /F1 10 Tf (neu) Tj ET\nendstream endobj\n")))

	for _, locked := range [][]byte{
		bytes.Replace(pdfOf(page, simple, ""), []byte("trailer<<"), []byte("trailer<</Encrypt 9 0 R"), 1),
		pdfOf(page, simple, "11 0 obj<</Type/XRef/Encrypt 9 0 R>>stream\n\nendstream endobj\n"),
		[]byte("no PDF"),
	} {
		_, err := Extract(context.Background(), "pdf", bytes.NewReader(locked))
		require.ErrorIs(t, err, ErrUnsupported)
	}
}

// A document that breaks its parser ends the process it is parsed in, nothing else.
func TestHostileDocuments(t *testing.T) {
	old := timeLimit
	timeLimit = 2 * time.Second
	defer func() { timeLimit = old }()
	for _, ext := range []string{"test-loop", "test-memory", "test-stack", "test-panic", "test-file", "test-env"} {
		parsers[ext] = func([]byte, *text) error { return nil }
		defer delete(parsers, ext)
		start := time.Now()
		res, err := Extract(context.Background(), ext, strings.NewReader("x"))
		require.Less(t, time.Since(start), 30*time.Second, ext)
		if ext == "test-env" {
			require.NoError(t, err)
			require.NotContains(t, res, "HOME")
			continue
		}
		require.Error(t, err, ext)
		require.Empty(t, res)
		if ext == "test-loop" {
			require.ErrorIs(t, err, context.DeadlineExceeded)
		}
	}
}

func TestHugeDocuments(t *testing.T) {
	_, err := Extract(context.Background(), "pdf", io.LimitReader(zeros{}, maxDocument+10))
	require.ErrorIs(t, err, ErrUnsupported)

	// A ZIP bomb: what fits is taken, the rest is not unpacked.
	bomb := zipOf(t, map[string]string{"word/document.xml": "<w:t>Anfang</w:t><w:p></w:p>" + strings.Repeat(strings.Repeat(" ", 1<<20), 200)})
	require.Less(t, len(bomb), 1<<20)
	require.Equal(t, "Anfang", extract(t, "docx", bomb))
	require.Len(t, extract(t, "docx", zipOf(t, map[string]string{"word/document.xml": "<w:t>" + strings.Repeat("x", 4*MaxText) + "</w:t>"})), MaxText)
	deep := zipOf(t, map[string]string{"word/document.xml": strings.Repeat("<a>", 1<<20) + "<w:t>tief</w:t>"})
	require.Equal(t, "tief", extract(t, "docx", deep))
	require.Empty(t, extract(t, "html", []byte(strings.Repeat("<div>", 1<<20))))

	// The same for a page of a PDF, and structures without an end.
	const font = "<</Type/Font/Subtype/Type1>>"
	extract(t, "pdf", pdfOf(strings.Repeat("[", 1<<20), font, ""))
	extract(t, "pdf", pdfOf(strings.Repeat("<<", 1<<20), font, ""))
	extract(t, "pdf", pdfOf(strings.Repeat("q ", 1<<20), font, ""))
	// Small ones that must not take long.
	for _, small := range []string{"[1 ", "[1 0 ", "<</A 1 ", "1 0 obj[1 0 "} {
		extract(t, "pdf", []byte("%PDF-1.4 1 0 obj "+strings.Repeat(small, 60)))
		extract(t, "pdf", pdfOf(strings.Repeat(small, 60), font, ""))
	}
	extract(t, "pdf", []byte("%PDF-1.4 "+strings.Repeat("1 0 obj<<>>(", 100000)))
	extract(t, "pdf", pdfOf("/X Do /X Do", font, "8 0 obj<</Subtype/Form>>stream\n/X Do /X Do\nendstream endobj\n"))
	extract(t, "pdf", []byte("%PDF-1.4\n1 0 obj<</Type/Catalog/Pages 2 0 R>>endobj 2 0 obj<</Kids[2 0 R 3 0 R]>>endobj 3 0 obj 3 0 R endobj"))
}

// Over the budget nothing of the text is kept.
func TestPDFBudget(t *testing.T) {
	const font = "<</Type/Font/Subtype/Type1>>"
	show := "BT /F1 10 Tf (Anfang) Tj ET "
	packed := func(page string) []byte {
		return []byte(strings.Replace(string(pdfOf(deflate(page), font, "")), "/Length 6 0 R", "/Filter/FlateDecode", 1))
	}
	form := "8 0 obj<</Subtype/Form>>stream\nBT /F1 10 Tf (Form) Tj ET\nendstream endobj\n"
	require.Equal(t, "Anfang\nForm", strings.ReplaceAll(extract(t, "pdf", pdfOf(show+"/X Do /X Do /X Do", font, form)), " ", "\n"), "once")

	objects := "%PDF-1.4 "
	for name, doc := range map[string][]byte{
		"unpacked":  packed(show + strings.Repeat(" ", maxUnpacked+1)),
		"operators": packed(show + strings.Repeat("q ", pdfBudget/pdfStep)),
		"looking":   []byte(objects + strings.Repeat("1 0 obj<<>>%", 1<<17)),
		"trailers":  []byte(objects + strings.Repeat("trailer(", 1<<17)),
		"widths":    pdfOf(show, "<</Subtype/Type0/DescendantFonts[<</W["+strings.Repeat("0 65535 1 ", 1000)+"]>>]>>", ""),
	} {
		_, err := parse("pdf", doc)
		require.ErrorIs(t, err, errPDFBudget, name)
	}

	// The same for what takes too long.
	old := pdfTimeLimit
	pdfTimeLimit = time.Nanosecond
	defer func() { pdfTimeLimit = old }()
	_, err := Extract(context.Background(), "pdf", bytes.NewReader(pdfOf(show, font, "")))
	require.ErrorIs(t, err, ErrUnsupported)
}

type zeros struct{}

func (zeros) Read(p []byte) (int, error) {
	clear(p)
	return len(p), nil
}

func TestUnsupported(t *testing.T) {
	require.False(t, Supports("exe"))
	require.True(t, Supports("pdf"))
	require.True(t, Supports("go"))
	for ext, doc := range map[string]string{"exe": "MZ", "docx": "\xd0\xcf\x11\xe0 an encrypted one", "odt": "", "pdf": ""} {
		_, err := Extract(context.Background(), ext, strings.NewReader(doc))
		require.ErrorIs(t, err, ErrUnsupported, ext)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err := Extract(ctx, "pdf", strings.NewReader("%PDF-1.4"))
	require.ErrorIs(t, err, context.Canceled)
	require.False(t, errors.Is(err, ErrUnsupported))
}

// The parsers themselves: no panic and no endless loop.
func FuzzParse(f *testing.F) {
	names, _ := filepath.Glob("testdata/sample.*")
	for _, name := range names {
		raw, _ := os.ReadFile(name)
		f.Add(strings.TrimPrefix(filepath.Ext(name), "."), raw)
	}
	f.Add("pdf", pdfOf("BT /F1 10 Tf (x) Tj ET /X Do", "<</Subtype/Type0/ToUnicode 5 0 R/DescendantFonts[<</W[1 2 3 4[5]]>>]>>", ""))
	f.Add("html", []byte("<p>a &amp; <b>b</b>"))
	f.Fuzz(func(t *testing.T, ext string, doc []byte) {
		if parsers[ext] != nil {
			_, _ = parse(ext, doc)
		}
	})
}
