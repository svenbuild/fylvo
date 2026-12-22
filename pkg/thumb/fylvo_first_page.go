package thumb

import (
	"bufio"
	"bytes"
	"context"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"
)

const (
	// firstPageLines are more lines than a page of a text has in LibreOffice, 66 at most.
	firstPageLines = 100
	// firstPageBytes is more than LibreOffice reads of a text to find its encoding.
	firstPageBytes = 64 << 10
	// firstPageAtMost is where a text with very long lines is left as it is.
	firstPageAtMost = 1 << 20
	// firstPageOfAtMost is the most pages a PDF may have. firstPageTime and firstPageMemory, in KB,
	// are the most it may take to cut it.
	firstPageOfAtMost = 5000
	firstPageTime     = 10 * time.Second
	firstPageMemory   = 512 << 10
)

// firstPageOnly writes a copy of the document src to dst that ends after the first page (Fylvo).
// The picture is one of the first page, but LibreOffice reads everything for it: a PDF of 300
// pages takes 10 s, a text of 5 MB takes 49 s. It reports false, and the whole document is to be
// used, for every other type and wherever the picture could become another one.
func firstPageOnly(ctx context.Context, src, ext, dst string) bool {
	// A file that was renamed keeps its old extension in the storage, and LibreOffice goes by that.
	if !strings.EqualFold(filepath.Ext(src), "."+ext) {
		return false
	}
	switch strings.ToLower(ext) {
	case "pdf":
		return firstPageOfPDF(ctx, src, dst)
	case "txt":
		return beginningOfText(src, dst)
	}
	return false
}

func firstPageOfPDF(ctx context.Context, src, dst string) bool {
	// The time of qpdf grows with the square of the pages, and a file of 2 KB can keep it busy for
	// good. The whole task has 5 minutes, and what does not work out here leaves them to LibreOffice.
	ctx, cancel := context.WithTimeout(ctx, firstPageTime)
	defer cancel()
	info, err := withinMemory(ctx, "pdfinfo", "-box", "-f", "1", "-l", strconv.Itoa(firstPageOfAtMost), src).Output()
	if err != nil || !severalPagesOfOneSize(info) {
		return false
	}
	// Any warning, about a damaged file too, ends with another code than 0.
	return withinMemory(ctx, "qpdf", "--stream-data=preserve", src, "--pages", ".", "1", "--", dst).Run() == nil
}

// withinMemory is a command that fails when it needs more than firstPageMemory.
func withinMemory(ctx context.Context, name string, args ...string) *exec.Cmd {
	limit := "ulimit -v " + strconv.Itoa(firstPageMemory) + ` && exec "$@"`
	return exec.CommandContext(ctx, "sh", append([]string{"-c", limit, "sh", name}, args...)...)
}

// pdfPageLine is a line of pdfinfo about one page: "Page    2 size: 595 x 842 pts (A4)".
var pdfPageLine = regexp.MustCompile(`(?m)^Page +(\d+) +(\w+): *(.*)$`)

// pdfPages is the line with the number of pages.
var pdfPages = regexp.MustCompile(`(?m)^Pages: +(\d+)\s*$`)

// severalPagesOfOneSize tells if a PDF has more than one page and all are of one size, as far as
// pdfinfo was asked: with more pages than that it is false. With several
// sizes LibreOffice may give the first page the size of another one.
func severalPagesOfOneSize(info []byte) bool {
	pages := pdfPages.FindSubmatch(info)
	if pages == nil {
		return false
	}
	if n, err := strconv.Atoi(string(pages[1])); err != nil || n > firstPageOfAtMost {
		return false
	}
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

func beginningOfText(src, dst string) bool {
	file, err := os.Open(src)
	if err != nil {
		return false
	}
	defer file.Close()
	in := bufio.NewReader(io.LimitReader(file, firstPageAtMost))
	var head bytes.Buffer
	for lines := 0; lines < firstPageLines || head.Len() < firstPageBytes; lines++ {
		line, err := in.ReadBytes('\n')
		if err != nil {
			return false // all of it is short, or the lines are too long
		}
		head.Write(line)
	}
	// In UTF-16 the end of a line is not one byte.
	if bytes.IndexByte(head.Bytes(), 0) >= 0 {
		return false
	}
	return os.WriteFile(dst, head.Bytes(), 0o600) == nil
}
