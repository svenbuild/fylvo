package manager

import (
	"context"
	"io"
	"testing"
	"time"

	"github.com/cloudreve/Cloudreve/v4/inventory"
	"github.com/cloudreve/Cloudreve/v4/inventory/types"
	"github.com/cloudreve/Cloudreve/v4/pkg/filemanager/fs"
	"github.com/cloudreve/Cloudreve/v4/pkg/filemanager/fs/dbfs"
	"github.com/cloudreve/Cloudreve/v4/pkg/hashid"
	"github.com/cloudreve/Cloudreve/v4/pkg/serializer"
	"github.com/stretchr/testify/require"
)

// Visitors of a link may walk its folders for the ZIP they download, and for nothing else.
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

// One ZIP is one download of its link, and the last one is given away once.
func TestArchiveDownloadIsCountedOnce(t *testing.T) {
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
	prepare := func(uris []*fs.URI) error {
		return NewFileManager(e.dep, e.visitor).PrepareArchiveDownload(e.ctx, uris, false)
	}
	require.Error(t, prepare(uris), "files of two links")
	require.NoError(t, prepare(uris[:2]), "nothing was counted by the refused one")
	share, err := e.dep.ShareClient().GetByID(e.ctx, ids[0])
	require.NoError(t, err)
	require.Equal(t, 1, share.Downloads)
	require.Zero(t, *share.RemainDownloads)

	stale := 1
	share.RemainDownloads = &stale
	require.ErrorIs(t, e.dep.ShareClient().Downloaded(e.ctx, share), inventory.ErrShareLinkExpired, "another request took the last one")
	require.Error(t, prepare(uris[:2]))
	_, err = NewFileManager(e.dep, e.visitor).CreateArchive(context.WithValue(e.ctx, inventory.ShareDownloadCounted{}, true),
		uris[:2], io.Discard, fs.WithArchiveDownload(), fs.WithDryRun(func(string, fs.Entity) {}))
	require.NoError(t, err, "the counted download itself still works")
}

// A running upload is no empty file, neither in a download nor in an archive task.
func TestArchiveNoticesRunningUploads(t *testing.T) {
	e := newStaleEnv(t)
	e.beginFor(e.owner, e.uri("cloudreve://my/Busy/running.bin"), 10, nil, time.Hour)
	_, err := e.fs(e.owner).Create(e.ctx, e.uri("cloudreve://my/Busy/empty.txt"), types.FileTypeFile)
	require.NoError(t, err)
	for _, opts := range [][]fs.Option{nil, {fs.WithArchiveDownload()}} {
		failed, err := NewFileManager(e.dep, e.owner).CreateArchive(e.ctx, []*fs.URI{e.uri("cloudreve://my/Busy")}, io.Discard, opts...)
		require.NoError(t, err)
		require.Equal(t, 1, failed)
	}
}

// What the ZIP of the server would leave out is refused before it begins, so the browser packs it.
func TestArchiveDownloadIsRefusedWhenIncomplete(t *testing.T) {
	e := newStaleEnv(t)
	for _, name := range []string{"a.txt", "deep/b.txt"} {
		e.finish(e.beginFor(e.owner, e.uri("cloudreve://my/Full/"+name), 10, nil, time.Hour))
	}
	prepare := func(complete bool) error {
		return NewFileManager(e.dep, e.owner).PrepareArchiveDownload(e.ctx, []*fs.URI{e.uri("cloudreve://my/Full")}, complete)
	}
	require.NoError(t, prepare(true))

	limit := e.owner.Edges.Group.Settings.MaxWalkedFiles
	e.owner.Edges.Group.Settings.MaxWalkedFiles = 2
	require.ErrorIs(t, prepare(false), dbfs.ErrFileCountLimitedReached)
	e.owner.Edges.Group.Settings.MaxWalkedFiles = limit

	_, err := e.fs(e.owner).Create(e.ctx, e.uri("cloudreve://my/Full/deep/link"), types.FileTypeFolder, dbfs.WithSymbolicLink())
	require.NoError(t, err)
	var refused serializer.AppError
	require.ErrorAs(t, prepare(true), &refused)
	require.Equal(t, serializer.CodeArchiveIncomplete, refused.Code)
	require.NoError(t, prepare(false), "other clients get the rest")
}

// Files of one name from several folders all stay in the ZIP.
func TestArchiveKeepsFilesOfOneName(t *testing.T) {
	e := newStaleEnv(t)
	var uris []*fs.URI
	for _, path := range []string{"a/report.pdf", "b/report.pdf", "c/Report.pdf", "a/docs/x", "b/docs/x"} {
		e.finish(e.beginFor(e.owner, e.uri("cloudreve://my/"+path), 10, nil, time.Hour))
	}
	for _, path := range []string{"a/report.pdf", "b/report.pdf", "c/Report.pdf", "a/docs", "b/docs"} {
		uris = append(uris, e.uri("cloudreve://my/"+path))
	}
	var names []string
	_, err := NewFileManager(e.dep, e.owner).CreateArchive(e.ctx, uris, io.Discard,
		fs.WithDryRun(func(name string, _ fs.Entity) { names = append(names, name) }))
	require.NoError(t, err)
	require.Equal(t, []string{"report.pdf", "report (2).pdf", "Report (3).pdf", "docs/x", "docs/x (2)"}, names)
}
