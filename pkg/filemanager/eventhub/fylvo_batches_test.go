package eventhub

import (
	"context"
	"fmt"
	"testing"
	"testing/synctest"
	"time"

	"github.com/cloudreve/Cloudreve/v4/ent"
	"github.com/cloudreve/Cloudreve/v4/inventory"
	"github.com/cloudreve/Cloudreve/v4/pkg/logging"
	"github.com/stretchr/testify/require"
)

var testContext = context.WithValue(context.Background(), logging.LoggerCtx{}, logging.NewConsoleLogger(logging.LevelError))

func newTestSubscriber(t *testing.T) (*subscriber, *memoryEvents) {
	ctx := context.WithValue(context.Background(), inventory.UserCtx{}, &ent.User{ID: 1})
	db := &memoryEvents{}
	s, err := newSubscriber(ctx, testClient, oneUser{}, db, time.Hour, time.Second)
	require.NoError(t, err)
	return s, db
}

func TestWhenEventsAreSent(t *testing.T) {
	for name, test := range map[string]struct{ events, sent []int }{
		"one event":                   {[]int{0}, []int{1000}},
		"a pause ends the wait":       {[]int{0, 900, 5000}, []int{1900, 6000}},
		"events that do not stop":     {[]int{0, 800, 1600, 2400, 3200, 4000}, []int{3000, 5000}},
		"a photo every three seconds": {[]int{0, 3000, 6000}, []int{1000, 4000, 7000}},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				s, _ := newTestSubscriber(t)
				stream := s.addStreamLocked()
				start := time.Now()
				go func() {
					for i, at := range test.events {
						time.Sleep(time.Until(start.Add(time.Duration(at) * time.Millisecond)))
						s.Publish(Event{Type: EventTypeCreate, FileID: fmt.Sprint(i)})
					}
					time.Sleep(time.Minute)
					s.close()
				}()
				var sent []int
				count := 0
				for batch := range stream.Events {
					sent = append(sent, int(time.Since(start).Milliseconds()))
					count += len(batch)
				}
				require.Equal(t, test.sent, sent)
				require.Equal(t, len(test.events), count)
			})
		})
	}
}

// A line that takes nothing for a while: the client does not have to start anew for it, only when it
// goes on.
func TestAClientMayPauseForAMinute(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s, _ := newTestSubscriber(t)
		stream := s.addStreamLocked()
		publish := func(count int) {
			for i := range count {
				s.Publish(Event{Type: EventTypeCreate, FileID: fmt.Sprint(i)})
				time.Sleep(1001 * time.Millisecond)
			}
		}
		publish(60)
		require.True(t, s.Online())
		require.Len(t, stream.Events, 60)
		publish(60)
		require.False(t, s.Online())
		_, complete := s.setOnline(testContext)
		require.False(t, complete)
		s.close()
	})
}

func TestNoTimerIsLeftRunning(t *testing.T) {
	for name, end := range map[string]func(s *subscriber, stream *Stream){
		"stop":    func(s *subscriber, _ *Stream) { s.Stop() },
		"offline": func(s *subscriber, stream *Stream) { s.setOffline(stream) },
		"close":   func(s *subscriber, _ *Stream) { s.close() },
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				s, _ := newTestSubscriber(t)
				stream := s.addStreamLocked()
				s.Publish(Event{Type: EventTypeCreate, FileID: "1"})
				timer := s.timer
				end(s, stream)
				require.Nil(t, s.timer)
				require.False(t, timer.Stop())
				if name == "offline" {
					require.Len(t, s.buffer, 1)
				} else {
					require.Empty(t, s.buffer)
				}
			})
		})
	}
}

func received(stream *Stream) (ids []string) {
	for batch := range stream.Events {
		for _, event := range batch {
			ids = append(ids, event.FileID)
		}
	}
	return ids
}

func TestEventsOfAnOfflineClientComeOnceAndInOrder(t *testing.T) {
	for count, writes := range map[int]int{offlineBuffer - 1: 0, 250: 2} {
		t.Run(fmt.Sprint(count), func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				s, db := newTestSubscriber(t)
				s.setOffline(s.addStreamLocked())
				var want []string
				for i := range count {
					want = append(want, fmt.Sprint(i))
					s.Publish(Event{Type: EventTypeCreate, FileID: fmt.Sprint(i)})
					time.Sleep(900 * time.Millisecond)
				}
				time.Sleep(time.Minute)
				require.Equal(t, writes, db.writes)
				require.NotEmpty(t, s.Buffer())
				require.Len(t, db.stored, count-len(s.Buffer()))
				stream, complete := s.setOnline(testContext)
				require.True(t, complete)
				time.Sleep(time.Minute)
				s.close()
				require.Equal(t, want, received(stream))
			})
		})
	}
}

func TestALineThatBreaksAgainAtOnceLosesNothing(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s, db := newTestSubscriber(t)
		s.setOffline(s.addStreamLocked())
		s.Publish(Event{Type: EventTypeCreate, FileID: "1"})
		time.Sleep(time.Minute)
		stream, complete := s.setOnline(testContext)
		require.True(t, complete)
		s.Publish(Event{Type: EventTypeCreate, FileID: "2"})
		time.Sleep(500 * time.Millisecond)
		s.setOffline(stream)
		require.Empty(t, received(stream))
		s.Publish(Event{Type: EventTypeCreate, FileID: "3"})
		time.Sleep(time.Minute)
		stream, complete = s.setOnline(testContext)
		require.True(t, complete)
		time.Sleep(time.Minute)
		s.close()
		require.Equal(t, []string{"1", "2", "3"}, received(stream))
		require.Zero(t, db.writes)
	})
}

func TestABatchThatDidNotArriveIsTold(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s, _ := newTestSubscriber(t)
		s.setOffline(s.addStreamLocked())
		s.Publish(Event{Type: EventTypeCreate, FileID: "1"})
		stream, complete := s.setOnline(testContext)
		require.True(t, complete)
		time.Sleep(time.Minute)
		require.Len(t, <-stream.Events, 1)
		stream.Lost = true
		s.setOffline(stream)
		_, complete = s.setOnline(testContext)
		require.False(t, complete)
		s.close()
	})
}

// A timer can end while an event is added: it sends the event, and the new timer does not go on.
func TestATimerThatEndsMeanwhileLeavesNoOther(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s, _ := newTestSubscriber(t)
		stream := s.addStreamLocked()
		s.Publish(Event{Type: EventTypeCreate, FileID: "1"})
		s.mu.Lock()
		time.Sleep(time.Second)
		s.publishLocked(Event{Type: EventTypeCreate, FileID: "2"})
		s.mu.Unlock()
		synctest.Wait()
		require.Len(t, <-stream.Events, 2)

		time.Sleep(500 * time.Millisecond)
		s.Publish(Event{Type: EventTypeCreate, FileID: "3"})
		time.Sleep(900 * time.Millisecond)
		require.Empty(t, stream.Events)
		time.Sleep(200 * time.Millisecond)
		require.Len(t, <-stream.Events, 1)
	})
}

// The clients take what the server has now at every path an event names, so each path they know and
// each new one has to be told.
func TestMergedEventsTellEveryPath(t *testing.T) {
	event := func(kind EventType, from, to string) *Event {
		return &Event{Type: kind, FileID: "1", From: from, To: to}
	}
	create := func(at string) *Event { return event(EventTypeCreate, at, "") }
	modify := func(at string) *Event { return event(EventTypeModify, at, "") }
	remove := func(at string) *Event { return event(EventTypeDelete, at, "") }
	rename := func(from, to string) *Event { return event(EventTypeRename, from, to) }
	for name, test := range map[string]struct{ in, out []*Event }{
		"a new file":                      {[]*Event{create("/a"), modify("/a"), rename("/a", "/b")}, []*Event{create("/b")}},
		"created and deleted":             {[]*Event{create("/a"), rename("/a", "/b"), remove("/b")}, nil},
		"changed and renamed":             {[]*Event{modify("/a"), rename("/a", "/b"), modify("/b")}, []*Event{rename("/a", "/b")}},
		"renamed twice":                   {[]*Event{rename("/a", "/b"), rename("/b", "/c")}, []*Event{rename("/a", "/c")}},
		"renamed and deleted":             {[]*Event{rename("/a", "/b"), rename("/b", "/c"), remove("/c")}, []*Event{remove("/a")}},
		"changed, renamed there and back": {[]*Event{modify("/a"), rename("/a", "/b"), rename("/b", "/a")}, []*Event{modify("/a")}},
		"deleted and restored":            {[]*Event{remove("/a"), create("/a")}, []*Event{modify("/a")}},
		"deleted and restored elsewhere":  {[]*Event{remove("/a"), create("/b")}, []*Event{rename("/a", "/b")}},
		"deleted, restored and deleted":   {[]*Event{remove("/a"), create("/a"), remove("/a")}, []*Event{remove("/a")}},
		"deleted, restored and renamed":   {[]*Event{remove("/a"), create("/a"), rename("/a", "/b")}, []*Event{rename("/a", "/b")}},
		"renamed, deleted and restored":   {[]*Event{rename("/a", "/b"), remove("/b"), create("/b")}, []*Event{rename("/a", "/b")}},
		"created, deleted and restored":   {[]*Event{create("/a"), remove("/a"), create("/a")}, []*Event{create("/a")}},
	} {
		t.Run(name, func(t *testing.T) {
			require.ElementsMatch(t, test.out, DebounceEvents(test.in))
		})
	}
}
