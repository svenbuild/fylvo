package manager

import (
	"context"
	"testing"

	"github.com/cloudreve/Cloudreve/v4/ent/directlink"
	"github.com/cloudreve/Cloudreve/v4/inventory"
	"github.com/cloudreve/Cloudreve/v4/pkg/boolset"
	"github.com/cloudreve/Cloudreve/v4/pkg/filemanager/fs"
	"github.com/cloudreve/Cloudreve/v4/pkg/filemanager/fs/dbfs"
	"github.com/stretchr/testify/require"
)

// Fylvo: direct links are removed. What older versions left in the database (links of a
// file, the two permission bits of a group) changes nothing, and the links go with their file.
func TestOldDirectLinksAreHarmless(t *testing.T) {
	e := newStaleEnv(t)
	target := e.uri("cloudreve://my/Shared/doc.txt")
	file, err := e.fs(e.owner).Get(e.ctx, target)
	require.NoError(t, err)
	e.client.DirectLink.Create().SetFileID(file.ID()).SetName("doc.txt").SetSpeed(0).SetDownloads(3).SaveX(e.ctx)

	group := e.owner.Edges.Group
	permissions := *group.Permissions
	boolset.Set(11, true, &permissions)
	boolset.Set(17, true, &permissions)
	e.client.Group.UpdateOneID(group.ID).SetPermissions(&permissions).ExecX(e.ctx)
	require.NoError(t, e.kv.DeleteAll())
	owner := e.reload(e.owner)

	_, err = e.fs(owner).Get(e.ctx, target, dbfs.WithExtendedInfo())
	require.NoError(t, err)

	ctx := context.WithValue(e.ctx, inventory.UserCtx{}, owner)
	m := NewFileManager(e.dep, owner)
	require.NoError(t, m.Delete(ctx, []*fs.URI{target}, fs.WithSkipSoftDelete(true)))
	require.Zero(t, e.client.DirectLink.Query().Where(directlink.FileID(file.ID())).CountX(e.ctx))
}
