package manager

import (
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
	failed, err := m.CreateArchive(e.ctx, []*fs.URI{e.uri(link + "/sub")}, io.Discard,
		fs.WithDryRun(func(name string, _ fs.Entity) { names = append(names, name) }))
	require.NoError(t, err)
	require.Zero(t, failed)
	require.ElementsMatch(t, []string{"sub/a.txt", "sub/deep/er/b.txt"}, names)
}
