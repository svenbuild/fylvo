package dbfs

import (
	"context"
	"testing"
	"time"

	"github.com/cloudreve/Cloudreve/v4/ent"
	"github.com/cloudreve/Cloudreve/v4/ent/user"
	"github.com/cloudreve/Cloudreve/v4/inventory"
	"github.com/cloudreve/Cloudreve/v4/inventory/types"
	"github.com/cloudreve/Cloudreve/v4/pkg/boolset"
	"github.com/cloudreve/Cloudreve/v4/pkg/filemanager/fs"
	"github.com/cloudreve/Cloudreve/v4/pkg/hashid"
	"github.com/gofrs/uuid"
	"github.com/stretchr/testify/require"
)

// What a share holds and whom it lets in counts at every request.
func TestAShareIsCheckedAtEveryRequest(t *testing.T) {
	const doc, inSub = "/doc.txt", "/sub/deep/inner.txt"
	for name, c := range map[string]struct {
		change func(e *sharedFolderEnv, link *ent.Share, owner fs.FileSystem) error
		gone   []string
	}{
		"a folder is moved out": {func(e *sharedFolderEnv, _ *ent.Share, owner fs.FileSystem) error {
			_, err := owner.MoveOrCopy(e.ctx, []*fs.URI{e.uri("cloudreve://my/Shared/sub")}, e.uri("cloudreve://my/Private"), false)
			return err
		}, []string{inSub}},
		"a file is moved out": {func(e *sharedFolderEnv, _ *ent.Share, owner fs.FileSystem) error {
			_, err := owner.MoveOrCopy(e.ctx, []*fs.URI{e.uri("cloudreve://my/Shared/doc.txt")}, e.uri("cloudreve://my/Private"), false)
			return err
		}, []string{doc}},
		"a folder goes to the trash": {func(e *sharedFolderEnv, _ *ent.Share, owner fs.FileSystem) error {
			return owner.SoftDelete(e.ctx, e.uri("cloudreve://my/Shared/sub"))
		}, []string{inSub}},
		"a folder is renamed": {func(e *sharedFolderEnv, _ *ent.Share, owner fs.FileSystem) error {
			_, _, err := owner.Rename(e.ctx, e.uri("cloudreve://my/Shared/sub/deep"), "other")
			return err
		}, []string{inSub}},
		"the shared folder goes to the trash": {func(e *sharedFolderEnv, _ *ent.Share, owner fs.FileSystem) error {
			return owner.SoftDelete(e.ctx, e.uri("cloudreve://my/Shared"))
		}, []string{"", doc, inSub}},
		"the visitor may no longer open shares": {func(e *sharedFolderEnv, _ *ent.Share, _ fs.FileSystem) error {
			group := e.reload(e.outsider).Edges.Group
			allowed := *group.Permissions
			boolset.Sets(map[types.GroupPermission]bool{types.GroupPermissionShareDownload: false}, &allowed)
			return e.client.Group.UpdateOne(group).SetPermissions(&allowed).Exec(e.ctx)
		}, []string{"", doc, inSub}},
		"the owner is switched off": {func(e *sharedFolderEnv, _ *ent.Share, _ fs.FileSystem) error {
			return e.client.User.UpdateOne(e.owner).SetStatus(user.StatusManualBanned).Exec(e.ctx)
		}, []string{"", doc, inSub}},
		"the link gets a password": {func(e *sharedFolderEnv, link *ent.Share, _ fs.FileSystem) error {
			return e.client.Share.UpdateOne(link).SetPassword("secret").Exec(e.ctx)
		}, []string{"", doc, inSub}},
		"the link runs out": {func(e *sharedFolderEnv, link *ent.Share, _ fs.FileSystem) error {
			return e.client.Share.UpdateOne(link).SetExpires(time.Now().Add(-time.Second)).Exec(e.ctx)
		}, []string{"", doc, inSub}},
		"the link is deleted": {func(e *sharedFolderEnv, link *ent.Share, _ fs.FileSystem) error {
			return e.shareClient.Delete(e.ctx, link.ID)
		}, []string{"", doc, inSub}},
	} {
		t.Run(name, func(t *testing.T) {
			e := newSharedFolderEnv(t)
			owner := e.as(e.owner)
			e.mkdir(owner, "cloudreve://my/Shared/sub/deep")
			e.upload(owner, "cloudreve://my/Shared/sub/deep/inner.txt", 10)
			link, at := e.uploadLink(nil)
			hinted := context.WithValue(e.ctx, ContextHintCtxKey{}, uuid.Must(uuid.NewV4()))
			open := func(path string) error {
				f := e.as(e.outsider)
				defer f.Recycle()
				if path == "" {
					_, err := namesWith(hinted, f, at(path))
					return err
				}
				_, err := f.Get(hinted, at(path), WithRequiredCapabilities(NavigatorCapabilityDownloadFile))
				return err
			}
			for i := 0; i < 2; i++ {
				for _, path := range []string{"", doc, inSub} {
					require.NoError(t, open(path), path)
				}
			}
			require.NoError(t, c.change(e, link, e.as(e.owner)))
			// The deepest first: a look at the folder above would refresh what is known of it.
			for _, path := range []string{inSub, doc, ""} {
				gone := false
				for _, g := range c.gone {
					gone = gone || g == path
				}
				if gone {
					err := open(path)
					require.Error(t, err, path)
					require.Regexp(t, "Shared file does not exist|permission to access share links|Path not exist|[Ii]ncorrect.*password|password.*incorrect", err.Error(), path)
				} else {
					require.NoError(t, open(path), path)
				}
			}
		})
	}
}

// The folder above a shared one, and the folder of a single shared file, go to the trash.
func TestAShareEndsWithTheFolderAboveIt(t *testing.T) {
	e := newSharedFolderEnv(t)
	owner := e.as(e.owner)
	e.mkdir(owner, "cloudreve://my/Outer/Inner")
	e.upload(owner, "cloudreve://my/Outer/Inner/doc.txt", 10)
	hinted := context.WithValue(e.ctx, ContextHintCtxKey{}, uuid.Must(uuid.NewV4()))
	open := map[string]func() error{}
	for _, shared := range []string{"cloudreve://my/Outer/Inner", "cloudreve://my/Outer/Inner/doc.txt"} {
		target, err := owner.Get(e.ctx, e.uri(shared))
		require.NoError(t, err)
		link, err := e.shareClient.Upsert(e.ctx, &inventory.CreateShareParams{OwnerID: e.owner.ID, FileID: target.ID()})
		require.NoError(t, err)
		at := e.uri(fs.NewShareUri(hashid.EncodeShareID(e.hasher, link.ID), "") + "/doc.txt")
		open[shared] = func() error {
			f := e.as(e.outsider)
			defer f.Recycle()
			_, err := f.Get(hinted, at, WithRequiredCapabilities(NavigatorCapabilityDownloadFile))
			return err
		}
		require.NoError(t, open[shared](), shared)
	}
	require.NoError(t, e.as(e.owner).SoftDelete(e.ctx, e.uri("cloudreve://my/Outer")))
	for shared, open := range open {
		require.ErrorContains(t, open(), "Shared file does not exist", shared)
	}
}
