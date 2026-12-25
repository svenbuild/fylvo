package explorer

import (
	"context"
	"net/http/httptest"
	"testing"

	"github.com/cloudreve/Cloudreve/v4/application/dependency"
	"github.com/cloudreve/Cloudreve/v4/ent"
	"github.com/cloudreve/Cloudreve/v4/ent/task"
	"github.com/cloudreve/Cloudreve/v4/inventory"
	"github.com/cloudreve/Cloudreve/v4/pkg/boolset"
	"github.com/cloudreve/Cloudreve/v4/pkg/queue"
	"github.com/cloudreve/Cloudreve/v4/pkg/util"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

type serverTask struct{ *queue.DBTask }

func (serverTask) Do(context.Context) (task.Status, error) { return task.StatusCompleted, nil }

// A task of the server itself (clean-up at night) has no owner. For other accounts it does not exist.
func TestTasksWithoutAnOwner(t *testing.T) {
	c, engine := gin.CreateTestContext(httptest.NewRecorder())
	engine.ContextWithFallback = true
	c.Request = httptest.NewRequest("GET", "/", nil)
	dep := dependency.NewDependency()
	dep.TaskRegistry().Set(1, serverTask{&queue.DBTask{Task: &ent.Task{ID: 1}}})
	util.WithValue(c, dependency.DepCtx{}, dep)
	util.WithValue(c, inventory.UserCtx{}, &ent.User{ID: 5, Edges: ent.UserEdges{Group: &ent.Group{Permissions: &boolset.BooleanSet{}}}})

	require.NotPanics(t, func() {
		progress, err := TaskPhaseProgress(c, 1)
		require.NoError(t, err)
		require.Empty(t, progress)
		require.Error(t, CancelDownloadTask(c, 1))
		require.Error(t, (&SetDownloadFilesService{}).SetDownloadFiles(c, 1))
	})
}
