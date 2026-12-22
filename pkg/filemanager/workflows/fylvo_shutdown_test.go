package workflows

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"github.com/cloudreve/Cloudreve/v4/pkg/downloader"
	"github.com/cloudreve/Cloudreve/v4/pkg/logging"
	"github.com/stretchr/testify/require"
)

type cancelCounter struct {
	downloader.Downloader
	cancelled int
}

func (d *cancelCounter) Cancel(context.Context, *downloader.TaskHandle) error {
	d.cancelled++
	return nil
}

func TestShutdownKeepsTheDownload(t *testing.T) {
	dir := t.TempDir()
	d := &cancelCounter{}
	m := &RemoteDownloadTask{d: d, l: logging.NewConsoleLogger(logging.LevelError), state: &RemoteDownloadTaskState{
		Handle: &downloader.TaskHandle{ID: "a"}, Status: &downloader.TaskStatus{SavePath: dir}}}

	ended, cancel := context.WithCancel(context.Background())
	cancel()
	require.NoError(t, m.Cleanup(ended))
	require.Zero(t, d.cancelled)
	require.DirExists(t, dir)

	require.NoError(t, m.Cleanup(context.Background()))
	require.Equal(t, 1, d.cancelled)
	require.NoDirExists(t, dir)
}

// A task counts as done after its clean-up, so that does not wait when there is nothing to wait for.
func TestTempFolderGoesAtOnce(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "7")
	require.NoError(t, os.MkdirAll(filepath.Join(dir, "deep"), 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "deep", "a.zip"), []byte("a"), 0o600))
	start := time.Now()
	require.NoError(t, removeTempFolder(dir))
	require.NoDirExists(t, dir)
	require.Less(t, time.Since(start), 500*time.Millisecond)
	require.NoError(t, removeTempFolder(dir), "a folder that is gone is no error")
}

// A task that ran out of time may still write. It can, into the file that has no name any more, and
// nothing of it stays.
func TestTempFolderGoesUnderAWriter(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Windows keeps open files")
	}
	dir := filepath.Join(t.TempDir(), "7")
	require.NoError(t, os.MkdirAll(dir, 0o700))
	file, err := os.Create(filepath.Join(dir, "a.zip"))
	require.NoError(t, err)
	_, err = file.WriteString("begun")
	require.NoError(t, err)

	require.NoError(t, removeTempFolder(dir))
	require.NoDirExists(t, dir)
	_, err = file.WriteString(", ended")
	require.NoError(t, err)
	require.NoError(t, file.Close())
	require.NoDirExists(t, dir)
}
