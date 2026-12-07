package app

import (
	"context"
	"testing"
	"time"
)

// The DEMO_SLOW_CONSUMER subscriber fills its own bounded queue and drops the
// newest events, while publication never blocks and the counter consumer
// still receives every event. Stop ends the slow wait at once.
func TestDemoSlowConsumerDropsWithoutBlocking(t *testing.T) {
	hub, err := newEventHub(context.Background(), "node-a", nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := hub.AddSlowConsumer(time.Hour); err != nil {
		t.Fatal(err)
	}
	const n = eventQueue * 2
	start := time.Now()
	dropped := 0
	for i := 0; i < n; i++ {
		_, d, err := hub.Publish(TopicFileAdded, "f.txt")
		if err != nil {
			t.Fatal(err)
		}
		dropped += d.Dropped
		// Pace like real uploads: let the fast counter consumer keep up,
		// so only the slow subscriber's queue fills.
		for hub.Stats().Counted < uint64(i+1) && time.Since(start) < 5*time.Second {
			time.Sleep(time.Millisecond)
		}
	}
	if took := time.Since(start); took > 5*time.Second {
		t.Fatalf("publication blocked behind the slow consumer: %v", took)
	}
	st := hub.Stats()
	if st.Counted != n {
		t.Fatalf("counter consumer got %d of %d", st.Counted, n)
	}
	if st.SlowConsumer == nil || st.SlowConsumer.Received > 1 {
		t.Fatalf("slow consumer stats %+v", st.SlowConsumer)
	}
	// The slow one holds at most 1 in hand + eventQueue queued; the rest drop.
	if want := n - eventQueue - 1; dropped < want || st.Bus.Dropped != uint64(dropped) {
		t.Fatalf("dropped=%d bus=%d, want at least %d", dropped, st.Bus.Dropped, want)
	}
	stopped := make(chan struct{})
	go func() { hub.Stop(); close(stopped) }()
	select {
	case <-stopped:
	case <-time.After(2 * time.Second):
		t.Fatal("Stop waited for the slow consumer's delay")
	}
}

func TestDemoSlowConsumerOffByDefault(t *testing.T) {
	hub, err := newEventHub(context.Background(), "node-a", nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer hub.Stop()
	if err := hub.AddSlowConsumer(0); err != nil {
		t.Fatal(err)
	}
	if st := hub.Stats(); st.SlowConsumer != nil || st.Bus.Subscribers != 4 {
		t.Fatalf("demo consumer present by default: %+v", st)
	}
}
