package manager

import (
	"context"
	"testing"
	"time"

	"github.com/cloudreve/Cloudreve/v4/application/dependency"
	"github.com/cloudreve/Cloudreve/v4/ent/task"
	"github.com/cloudreve/Cloudreve/v4/inventory"
	"github.com/cloudreve/Cloudreve/v4/pkg/filemanager/fs"
	"github.com/cloudreve/Cloudreve/v4/pkg/filemanager/fs/dbfs"
	"github.com/cloudreve/Cloudreve/v4/pkg/queue"
	"github.com/cloudreve/Cloudreve/v4/pkg/serializer"
	"github.com/stretchr/testify/require"
)

// What a batch deleted is cleaned up also when one of its files was refused.
func TestPartlyRefusedDeletionIsCleanedUp(t *testing.T) {
	e := newStaleEnv(t)
	uris := []*fs.URI{e.uri("cloudreve://my/a.txt"), e.uri("cloudreve://my/b.txt")}
	for _, uri := range uris {
		e.finish(e.beginFor(e.owner, uri, 10, nil, time.Hour))
	}
	a, err := e.fs(e.owner).Get(e.ctx, uris[0])
	require.NoError(t, err)
	ids := dbfs.ExpectedIDs{}
	ids.Expect(uris[1], a.ID())

	ctx := context.WithValue(e.ctx, inventory.UserCtx{}, e.owner)
	ctx = context.WithValue(ctx, dependency.DepCtx{}, e.dep)
	err = NewFileManager(e.dep, e.owner).Delete(dbfs.WithExpectedIDs(ctx, ids), uris, fs.WithSkipSoftDelete(true))
	var refused *serializer.AggregateError
	require.ErrorAs(t, err, &refused)
	require.Len(t, refused.Raw(), 1)
	_, err = e.fs(e.owner).Get(e.ctx, uris[1])
	require.NoError(t, err)
	n, err := e.client.Task.Query().Where(task.Type(queue.ExplicitEntityRecycleTaskType)).Count(e.ctx)
	require.NoError(t, err)
	require.Equal(t, 1, n)
}
