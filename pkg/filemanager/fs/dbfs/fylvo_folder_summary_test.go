package dbfs

import (
	"fmt"
	"testing"

	"github.com/cloudreve/Cloudreve/v4/ent"
	"github.com/cloudreve/Cloudreve/v4/inventory/types"
	"github.com/stretchr/testify/require"
)

// Fylvo: the size of a folder has every version and thumbnail of every file below it, a version that
// several copies share once for each of them, nothing behind a shortcut, and tells when it is not
// complete because the walk limit of the group was reached.
func TestFolderSummary(t *testing.T) {
	e := newSharedFolderEnv(t)
	owner := e.as(e.owner)
	e.mkdir(owner, "cloudreve://my/Sum")
	root, err := owner.Get(e.ctx, e.uri("cloudreve://my/Sum"))
	require.NoError(t, err)
	folder := func(parent int, name string, symbolic bool) int {
		return e.client.File.Create().SetName(name).SetOwnerID(e.owner.ID).SetType(int(types.FileTypeFolder)).
			SetFileChildren(parent).SetIsSymbolic(symbolic).SaveX(e.ctx).ID
	}
	policy := e.client.StoragePolicy.Query().FirstX(e.ctx)
	entity := func(size int64, kind types.EntityType, files ...*ent.File) {
		e.client.Entity.Create().SetType(int(kind)).SetSource("x").SetSize(size).SetStoragePolicyID(policy.ID).AddFile(files...).SaveX(e.ctx)
	}
	file := func(parent int, name string) *ent.File {
		return e.client.File.Create().SetName(name).SetOwnerID(e.owner.ID).SetType(int(types.FileTypeFile)).
			SetFileChildren(parent).SaveX(e.ctx)
	}

	var files, folders int
	var size int64
	parents := []int{root.ID()}
	for i := range 40 {
		parent := parents[i*i%len(parents)]
		parents = append(parents, folder(parent, fmt.Sprintf("d%d", i), false))
		folders++
		for j := range i % 5 {
			f := file(parent, fmt.Sprintf("f%d-%d", i, j))
			files++
			for k := range j {
				bytes := int64(1000*i + 10*j + k)
				entity(bytes, []types.EntityType{types.EntityTypeVersion, types.EntityTypeThumbnail}[k%2], f)
				size += bytes
			}
		}
	}
	entity(7, types.EntityTypeVersion, file(parents[3], "one"), file(parents[3], "copy"), file(parents[20], "copy"))
	files, size = files+3, size+3*7
	shortcut := folder(root.ID(), "shortcut", true)
	entity(1<<40, types.EntityTypeVersion, file(shortcut, "behind"))
	folders++

	for _, limit := range []int{1, 2, 30, files + folders, files + folders + 1, files + folders + 2, 1000} {
		group := e.client.User.QueryGroup(e.owner).OnlyX(e.ctx)
		group.Settings.MaxWalkedFiles = limit
		e.client.Group.UpdateOne(group).SetSettings(group.Settings).ExecX(e.ctx)
		require.NoError(t, e.kv.Delete(folderSummaryCachePrefix, fmt.Sprint(root.ID())))

		got, err := e.as(e.owner).Get(e.ctx, e.uri("cloudreve://my/Sum"), WithLoadFolderSummary())
		require.NoError(t, err)
		summary := got.FolderSummary()
		complete := files+folders+1 < limit
		require.Equal(t, complete, summary.Completed, "limit %d", limit)
		if complete {
			require.Equal(t, files, summary.Files)
			require.Equal(t, folders, summary.Folders)
			require.Equal(t, size, summary.Size)
		} else {
			require.Equal(t, limit-1, summary.Files+summary.Folders, "limit %d", limit)
			require.LessOrEqual(t, summary.Size, size)
		}
	}

	empty := folder(parents[1], "empty", false)
	require.NotZero(t, empty)
	got, err := e.as(e.owner).Get(e.ctx, e.uri("cloudreve://my/Sum/shortcut"), WithLoadFolderSummary())
	require.NoError(t, err)
	require.Zero(t, got.FolderSummary().Files)
}
