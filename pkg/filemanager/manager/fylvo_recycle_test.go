package manager

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cloudreve/Cloudreve/v4/application/dependency"
	"github.com/cloudreve/Cloudreve/v4/ent"
	"github.com/cloudreve/Cloudreve/v4/ent/entity"
	"github.com/cloudreve/Cloudreve/v4/ent/hook"
	"github.com/cloudreve/Cloudreve/v4/ent/task"
	"github.com/cloudreve/Cloudreve/v4/inventory"
	"github.com/cloudreve/Cloudreve/v4/inventory/types"
	"github.com/cloudreve/Cloudreve/v4/pkg/alerts"
	"github.com/cloudreve/Cloudreve/v4/pkg/filemanager/fs/dbfs"
	"github.com/cloudreve/Cloudreve/v4/pkg/logging"
	"github.com/cloudreve/Cloudreve/v4/pkg/queue"
	"github.com/cloudreve/Cloudreve/v4/pkg/util"
	"github.com/gofrs/uuid"
	"github.com/samber/lo"
	"github.com/stretchr/testify/require"
)

type brokenFileClient struct{ inventory.FileClient }

func (brokenFileClient) HasStaleEntities(context.Context) (bool, error) {
	return false, errors.New("no answer")
}

type brokenFilesDep struct{ dependency.Dep }

func (d brokenFilesDep) FileClient() inventory.FileClient {
	return brokenFileClient{d.Dep.FileClient()}
}

// newRecycleEnv is a server that was just started, with the queue of the clean-up, and the context of a
// cron job.
func newRecycleEnv(t *testing.T) (*staleEnv, context.Context) {
	t.Chdir(t.TempDir())
	util.UseWorkingDir = true
	lastRoutine.Store(nil)
	t.Cleanup(func() {
		util.UseWorkingDir = false
		lastRoutine.Store(nil)
	})
	e := newStaleEnv(t)
	ctx := context.WithValue(e.ctx, inventory.UserCtx{}, e.reload(e.owner))
	ctx = context.WithValue(ctx, logging.CorrelationIDCtx{}, uuid.Must(uuid.NewV4()))

	// The queue starts in the background and takes up what was left before. Only after that a new task
	// is surely not taken twice.
	left := e.client.Task.Create().SetType(queue.EntityRecycleRoutineTaskType).SetPrivateState("{}").
		SetCorrelationID(uuid.Must(uuid.NewV4())).SetPublicState(&types.TaskPublicState{}).SaveX(ctx)
	q := e.dep.EntityRecycleQueue(ctx)
	q.Start()
	t.Cleanup(q.Shutdown)
	require.Eventually(t, func() bool {
		return e.client.Task.GetX(e.ctx, left.ID).Status == task.StatusCompleted
	}, 20*time.Second, 10*time.Millisecond)
	e.client.Task.DeleteOne(left).ExecX(e.ctx)
	return e, ctx
}

// recycle is one turn of the cron job. It returns how the tasks so far ended, the oldest first.
func (e *staleEnv) recycle(ctx context.Context) (ended []task.Status) {
	CronRecycleEntities(ctx)
	require.Eventually(e.t, func() bool {
		ended = nil
		for _, row := range e.client.Task.Query().Where(task.Type(queue.EntityRecycleRoutineTaskType)).Order(ent.Asc(task.FieldID)).AllX(e.ctx) {
			if row.Status != task.StatusCompleted && row.Status != task.StatusError {
				return false
			}
			ended = append(ended, row.Status)
		}
		return lastRoutine.Load().completed.Load() == (ended[len(ended)-1] == task.StatusCompleted)
	}, 20*time.Second, 10*time.Millisecond)
	return ended
}

// The recurring clean-up makes a task only when there is something to do, or when the last one failed.
func TestRecycleRoutineRunsOnlyWhenNeeded(t *testing.T) {
	e, ctx := newRecycleEnv(t)
	run := e.recycle
	const ok, failed = task.StatusCompleted, task.StatusError

	require.Equal(t, []task.Status{ok}, run(ctx), "the first one after a start, how the last one ended is not known")
	require.Equal(t, []task.Status{ok}, run(ctx), "nothing is stale")

	// One stale entity: it is removed, the other stays.
	keep := e.uri("cloudreve://my/Shared/keep.txt")
	e.finish(e.beginFor(e.owner, keep, 5, nil, time.Hour))
	target := e.uri("cloudreve://my/Shared/doc.txt")
	file, err := e.fs(e.owner).Get(e.ctx, target, dbfs.WithFileEntities())
	require.NoError(t, err)
	id, source := file.PrimaryEntity().ID(), file.PrimaryEntity().Source()
	require.NoError(t, os.MkdirAll(filepath.Dir(source), 0700))
	require.NoError(t, os.WriteFile(source, []byte("0123456789"), 0600))
	e.client.Entity.UpdateOneID(id).SetReferenceCount(0).ExecX(e.ctx)
	require.Equal(t, []task.Status{ok, ok}, run(ctx))
	require.False(t, e.client.Entity.Query().Where(entity.ID(id)).ExistX(e.ctx))
	require.NoFileExists(t, source)
	left, err := e.fs(e.owner).Get(e.ctx, keep, dbfs.WithFileEntities())
	require.NoError(t, err)
	require.True(t, e.client.Entity.Query().Where(entity.ID(left.PrimaryEntity().ID())).ExistX(e.ctx))
	require.Equal(t, []task.Status{ok, ok}, run(ctx))

	// The check does not work: as before, a task.
	broken := context.WithValue(ctx, dependency.DepCtx{}, brokenFilesDep{e.dep})
	require.Equal(t, []task.Status{ok, ok, ok}, run(broken))

	// A failed task is followed by another one, also when nothing is stale any more.
	stuck := left.PrimaryEntity().ID()
	e.client.Entity.UpdateOneID(stuck).SetReferenceCount(0).ExecX(e.ctx)
	e.client.StoragePolicy.UpdateOneID(1).SetType("oss").ExecX(e.ctx)
	require.NoError(t, e.kv.DeleteAll())
	require.Equal(t, []task.Status{ok, ok, ok, failed}, run(ctx))
	e.client.Entity.UpdateOneID(stuck).SetReferenceCount(1).ExecX(e.ctx)
	require.Equal(t, []task.Status{ok, ok, ok, failed, ok}, run(ctx))
	require.Equal(t, []task.Status{ok, ok, ok, failed, ok}, run(ctx))
}

// A task whose end could not be stored did not complete: another one follows, with nothing stale.
func TestRecycleRoutineRunsAgainWhenItsEndIsNotStored(t *testing.T) {
	e, ctx := newRecycleEnv(t)
	var refused atomic.Int32
	e.client.Task.Use(func(next ent.Mutator) ent.Mutator {
		return hook.TaskFunc(func(ctx context.Context, m *ent.TaskMutation) (ent.Value, error) {
			if status, _ := m.Status(); status == task.StatusCompleted && refused.CompareAndSwap(0, 1) {
				return nil, errors.New("disk full")
			}
			return next.Mutate(ctx, m)
		})
	})
	CronRecycleEntities(ctx)
	require.Eventually(t, func() bool { return refused.Load() == 1 }, 20*time.Second, 10*time.Millisecond)

	CronRecycleEntities(ctx)
	require.Eventually(t, func() bool {
		return e.client.Task.Query().Where(task.StatusEQ(task.StatusCompleted)).CountX(e.ctx) == 1
	}, 20*time.Second, 10*time.Millisecond)
	require.Equal(t, 2, e.client.Task.Query().CountX(e.ctx))
}

// The alert about failed clean-ups ends when nothing is stale any more, also after a restart.
func TestAlertAboutTheCleanUpEndsWithNothingToDo(t *testing.T) {
	e, ctx := newRecycleEnv(t)
	// waitFor runs the watcher, as after a start, until it says so.
	waitFor := func(open bool) {
		watching, stop := context.WithCancel(ctx)
		done := alerts.Start(watching, e.dep)
		defer func() { stop(); <-done }()
		require.Eventually(t, func() bool {
			return open == lo.ContainsBy(alerts.Active(ctx), func(a alerts.Alert) bool { return a.Kind == alerts.Queue })
		}, 20*time.Second, 10*time.Millisecond)
	}
	for range 10 {
		e.client.Task.Create().SetType(queue.EntityRecycleRoutineTaskType).SetStatus(task.StatusError).
			SetCorrelationID(uuid.Must(uuid.NewV4())).SetPublicState(&types.TaskPublicState{}).ExecX(ctx)
	}
	waitFor(true)
	require.Len(t, e.recycle(ctx), 11)
	waitFor(false)
	require.Len(t, e.recycle(ctx), 11)
}
