package workflows

import (
	"bytes"
	"context"
	"io"
	"net"
	"sync"
	"testing"

	"github.com/cloudreve/Cloudreve/v4/application/dependency/deptest"
	"github.com/cloudreve/Cloudreve/v4/ent/task"
	"github.com/cloudreve/Cloudreve/v4/inventory"
	"github.com/cloudreve/Cloudreve/v4/inventory/types"
	"github.com/cloudreve/Cloudreve/v4/pkg/cluster"
	"github.com/cloudreve/Cloudreve/v4/pkg/downloader"
	"github.com/cloudreve/Cloudreve/v4/pkg/filemanager/fs"
	"github.com/cloudreve/Cloudreve/v4/pkg/filemanager/manager"
	"github.com/cloudreve/Cloudreve/v4/pkg/logging"
	"github.com/stretchr/testify/require"
)

type countingDownloader struct {
	downloader.Downloader
	started int
}

func (d *countingDownloader) CreateTask(context.Context, string, map[string]interface{}) (*downloader.TaskHandle, error) {
	d.started++
	return &downloader.TaskHandle{}, nil
}

// Fylvo: a torrent file that names an address in the local network never reaches the downloader.
func TestTorrentWithLocalAddressIsRefused(t *testing.T) {
	_, dep := deptest.New(t)
	db := dep.DBClient()
	u := deptest.NewUser(t, db, "anna@example.com", 2)
	c, _ := deptest.Request(dep, u, "GET", "/")
	db.StoragePolicy.GetX(c, 1).Update().SetDirNameRule(t.TempDir()).ExecX(c)
	db.File.Create().SetName(inventory.RootFolderName).SetType(int(types.FileTypeFolder)).SetOwnerID(u.ID).SaveX(c)
	pool, err := cluster.NewNodePool(c, thisServer{})
	require.NoError(t, err)
	server, err := pool.Get(c, types.NodeCapabilityRemoteDownload)
	require.NoError(t, err)

	upload := func(name, content string) {
		uri, err := fs.NewUriFromString("cloudreve://my/" + name)
		require.NoError(t, err)
		_, err = manager.NewFileManager(dep, u).Update(c, &fs.UploadRequest{
			Props: &fs.UploadProps{Uri: uri, Size: int64(len(content))},
			File:  io.NopCloser(bytes.NewBufferString(content)),
		})
		require.NoError(t, err)
	}
	d := &countingDownloader{}
	start := func(name, content string) (task.Status, int, error) {
		upload(name, content)
		uri, err := fs.NewUriFromString("cloudreve://my/" + name)
		require.NoError(t, err)
		d.started = 0
		m := &RemoteDownloadTask{l: logging.NewConsoleLogger(logging.LevelError), node: server, d: d,
			state: &RemoteDownloadTaskState{SrcFileUri: uri.String()}}
		status, err := m.createDownloadTask(c, dep)
		return status, d.started, err
	}

	status, started, err := start("public.torrent", "d8:announce18:udp://8.8.8.8:80/a4:infod4:name1:aee")
	require.NoError(t, err)
	require.Equal(t, task.StatusSuspending, status)
	require.Equal(t, 1, started)

	for name, content := range map[string]string{
		"local.torrent": "d8:announce19:http://127.0.0.1:804:infod4:name1:aee",
		"no.torrent":    "<metalink/>",
	} {
		status, started, err = start(name, content)
		require.ErrorContains(t, err, "torrent rejected", name)
		require.Equal(t, task.StatusError, status)
		require.Zero(t, started)
	}

	// A new version that comes while the names in the first are looked up is not downloaded unchecked.
	usual := net.DefaultResolver
	t.Cleanup(func() { net.DefaultResolver = usual })
	var replace sync.Once
	net.DefaultResolver = &net.Resolver{PreferGo: true, Dial: func(context.Context, string, string) (net.Conn, error) {
		replace.Do(func() {
			upload("swap.torrent", "d8:announce19:http://127.0.0.1:804:infod4:name1:aee")
		})
		client, server := net.Pipe()
		go func() {
			defer server.Close()
			// The answer to every question: no such name.
			for buf := make([]byte, 4096); ; {
				n, err := server.Read(buf)
				if err != nil {
					return
				}
				buf[4] |= 0x80
				buf[5] = buf[5]&0xf0 | 3
				_, _ = server.Write(buf[:n])
			}
		}()
		return client, nil
	}}
	_, started, err = start("swap.torrent", "d8:announce27:http://tracker.example.com/4:infod4:name1:aee")
	require.ErrorContains(t, err, "Entity not exist")
	require.Zero(t, started)
}
