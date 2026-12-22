package local

import (
	"bytes"
	"context"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"github.com/cloudreve/Cloudreve/v4/ent"
	"github.com/cloudreve/Cloudreve/v4/pkg/filemanager/fs"
	"github.com/cloudreve/Cloudreve/v4/pkg/logging"
	"github.com/cloudreve/Cloudreve/v4/pkg/util"
	"github.com/stretchr/testify/require"
)

// However a file gets into the storage, by a copy or taken over, it is there with its content, its
// progress was counted, and it stays when the temporary one goes.
func TestPutOfTemporaryFile(t *testing.T) {
	content := bytes.Repeat([]byte("0123456789"), 100_000)
	d := New(&ent.StoragePolicy{}, logging.NewConsoleLogger(logging.LevelError))
	for name, c := range map[string]struct {
		taken  bool
		change func(t *testing.T, r *fs.UploadRequest, src, dst string)
	}{
		"temporary":     {true, func(*testing.T, *fs.UploadRequest, string, string) {}},
		"not temporary": {false, func(_ *testing.T, r *fs.UploadRequest, _, _ string) { r.Temporary = false }},
		"encrypted on the way": {false, func(_ *testing.T, r *fs.UploadRequest, _, _ string) {
			r.File = io.NopCloser(r.File)
		}},
		"behind a gate": {false, func(_ *testing.T, r *fs.UploadRequest, _, _ string) {
			r.WrapWriter = func(w io.Writer) io.Writer { return w }
		}},
		"name is taken": {false, func(t *testing.T, r *fs.UploadRequest, _, dst string) {
			require.NoError(t, os.WriteFile(dst, nil, 0o600))
		}},
		"through a link": {false, func(t *testing.T, r *fs.UploadRequest, src, _ string) {
			require.NoError(t, os.Symlink(src, src+".link"))
			file, err := os.Open(src + ".link")
			require.NoError(t, err)
			r.File = file
		}},
		"replaced meanwhile": {false, func(t *testing.T, _ *fs.UploadRequest, src, _ string) {
			require.NoError(t, os.Rename(src, src+".old"))
			require.NoError(t, os.WriteFile(src, []byte("another"), 0o600))
		}},
		"open to everybody":  {true, func(t *testing.T, _ *fs.UploadRequest, src, _ string) { require.NoError(t, os.Chmod(src, 0o666)) }},
		"for the owner only": {false, func(t *testing.T, _ *fs.UploadRequest, src, _ string) { require.NoError(t, os.Chmod(src, 0o600)) }},
		"has another name": {false, func(t *testing.T, _ *fs.UploadRequest, src, _ string) {
			require.NoError(t, os.Link(src, src+".library"))
		}},
		"folder gives its group": {false, func(t *testing.T, _ *fs.UploadRequest, _, dst string) {
			require.NoError(t, os.Chmod(filepath.Dir(dst), 0o700|os.ModeSetgid))
		}},
		"old": {true, func(t *testing.T, _ *fs.UploadRequest, src, _ string) {
			require.NoError(t, os.Chtimes(src, time.Unix(1e9, 0), time.Unix(1e9, 0)))
		}},
		"outside of the data folder": {false, func(t *testing.T, r *fs.UploadRequest, _, _ string) {
			r.Props.SavePath = filepath.Join(t.TempDir(), "a.zip")
		}},
		"gone meanwhile": {false, func(t *testing.T, _ *fs.UploadRequest, src, _ string) { require.NoError(t, os.Remove(src)) }},
	} {
		t.Run(name, func(t *testing.T) {
			dir, err := os.MkdirTemp(util.DataPath(""), "take-over-")
			require.NoError(t, err)
			defer os.RemoveAll(dir)
			src, dst := filepath.Join(dir, "temp", "a.zip"), filepath.Join(dir, "uploads", "a.zip")
			require.NoError(t, os.Mkdir(filepath.Dir(src), 0o700))
			require.NoError(t, os.Mkdir(filepath.Dir(dst), 0o700))
			require.NoError(t, os.WriteFile(src, content, 0o644))
			file, err := os.Open(src)
			require.NoError(t, err)
			defer file.Close()
			before, err := file.Stat()
			require.NoError(t, err)

			var progress int64
			r := &fs.UploadRequest{
				Props:        &fs.UploadProps{SavePath: dst, Size: int64(len(content))},
				File:         file,
				Mode:         fs.ModeOverwrite,
				Temporary:    true,
				ProgressFunc: func(_, diff, _ int64) { progress += diff },
			}
			c.change(t, r, src, dst)
			require.NoError(t, d.Put(context.Background(), r))

			dst = r.Props.SavePath
			after, err := os.Lstat(dst)
			require.NoError(t, err)
			require.True(t, after.Mode().IsRegular())
			if c.taken {
				copied, err := os.OpenFile(filepath.Join(dir, "copied"), os.O_CREATE|os.O_RDWR, Perm)
				require.NoError(t, err)
				want, err := copied.Stat()
				require.NoError(t, err)
				require.NoError(t, copied.Close())
				require.Equal(t, want.Mode(), after.Mode(), "not the rights of a copy")
			}
			require.WithinDuration(t, time.Now(), after.ModTime(), time.Minute)
			require.Equal(t, c.taken && runtime.GOOS != "windows", os.SameFile(before, after))
			require.NoError(t, os.RemoveAll(filepath.Dir(src)))
			got, err := os.ReadFile(dst)
			require.NoError(t, err)
			require.True(t, bytes.Equal(content, got))
			require.Equal(t, int64(len(content)), progress)
		})
	}
}
