package thumb

import (
	"bufio"
	"bytes"
	"context"
	"io"
	"os"
	"os/exec"
	"regexp"
	"strings"
	"unicode/utf8"
)

// textForFirstPage is enough of a text for its first page, which LibreOffice fills with at most
// 66 lines of 80 characters.
const textForFirstPage = 64 << 10

// firstPageOnly writes a copy of the document src to dst that ends after the first page (Fylvo).
// The picture is one of the first page, but LibreOffice reads everything for it: a PDF of 300
// pages takes 10 s, a text of 5 MB takes 49 s. It reports false, and the whole document is to be
// used, for every other type and wherever the picture could become another one.
func firstPageOnly(ctx context.Context, src, ext, dst string) bool {
	switch strings.ToLower(ext) {
	case "pdf":
		return firstPageOfPDF(ctx, src, dst)
	case "txt":
		return beginningOfText(src, dst)
	case "md":
		// LibreOffice looks for the encoding in all of it, not at the start as for a .txt.
		return validUTF8(src) && beginningOfText(src, dst)
	}
	return false
}

func firstPageOfPDF(ctx context.Context, src, dst string) bool {
	info, err := exec.CommandContext(ctx, "pdfinfo", "-box", "-f", "1", "-l", "1000000", src).Output()
	if err != nil || !severalPagesOfOneSize(info) {
		return false
	}
	// Any warning, about a damaged file too, ends with another code than 0.
	return exec.CommandContext(ctx, "qpdf", "--stream-data=preserve", src, "--pages", ".", "1", "--", dst).Run() == nil
}

// pdfPageLine is a line of pdfinfo about one page: "Page    2 size: 595 x 842 pts (A4)".
var pdfPageLine = regexp.MustCompile(`(?m)^Page +(\d+) +(\w+): *(.*)$`)

// severalPagesOfOneSize tells if a PDF has more than one page and all are of one size. With several
// sizes LibreOffice may give the first page the size of another one.
func severalPagesOfOneSize(info []byte) bool {
	first := map[string]string{}
	several := false
	for _, line := range pdfPageLine.FindAllSubmatch(info, -1) {
		page, kind, value := string(line[1]), string(line[2]), string(line[3])
		if page == "1" {
			first[kind] = value
		} else if first[kind] != value {
			return false
		} else {
			several = true
		}
	}
	return several
}

func validUTF8(path string) bool {
	file, err := os.Open(path)
	if err != nil {
		return false
	}
	defer file.Close()
	for in := bufio.NewReaderSize(file, 64<<10); ; {
		if r, size, err := in.ReadRune(); err != nil {
			return err == io.EOF
		} else if r == utf8.RuneError && size == 1 {
			return false
		}
	}
}

func beginningOfText(src, dst string) bool {
	in, err := os.Open(src)
	if err != nil {
		return false
	}
	defer in.Close()
	head := make([]byte, textForFirstPage+1)
	n, err := io.ReadFull(in, head)
	if err != nil || n <= textForFirstPage {
		return false // all of it is short
	}
	// Up to the end of a line, so that no character is cut in two. In UTF-16 that is not one byte.
	end := bytes.LastIndexByte(head, '\n') + 1
	if end < textForFirstPage/2 || bytes.IndexByte(head[:end], 0) >= 0 {
		return false
	}
	return os.WriteFile(dst, head[:end], 0o600) == nil
}
