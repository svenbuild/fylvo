package queue

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cloudreve/Cloudreve/v4/ent"
	"github.com/cloudreve/Cloudreve/v4/ent/task"
	"github.com/cloudreve/Cloudreve/v4/inventory/types"
	"github.com/cloudreve/Cloudreve/v4/pkg/logging"
	"github.com/stretchr/testify/require"
)

type resumeDep struct{}

func (resumeDep) ForkWithLogger(ctx context.Context, _ logging.Logger) context.Context { return ctx }

// asking is a task that looks for something once a second, like a remote download.
type asking struct {
	*InMemoryTask
	runs atomic.Int32
	last int32
	done chan struct{}
}

func (a *asking) Do(context.Context) (task.Status, error) {
	if a.runs.Add(1) == a.last {
		close(a.done)
		return task.StatusCompleted, nil
	}
	a.ResumeAfter(time.Second)
	return task.StatusSuspending, nil
}

func inMemory(resume int64) *InMemoryTask {
	return &InMemoryTask{DBTask: &DBTask{Task: &ent.Task{PublicState: &types.TaskPublicState{ResumeTime: resume}}}}
}

// A task that waits goes on when it said so: not at once in a circle, and not only when the queue
// looks the next time.
func TestSuspendedTaskGoesOnInTime(t *testing.T) {
	q := New(logging.NewConsoleLogger(logging.LevelError), nil, nil, resumeDep{}, WithWorkerCount(2), WithName("resume-test"),
		WithMaxTaskExecution(time.Minute), WithTaskPullInterval(time.Hour))
	q.Start()
	defer q.Shutdown()

	a := &asking{InMemoryTask: inMemory(0), last: 4, done: make(chan struct{})}
	start := time.Now()
	require.NoError(t, q.QueueTask(context.Background(), a))
	select {
	case <-a.done:
	case <-time.After(20 * time.Second):
		t.Fatalf("ran %d times only", a.runs.Load())
	}
	// Times are whole seconds: three pauses of up to one second each.
	require.Greater(t, time.Since(start), 1900*time.Millisecond)
	require.Less(t, time.Since(start), 5*time.Second)
}

func TestSchedulerPassesOverWaitingTasks(t *testing.T) {
	s := NewFifoScheduler(0, logging.NewConsoleLogger(logging.LevelError))
	_, err := s.Request()
	require.ErrorIs(t, err, ErrNoTaskInQueue)
	require.Zero(t, s.Next())

	now := time.Now().Unix()
	waiting := func(resume int64) Task { return &asking{InMemoryTask: inMemory(resume)} }
	first, second, later, muchLater := waiting(0), waiting(now), waiting(now+1000), waiting(now+5000)
	for _, task := range []Task{first, later, second, muchLater} {
		require.NoError(t, s.Queue(task))
	}
	// Of those that are due, the one that came last, as before.
	for _, want := range []Task{second, first} {
		got, err := s.Request()
		require.NoError(t, err)
		require.Same(t, want, got)
	}
	_, err = s.Request()
	require.ErrorIs(t, err, ErrNoTaskInQueue)
	require.Equal(t, now+1000, s.Next())
	require.NoError(t, s.Queue(first))
	got, err := s.Request()
	require.NoError(t, err)
	require.Same(t, first, got)
}
