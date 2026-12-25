package inventory

import (
	"context"
	"testing"
	"time"

	"github.com/cloudreve/Cloudreve/v4/ent"
	"github.com/cloudreve/Cloudreve/v4/ent/entity"
	"github.com/cloudreve/Cloudreve/v4/ent/user"
	"github.com/cloudreve/Cloudreve/v4/inventory/types"
	"github.com/cloudreve/Cloudreve/v4/pkg/boolset"
	"github.com/stretchr/testify/require"
)

// An upload reserves its size first, so nothing is left to apply: that must not cost a commit.
func TestApplyStorageDiffWritesNothingForZero(t *testing.T) {
	ctx := context.Background()
	client := openTestDB(t)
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

// recountAt starts a recount of the used storage at a bad moment: when the files are changed and their size is not
// taken off yet.
type recountAt struct {
	UserClient
	recount func()
	done    chan struct{}
}

func (u *recountAt) ApplyStorageDiff(ctx context.Context, diff StorageDiff) error {
	u.done = make(chan struct{})
	go func() {
		defer close(u.done)
		u.recount()
	}()
	select {
	case <-u.done:
	case <-time.After(200 * time.Millisecond):
	}
	return u.UserClient.ApplyStorageDiff(ctx, diff)
}

func TestARecountDuringADeletionIsRight(t *testing.T) {
	ctx := context.Background()
	client := openTestDB(t)
	group := client.Group.Create().SetName("group").SetPermissions(&boolset.BooleanSet{}).SetSettings(&types.GroupSetting{}).SaveX(ctx)
	owner := client.User.Create().SetEmail("a@example.com").SetNick("a").SetGroup(group).SetStorage(1007).SaveX(ctx)
	policy := client.StoragePolicy.Create().SetName("local").SetType(types.PolicyTypeLocal).SetSettings(&types.PolicySetting{}).SaveX(ctx)
	for name, size := range map[string]int64{"stays": 7, "goes": 1000} {
		stored := client.Entity.Create().SetType(int(types.EntityTypeVersion)).SetSource(name).SetSize(size).SetStoragePolicyID(policy.ID).SetCreatedBy(owner.ID).SaveX(ctx)
		client.File.Create().SetName(name).SetType(int(types.FileTypeFile)).SetOwnerID(owner.ID).AddEntities(stored).SaveX(ctx)
	}

	users := NewUserClient(client)
	var recounted error
	at := &recountAt{UserClient: users, recount: func() { _, recounted = users.CalculateStorage(ctx, owner.ID) }}
	_, tx, txCtx, err := WithTx(ctx, users)
	require.NoError(t, err)
	tx.tx.Client().Entity.Update().Where(entity.Source("goes")).SetDeletedAt(time.Now()).ExecX(txCtx)
	tx.AppendStorageDiff(StorageDiff{owner.ID: -1000})
	require.NoError(t, CommitWithStorageDiff(ctx, tx, nil, at))
	<-at.done
	require.NoError(t, recounted)
	require.EqualValues(t, 7, client.User.GetX(ctx, owner.ID).Storage)
}

// An upload that is stored between the count and its result: the recount does not take it back.
func TestARecountKeepsAnUploadInBetween(t *testing.T) {
	ctx := context.Background()
	client := openTestDB(t)
	group := client.Group.Create().SetName("group").SetPermissions(&boolset.BooleanSet{}).SetSettings(&types.GroupSetting{}).SaveX(ctx)
	owner := client.User.Create().SetEmail("a@example.com").SetNick("a").SetGroup(group).SetStorage(5).SaveX(ctx)
	policy := client.StoragePolicy.Create().SetName("local").SetType(types.PolicyTypeLocal).SetSettings(&types.PolicySetting{}).SaveX(ctx)
	upload := func(name string, size int64) {
		stored := client.Entity.Create().SetType(int(types.EntityTypeVersion)).SetSource(name).SetSize(size).SetStoragePolicyID(policy.ID).SetCreatedBy(owner.ID).SaveX(ctx)
		client.File.Create().SetName(name).SetType(int(types.FileTypeFile)).SetOwnerID(owner.ID).AddEntities(stored).SaveX(ctx)
	}
	upload("before", 7)

	writes := 0
	client.User.Use(func(next ent.Mutator) ent.Mutator {
		return ent.MutateFunc(func(ctx context.Context, m ent.Mutation) (ent.Value, error) {
			if writes++; writes == 1 {
				upload("in between", 1000)
				client.User.Update().Where(user.ID(owner.ID)).AddStorage(1000).ExecX(ctx)
			}
			return next.Mutate(ctx, m)
		})
	})
	total, err := NewUserClient(client).CalculateStorage(ctx, owner.ID)
	require.NoError(t, err)
	require.EqualValues(t, 1007, total)
	require.EqualValues(t, 1007, client.User.GetX(ctx, owner.ID).Storage)
}

// A change that hangs: better no new number than a wrong one.
func TestARecountGivesUpWithoutAQuietMoment(t *testing.T) {
	defer func(before time.Duration) { recountPatience = before }(recountPatience)
	recountPatience = 20 * time.Millisecond
	done := BeginStorageChange()
	stored := false
	sum, store := func() (int64, error) { return 7, nil }, func(int64) (bool, error) { stored = true; return true, nil }
	_, err := recountStorage(context.Background(), sum, store)
	require.ErrorIs(t, err, errStorageBusy)
	require.False(t, stored)
	done()
	total, err := recountStorage(context.Background(), sum, store)
	require.NoError(t, err)
	require.EqualValues(t, 7, total)
	require.True(t, stored)
}
