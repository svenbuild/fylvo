package workflows

import (
	"context"
	"testing"

	"github.com/cloudreve/Cloudreve/v4/pkg/cluster"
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

type masterNode struct{ cluster.Node }

func (masterNode) IsMaster() bool { return true }

func TestShutdownKeepsTheDownload(t *testing.T) {
	dir := t.TempDir()
	d := &cancelCounter{}
	m := &RemoteDownloadTask{d: d, node: masterNode{}, l: logging.NewConsoleLogger(logging.LevelError), state: &RemoteDownloadTaskState{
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
