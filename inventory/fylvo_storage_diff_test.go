package inventory

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/cloudreve/Cloudreve/v4/ent"
	"github.com/cloudreve/Cloudreve/v4/ent/enttest"
	"github.com/cloudreve/Cloudreve/v4/inventory/types"
	"github.com/cloudreve/Cloudreve/v4/pkg/boolset"
	"github.com/stretchr/testify/require"
)

// An upload reserves its size first, so nothing is left to apply: that must not cost a commit.
func TestApplyStorageDiffWritesNothingForZero(t *testing.T) {
	ctx := context.Background()
	client := enttest.Open(t, "sqlite3", filepath.Join(t.TempDir(), "fylvo.db"))
	t.Cleanup(func() { _ = client.Close() })
	group := client.Group.Create().SetName("group").SetPermissions(&boolset.BooleanSet{}).SetSettings(&types.GroupSetting{}).SaveX(ctx)
	a := client.User.Create().SetEmail("a@example.com").SetNick("a").SetGroup(group).SetStorage(5).SaveX(ctx)
	b := client.User.Create().SetEmail("b@example.com").SetNick("b").SetGroup(group).SetStorage(5).SaveX(ctx)

	updates := 0
	client.User.Use(func(next ent.Mutator) ent.Mutator {
		return ent.MutateFunc(func(ctx context.Context, m ent.Mutation) (ent.Value, error) {
			updates++
			return next.Mutate(ctx, m)
		})
	})

	users := NewUserClient(client)
	require.NoError(t, users.ApplyStorageDiff(ctx, StorageDiff{a.ID: 0}))
	require.Equal(t, 0, updates)
	require.NoError(t, users.ApplyStorageDiff(ctx, StorageDiff{a.ID: 0, b.ID: -2}))
	require.Equal(t, 1, updates)
	require.EqualValues(t, 5, client.User.GetX(ctx, a.ID).Storage)
	require.EqualValues(t, 3, client.User.GetX(ctx, b.ID).Storage)

	// As an upload does it: the reservation is the only write.
	_, tx, txCtx, err := WithTx(ctx, users)
	require.NoError(t, err)
	require.NoError(t, tx.ReserveStorage(txCtx, users, a.ID, 10, 100))
	tx.AppendStorageDiff(StorageDiff{a.ID: 10})
	require.NoError(t, CommitWithStorageDiff(txCtx, tx, nil, users))
	require.EqualValues(t, 15, client.User.GetX(ctx, a.ID).Storage)
	require.Equal(t, 2, updates)
}
