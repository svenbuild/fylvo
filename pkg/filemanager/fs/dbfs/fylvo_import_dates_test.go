package dbfs

import (
	"testing"
	"time"

	"github.com/cloudreve/Cloudreve/v4/pkg/filemanager/fs"
	"github.com/gofrs/uuid"
	"github.com/stretchr/testify/require"
)

// Fylvo: the import of an existing folder keeps the dates of the files and folders on disk.

var diskDate = time.Date(2014, 5, 17, 9, 30, 12, 0, time.UTC)

// importFile creates a file the way the admin import does: the content stays where it is on
// disk, only the database rows are made.
func (e *sharedFolderEnv) importFile(f fs.FileSystem, raw string, size int64, modified time.Time) error {
	src := &fs.PhysicalObject{Name: "x", Source: "import/x", Size: size, LastModify: modified}
	policy, err := e.policies.GetPolicyByID(e.ctx, 1)
	require.NoError(e.t, err)

	_, err = f.PrepareUpload(e.ctx, &fs.UploadRequest{
		Props: &fs.UploadProps{
			Uri:                    e.uri(raw),
			Size:                   size,
			UploadSessionID:        uuid.Must(uuid.NewV4()).String(),
			PreferredStoragePolicy: policy.ID,
			SavePath:               src.Source,
			LastModified:           &src.LastModify,
		},
		ImportFrom: src,
	})
	return err
}

func (e *sharedFolderEnv) dates(f fs.FileSystem, raw string) (created, updated time.Time) {
	file, err := f.Get(e.ctx, e.uri(raw), WithFileEntities())
	require.NoError(e.t, err)
	return file.CreatedAt(), file.UpdatedAt()
}

func requireSameTime(t *testing.T, want, got time.Time, what string) {
	t.Helper()
	require.Equal(t, want.Unix(), got.Unix(), "%s: want %s, got %s", what, want, got)
}

// A file on disk that an imported file uses stays known after a rename, in the trash and while it
// waits to be recycled after a delete for good, so that a second import does not register it again
// (two files on one file on disk: deleting one for good would delete the content of the other).
// The skip itself was checked with a real second import.
func TestImportedSourceStaysKnown(t *testing.T) {
	e := newSharedFolderEnv(t)
	require.NoError(t, e.importFile(e.as(e.owner), "cloudreve://my/Import/a.txt", 10, diskDate))
	known := func(what string) {
		used, err := e.fileClient.ImportedSources(e.ctx, []string{"import/x", "import/other"})
		require.NoError(t, err)
		require.Equal(t, map[string]bool{"import/x": true}, used, what)
	}
	known("after the import")

	require.NoError(t, e.rename(e.as(e.owner), "cloudreve://my/Import/a.txt", "b.txt"))
	known("after a rename")

	id := e.fileID(e.as(e.owner), "cloudreve://my/Import/b.txt")
	e.remove(true, "cloudreve://my/Import/b.txt")
	known("in the trash")

	_, _, err := e.as(e.owner).Delete(e.ctx, []*fs.URI{e.trashUri(e.as(e.owner), id)})
	require.NoError(t, err)
	known("deleted for good, waiting to be recycled")

	used, err := e.fileClient.ImportedSources(e.ctx, nil)
	require.NoError(t, err)
	require.Empty(t, used)
}
