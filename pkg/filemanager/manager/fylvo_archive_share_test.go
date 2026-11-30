package manager

import (
	"context"
	"io"
	"testing"
	"time"

	"github.com/cloudreve/Cloudreve/v4/inventory"
	"github.com/cloudreve/Cloudreve/v4/inventory/types"
	"github.com/cloudreve/Cloudreve/v4/pkg/filemanager/fs"
	"github.com/cloudreve/Cloudreve/v4/pkg/hashid"
	"github.com/stretchr/testify/require"
)

// Visitors of a link may not walk its folders: the ZIP they get is built from the lists.
func TestArchiveOfALinkHoldsSubfolders(t *testing.T) {
	e := newStaleEnv(t)
	for _, name := range []string{"a.txt", "deep/er/b.txt"} {
		e.finish(e.beginFor(e.owner, e.uri("cloudreve://my/Public/sub/"+name), 10, nil, time.Hour))
	}
	folder, err := e.fs(e.owner).Get(e.ctx, e.uri("cloudreve://my/Public"))
	require.NoError(t, err)
	share, err := e.dep.ShareClient().Upsert(e.ctx, &inventory.CreateShareParams{
		OwnerID: e.owner.ID, FileID: folder.ID(), Props: &types.ShareProps{},
	})
	require.NoError(t, err)

	link := fs.NewShareUri(hashid.EncodeShareID(e.dep.HashIDEncoder(), share.ID), "")
	var names []string
	m := NewFileManager(e.dep, e.visitor)
	defer m.Recycle()
	link1 := []*fs.URI{e.uri(link + "/sub")}
	failed, err := m.CreateArchive(e.ctx, link1, io.Discard, fs.WithDryRun(func(name string, _ fs.Entity) { names = append(names, name) }))
	require.NoError(t, err)
	require.Equal(t, 1, failed, "an archive task takes nothing out of a link's folder")
	require.Empty(t, names)

	failed, err = m.CreateArchive(e.ctx, link1, io.Discard, fs.WithArchiveDownload(),
		fs.WithDryRun(func(name string, _ fs.Entity) { names = append(names, name) }))
	require.NoError(t, err)
	require.Zero(t, failed)
	require.ElementsMatch(t, []string{"sub/a.txt", "sub/deep/er/b.txt"}, names)
}

// One ZIP is one download of each link in it, and the last one is given away once.
func TestArchiveDownloadIsCountedPerLink(t *testing.T) {
	e := newStaleEnv(t)
	var uris []*fs.URI
	var ids []int
	for _, name := range []string{"one", "two"} {
		for _, file := range []string{"a.txt", "b.txt"} {
			e.finish(e.beginFor(e.owner, e.uri("cloudreve://my/"+name+"/"+file), 10, nil, time.Hour))
		}
		folder, err := e.fs(e.owner).Get(e.ctx, e.uri("cloudreve://my/"+name))
		require.NoError(t, err)
		share, err := e.dep.ShareClient().Upsert(e.ctx, &inventory.CreateShareParams{
			OwnerID: e.owner.ID, FileID: folder.ID(), Props: &types.ShareProps{}, RemainDownloads: 1,
		})
		require.NoError(t, err)
		ids = append(ids, share.ID)
		link := fs.NewShareUri(hashid.EncodeShareID(e.dep.HashIDEncoder(), share.ID), "")
		uris = append(uris, e.uri(link+"/a.txt"), e.uri(link+"/b.txt"))
	}
	prepare := func() error { return NewFileManager(e.dep, e.visitor).PrepareArchiveDownload(e.ctx, uris) }
	require.NoError(t, prepare())
	for _, id := range ids {
		share, err := e.dep.ShareClient().GetByID(e.ctx, id)
		require.NoError(t, err)
		require.Equal(t, 1, share.Downloads)
		require.Zero(t, *share.RemainDownloads)
		stale := 1
		share.RemainDownloads = &stale
		require.Error(t, e.dep.ShareClient().Downloaded(e.ctx, share), "another request took the last one")
	}
	require.Error(t, prepare())
	_, err := NewFileManager(e.dep, e.visitor).CreateArchive(context.WithValue(e.ctx, inventory.ShareDownloadCounted{}, true),
		uris, io.Discard, fs.WithArchiveDownload(), fs.WithDryRun(func(string, fs.Entity) {}))
	require.NoError(t, err, "the counted download itself still works")
}
