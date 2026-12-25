package inventory

import (
	"context"
	"errors"
	"path/filepath"
	"testing"

	"github.com/cloudreve/Cloudreve/v4/ent"
	"github.com/cloudreve/Cloudreve/v4/ent/enttest"
	"github.com/cloudreve/Cloudreve/v4/ent/file"
	"github.com/cloudreve/Cloudreve/v4/inventory/types"
	"github.com/cloudreve/Cloudreve/v4/pkg/boolset"
	"github.com/stretchr/testify/require"
)

// A change in the admin area that the database refused is not reported as saved.
func TestUpdateReportsAFailedMetadataWrite(t *testing.T) {
	ctx := context.Background()
	client := enttest.Open(t, "sqlite3", filepath.Join(t.TempDir(), "fylvo.db"))
	t.Cleanup(func() { require.NoError(t, client.Close()) })
	g := client.Group.Create().SetName("User").SetPermissions(&boolset.BooleanSet{}).SaveX(ctx)
	u := client.User.Create().SetEmail("a@fylvo.test").SetNick("a").SetGroup(g).SaveX(ctx)
	policy := client.StoragePolicy.Create().SetName("local").SetType("local").SaveX(ctx)
	f := client.File.Create().SetType(int(types.FileTypeFile)).SetName("a.txt").SetOwner(u).SetStoragePolicies(policy).SaveX(ctx)
	client.Metadata.Create().SetFile(f).SetName("tag:a").SetValue("").SaveX(ctx)
	f = client.File.Query().Where(file.ID(f.ID)).WithMetadata().OnlyX(ctx)
	files := &fileClient{client: client, sqlite: true}

	_, err := files.Update(ctx, f)
	require.NoError(t, err)

	refused := errors.New("database is locked")
	client.Metadata.Use(func(next ent.Mutator) ent.Mutator {
		return ent.MutateFunc(func(ctx context.Context, m ent.Mutation) (ent.Value, error) {
			if m.Op().Is(ent.OpUpdateOne) {
				return nil, refused
			}
			return next.Mutate(ctx, m)
		})
	})
	_, err = files.Update(ctx, f)
	require.ErrorIs(t, err, refused)
}
