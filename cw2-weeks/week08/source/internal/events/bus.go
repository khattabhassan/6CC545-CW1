// Package events is an assessed process-local publish/subscribe wireframe.
//
// Supplied scaffold: Event, Delivery, Bus fields, Subscription, New, ErrClosed.
// Student implementation (Week 6): Subscribe, Publish, Close, validation, Stats.
//
// Delivery policy (documented in docs/api-and-protocols.md):
//   - fan-out: every active subscriber of a topic has its OWN bounded queue and
//     receives its own copy of each event (this is not a worker pool);
//   - drop-newest: if a subscriber's queue is full, the event being published is
//     dropped for that subscriber only and counted in Delivery.Dropped;
//   - Publish never blocks on a consumer and starts no goroutines;
//   - at-most-once, in-memory, not durable: events are lost on restart and
//     dropped on overflow. Periodic reconciliation (Week 10) repairs this.
//
// Synchronisation (Go memory model): every channel send in Publish and every
// close in cancel/Close happens while holding b.mu. A close removes the
// subscriber from the map in the same critical section, so a later Publish
// that acquires b.mu cannot observe that subscriber and cannot send on the
// closed channel. Unlock of b.mu happens-before the next Lock, which orders the
// sends and the close. Sends are non-blocking (select/default), so holding the
// lock never waits for a consumer.
package events

import (
	"errors"
	"fmt"
	"regexp"
	"sync"
	"sync/atomic"
)

var ErrNotImplemented = errors.New("TODO W06: event bus not implemented")
var ErrClosed = errors.New("event bus closed")

// ErrInvalidEvent and ErrInvalidTopic report rejected input before any state changes.
var ErrInvalidEvent = errors.New("invalid event")
var ErrInvalidTopic = errors.New("invalid topic")

// Field bounds keep events small; an event carries metadata, never file bodies.
const (
	MaxTopicLen  = 64
	MaxIDLen     = 96
	MaxOriginLen = 32
	MaxNameLen   = 128
)

// Kind is the topic. ID is unique within the origin node's event history.
// Only publish metadata; never put file bodies, tokens or keys in an event.
type Event struct{ ID, Kind, Origin, Name string }
type Delivery struct{ Delivered, Dropped int }
type subscriber struct {
	topic string
	ch    chan Event
}
type Bus struct {
	mu          sync.Mutex
	capacity    int
	next        uint64
	closed      bool
	subscribers map[uint64]subscriber
	// Cumulative counters, protected by mu like the subscriber map.
	published, delivered, dropped uint64
	// Forward worker outcomes, updated outside mu.
	forwardSent, forwardDropped atomic.Uint64
}
type Subscription struct {
	C      <-chan Event
	cancel func()
}

func (s *Subscription) Cancel() {
	if s != nil && s.cancel != nil {
		s.cancel()
	}
}

// Stats is a detached copy of the bus counters for diagnostics.
type Stats struct {
	Subscribers int    `json:"subscribers"`
	Published   uint64 `json:"published"`
	Delivered   uint64 `json:"delivered"`
	Dropped     uint64 `json:"dropped"`
	Closed      bool   `json:"closed"`
}

// New is supplied allocation infrastructure. A bounded queue is mandatory.
func New(capacity int) (*Bus, error) {
	if capacity < 1 || capacity > 1024 {
		return nil, errors.New("capacity must be 1..1024")
	}
	return &Bus{capacity: capacity, subscribers: make(map[uint64]subscriber)}, nil
}

// Topics are short dotted lower-case names such as file.added or peer.expired.
var topicPattern = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]*$`)

func validTopic(t string) bool {
	return len(t) >= 1 && len(t) <= MaxTopicLen && topicPattern.MatchString(t)
}

// Validate checks that every supplied field is present and bounded.
func (e Event) Validate() error {
	switch {
	case !validTopic(e.Kind):
		return fmt.Errorf("%w: kind must be 1-%d chars of a-z, 0-9, '.', '_' or '-'", ErrInvalidEvent, MaxTopicLen)
	case e.ID == "" || len(e.ID) > MaxIDLen:
		return fmt.Errorf("%w: id must be 1-%d bytes", ErrInvalidEvent, MaxIDLen)
	case e.Origin == "" || len(e.Origin) > MaxOriginLen:
		return fmt.Errorf("%w: origin must be 1-%d bytes", ErrInvalidEvent, MaxOriginLen)
	case e.Name == "" || len(e.Name) > MaxNameLen:
		return fmt.Errorf("%w: name must be 1-%d bytes", ErrInvalidEvent, MaxNameLen)
	}
	return nil
}

// Subscribe registers an independent bounded queue for topic. The bus owns the
// channel and is the only closer; the caller receives a receive-only view.
// Cancel is idempotent. Cancel closes the queue immediately, so no new event is
// accepted for it; events ALREADY buffered can still be drained, after which a
// receive reports ok=false (see TestBufferedEventsDrainAfterCancel).
func (b *Bus) Subscribe(topic string) (*Subscription, error) {
	if !validTopic(topic) {
		return nil, fmt.Errorf("%w %q", ErrInvalidTopic, topic)
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.closed {
		return nil, ErrClosed
	}
	b.next++
	id := b.next
	ch := make(chan Event, b.capacity)
	b.subscribers[id] = subscriber{topic: topic, ch: ch}
	var once sync.Once
	return &Subscription{C: ch, cancel: func() { once.Do(func() { b.remove(id) }) }}, nil
}

// remove closes a subscriber's channel exactly once. If Close already ran, the
// subscriber is no longer in the map and nothing is closed twice.
func (b *Bus) remove(id uint64) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if s, ok := b.subscribers[id]; ok {
		delete(b.subscribers, id)
		close(s.ch)
	}
}

// Publish delivers a copy of e to each active subscriber of e.Kind. It never
// blocks: a full queue drops this (newest) event for that subscriber only.
// Delivery reports exact counts. Publishing to a topic with no subscribers is
// not an error (Delivered=0, Dropped=0).
func (b *Bus) Publish(e Event) (Delivery, error) {
	if err := e.Validate(); err != nil {
		return Delivery{}, err
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.closed {
		return Delivery{}, ErrClosed
	}
	var d Delivery
	for _, s := range b.subscribers {
		if s.topic != e.Kind {
			continue
		}
		select {
		case s.ch <- e: // Event holds only strings, so this is an immutable copy.
			d.Delivered++
		default:
			d.Dropped++
		}
	}
	b.published++
	b.delivered += uint64(d.Delivered)
	b.dropped += uint64(d.Dropped)
	return d, nil
}

// Close marks the bus closed, closes every queue once and empties the map.
// Repeated Close returns nil. Later Publish/Subscribe return ErrClosed.
func (b *Bus) Close() error {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.closed {
		return nil
	}
	b.closed = true
	for id, s := range b.subscribers {
		close(s.ch)
		delete(b.subscribers, id)
	}
	return nil
}

// Stats returns a detached snapshot of the counters.
func (b *Bus) Stats() Stats {
	b.mu.Lock()
	defer b.mu.Unlock()
	return Stats{Subscribers: len(b.subscribers), Published: b.published, Delivered: b.delivered, Dropped: b.dropped, Closed: b.closed}
}
