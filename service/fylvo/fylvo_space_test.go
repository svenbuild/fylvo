package fylvo

import (
	"fmt"
	"testing"

	"github.com/cloudreve/Cloudreve/v4/ent"
	"github.com/cloudreve/Cloudreve/v4/inventory/types"
	"github.com/cloudreve/Cloudreve/v4/pkg/hashid"
	"github.com/stretchr/testify/require"
)

// Fylvo: what takes space.

type spaceEnv struct {
	*activityEnv
	root *ent.File
}

func newSpaceEnv(t *testing.T) *spaceEnv {
	e := newActivityEnv(t)
	root, err := e.dep.FileClient().Root(e.ctx, e.owner)
	require.NoError(t, err)
	// The ids of the accounts are the same in each test.
	spaceMu.Lock()
	defer spaceMu.Unlock()
	clear(spaceSlots)
	t.Cleanup(func() {
		spaceReaderMu.Lock()
		defer spaceReaderMu.Unlock()
		if reader := spaceReaders[e.client]; reader != nil {
			require.NoError(t, reader.Close())
		}
		delete(spaceReaders, e.client)
	})
	return &spaceEnv{e, root}
}

func (e *spaceEnv) folder(parent *ent.File, name string) *ent.File {
	return e.client.File.Create().SetName(name).SetType(int(types.FileTypeFolder)).SetOwnerID(parent.OwnerID).
		SetParent(parent).SaveX(e.ctx)
}

func (e *spaceEnv) entity(f *ent.File, size int64, typ types.EntityType) *ent.Entity {
	return e.client.Entity.Create().SetType(int(typ)).SetSource("x").SetSize(size).SetStoragePolicyID(1).
		AddFile(f).SaveX(e.ctx)
}

// file adds a file with versions of the given sizes, the last one the current.
func (e *spaceEnv) file(parent *ent.File, name string, sizes ...int64) *ent.File {
	f := e.client.File.Create().SetName(name).SetType(int(types.FileTypeFile)).SetOwnerID(parent.OwnerID).
		SetParent(parent).SaveX(e.ctx)
	for _, size := range sizes {
		f = f.Update().SetPrimaryEntity(e.entity(f, size, types.EntityTypeVersion).ID).SetSize(size).SaveX(e.ctx)
	}
	return f
}

func (e *spaceEnv) id(f *ent.File) string {
	return hashid.EncodeFileID(e.hasher, f.ID)
}

// get counts anew, after the used capacity was counted the way the server always does.
func (e *spaceEnv) get() *SpaceResponse {
	_, err := e.dep.UserClient().CalculateStorage(e.ctx, e.owner.ID)
	require.NoError(e.t, err)
	res, err := (&SpaceService{Refresh: true}).Get(e.as(e.owner))
	for err == nil && res.Counting {
		res, err = (&SpaceService{}).Get(e.as(e.owner))
	}
	require.NoError(e.t, err)
	return res
}

func (e *spaceEnv) requireParts(res *SpaceResponse, want map[string]SpacePart) {
	e.t.Helper()
	var sum int64
	got := map[string]SpacePart{}
	for _, p := range res.Parts {
		sum += p.Size
		if p.Size != 0 || p.Files != 0 {
			got[p.Kind] = p
		}
	}
	for kind, p := range want {
		p.Kind = kind
		want[kind] = p
	}
	require.Equal(e.t, want, got)
	require.Equal(e.t, res.Used, sum, "the parts add up to the used capacity")
}

func (e *spaceEnv) names(items []SpaceItem) []string {
	names := []string{}
	for _, item := range items {
		names = append(names, fmt.Sprintf("%s %d", item.Path, item.Size))
	}
	return names
}

func TestSpaceOlderVersions(t *testing.T) {
	e := newSpaceEnv(t)
	e.file(e.root, "plain.txt", 5)
	e.file(e.root, "versions.txt", 10, 20, 40)
	// What has no current version keeps everything it has.
	e.file(e.root, "lost.txt", 70).Update().ClearPrimaryEntity().ExecX(e.ctx)

	res := e.get()
	require.Equal(t, []string{"cloudreve://my/versions.txt 30"}, e.names(res.Versions))
	require.Equal(t, 2, res.Versions[0].Count)
	e.requireParts(res, map[string]SpacePart{"document": {Size: 115, Files: 4}, "versions": {Size: 30, Files: 1}})
}

// An account sees nothing of others, also not of the folders they shared with it.
func TestSpaceOnlyOwn(t *testing.T) {
	e := newSpaceEnv(t)
	e.file(e.folder(e.root, "Secret"), "a.txt", 5, 6)
	res, err := (&SpaceService{Refresh: true}).Get(e.as(e.member))
	require.NoError(t, err)
	require.Empty(t, append(append(res.Folders, res.Files...), res.Versions...))
}
