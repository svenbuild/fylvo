package eventhub

import (
	"context"
	"errors"
	"fmt"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cloudreve/Cloudreve/v4/ent"
	"github.com/cloudreve/Cloudreve/v4/inventory"
	"github.com/cloudreve/Cloudreve/v4/pkg/logging"
	"github.com/cloudreve/Cloudreve/v4/pkg/setting"
	"github.com/gofrs/uuid"
	"github.com/stretchr/testify/require"
)

const testClient = "6a1c2b1e-7f63-4b92-9d3e-0f5d4c3b2a10"

type memoryEvents struct {
	inventory.FsEventClient
	stored []*ent.FsEvent
	full   atomic.Bool
}

func (m *memoryEvents) Create(_ context.Context, _ int, _ uuid.UUID, events ...string) error {
	if m.full.Load() {
		return errors.New("no space")
	}
	for _, event := range events {
		m.stored = append(m.stored, &ent.FsEvent{Event: event})
	}
	return nil
}

func (m *memoryEvents) DeleteBySubscriber(context.Context, uuid.UUID) error {
	m.stored = nil
	return nil
}

func (m *memoryEvents) DeleteAll(context.Context) error { return nil }

func (m *memoryEvents) TakeBySubscriber(context.Context, uuid.UUID, int) ([]*ent.FsEvent, error) {
	stored := m.stored
	m.stored = nil
	return stored, nil
}

type oneUser struct{ inventory.UserClient }

func (oneUser) GetLoginUserByID(context.Context, int) (*ent.User, error) {
	return &ent.User{ID: 1}, nil
}

type testSettings struct{ setting.Provider }

func (testSettings) EventHubMaxOfflineDuration(context.Context) time.Duration { return time.Hour }
func (testSettings) EventHubDebounceDelay(context.Context) time.Duration {
	return 5 * time.Millisecond
}

type hubTest struct {
	*testing.T
	ctx   context.Context
	hub   EventHub
	db    *memoryEvents
	count int
}

func newHubTest(t *testing.T) *hubTest {
	ctx := context.WithValue(context.Background(), logging.LoggerCtx{}, logging.NewConsoleLogger(logging.LevelError))
	ctx = context.WithValue(ctx, inventory.UserCtx{}, &ent.User{ID: 1})
	db := &memoryEvents{}
	hub := NewEventHub(oneUser{}, db, testSettings{})
	t.Cleanup(hub.Close)
	return &hubTest{T: t, ctx: ctx, hub: hub, db: db}
}

func (h *hubTest) subscribe() (*Stream, bool) {
	stream, resumed, err := h.hub.Subscribe(h.ctx, 1, testClient)
	require.NoError(h, err)
	return stream, resumed
}

func (h *hubTest) publish() {
	h.count++
	for _, sub := range h.hub.GetSubscribers(h.ctx, 1) {
		sub.Publish(Event{Type: EventTypeCreate, FileID: fmt.Sprint(h.count)})
	}
}

// receive returns the IDs of the files in the next events until nothing comes anymore.
func (h *hubTest) receive(stream *Stream) (ids []string) {
	for {
		select {
		case events, ok := <-stream.Events:
			if !ok {
				return ids
			}
			for _, event := range events {
				ids = append(ids, event.FileID)
			}
		case <-time.After(100 * time.Millisecond):
			return ids
		}
	}
}

func (h *hubTest) ended(stream *Stream) bool {
	select {
	case _, ok := <-stream.Events:
		return !ok
	default:
		return false
	}
}

func (h *hubTest) sub() *subscriber {
	return h.hub.(*eventHub).topics[1][testClient]
}

func (h *hubTest) leave(stream *Stream) {
	h.hub.Unsubscribe(h.ctx, 1, testClient, stream)
}

func wait() { time.Sleep(50 * time.Millisecond) }

func TestEveryStreamGetsEveryEvent(t *testing.T) {
	h := newHubTest(t)
	first, _ := h.subscribe()
	second, _ := h.subscribe()
	h.publish()
	require.Equal(t, []string{"1"}, h.receive(first))
	require.Equal(t, []string{"1"}, h.receive(second))

	h.leave(first)
	h.publish()
	require.Equal(t, []string{"2"}, h.receive(second))
	h.leave(first) // again, like a handler whose stream was ended
	require.True(t, h.sub().Online())

	// Only without any stream for the time they are away.
	require.Empty(t, h.db.stored)
	h.leave(second)
	h.publish()
	wait()
	third, resumed := h.subscribe()
	require.True(t, resumed)
	require.Equal(t, []string{"3"}, h.receive(third))
}

func TestDeadStreamDoesNotDisturbTheOthers(t *testing.T) {
	h := newHubTest(t)
	dead, _ := h.subscribe()
	live, _ := h.subscribe()
	for i := 1; i <= bufSize+1; i++ {
		h.publish()
		require.Equal(t, []string{fmt.Sprint(i)}, h.receive(live))
	}
	require.Empty(t, h.receive(dead), "nothing is kept for it, it ends at once")
	require.True(t, h.ended(dead))
	require.False(t, h.ended(live))
}

func TestCopiedIDGetsEverything(t *testing.T) {
	h := newHubTest(t)
	a, _ := h.subscribe()
	b, resumed := h.subscribe()
	require.False(t, resumed)
	for range 3 {
		h.publish()
		require.Equal(t, h.receive(a), h.receive(b))
	}
	require.False(t, h.ended(a))
	require.False(t, h.ended(b))
}

// The answers are all an older app knows.
func TestTwoLossesInAShortTime(t *testing.T) {
	h := newHubTest(t)
	first, _ := h.subscribe()
	second, resumed := h.subscribe()
	require.False(t, resumed)
	third, resumed := h.subscribe()
	require.False(t, resumed)
	for _, stream := range []*Stream{first, second, third} {
		require.False(t, h.ended(stream))
		h.leave(stream)
	}
	_, resumed = h.subscribe()
	require.True(t, resumed)
}

func TestLossesAreTold(t *testing.T) {
	for name, lose := range map[string]func(h *hubTest, stream *Stream){
		"not written": func(h *hubTest, stream *Stream) {
			stream.Lost = true
			h.leave(stream)
		},
		"not taken": func(h *hubTest, stream *Stream) {
			h.publish()
			wait()
			h.leave(stream)
		},
		"full": func(h *hubTest, stream *Stream) {
			for i := 0; i <= bufSize; i++ {
				h.publish()
				wait()
			}
			h.receive(stream)
			require.True(h, h.ended(stream))
			h.leave(stream)
		},
		"not stored": func(h *hubTest, stream *Stream) {
			h.leave(stream)
			h.db.full.Store(true)
			h.publish()
			wait()
			h.db.full.Store(false)
		},
	} {
		t.Run(name, func(t *testing.T) {
			h := newHubTest(t)
			stream, _ := h.subscribe()
			lose(h, stream)
			stream, resumed := h.subscribe()
			require.False(t, resumed)
			h.leave(stream)
			_, resumed = h.subscribe()
			require.True(t, resumed)
		})
	}
}

func TestAnEndedStreamOfAShareLeavesNothingBehind(t *testing.T) {
	h := newHubTest(t)
	a, _ := h.subscribe()
	b, _ := h.subscribe()
	h.hub.Remove(h.ctx, 1, testClient, a)
	require.True(t, h.sub().Online())
	h.hub.Remove(h.ctx, 1, testClient, b)
	require.Empty(t, h.hub.GetSubscribers(h.ctx, 1))
}
