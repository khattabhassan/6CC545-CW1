package app

// Week 6: one event bus per node, two consumers and the peer forwarders.
//
// Ownership: newEventHub is called ONCE from Wire (never from a request
// handler), so every handler and consumer shares the same *events.Bus. The hub
// owns the bus, the consumer and forwarder goroutines and their WaitGroup;
// Stop closes the bus (which closes every subscription channel), cancels the
// forwarders and waits for all of them.

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"log"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"example.edu/6cc545/cw1/internal/events"
	"example.edu/6cc545/cw1/internal/ipc"
)

const (
	TopicFileAdded = "file.added"
	// TopicPeerNotice carries notifications RECEIVED from peers. Forward
	// workers only subscribe to file.added, so inbound notices are never
	// re-broadcast (no endless loop between nodes).
	TopicPeerNotice = "peer.file.added"
	eventQueue      = 64
	ipcEventPrefix  = "cw2-event "
	dedupeWindow    = 256
	recentLogLines  = 32
)

type eventHub struct {
	bus    *events.Bus
	nodeID string
	seq    atomic.Uint64

	counted  atomic.Uint64 // consumer 1: event counter
	received atomic.Uint64 // inbound peer notifications accepted
	dupes    atomic.Uint64 // inbound duplicates ignored

	mu     sync.Mutex
	recent []string // consumer 2 keeps the last few structured log lines
	seen   map[string]struct{}
	order  []string // FIFO for the bounded dedupe window

	// notices is poked (non-blocking, 1 slot) when a peer notification is
	// accepted, so Week 10 sync can reconcile at once instead of waiting.
	notices chan struct{}

	// Optional Week 6 demonstration subscriber (DEMO_SLOW_CONSUMER).
	slowDelay    time.Duration
	slowReceived atomic.Uint64

	ctx    context.Context
	cancel context.CancelFunc
	wg     sync.WaitGroup
	once   sync.Once
}

// Notices is signalled after an accepted inbound peer notification.
func (h *eventHub) Notices() <-chan struct{} { return h.notices }

// SendEventFunc adapts the node's peer transport to events.Forward.
type SendEventFunc func(ctx context.Context, peer string, e events.Event) error

func newEventHub(ctx context.Context, nodeID string, peers []string, send SendEventFunc) (*eventHub, error) {
	bus, err := events.New(eventQueue)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithCancel(ctx)
	h := &eventHub{bus: bus, nodeID: nodeID, ctx: ctx, cancel: cancel, seen: make(map[string]struct{}), notices: make(chan struct{}, 1)}

	// Subscribe both consumers BEFORE anything can publish.
	counterSub, err := bus.Subscribe(TopicFileAdded)
	if err != nil {
		cancel()
		return nil, err
	}
	logSub, err := bus.Subscribe(TopicFileAdded)
	if err != nil {
		cancel()
		return nil, err
	}
	noticeSub, err := bus.Subscribe(TopicPeerNotice)
	if err != nil {
		cancel()
		return nil, err
	}
	h.consume(ctx, counterSub, func(events.Event) { h.counted.Add(1) })
	h.consume(ctx, logSub, func(e events.Event) { h.logLine("local", e) })
	syncedSub, err := bus.Subscribe(TopicFileSynced)
	if err != nil {
		cancel()
		return nil, err
	}
	h.consume(ctx, noticeSub, func(e events.Event) {
		h.logLine("peer", e)
		select {
		case h.notices <- struct{}{}:
		default:
		}
	})
	h.consume(ctx, syncedSub, func(e events.Event) { h.logLine("sync", e) })

	for _, p := range peers {
		peer := p
		h.wg.Add(1)
		go func() {
			defer h.wg.Done()
			policy := events.DefaultForwardPolicy
			policy.OnResult = func(e events.Event, attempts int, err error) {
				if err != nil {
					log.Printf("event forward node=%s peer=%s id=%s outcome=dropped attempts=%d reason=%q", nodeID, peer, e.ID, attempts, err.Error())
				}
			}
			err := bus.ForwardWith(ctx, TopicFileAdded, policy, func(c context.Context, e events.Event) error {
				return send(c, peer, e)
			})
			if err != nil && ctx.Err() == nil {
				log.Printf("event forward node=%s peer=%s stopped: %v", nodeID, peer, err)
			}
		}()
	}
	return h, nil
}

// AddSlowConsumer subscribes a deliberately slow file.added consumer that
// waits delay per event. It exists only to show live that a full queue drops
// the newest event for that subscriber alone, while publication and the other
// consumers carry on. It must be called before the node starts serving. The
// wait ends at once when the hub stops, so shutdown stays bounded.
func (h *eventHub) AddSlowConsumer(delay time.Duration) error {
	if delay <= 0 {
		return nil
	}
	sub, err := h.bus.Subscribe(TopicFileAdded)
	if err != nil {
		return err
	}
	h.slowDelay = delay
	h.consume(h.ctx, sub, func(events.Event) {
		h.slowReceived.Add(1)
		t := time.NewTimer(delay)
		defer t.Stop()
		select {
		case <-t.C:
		case <-h.ctx.Done():
		}
	})
	log.Printf("event demo node=%s slow_consumer=on delay=%s queue=%d", h.nodeID, delay, eventQueue)
	return nil
}

// consume runs one consumer until its subscription closes or ctx ends.
func (h *eventHub) consume(ctx context.Context, sub *events.Subscription, fn func(events.Event)) {
	h.wg.Add(1)
	go func() {
		defer h.wg.Done()
		defer sub.Cancel()
		for {
			select {
			case <-ctx.Done():
				return
			case e, ok := <-sub.C:
				if !ok {
					return
				}
				fn(e)
			}
		}
	}()
}

// logLine is the structured diagnostic consumer. Only small metadata fields
// are logged: never file content, tokens or keys.
func (h *eventHub) logLine(source string, e events.Event) {
	line := fmt.Sprintf("event node=%s source=%s kind=%s id=%s origin=%s name=%s", h.nodeID, source, e.Kind, e.ID, e.Origin, e.Name)
	log.Print(line)
	h.mu.Lock()
	h.recent = append(h.recent, time.Now().UTC().Format(time.RFC3339)+" "+line)
	if len(h.recent) > recentLogLines {
		h.recent = append([]string(nil), h.recent[len(h.recent)-recentLogLines:]...)
	}
	h.mu.Unlock()
}

// Publish emits a locally originated event with a fresh ID.
func (h *eventHub) Publish(kind, name string) (events.Event, events.Delivery, error) {
	e := events.Event{ID: fmt.Sprintf("%s-%d", h.nodeID, h.seq.Add(1)), Kind: kind, Origin: h.nodeID, Name: name}
	d, err := h.bus.Publish(e)
	if err != nil {
		log.Printf("event publish node=%s id=%s failed: %v", h.nodeID, e.ID, err)
	} else if d.Dropped > 0 {
		log.Printf("event publish node=%s id=%s delivered=%d dropped=%d", h.nodeID, e.ID, d.Delivered, d.Dropped)
	}
	return e, d, err
}

// encodeForIPC wraps an event in a CW1 ipc.Message. The ipc RequestID must be
// a short ID, so it is derived from the event ID; the event itself, with its
// original ID and Origin, travels in Text.
func encodeForIPC(from string, e events.Event) (ipc.Message, error) {
	b, err := json.Marshal(e)
	if err != nil {
		return ipc.Message{}, err
	}
	sum := sha256.Sum256([]byte(e.Origin + "/" + e.ID))
	return ipc.Message{Version: ipc.Version, RequestID: "ev" + hex.EncodeToString(sum[:8]), NodeID: from, Text: ipcEventPrefix + string(b)}, nil
}

// HandleInbound accepts a peer notification delivered by the IPC transport.
// It returns false when m is not an event, so the caller can treat it as an
// ordinary CW1 message. Own-origin and duplicate events are ignored; accepted
// ones are published on TopicPeerNotice, which no forwarder subscribes to.
func (h *eventHub) HandleInbound(m ipc.Message) bool {
	if !strings.HasPrefix(m.Text, ipcEventPrefix) {
		return false
	}
	var e events.Event
	if err := json.Unmarshal([]byte(strings.TrimPrefix(m.Text, ipcEventPrefix)), &e); err != nil || e.Validate() != nil || e.Kind != TopicFileAdded {
		log.Printf("event inbound node=%s from=%s rejected: malformed", h.nodeID, m.NodeID)
		return true
	}
	if e.Origin == h.nodeID {
		h.dupes.Add(1)
		return true
	}
	key := e.Origin + "/" + e.ID
	h.mu.Lock()
	if _, dup := h.seen[key]; dup {
		h.mu.Unlock()
		h.dupes.Add(1)
		return true
	}
	h.seen[key] = struct{}{}
	h.order = append(h.order, key)
	if len(h.order) > dedupeWindow {
		delete(h.seen, h.order[0])
		h.order = h.order[1:]
	}
	h.mu.Unlock()
	h.received.Add(1)
	notice := e
	notice.Kind = TopicPeerNotice // keep ID and Origin; change only the local topic
	if _, err := h.bus.Publish(notice); err != nil {
		log.Printf("event inbound node=%s id=%s publish failed: %v", h.nodeID, e.ID, err)
	}
	return true
}

// EventStats is the /v1/events diagnostic view.
type EventStats struct {
	NodeID          string       `json:"node_id"`
	Bus             events.Stats `json:"bus"`
	Counted         uint64       `json:"counter_consumer_total"`
	ForwardSent     uint64       `json:"forward_sent"`
	ForwardDropped  uint64       `json:"forward_dropped"`
	InboundAccepted uint64       `json:"inbound_accepted"`
	InboundIgnored  uint64       `json:"inbound_duplicates_ignored"`
	Recent          []string     `json:"recent"`
	Policy          string       `json:"policy"`
	// Present only when DEMO_SLOW_CONSUMER is set.
	SlowConsumer *SlowConsumerStats `json:"slow_consumer,omitempty"`
}

// SlowConsumerStats shows the demo subscriber beside the counter consumer:
// counter_consumer_total minus received (minus any still queued) were dropped.
type SlowConsumerStats struct {
	Delay    string `json:"delay"`
	Received uint64 `json:"received"`
}

func (h *eventHub) Stats() EventStats {
	sent, dropped := h.bus.ForwardCounters()
	h.mu.Lock()
	recent := append([]string{}, h.recent...)
	h.mu.Unlock()
	st := EventStats{NodeID: h.nodeID, Bus: h.bus.Stats(), Counted: h.counted.Load(), ForwardSent: sent, ForwardDropped: dropped,
		InboundAccepted: h.received.Load(), InboundIgnored: h.dupes.Load(), Recent: recent,
		Policy: fmt.Sprintf("bounded queue %d per subscriber, drop-newest, in-memory at-most-once", eventQueue)}
	if h.slowDelay > 0 {
		st.SlowConsumer = &SlowConsumerStats{Delay: h.slowDelay.String(), Received: h.slowReceived.Load()}
	}
	return st
}

// Stop closes the bus, cancels forwarders and waits for every goroutine.
func (h *eventHub) Stop() {
	h.once.Do(func() {
		_ = h.bus.Close()
		h.cancel()
		h.wg.Wait()
	})
}
