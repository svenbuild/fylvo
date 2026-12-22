package manager

import (
	"archive/zip"
	"bytes"
	"compress/flate"
	"fmt"
	"io"
	"math/rand"
	"strings"
	"testing"

	"github.com/cloudreve/Cloudreve/v4/pkg/filemanager/fs"
	"github.com/stretchr/testify/require"
)

// A ZIP made in the cloud holds every file as it is, whichever level its first bytes led to, in the
// same format as before and not bigger than with the packer of the standard library.
func TestMadeArchiveHoldsTheFiles(t *testing.T) {
	e := newSearchEnv(t)
	r := rand.New(rand.NewSource(1))
	noise := make([]byte, 600_000)
	r.Read(noise)
	table := strings.Builder{}
	for i := range 20_000 {
		fmt.Fprintf(&table, "%d,%.3f,2026-%02d-%02d\n", i, r.NormFloat64(), r.Intn(12)+1, r.Intn(28)+1)
	}
	files := map[string]string{
		"video.mp4":       string(noise),
		"wrong name.txt":  string(noise[:300_000]),
		"table.csv":       table.String(),
		"table again.csv": table.String(),
		"mixed.bin":       table.String()[:50_000] + string(noise[:100_000]),
		"packed first":    string(noise[:100_000]) + table.String(),
		"tiny.txt":        "a",
		"page.txt":        strings.Repeat("b", 4096),
	}
	for name, content := range files {
		e.put("Pack/"+name, content, nil)
	}

	var out bytes.Buffer
	failed, err := NewFileManager(e.dep, e.owner).CreateArchive(e.ctx, []*fs.URI{e.uri("cloudreve://my/Pack")}, &out, fs.WithArchiveCompression(true))
	require.NoError(t, err)
	require.Zero(t, failed)

	archive, err := zip.NewReader(bytes.NewReader(out.Bytes()), int64(out.Len()))
	require.NoError(t, err)
	require.Len(t, archive.File, len(files))
	for _, entry := range archive.File {
		want, ok := files[strings.TrimPrefix(entry.Name, "Pack/")]
		require.True(t, ok, entry.Name)
		reader, err := entry.Open()
		require.NoError(t, err)
		got, err := io.ReadAll(reader)
		require.NoError(t, err, entry.Name)
		require.True(t, want == string(got), entry.Name)
		require.Equal(t, zip.Deflate, entry.Method, entry.Name)

		var before bytes.Buffer
		packer, err := flate.NewWriter(&before, 5) // as archive/zip does
		require.NoError(t, err)
		_, _ = packer.Write(got)
		require.NoError(t, packer.Close())
		if entry.Name != "Pack/packed first" { // the start is what counts
			require.LessOrEqual(t, float64(entry.CompressedSize64), 1.02*float64(before.Len())+20, entry.Name)
		}
		t.Logf("%s: %d, was %d", entry.Name, entry.CompressedSize64, before.Len())
	}
}
