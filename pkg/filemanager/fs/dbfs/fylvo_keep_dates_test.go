package dbfs

import (
	"testing"
	"time"

	"github.com/cloudreve/Cloudreve/v4/pkg/filemanager/fs"
	"github.com/stretchr/testify/require"
)

// Fylvo: "last changed" of a file changes only when its content changes. Renaming, moving,
// copying, tagging and the trash keep it.

func (e *sharedFolderEnv) changedAt(raw string) time.Time {
	file, err := e.as(e.owner).Get(e.ctx, e.uri(raw))
	require.NoError(e.t, err)
	return file.UpdatedAt()
}

func TestFileTrashedWithoutAKeptDateStillComesBack(t *testing.T) {
	e := newSharedFolderEnv(t)
	owner := e.as(e.owner)
	e.upload(owner, "cloudreve://my/a.txt", 10)

	require.NoError(t, e.as(e.owner).SoftDelete(e.ctx, e.uri("cloudreve://my/a.txt")))
	trash, err := e.as(e.owner).AllFilesInTrashBin(e.ctx, fs.WithPageSize(100))
	require.NoError(t, err)
	require.Len(t, trash.Files, 1)
	trashed := trash.Files[0].(*File)
	// Old trash entries have no kept date.
	require.NoError(t, e.fileClient.RemoveMetadata(e.ctx, trashed.Model, MetadataRestoreModifiedAt))
	deletedAt := trashed.UpdatedAt()

	require.NoError(t, e.as(e.owner).Restore(e.ctx, trashed.Uri(false)))
	requireSameTime(t, deletedAt, e.changedAt("cloudreve://my/a.txt"), "keeps the deletion date")
}
