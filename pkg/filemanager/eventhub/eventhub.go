package eventhub

import (
	"context"
	"sync"
	"time"

	"github.com/cloudreve/Cloudreve/v4/inventory"
	"github.com/cloudreve/Cloudreve/v4/pkg/logging"
	"github.com/cloudreve/Cloudreve/v4/pkg/setting"
)

type (
	EventHub interface {
		// Subscribe to a topic and return a stream to receive events.
		// If a subscriber with the same ID already exists,
		// it gets one more stream and any buffered events will be flushed.
		Subscribe(ctx context.Context, topic int, id string) (*Stream, bool, error)
		// Unsubscribe ends a stream. After the last one it marks the subscriber as offline instead of removing it.
		// Buffered events will be kept for when the subscriber reconnects.
		// Subscribers that remain offline for more than 14 days will be permanently removed.
		Unsubscribe(ctx context.Context, topic int, id string, stream *Stream)
		// Remove ends a stream, and with the last one the subscription for good. Nothing is collected for a later reconnect,
		// and what was collected so far is dropped.
		Remove(ctx context.Context, topic int, id string, stream *Stream)
		// Get subscribers of a topic.
		GetSubscribers(ctx context.Context, topic int) []Subscriber
		// Close shuts down the event hub and disconnects all subscribers.
		Close()
	}
)

const (
	// Batches come at least the debounce delay apart: with 1 second a client may read nothing for 80.
	bufSize       = 80
	cleanupPeriod = 1 * time.Hour
)

type eventHub struct {
	mu            sync.RWMutex
	topics        map[int]map[string]*subscriber
	userClient    inventory.UserClient
	fsEventClient inventory.FsEventClient
	settings      setting.Provider
	closed        bool
	closeCh       chan struct{}
	wg            sync.WaitGroup
}

func NewEventHub(userClient inventory.UserClient, fsEventClient inventory.FsEventClient, settings setting.Provider) EventHub {
	e := &eventHub{
		topics:        make(map[int]map[string]*subscriber),
		userClient:    userClient,
		fsEventClient: fsEventClient,
		settings:      settings,
		closeCh:       make(chan struct{}),
	}

	// Remove all existing FsEvents
	fsEventClient.DeleteAll(context.Background())

	// Start background cleanup goroutine
	e.wg.Add(1)
	go e.cleanupLoop()

	return e
}

// cleanupLoop periodically removes subscribers that have been offline for too long.
func (e *eventHub) cleanupLoop() {
	defer e.wg.Done()

	ticker := time.NewTicker(cleanupPeriod)
	defer ticker.Stop()

	for {
		select {
		case <-e.closeCh:
			return
		case <-ticker.C:
			e.cleanupExpiredSubscribers()
		}
	}
}

// cleanupExpiredSubscribers removes subscribers that have been offline for more than 14 days.
func (e *eventHub) cleanupExpiredSubscribers() {
	e.mu.Lock()
	defer e.mu.Unlock()

	if e.closed {
		return
	}

	for topic, subs := range e.topics {
		for id, sub := range subs {
			if sub.shouldExpire() {
				sub.close()
				delete(subs, id)
			}
		}
		if len(subs) == 0 {
			delete(e.topics, topic)
		}
	}
}

func (e *eventHub) GetSubscribers(ctx context.Context, topic int) []Subscriber {
	e.mu.RLock()
	defer e.mu.RUnlock()

	subs := make([]Subscriber, 0, len(e.topics[topic]))
	for _, v := range e.topics[topic] {
		subs = append(subs, v)
	}
	return subs
}

func (e *eventHub) Subscribe(ctx context.Context, topic int, id string) (*Stream, bool, error) {
	l := logging.FromContext(ctx)
	l.Info("Subscribing to event hub for topic %d with id %s", topic, id)

	e.mu.Lock()
	defer e.mu.Unlock()

	if e.closed {
		return nil, false, ErrEventHubClosed
	}

	subs, ok := e.topics[topic]
	if !ok {
		subs = make(map[string]*subscriber)
		e.topics[topic] = subs
	}

	// Check if subscriber already exists
	if existingSub, ok := subs[id]; ok {
		if existingSub.isClosed() {
			// Subscriber was closed, create a new one
			delete(subs, id)
		} else {
			// Reactivate the subscriber
			l.Info("Reactivating subscriber %s for topic %d", id, topic)
			stream, complete := existingSub.setOnline(ctx)
			return stream, complete, nil
		}
	}

	sub, err := newSubscriber(ctx, id, e.userClient, e.fsEventClient, e.settings.EventHubMaxOfflineDuration(ctx), e.settings.EventHubDebounceDelay(ctx))
	if err != nil {
		return nil, false, err
	}

	e.topics[topic][id] = sub
	return sub.addStreamLocked(), false, nil
}

func (e *eventHub) Unsubscribe(ctx context.Context, topic int, id string, stream *Stream) {
	l := logging.FromContext(ctx)
	l.Info("Marking subscriber offline for topic %d with id %s", topic, id)

	e.mu.Lock()
	defer e.mu.Unlock()

	if e.closed {
		return
	}

	subs, ok := e.topics[topic]
	if !ok {
		return
	}

	if sub, ok := subs[id]; ok {
		// Mark as offline instead of deleting
		sub.setOffline(stream)
	}
}

func (e *eventHub) Remove(ctx context.Context, topic int, id string, stream *Stream) {
	l := logging.FromContext(ctx)
	l.Info("Removing subscriber for topic %d with id %s", topic, id)

	e.mu.Lock()
	defer e.mu.Unlock()

	if e.closed {
		return
	}

	subs := e.topics[topic]
	if sub, ok := subs[id]; ok && sub.isLast(stream) {
		sub.close()
		delete(subs, id)
	} else if ok {
		sub.setOffline(stream)
	}

	if len(subs) == 0 {
		delete(e.topics, topic)
	}
}

// Close shuts down the event hub and disconnects all subscribers.
func (e *eventHub) Close() {
	e.mu.Lock()

	if e.closed {
		e.mu.Unlock()
		return
	}

	e.closed = true
	close(e.closeCh)

	// Close all subscribers
	for _, subs := range e.topics {
		for _, sub := range subs {
			sub.close()
		}
	}
	e.topics = nil

	e.mu.Unlock()

	// Wait for cleanup goroutine to finish
	e.wg.Wait()
}
