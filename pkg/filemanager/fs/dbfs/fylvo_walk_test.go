package dbfs

import (
	"fmt"
	"testing"

	"github.com/cloudreve/Cloudreve/v4/ent"
	"github.com/cloudreve/Cloudreve/v4/inventory/types"
	"github.com/cloudreve/Cloudreve/v4/pkg/filemanager/fs"
	"github.com/stretchr/testify/require"
)

// Fylvo: a walk through a folder level with more entries than one database page (about 32'700 on
// SQLite) sees every entry exactly once. Delete, copy, folder size and ZIP downloads walk this way.
func TestWalkSeesEachEntryOfABigLevelOnce(t *testing.T) {
	e := newSharedFolderEnv(t)
	owner := e.as(e.owner)
	e.mkdir(owner, "cloudreve://my/Big")
	big, err := owner.Get(e.ctx, e.uri("cloudreve://my/Big"))
	require.NoError(t, err)

	const count = 33000
	for start := 0; start < count; start += 1000 {
		rows := make([]*ent.FileCreate, 0, 1000)
		for i := start; i < start+1000; i++ {
			rows = append(rows, e.client.File.Create().
				SetType(int(types.FileTypeFile)).
				SetName(fmt.Sprintf("IMG_%05d.jpg", i)).
				SetOwnerID(e.owner.ID).
				SetFileChildren(big.ID()).
				SetSize(1))
		}
		require.NoError(t, e.client.File.CreateBulk(rows...).Exec(e.ctx))
	}

	seen := make(map[int]int)
	err = e.as(e.owner).Walk(e.ctx, e.uri("cloudreve://my/Big"), 10, func(f fs.File, level int) error {
		seen[f.ID()]++
		return nil
	})
	require.NoError(t, err)
	require.Len(t, seen, count+1) // the files and the folder itself
	for id, n := range seen {
		require.Equal(t, 1, n, "entry %d seen %d times", id, n)
	}
}

// Fylvo: the entries of a level come in the order of their ids, whatever folder they are in and however
// many pages they take, with what was asked for on every page, and end exactly at the limit.
func TestWalkKeepsTheOrderAndTheLimit(t *testing.T) {
	e := newSharedFolderEnv(t)
	owner := e.as(e.owner)
	var folders []int
	for _, path := range []string{"cloudreve://my/Walk", "cloudreve://my/Walk/A", "cloudreve://my/Walk/B"} {
		e.mkdir(owner, path)
		folder, err := owner.Get(e.ctx, e.uri(path))
		require.NoError(t, err)
		folders = append(folders, folder.ID())
	}
	const count = 2500
	rows := make([]*ent.FileCreate, 0, count)
	for i := range count {
		rows = append(rows, e.client.File.Create().SetType(int(types.FileTypeFile)).SetName(fmt.Sprintf("%d.txt", count-i)).
			SetOwnerID(e.owner.ID).SetFileChildren(folders[1+i%2]).SetSize(int64(i)))
	}
	files := e.client.File.CreateBulk(rows...).SaveX(e.ctx)
	want := append([]int{}, folders...)
	for i, file := range files {
		want = append(want, file.ID)
		e.client.Metadata.Create().SetFileID(file.ID).SetName("n").SetValue(fmt.Sprint(i)).SetIsPublic(true).SaveX(e.ctx)
	}

	for _, limit := range []int{3, 4, 1000, 1003, 1004, 2003, 2004, count + 2, count + 3, count + 4, 100000} {
		group := e.client.User.QueryGroup(e.owner).OnlyX(e.ctx)
		group.Settings.MaxWalkedFiles = limit
		e.client.Group.UpdateOne(group).SetSettings(group.Settings).ExecX(e.ctx)

		var got []int
		err := e.as(e.owner).Walk(e.ctx, e.uri("cloudreve://my/Walk"), 10, func(f fs.File, level int) error {
			if f.Type() == types.FileTypeFile {
				require.Equal(t, fmt.Sprint(f.Size()), f.Metadata()["n"])
				require.Equal(t, 2, level)
				require.Equal(t, fmt.Sprintf("/Walk/%s/%d.txt", string("AB"[f.Size()%2]), count-f.Size()), f.Uri(false).Path())
			}
			got = append(got, f.ID())
			return nil
		}, WithFilePublicMetadata())
		if limit <= len(want) {
			require.ErrorIs(t, err, ErrFileCountLimitedReached)
		} else {
			require.NoError(t, err)
		}
		require.Equal(t, want[:min(limit, len(want))], got, "limit %d", limit)
	}
}

// Fylvo: a group of folders of the search is fixed by IDs. A folder deleted between two pages
// does not move a folder of the next group into one that was read already.
func TestFolderGroupIsFixedByIDs(t *testing.T) {
	folders := make(map[int]*File)
	for id := 1; id <= 25000; id++ {
		folders[id] = &File{Model: &ent.File{ID: id}}
	}

	first, to := folderGroup(folders, 0, 0)
	require.Len(t, first, maxParentsPerQuery)
	require.Equal(t, 10001, to)
	second, to2 := folderGroup(folders, to, 0)
	require.Len(t, second, maxParentsPerQuery)
	require.Equal(t, 20001, to2)
	last, end := folderGroup(folders, to2, 0)
	require.Len(t, last, 5000)
	require.Zero(t, end)

	delete(folders, 5)
	again, sameTo := folderGroup(folders, 0, to)
	require.Len(t, again, maxParentsPerQuery-1)
	require.Equal(t, to, sameTo)
	require.Equal(t, 10000, again[len(again)-1].ID)
}
