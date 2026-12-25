package manager

import (
	"context"
	"testing"

	"github.com/cloudreve/Cloudreve/v4/ent/entity"
	"github.com/cloudreve/Cloudreve/v4/inventory"
	"github.com/cloudreve/Cloudreve/v4/pkg/filemanager/fs"
	"github.com/cloudreve/Cloudreve/v4/pkg/filemanager/fs/dbfs"
	"github.com/stretchr/testify/require"
)

// Fylvo: what is stored with a policy of a removed type stays known, whoever cleans up.
func TestEntitiesOfARemovedPolicyTypeAreKept(t *testing.T) {
	changes := map[string]func(e *staleEnv){
		"removed type": func(e *staleEnv) { e.client.StoragePolicy.UpdateOneID(1).SetType("oss").ExecX(e.ctx) },
	}
	for name, change := range changes {
		t.Run(name, func(t *testing.T) { testEntitiesAreKept(t, change) })
	}
}

func testEntitiesAreKept(t *testing.T, change func(e *staleEnv)) {
	e := newStaleEnv(t)
	target := e.uri("cloudreve://my/Shared/doc.txt")
	file, err := e.fs(e.owner).Get(e.ctx, target, dbfs.WithFileEntities())
	require.NoError(t, err)
	id := file.PrimaryEntity().ID()

	change(e)
	require.NoError(t, e.kv.DeleteAll())

	owner := e.reload(e.owner)
	ctx := context.WithValue(e.ctx, inventory.UserCtx{}, owner)
	m := NewFileManager(e.dep, owner).(*manager)
	require.NoError(t, m.Delete(ctx, []*fs.URI{target}, fs.WithSkipSoftDelete(true)))
	for _, force := range []bool{false, true} {
		require.Error(t, m.RecycleEntities(ctx, force))
		require.Error(t, m.RecycleEntities(ctx, force, id))
		require.Equal(t, 1, e.client.Entity.Query().Where(entity.ID(id)).CountX(e.ctx))
	}
}

// A clean-up task that could not delete anything reports why.
func TestFailedRecycleTasksKeepTheirError(t *testing.T) {
	e := newStaleEnv(t)
	target := e.uri("cloudreve://my/Shared/doc.txt")
	file, err := e.fs(e.owner).Get(e.ctx, target, dbfs.WithFileEntities())
	require.NoError(t, err)
	e.client.StoragePolicy.UpdateOneID(1).SetType("oss").ExecX(e.ctx)
	require.NoError(t, e.kv.DeleteAll())
	owner := e.reload(e.owner)
	ctx := context.WithValue(e.ctx, inventory.UserCtx{}, owner)
	require.NoError(t, NewFileManager(e.dep, owner).(*manager).Delete(ctx, []*fs.URI{target}, fs.WithSkipSoftDelete(true)))

	named, err := newExplicitEntityRecycleTask(ctx, []int{file.PrimaryEntity().ID()})
	require.NoError(t, err)
	_, err = named.Do(ctx)
	require.Error(t, err)

	all, err := NewEntityRecycleRoutineTask(ctx)
	require.NoError(t, err)
	_, err = all.Do(ctx)
	require.Error(t, err)
}
