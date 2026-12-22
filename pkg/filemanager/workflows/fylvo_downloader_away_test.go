package workflows

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/cloudreve/Cloudreve/v4/ent"
	"github.com/cloudreve/Cloudreve/v4/ent/node"
	"github.com/cloudreve/Cloudreve/v4/ent/task"
	"github.com/cloudreve/Cloudreve/v4/inventory"
	"github.com/cloudreve/Cloudreve/v4/inventory/types"
	"github.com/cloudreve/Cloudreve/v4/pkg/boolset"
	"github.com/cloudreve/Cloudreve/v4/pkg/cluster"
	"github.com/cloudreve/Cloudreve/v4/pkg/downloader"
	"github.com/cloudreve/Cloudreve/v4/pkg/logging"
	"github.com/cloudreve/Cloudreve/v4/pkg/queue"
	"github.com/stretchr/testify/require"
)

type awayDownloader struct{ downloader.Downloader }

func (awayDownloader) Info(context.Context, *downloader.TaskHandle) (*downloader.TaskStatus, error) {
	return nil, errors.New("connection refused")
}

type thisServer struct{ inventory.NodeClient }

func (thisServer) GetMaster(context.Context) (*ent.Node, error) {
	capabilities := &boolset.BooleanSet{}
	boolset.Set(types.NodeCapabilityRemoteDownload, true, capabilities)
	return &ent.Node{Status: node.StatusActive, Capabilities: capabilities, Settings: &types.NodeSetting{}}, nil
}

// Fylvo: a downloader that restarts costs no download. Between two tries is time for that.
func TestDownloadWaitsForItsDownloader(t *testing.T) {
	ctx := context.Background()
	pool, err := cluster.NewNodePool(ctx, thisServer{})
	require.NoError(t, err)
	server, err := pool.Get(ctx, types.NodeCapabilityRemoteDownload)
	require.NoError(t, err)

	m := &RemoteDownloadTask{
		DBTask: &queue.DBTask{Task: &ent.Task{PublicState: &types.TaskPublicState{}}},
		l:      logging.NewConsoleLogger(logging.LevelError),
		state:  &RemoteDownloadTaskState{},
		node:   server,
		d:      awayDownloader{},
	}

	for range GetTaskStatusMaxTries - 1 {
		asked := time.Now().Unix()
		status, err := m.monitor(ctx, nil)
		require.NoError(t, err)
		require.Equal(t, task.StatusSuspending, status)
		require.GreaterOrEqual(t, m.ResumeTime()-asked, int64(20))
	}

	status, err := m.monitor(ctx, nil)
	require.Error(t, err)
	require.Equal(t, task.StatusError, status)
}
