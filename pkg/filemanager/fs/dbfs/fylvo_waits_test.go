package dbfs

import (
	"context"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cloudreve/Cloudreve/v4/ent"
	"github.com/cloudreve/Cloudreve/v4/ent/entity"
	"github.com/cloudreve/Cloudreve/v4/ent/file"
	"github.com/cloudreve/Cloudreve/v4/inventory"
	"github.com/cloudreve/Cloudreve/v4/pkg/cache"
	"github.com/cloudreve/Cloudreve/v4/pkg/connected/connectedtest"
	"github.com/cloudreve/Cloudreve/v4/pkg/logging"
	"github.com/samber/lo"
	"github.com/stretchr/testify/require"
)

// Fylvo: what decides on a read and then writes must not read beside a transaction that is just being
// stored. These tests have the connections of a server (inventory/fylvo_read_pool.go).

func newServerEnv(t *testing.T) *sharedFolderEnv {
	logger := logging.NewConsoleLogger(logging.LevelError)
	kv := cache.NewMemoStore("", logger)
	return sharedFolderEnvOn(t, connectedtest.Database(t, logger, kv), kv, logger)
}

// beside runs request while the transaction with change is open, and returns its answer after the commit.
func (e *sharedFolderEnv) beside(change func(ctx context.Context, fc inventory.FileClient), request func() error) error {
	reading := make(chan struct{})
	var changed atomic.Bool
	var once sync.Once
	e.client.Intercept(ent.InterceptFunc(func(next ent.Querier) ent.Querier {
		return ent.QuerierFunc(func(ctx context.Context, q ent.Query) (ent.Value, error) {
			if changed.Load() {
				once.Do(func() { close(reading) })
			}
			return next.Query(ctx, q)
		})
	}))
	fc, tx, ctx, err := inventory.WithTx(e.ctx, e.fileClient)
	require.NoError(e.t, err)
	change(ctx, fc)
	changed.Store(true)
	answer := make(chan error, 1)
	go func() { answer <- request() }()
	<-reading
	// It waits here. One that does not gets the time to decide on what it read.
	time.Sleep(100 * time.Millisecond)
	require.NoError(e.t, inventory.Commit(tx))
	return <-answer
}

func TestCopyDuringAPermanentDeletion(t *testing.T) {
	e := newServerEnv(t)
	doc := e.client.File.Query().Where(file.ID(e.id("cloudreve://my/Shared/doc.txt"))).WithEntities().OnlyX(e.ctx)
	var gone []*ent.Entity
	_ = e.beside(func(ctx context.Context, fc inventory.FileClient) {
		var err error
		gone, _, err = fc.Delete(ctx, []*ent.File{doc}, nil)
		require.NoError(t, err)
		require.NotEmpty(t, gone)
	}, func() error {
		return e.moveOrCopy(e.as(e.owner), []string{"cloudreve://my/Shared/doc.txt"}, "cloudreve://my/Private", true)
	})

	// The content is removed from the disk now, so no file may have it.
	ids := lo.Map(gone, func(item *ent.Entity, _ int) int { return item.ID })
	require.Zero(t, e.client.Entity.Query().Where(entity.IDIn(ids...), entity.HasFile()).CountX(e.ctx))
}

func TestUploadWhileTheShareIsDeleted(t *testing.T) {
	e := newServerEnv(t)
	session, err := e.as(e.editor).PrepareUpload(e.ctx, uploadOf(e.shared("/new.txt"), 5))
	require.NoError(t, err)
	err = e.beside(func(ctx context.Context, _ inventory.FileClient) {
		shares, _ := inventory.InheritTx(ctx, e.shareClient)
		require.NoError(t, shares.Delete(ctx, e.share.ID))
	}, func() error {
		_, err := e.as(e.editor).CompleteUpload(e.ctx, session)
		return err
	})
	require.Error(t, err)
	require.NotNil(t, e.client.Entity.GetX(e.ctx, session.EntityID).UploadSessionID, "the upload is not finished")
}

func TestCopyAgainstTheQuota(t *testing.T) {
	e := newServerEnv(t)
	const quota = 35 // 20 are stored
	e.client.Group.UpdateOneID(e.owner.GroupUsers).SetMaxStorage(quota).ExecX(e.ctx)
	require.EqualValues(t, 20, e.reload(e.owner).Storage)
	err := e.beside(func(ctx context.Context, _ inventory.FileClient) {
		users, _ := inventory.InheritTx(ctx, e.userClient)
		require.NoError(t, users.ReserveStorage(ctx, e.owner.ID, 10, quota))
	}, func() error {
		return e.moveOrCopy(e.as(e.owner), []string{"cloudreve://my/Shared/doc.txt"}, "cloudreve://my/Private", true)
	})
	require.Error(t, err)
	require.LessOrEqual(t, e.reload(e.owner).Storage, int64(quota))
}

// The first two requests of a new account come together: a listing that only reads must not make a second
// root folder beside the one that is being stored.
func TestOneRootFolderForANewAccount(t *testing.T) {
	e := newServerEnv(t)
	fresh := e.newUser("fresh")
	err := e.beside(func(ctx context.Context, fc inventory.FileClient) {
		_, err := fc.CreateFolder(ctx, nil, &inventory.CreateFolderParameters{Owner: fresh.ID, Name: inventory.RootFolderName})
		require.NoError(t, err)
	}, func() error {
		_, _, err := NewDatabaseFS(fresh, e.fileClient, e.shareClient, e.logger, e.locks, e.settings, e.policies,
			e.hasher, e.userClient, e.kv, e.kv, nil, e.events).List(inventory.WithReaders(e.ctx), e.uri("cloudreve://my"))
		return err
	})
	require.NoError(t, err)
	require.Equal(t, 1, e.client.User.GetX(e.ctx, fresh.ID).QueryFiles().CountX(e.ctx))

	// Alone, the listing makes it.
	other := e.newUser("other")
	_, _, err = e.as(other).List(inventory.WithReaders(e.ctx), e.uri("cloudreve://my"))
	require.NoError(t, err)
	require.Equal(t, 1, e.client.User.GetX(e.ctx, other.ID).QueryFiles().CountX(e.ctx))
}
