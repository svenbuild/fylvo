package eventhub

import (
	"context"
	"errors"
	"fmt"
	"sync/atomic"
	"testing"
	"testing/synctest"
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
	writes int
	full   atomic.Bool
}

func (m *memoryEvents) Create(_ context.Context, _ int, _ uuid.UUID, events ...string) error {
	if m.full.Load() {
		return errors.New("no space")
	}
	m.writes++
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
	if m.full.Load() {
		return nil, errors.New("no space")
	}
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

func (h *hubTest) sub() *subscriber {
	return h.hub.(*eventHub).topics[1][testClient]
}

func (h *hubTest) leave(stream *Stream) {
	h.hub.Unsubscribe(h.ctx, 1, testClient, stream)
}

// wait lets every batch go out. Only for synctest.
func wait() {
	time.Sleep(50 * time.Millisecond)
	synctest.Wait()
}

func TestLossesAreTold(t *testing.T) {
	for name, lose := range map[string]func(h *hubTest, stream *Stream){
		"not stored": func(h *hubTest, stream *Stream) {
			h.leave(stream)
			h.db.full.Store(true)
			for range offlineBuffer {
				h.publish()
			}
			wait()
			h.db.full.Store(false)
		},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				h := newHubTest(t)
				stream, _ := h.subscribe()
				lose(h, stream)
				stream, resumed := h.subscribe()
				require.False(t, resumed)
				h.leave(stream)
				_, resumed = h.subscribe()
				require.True(t, resumed)
			})
		})
	}
}

// What could not be read stays stored. It comes with a later reconnect, when it is out of date: with
// the old creation of a file its new deletion would be merged away.
func TestStoredEventsThatCouldNotBeReadAreToldTwice(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := newHubTest(t)
		stream, _ := h.subscribe()
		h.leave(stream)
		for range offlineBuffer {
			h.publish()
		}
		wait()
		require.Len(t, h.db.stored, offlineBuffer)
		h.db.full.Store(true)
		stream, resumed := h.subscribe()
		require.False(t, resumed)
		h.db.full.Store(false)
		h.leave(stream)
		h.sub().Publish(Event{Type: EventTypeDelete, FileID: "1"})
		wait()
		stream, resumed = h.subscribe()
		require.False(t, resumed)
		h.leave(stream)
		_, resumed = h.subscribe()
		require.True(t, resumed)
	})
}

// The table knows only the client, not the folder.
func TestTwoFoldersOfOneClientGetTheirOwnEvents(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := newHubTest(t)
		folders := []int{1, 2}
		for _, folder := range folders {
			stream, _, err := h.hub.Subscribe(h.ctx, folder, testClient)
			require.NoError(t, err)
			h.hub.Unsubscribe(h.ctx, folder, testClient, stream)
			for _, sub := range h.hub.GetSubscribers(h.ctx, folder) {
				sub.Publish(Event{Type: EventTypeCreate, FileID: fmt.Sprint(folder)})
			}
		}
		wait()
		for _, folder := range folders {
			stream, resumed, err := h.hub.Subscribe(h.ctx, folder, testClient)
			require.NoError(t, err)
			require.True(t, resumed)
			wait()
			require.Len(t, stream.Events, 1)
			batch := <-stream.Events
			require.Len(t, batch, 1)
			require.Equal(t, fmt.Sprint(folder), batch[0].FileID)
		}
	})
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
