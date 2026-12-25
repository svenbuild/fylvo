package eventhub

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/cloudreve/Cloudreve/v4/ent"
	"github.com/cloudreve/Cloudreve/v4/inventory"
	"github.com/cloudreve/Cloudreve/v4/pkg/logging"
	"github.com/gofrs/uuid"
	"github.com/samber/lo"
)

type Subscriber interface {
	ID() string
	Publish(evt Event)
	Stop()
	Buffer() []*Event
	// Owner returns the owner of the subscriber.
	Owner() (*ent.User, error)
	// Online returns whether the subscriber is online.
	Online() bool
	// OfflineSince returns when the subscriber went offline.
	// Returns zero time if the subscriber is online.
	OfflineSince() time.Time
}

// Stream is one open connection of a subscriber. Every one gets every event.
type Stream struct {
	// Events carries batches of events. It is closed when the client has to come back or the
	// subscriber is removed.
	Events <-chan []*Event
	// Lost is set by the one who reads the stream, before it unsubscribes: a write failed.
	Lost bool

	ch chan []*Event
}

const (
	userCacheTTL = 1 * time.Hour
	maxDelays    = 3
	// Fylvo: from so many events on, those of an offline client go to the database. Fewer wait in
	// memory: a restart forgets the subscriber and what it stored anyway.
	offlineBuffer = 100
)

type subscriber struct {
	mu            sync.Mutex
	userClient    inventory.UserClient
	fsEventClient inventory.FsEventClient

	id  string
	uid int
	// The open streams
	streams map[*Stream]struct{}
	// The client may have missed something.
	lost bool

	// Online status
	online       bool
	offlineSince time.Time

	// Debounce buffer for pending events
	buffer        []*Event
	timer         *time.Timer
	waitingSince  time.Time
	offlineMaxAge time.Duration
	debounceDelay time.Duration

	// Owner info
	ownerCached *ent.User
	cachedAt    time.Time

	// Close signal
	closed   bool
	closedCh chan struct{}
}

func newSubscriber(ctx context.Context, id string, userClient inventory.UserClient, fsEventClient inventory.FsEventClient, maxAge, debounceDelay time.Duration) (*subscriber, error) {
	user := inventory.UserFromContext(ctx)
	if user == nil || inventory.IsAnonymousUser(user) {
		return nil, errors.New("user not found")
	}

	return &subscriber{
		id:            id,
		streams:       make(map[*Stream]struct{}),
		userClient:    userClient,
		fsEventClient: fsEventClient,

		ownerCached:   user,
		uid:           user.ID,
		cachedAt:      time.Now(),
		closedCh:      make(chan struct{}),
		offlineMaxAge: maxAge,
		debounceDelay: debounceDelay,
	}, nil
}

func (s *subscriber) ID() string {
	return s.id
}

func (s *subscriber) Online() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.online
}

func (s *subscriber) OfflineSince() time.Time {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.offlineSince
}

func (s *subscriber) Owner() (*ent.User, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	return s.ownerLocked()
}

func (s *subscriber) ownerLocked() (*ent.User, error) {
	if time.Since(s.cachedAt) > userCacheTTL || s.ownerCached == nil {
		user, err := s.userClient.GetLoginUserByID(context.Background(), s.uid)
		if err != nil {
			return nil, fmt.Errorf("failed to get login user: %w", err)
		}

		s.ownerCached = user
		s.cachedAt = time.Now()
	}

	return s.ownerCached, nil
}

// Publish adds an event to the buffer and starts/resets the debounce timer.
// Events will be flushed to the channel after the debounce delay, see waitLocked.
// If the subscriber is offline, events are kept in the buffer only.
func (s *subscriber) Publish(evt Event) {
	s.mu.Lock()
	defer s.mu.Unlock()

	if s.closed {
		return
	}

	s.publishLocked(evt)
}

// publishLocked adds an event to the buffer and manages the debounce timer.
// Caller must hold s.mu.
func (s *subscriber) publishLocked(evt Event) {
	// Add event to buffer
	s.buffer = append(s.buffer, &evt)
	s.waitLocked()
}

// waitLocked resets or starts the debounce timer. Fylvo: events that keep coming hold the first
// one back for maxDelays delays at most.
// Caller must hold s.mu.
func (s *subscriber) waitLocked() {
	if s.waitingSince.IsZero() {
		s.waitingSince = time.Now()
	}
	if s.timer != nil {
		s.timer.Stop()
	}
	s.timer = time.AfterFunc(min(s.debounceDelay, maxDelays*s.debounceDelay-time.Since(s.waitingSince)), s.flush)
}

// flush sends all buffered events to the channel.
// Called by the debounce timer.
func (s *subscriber) flush() {
	s.mu.Lock()
	defer s.mu.Unlock()

	s.flushLocked(context.Background())
}

// flushLocked sends all buffered events to the channel.
// Caller must hold s.mu.
func (s *subscriber) flushLocked(ctx context.Context) {
	// The timer that brought us here can have been replaced while it waited for the lock.
	if s.timer != nil {
		s.timer.Stop()
		s.timer = nil
	}
	s.waitingSince = time.Time{}
	if len(s.buffer) == 0 || s.closed {
		return
	}

	if !s.online {
		if len(s.buffer) < offlineBuffer {
			return
		}
		owner, err := s.ownerLocked()
		if err != nil {
			return
		}
		if err := s.fsEventClient.Create(ctx, owner.ID, uuid.FromStringOrNil(s.id), lo.Map(s.buffer, func(item *Event, index int) string {
			res, _ := json.Marshal(item)
			return string(res)
		})...); err != nil {
			s.lost = true
		}
	} else {
		// TODO: implement event merging logic here
		// For now, send all buffered events individually
		if debouncedEvents := DebounceEvents(s.buffer); len(debouncedEvents) > 0 {
			for stream := range s.streams {
				select {
				case stream.ch <- debouncedEvents:
				default:
					// Takes nothing: dead, or too slow. What waits for it is of no use any more.
					s.lost = true
					stream.drop()
					s.endLocked(stream)
				}
			}
		}
	}

	// Clear the buffer
	s.buffer = nil
}

// Stop cancels any pending debounce timer and flushes remaining events.
// Should be called before closing the subscriber.
func (s *subscriber) Stop() {
	s.mu.Lock()
	defer s.mu.Unlock()

	// Flush any remaining events before stopping
	s.flushLocked(context.Background())
}

// drop throws away what was not read yet.
func (s *Stream) drop() {
	for {
		select {
		case <-s.ch:
		default:
			return
		}
	}
}

// endLocked ends a stream.
// Caller must hold s.mu.
func (s *subscriber) endLocked(stream *Stream) {
	delete(s.streams, stream)
	close(stream.ch)
	if len(s.streams) == 0 {
		s.online = false
		s.offlineSince = time.Now()
	}
}

// setOnline adds a stream, marks the subscriber as online and flushes any buffered events. It
// returns false if the client has to start anew.
func (s *subscriber) setOnline(ctx context.Context) (*Stream, bool) {
	l := logging.FromContext(ctx)
	s.mu.Lock()
	defer s.mu.Unlock()

	// With an older stream still open: nobody knows whether it is dead and what got lost there.
	s.lost = s.lost || len(s.streams) > 0
	s.online = true
	s.ownerCached = nil
	s.offlineSince = time.Time{}

	// Retrieve events from inventory
	events, err := s.fsEventClient.TakeBySubscriber(ctx, uuid.FromStringOrNil(s.id), s.uid)
	if err != nil {
		l.Error("Failed to get events from inventory: %s", err)
		s.lost = true
	}

	// They are older than those in the buffer
	var stored []*Event
	for _, event := range events {
		var eventParsed Event
		err := json.Unmarshal([]byte(event.Event), &eventParsed)
		if err != nil {
			l.Error("Failed to unmarshal event: %s", err)
			s.lost = true
			continue
		}
		stored = append(stored, &eventParsed)
	}

	s.buffer = append(stored, s.buffer...)

	// Flush buffered events if any
	if len(s.buffer) > 0 {
		s.waitLocked()
	}

	complete := !s.lost
	// Fylvo: what could not be read comes with a later reconnect, out of date.
	s.lost = err != nil
	return s.addStreamLocked(), complete
}

// addStreamLocked opens a stream.
// Caller must hold s.mu.
func (s *subscriber) addStreamLocked() *Stream {
	ch := make(chan []*Event, bufSize)
	stream := &Stream{Events: ch, ch: ch}
	s.streams[stream] = struct{}{}
	s.online = true
	return stream
}

// setOffline ends a stream. Without another one the subscriber is marked as offline.
func (s *subscriber) setOffline(stream *Stream) {
	s.mu.Lock()
	defer s.mu.Unlock()

	if s.closed {
		return
	}

	if stream.Lost || len(stream.ch) > 0 {
		s.lost = true
	}
	if _, ok := s.streams[stream]; !ok {
		return
	}
	s.endLocked(stream)
	if s.online {
		return
	}

	// flush the buffer
	s.flushLocked(context.Background())
}

// close permanently closes the subscriber.
func (s *subscriber) close() {
	s.mu.Lock()
	defer s.mu.Unlock()

	if s.closed {
		return
	}

	s.closed = true
	if s.timer != nil {
		s.timer.Stop()
		s.timer = nil
	}

	// Delete the FsEvent
	s.fsEventClient.DeleteBySubscriber(context.Background(), uuid.FromStringOrNil(s.id))

	// Signal close and close the channel
	close(s.closedCh)
	for stream := range s.streams {
		s.endLocked(stream)
	}
	s.buffer = nil
}

// isLast returns whether no stream but this one is open.
func (s *subscriber) isLast(stream *Stream) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, open := s.streams[stream]
	return len(s.streams) == 0 || len(s.streams) == 1 && open
}

// isClosed returns whether the subscriber is closed.
func (s *subscriber) isClosed() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.closed
}

// shouldExpire returns whether the subscriber should be expired (offline for too long).
func (s *subscriber) shouldExpire() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return !s.online && !s.offlineSince.IsZero() && time.Since(s.offlineSince) > s.offlineMaxAge
}

// Buffer returns a copy of the current buffered events.
// Useful for debugging or implementing custom merging logic.
func (s *subscriber) Buffer() []*Event {
	s.mu.Lock()
	defer s.mu.Unlock()

	if len(s.buffer) == 0 {
		return nil
	}

	// Return a copy to avoid data races
	buf := make([]*Event, len(s.buffer))
	copy(buf, s.buffer)
	return buf
}
