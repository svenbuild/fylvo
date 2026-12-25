package manager

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/cloudreve/Cloudreve/v4/ent/task"
	"github.com/cloudreve/Cloudreve/v4/inventory"
	"github.com/cloudreve/Cloudreve/v4/inventory/types"
	"github.com/cloudreve/Cloudreve/v4/pkg/queue"
	"github.com/cloudreve/Cloudreve/v4/pkg/util"
	"github.com/gofrs/uuid"
	"github.com/stretchr/testify/require"
)

// The check for uploads to S3 or OneDrive that never ended, a day later and after a restart of the
// server: the content of a complete upload stays, whatever the state of the task is by then.
func TestSentinelLeavesCompleteUploads(t *testing.T) {
	e := newStaleEnv(t)
	ctx := context.WithValue(e.ctx, inventory.UserCtx{}, e.owner)
	for name, complete := range map[string]bool{"complete.bin": true, "abandoned.bin": false} {
		u := e.beginFor(e.owner, e.uri("cloudreve://my/Shared/"+name), 7, nil, time.Hour)
		entity, err := u.f.GetEntity(ctx, u.session.EntityID)
		require.NoError(t, err)
		content := util.RelativePath(entity.Source())
		require.NoError(t, os.MkdirAll(filepath.Dir(content), 0o700))
		require.NoError(t, os.WriteFile(content, []byte("content"), 0o600))
		defer os.Remove(content)

		created, err := newUploadSentinelCheckTask(ctx, u.session)
		require.NoError(t, err)
		stored, err := e.client.Task.Create().SetType(queue.UploadSentinelCheckTaskType).SetStatus(task.StatusSuspending).
			SetPublicState(&types.TaskPublicState{}).SetPrivateState(created.State()).SetUserID(e.owner.ID).
			SetCorrelationID(uuid.Must(uuid.NewV4())).Save(ctx)
		require.NoError(t, err)
		if complete {
			e.finish(u)
			require.NoError(t, e.dep.TaskClient().SetCompleteByID(ctx, stored.ID))
		}

		// As the queue does it: the state is written first.
		require.NoError(t, e.client.Task.UpdateOneID(stored.ID).SetStatus(task.StatusProcessing).Exec(ctx))
		status, err := NewUploadSentinelCheckTaskFromModel(stored).Do(ctx)
		require.NoError(t, err)
		require.Equal(t, task.StatusCompleted, status)
		if complete {
			require.FileExists(t, content)
		} else {
			require.NoFileExists(t, content)
		}
	}
}

// Without a restart in between, the queue runs the very task that was made with the upload.
func TestQueuedSentinelChecksItsUpload(t *testing.T) {
	e := newStaleEnv(t)
	ctx := context.WithValue(e.ctx, inventory.UserCtx{}, e.owner)
	u := e.beginFor(e.owner, e.uri("cloudreve://my/Shared/abandoned.bin"), 7, nil, time.Hour)
	entity, err := u.f.GetEntity(ctx, u.session.EntityID)
	require.NoError(t, err)
	content := util.RelativePath(entity.Source())
	require.NoError(t, os.MkdirAll(filepath.Dir(content), 0o700))
	require.NoError(t, os.WriteFile(content, []byte("content"), 0o600))
	defer os.Remove(content)

	created, err := newUploadSentinelCheckTask(ctx, u.session)
	require.NoError(t, err)
	created.Task, err = e.client.Task.Create().SetType(created.Type()).SetStatus(task.StatusProcessing).
		SetPublicState(created.Task.PublicState).SetPrivateState(created.State()).SetUserID(e.owner.ID).
		SetCorrelationID(created.CorrelationID()).Save(ctx)
	require.NoError(t, err)

	status, err := created.Do(ctx)
	require.NoError(t, err)
	require.Equal(t, task.StatusCompleted, status)
	require.NoFileExists(t, content)
}
