package workflows

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/cloudreve/Cloudreve/v4/application/dependency/deptest"
	"github.com/cloudreve/Cloudreve/v4/ent"
	"github.com/cloudreve/Cloudreve/v4/inventory"
	"github.com/cloudreve/Cloudreve/v4/inventory/types"
	"github.com/cloudreve/Cloudreve/v4/pkg/downloader"
	"github.com/cloudreve/Cloudreve/v4/pkg/logging"
	"github.com/cloudreve/Cloudreve/v4/pkg/queue"
	"github.com/stretchr/testify/require"
)

// Fylvo: the names in a torrent come from a stranger. None may read a file of this server or store one
// outside the chosen folder.
func TestDownloadedNamesStayInTheirFolder(t *testing.T) {
	_, dep := deptest.New(t)
	db := dep.DBClient()
	u := deptest.NewUser(t, db, "anna@example.com", 2)
	c, _ := deptest.Request(dep, u, "GET", "/")
	db.StoragePolicy.GetX(c, 1).Update().SetDirNameRule(t.TempDir()).ExecX(c)
	db.File.Create().SetName(inventory.RootFolderName).SetType(int(types.FileTypeFolder)).SetOwnerID(u.ID).SaveX(c)

	dir := t.TempDir()
	saved := filepath.Join(dir, "download")
	require.NoError(t, os.Mkdir(saved, 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "secret.txt"), []byte("12345"), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(saved, "a..b.txt"), []byte("12345"), 0o600))

	run := func(name string) (validate, transfer error) {
		status := &downloader.TaskStatus{SavePath: saved, State: downloader.StatusCompleted,
			Files: []downloader.TaskFile{{Index: 1, Name: name, Size: 5, Selected: true}}}
		m := &RemoteDownloadTask{
			DBTask:   &queue.DBTask{Task: &ent.Task{PublicState: &types.TaskPublicState{}}},
			l:        logging.NewConsoleLogger(logging.LevelError),
			state:    &RemoteDownloadTaskState{Dst: "cloudreve://my", Status: status},
			progress: queue.Progresses{},
		}
		validate = m.validateFiles(c, dep, status)
		_, transfer = m.masterTransfer(c, dep)
		return validate, transfer
	}

	validate, transfer := run("a..b.txt")
	require.NoError(t, validate)
	require.NoError(t, transfer)
	stored := db.File.Query().CountX(c)
	for _, name := range []string{"../secret.txt", "x/../../secret.txt", `x\..\..\secret.txt`} {
		validate, transfer = run(name)
		require.ErrorIs(t, validate, errNameLeavesFolder, name)
		require.ErrorContains(t, transfer, errNameLeavesFolder.Error(), name)
	}
	require.NoError(t, os.Symlink(filepath.Join(dir, "secret.txt"), filepath.Join(saved, "link.txt")))
	_, transfer = run("link.txt")
	require.ErrorContains(t, transfer, "escapes")
	require.Equal(t, stored, db.File.Query().CountX(c))
}
