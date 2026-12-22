package thumb

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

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
	} {
		require.False(t, severalPagesOfOneSize([]byte(info)), name)
	}
}

func TestBeginningOfText(t *testing.T) {
	dir := t.TempDir()
	src, dst := filepath.Join(dir, "a.txt"), filepath.Join(dir, "b.txt")
	cut := func(content string) (string, bool) {
		require.NoError(t, os.WriteFile(src, []byte(content), 0o600))
		_ = os.Remove(dst)
		if !firstPageOnly(context.Background(), src, "TXT", dst) {
			require.NoFileExists(t, dst)
			return "", false
		}
		got, err := os.ReadFile(dst)
		require.NoError(t, err)
		return string(got), true
	}

	long := strings.Repeat("Gr\u00fc\u00dfe, a line of text\r\n", 20_000)
	got, ok := cut(long)
	require.True(t, ok)
	require.True(t, strings.HasPrefix(long, got))
	require.True(t, strings.HasSuffix(got, "\r\n"))
	require.Greater(t, len(got), textForFirstPage/2)
	require.LessOrEqual(t, len(got), textForFirstPage+1)

	for name, content := range map[string]string{
		"empty":           "",
		"short":           "a\n",
		"just all of it":  long[:textForFirstPage],
		"one line":        strings.Repeat("a", 3*textForFirstPage),
		"line far behind": "a\n" + strings.Repeat("a", 3*textForFirstPage) + "\n",
		"UTF-16":          strings.Repeat("a\x00\n\x00", textForFirstPage),
	} {
		_, ok := cut(content)
		require.False(t, ok, name)
	}
	require.NoError(t, os.WriteFile(src, []byte(long), 0o600))
	require.True(t, firstPageOnly(context.Background(), src, "md", dst))
	require.NoError(t, os.WriteFile(src, []byte(long+"Gr\xfc\xdfe\n"), 0o600))
	require.False(t, firstPageOnly(context.Background(), src, "md", dst), "not UTF-8 further on")
	require.True(t, firstPageOnly(context.Background(), src, "txt", dst))
	require.False(t, firstPageOnly(context.Background(), src, "csv", dst), "the width of a column can depend on every line")
	require.False(t, firstPageOnly(context.Background(), filepath.Join(dir, "missing.txt"), "txt", dst))
	require.False(t, firstPageOnly(context.Background(), filepath.Join(dir, "missing.pdf"), "pdf", dst))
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
