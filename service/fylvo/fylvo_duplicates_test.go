package fylvo

import (
	"context"
	"fmt"
	"testing"

	"github.com/cloudreve/Cloudreve/v4/ent"
	"github.com/cloudreve/Cloudreve/v4/inventory"
	"github.com/cloudreve/Cloudreve/v4/inventory/types"
	"github.com/cloudreve/Cloudreve/v4/pkg/checksums"
	"github.com/cloudreve/Cloudreve/v4/pkg/setting"
	"github.com/stretchr/testify/require"
)

func TestDuplicates(t *testing.T) {
	e := newSpaceEnv(t)
	photos := e.folder(e.root, "photos")
	summer := e.folder(photos, "summer")
	a, b := e.file(e.root, "a.jpg", 5), e.file(summer, "a.jpg", 5)
	changed := e.file(photos, "changed.jpg", 5)
	bin := e.folder(e.root, "bin")
	gone := e.file(bin, "gone.jpg", 5)
	bin.Update().ClearParent().ExecX(e.ctx)
	foreign := e.file(e.root, "foreign.jpg", 5)
	foreign.Update().SetOwnerID(e.owner.ID + 1).ExecX(e.ctx)

	file := func(f *ent.File) checksums.File {
		found, _, err := e.dep.FileClient().SearchableFiles(e.ctx, f.ID-1, f.ID, 1)
		require.NoError(t, err)
		return checksums.File{ID: f.ID, Version: found[0].Version}
	}
	first := []checksums.File{file(a), file(b), file(changed), file(gone), file(foreign)}
	second := []checksums.File{file(a), file(gone)}
	// The same size, but another version than the one that was read.
	changed.Update().SetPrimaryEntity(e.entity(changed, 5, types.EntityTypeVersion).ID).ExecX(e.ctx)

	// The search has no use for the folders, so it does not collect them.
	found, err := e.dep.FileClient().SearchableFilesByID(e.ctx, e.owner.ID, []int{b.ID})
	require.NoError(t, err)
	require.Len(t, found, 1)
	require.NotContains(t, fmt.Sprint(found), "summer")

	calls := 0
	old := sameContent
	t.Cleanup(func() { sameContent = old })
	sameContent = func(_ context.Context, owner, _, _ int) ([]checksums.Group, error) {
		calls++
		require.Equal(t, e.owner.ID, owner)
		return []checksums.Group{
			{Size: 5, Files: first, More: true},
			{Size: 5, Files: second},
		}, nil
	}
	list := func() *DuplicatesResponse {
		c := e.as(e.owner)
		res, err := ListDuplicates(c)
		require.NoError(t, err)
		return res
	}
	require.Empty(t, list().Groups)
	require.Zero(t, calls, "switched off")

	require.NoError(t, e.dep.SettingClient().Set(e.ctx, map[string]string{inventory.ChecksumsSetting: "1"}))
	require.NoError(t, e.dep.KV().Delete(setting.KvSettingPrefix, inventory.ChecksumsSetting))
	groups := list().Groups
	require.Equal(t, []DuplicateGroup{{Size: 5, More: true, Files: []SpaceItem{
		{ID: e.id(a), Name: "a.jpg", Path: "cloudreve://my/a.jpg", Size: 5},
		{ID: e.id(b), Name: "a.jpg", Path: "cloudreve://my/photos/summer/a.jpg", Size: 5},
	}}}, groups)
}
