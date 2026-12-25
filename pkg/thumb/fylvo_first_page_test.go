package thumb

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const pdfinfoTwoPages = `Title:           Two pages
Page size:       from the title, not a page
Pages:           2
Page    1 size:  595.28 x 841.89 pts (A4)
Page    1 rot:   0
Page    1 MediaBox:     0.00     0.00   595.28   841.89
Page    2 size:  595.28 x 841.89 pts (A4)
Page    2 rot:   0
Page    2 MediaBox:     0.00     0.00   595.28   841.89
File size:       12345 bytes
`

func TestSeveralPagesOfOneSize(t *testing.T) {
	require.True(t, severalPagesOfOneSize([]byte(pdfinfoTwoPages)))
	for name, info := range map[string]string{
		"one page":      pdfinfoTwoPages[:strings.Index(pdfinfoTwoPages, "Page    2")],
		"another size":  strings.Replace(pdfinfoTwoPages, "Page    2 size:  595.28", "Page    2 size:  700", 1),
		"turned":        strings.Replace(pdfinfoTwoPages, "Page    2 rot:   0", "Page    2 rot:   90", 1),
		"another box":   strings.Replace(pdfinfoTwoPages, "Page    2 MediaBox:     0.00", "Page    2 MediaBox:     -9.00", 1),
		"box only here": pdfinfoTwoPages + "Page    2 CropBox:     0.00     0.00   10.00   10.00\n",
		"nothing":       "",
		"no number":     strings.Replace(pdfinfoTwoPages, "Pages:           2", "", 1),
		"too many":      strings.Replace(pdfinfoTwoPages, "Pages:           2", "Pages:           5001", 1),
	} {
		require.False(t, severalPagesOfOneSize([]byte(info)), name)
	}
}

func TestBeginningOfText(t *testing.T) {
	dir := t.TempDir()
	src, dst := filepath.Join(dir, "a.TXT"), filepath.Join(dir, "b.txt")
	cut := func(content string) (string, bool) {
		require.NoError(t, os.WriteFile(src, []byte(content), 0o600))
		_ = os.Remove(dst)
		if !firstPageOnly(context.Background(), src, "txt", dst) {
			require.NoFileExists(t, dst)
			return "", false
		}
		got, err := os.ReadFile(dst)
		require.NoError(t, err)
		return string(got), true
	}

	for name, line := range map[string]string{
		"lines":           "Gr\u00fc\u00dfe, a line of text\r\n",
		"long lines":      strings.Repeat("words ", 500) + "\n",
		"padded lines":    "a" + strings.Repeat(" ", 1500) + "\n",
		"no width at all": strings.Repeat("\u200b", 1500) + "\n",
		"empty lines":     "\n",
	} {
		content := strings.Repeat(line, 100_000/len(line)*3+300)
		got, ok := cut(content)
		require.True(t, ok, name)
		require.True(t, strings.HasPrefix(content, got), name)
		require.True(t, strings.HasSuffix(got, line), name)
		require.Less(t, len(got), len(content), name)
		require.GreaterOrEqual(t, len(got), firstPageBytes, name)
		require.GreaterOrEqual(t, strings.Count(got, "\n"), firstPageLines, name)
	}
	for name, content := range map[string]string{
		"empty":           "",
		"short":           strings.Repeat("a line\n", 1000),
		"few lines":       strings.Repeat(strings.Repeat("a", 9000)+"\n", 99),
		"one line":        strings.Repeat("a", 3*firstPageAtMost),
		"line far behind": strings.Repeat("a\n", 99) + strings.Repeat("a", firstPageAtMost) + "\n",
		"UTF-16":          strings.Repeat("a\x00\n\x00", firstPageBytes),
	} {
		_, ok := cut(content)
		require.False(t, ok, name)
	}

	require.NoError(t, os.WriteFile(src, bytes.Repeat([]byte("a;b\n"), 100_000), 0o600))
	require.True(t, firstPageOnly(context.Background(), src, "txt", dst))
	require.NoError(t, os.Remove(dst))
	table := filepath.Join(dir, "table.csv")
	require.NoError(t, os.Rename(src, table))
	require.False(t, firstPageOnly(context.Background(), table, "txt", dst), "renamed, the storage has a table")
	require.False(t, firstPageOnly(context.Background(), table, "csv", dst), "the width of a column can depend on every line")
	require.False(t, firstPageOnly(context.Background(), filepath.Join(dir, "missing.txt"), "txt", dst))
	require.False(t, firstPageOnly(context.Background(), filepath.Join(dir, "missing.pdf"), "pdf", dst))
	require.NoFileExists(t, dst)
}

// What cannot be cut soon, with little memory, is left to LibreOffice, whatever the programs do.
func TestCuttingAPDFIsLimited(t *testing.T) {
	dir := t.TempDir()
	program := func(name, does string) {
		require.NoError(t, os.WriteFile(filepath.Join(dir, name), []byte("#!/bin/sh\n"+does+"\n"), 0o700))
	}
	info, limit := filepath.Join(dir, "info"), filepath.Join(dir, "limit")
	require.NoError(t, os.WriteFile(info, []byte(pdfinfoTwoPages), 0o600))
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	src, dst := filepath.Join(dir, "a.pdf"), filepath.Join(dir, "b.pdf")

	program("pdfinfo", "cat '"+info+"'")
	program("qpdf", "ulimit -v > '"+limit+"'")
	require.True(t, firstPageOnly(context.Background(), src, "pdf", dst))
	got, err := os.ReadFile(limit)
	require.NoError(t, err)
	require.Equal(t, "524288\n", string(got))

	// Both at once, each in its own document: a limit takes its time.
	var both sync.WaitGroup
	program("pdfinfo", `case "$*" in *pdfinfo.pdf*) exec sleep 60; esac; cat '`+info+"'")
	program("qpdf", "echo > '"+limit+"'; exec sleep 60")
	for _, slow := range []string{"qpdf", "pdfinfo"} {
		both.Go(func() {
			start := time.Now()
			assert.False(t, firstPageOnly(context.Background(), filepath.Join(dir, slow+".pdf"), "pdf", dst))
			assert.Less(t, time.Since(start), 2*firstPageTime, slow)
		})
	}
	both.Wait()
	got, err = os.ReadFile(limit)
	require.NoError(t, err)
	require.Equal(t, "\n", string(got), "qpdf was asked")
}

// Small files that name one page again and again. "flat" has the 5,000 pages it says it has, each with
// a long list, which costs qpdf 9 s without a limit of memory. "deep" says 2 and has 10 to the power of 8.
func TestCraftedPDFIsLeftAlone(t *testing.T) {
	for _, program := range []string{"pdfinfo", "qpdf"} {
		if _, err := exec.LookPath(program); err != nil {
			t.Skip(err)
		}
	}
	for name, tree := range map[string]struct{ levels, kids, count, list int }{"flat": {1, 5000, 5000, 20_000}, "deep": {8, 10, 2, 0}} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			var pdf strings.Builder
			var at []int
			object := func(content string) {
				at = append(at, pdf.Len())
				fmt.Fprintf(&pdf, "%d 0 obj\n%s\nendobj\n", len(at), content)
			}
			pdf.WriteString("%PDF-1.4\n")
			object("<</Type/Catalog/Pages 2 0 R>>")
			for level := range tree.levels {
				object(fmt.Sprintf("<</Type/Pages/Count %d/MediaBox[0 0 595 842]/Kids[", tree.count) + strings.Repeat(fmt.Sprintf("%d 0 R ", level+3), tree.kids) + "]>>")
			}
			object(fmt.Sprintf("<</Type/Page/Parent %d 0 R/Resources<<>>/List[%s]>>", tree.levels+1, strings.Repeat("0 ", tree.list)))
			xref := pdf.Len()
			// pdfinfo believes in as many pages as there are objects, so the rest are unused ones.
			size := len(at) + 1 + tree.count
			fmt.Fprintf(&pdf, "xref\n0 %d\n0000000000 65535 f \n", size)
			for _, offset := range at {
				fmt.Fprintf(&pdf, "%010d 00000 n \n", offset)
			}
			pdf.WriteString(strings.Repeat("0000000000 65535 f \n", tree.count))
			fmt.Fprintf(&pdf, "trailer\n<</Size %d/Root 1 0 R>>\nstartxref\n%d\n%%%%EOF\n", size, xref)

			dir := t.TempDir()
			src := filepath.Join(dir, "crafted.pdf")
			require.NoError(t, os.WriteFile(src, []byte(pdf.String()), 0o600))
			info, _ := exec.Command("pdfinfo", "-box", "-f", "1", "-l", "5000", src).Output()
			require.True(t, severalPagesOfOneSize(info), "qpdf is not asked at all")
			start := time.Now()
			require.False(t, firstPageOnly(context.Background(), src, "pdf", filepath.Join(dir, "first.pdf")))
			t.Logf("%d KB, left alone after %s", pdf.Len()>>10, time.Since(start))
			require.Less(t, time.Since(start), 2*firstPageTime)
		})
	}
}

// The picture of the first page alone is the one of the whole document, for every PDF and text in
// the folder FYLVO_TEST_DOCUMENTS. Needs LibreOffice, pdfinfo and qpdf, so it runs in the image:
//
//	CGO_ENABLED=0 go test -c -o thumb.test ./pkg/thumb
//	docker run --rm -v "$PWD/thumb.test:/thumb.test" -v <folder>:/documents:ro -e FYLVO_TEST_DOCUMENTS=/documents \
//	  --network none --entrypoint /thumb.test <image> -test.v -test.timeout 0 -test.parallel 2 -test.run FirstPageLooksTheSame
func TestFirstPageLooksTheSame(t *testing.T) {
	folder := os.Getenv("FYLVO_TEST_DOCUMENTS")
	if folder == "" {
		t.Skip("FYLVO_TEST_DOCUMENTS is not set")
	}
	files, err := filepath.Glob(filepath.Join(folder, "*.*"))
	require.NoError(t, err)
	for _, src := range files {
		t.Run(filepath.Base(src), func(t *testing.T) {
			t.Parallel()
			ext := strings.TrimPrefix(filepath.Ext(src), ".")
			dir := t.TempDir()
			dst := filepath.Join(dir, "first."+ext)
			start := time.Now()
			if !firstPageOnly(context.Background(), src, ext, dst) {
				t.Skip("used as a whole")
			}
			prepared := time.Since(start)
			office := func(args ...string) {
				ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
				defer cancel()
				_ = exec.CommandContext(ctx, "soffice", append([]string{"-env:UserInstallation=file://" + filepath.Join(dir, "profile"),
					"--headless", "--nologo", "--nofirststartwizard", "--invisible", "--norestore"}, args...)...).Run()
			}
			// The very first start makes the profile, and now and then nothing else.
			office("--terminate_after_init")
			picture := func(document, name string) ([]byte, time.Duration) {
				start := time.Now()
				office("--convert-to", "png", "--outdir", filepath.Join(dir, name), document)
				res, _ := os.ReadFile(filepath.Join(dir, name, strings.TrimSuffix(filepath.Base(document), filepath.Ext(document))+".png"))
				return res, time.Since(start)
			}
			first, took := picture(dst, "first")
			whole, before := picture(src, "whole")
			t.Logf("%.2f s, was %.2f s", (prepared + took).Seconds(), before.Seconds())
			if len(whole) == 0 {
				t.Skip("no picture of the whole document")
			}
			require.NotEmpty(t, first, "no picture of the first page")
			require.True(t, bytes.Equal(whole, first), "another picture")
		})
	}
}
