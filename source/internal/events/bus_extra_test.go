package events

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func ev(id string) Event { return Event{ID: id, Kind: "file.added", Origin: "node-a", Name: id + ".txt"} }

func recvWithin(t *testing.T, c <-chan Event, d time.Duration) (Event, bool) {
	t.Helper()
	select {
	case e, ok := <-c:
		return e, ok
	case <-time.After(d):
		t.Fatalf("no event within %v", d)
		return Event{}, false
	}
}

// Fan-out: two subscribers each receive EVERY event. If both read one shared
// channel (a worker pool) the events would be split between them instead.
func TestFanOutIsNotWorkSharing(t *testing.T) {
	b, _ := New(16)
	defer b.Close()
	s1, _ := b.Subscribe("file.added")
	s2, _ := b.Subscribe("file.added")
	const n = 10
	for i := 0; i < n; i++ {
		if d, err := b.Publish(ev(fmt.Sprint("e", i))); err != nil || d.Delivered != 2 {
			t.Fatalf("publish %d: %+v %v", i, d, err)
		}
	}
	for _, s := range []*Subscription{s1, s2} {
		for i := 0; i < n; i++ {
			got, ok := recvWithin(t, s.C, time.Second)
			if !ok || got.ID != fmt.Sprint("e", i) {
				t.Fatalf("subscriber missed or reordered event %d: %+v", i, got)
			}
		}
	}
}

// A full queue drops only for the slow subscriber; the active one keeps receiving.
func TestSlowSubscriberDoesNotAffectActiveOne(t *testing.T) {
	b, _ := New(1)
	defer b.Close()
	slow, _ := b.Subscribe("file.added")
	fast, _ := b.Subscribe("file.added")
	if d, _ := b.Publish(ev("1")); d != (Delivery{Delivered: 2}) {
		t.Fatalf("first: %+v", d)
	}
	recvWithin(t, fast.C, time.Second)
	done := make(chan Delivery, 1)
	go func() { d, _ := b.Publish(ev("2")); done <- d }()
	select {
	case d := <-done:
		if d != (Delivery{Delivered: 1, Dropped: 1}) {
			t.Fatalf("second: %+v", d)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("publish blocked on slow subscriber")
	}
	if got, _ := recvWithin(t, fast.C, time.Second); got.ID != "2" {
		t.Fatalf("fast got %+v", got)
	}
	if got, _ := recvWithin(t, slow.C, time.Second); got.ID != "1" {
		t.Fatalf("slow should keep the OLDER event, got %+v", got)
	}
	st := b.Stats()
	if st.Published != 2 || st.Delivered != 3 || st.Dropped != 1 {
		t.Fatalf("stats %+v", st)
	}
}

func TestCancelBeforePublication(t *testing.T) {
	b, _ := New(2)
	defer b.Close()
	s, _ := b.Subscribe("file.added")
	s.Cancel()
	if d, err := b.Publish(ev("x")); err != nil || d != (Delivery{}) {
		t.Fatalf("cancelled subscriber received: %+v %v", d, err)
	}
	if _, ok := recvWithin(t, s.C, time.Second); ok {
		t.Fatal("channel should be closed")
	}
}

func TestBufferedEventsDrainAfterCancel(t *testing.T) {
	b, _ := New(4)
	defer b.Close()
	s, _ := b.Subscribe("file.added")
	b.Publish(ev("a"))
	b.Publish(ev("b"))
	s.Cancel()
	for _, want := range []string{"a", "b"} {
		if got, ok := recvWithin(t, s.C, time.Second); !ok || got.ID != want {
			t.Fatalf("want buffered %s, got %+v ok=%v", want, got, ok)
		}
	}
	if _, ok := recvWithin(t, s.C, time.Second); ok {
		t.Fatal("expected closed after drain")
	}
}

// Subscribers join and leave while publishers run; no panic, no deadlock, and
// counts stay consistent. Run with -race.
func TestPublishWhileSubscribersJoinAndLeave(t *testing.T) {
	for round := 0; round < 20; round++ {
		b, _ := New(2)
		start := make(chan struct{})
		var wg sync.WaitGroup
		var delivered, dropped atomic.Int64
		for p := 0; p < 4; p++ {
			wg.Add(1)
			go func(p int) {
				defer wg.Done()
				<-start
				for i := 0; i < 50; i++ {
					d, err := b.Publish(ev(fmt.Sprintf("p%d-%d", p, i)))
					if err != nil && !errors.Is(err, ErrClosed) {
						t.Error(err)
					}
					delivered.Add(int64(d.Delivered))
					dropped.Add(int64(d.Dropped))
				}
			}(p)
		}
		for c := 0; c < 4; c++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				<-start
				for i := 0; i < 10; i++ {
					s, err := b.Subscribe("file.added")
					if err != nil {
						return
					}
					select {
					case <-s.C:
					default:
					}
					s.Cancel()
				}
			}()
		}
		close(start)
		wg.Wait()
		b.Close()
		st := b.Stats()
		if int64(st.Delivered) != delivered.Load() || int64(st.Dropped) != dropped.Load() {
			t.Fatalf("stats %+v vs %d/%d", st, delivered.Load(), dropped.Load())
		}
	}
}

func TestPublishAfterCloseAndRepeatedClose(t *testing.T) {
	b, _ := New(1)
	s, _ := b.Subscribe("file.added")
	for i := 0; i < 3; i++ {
		if err := b.Close(); err != nil {
			t.Fatal(err)
		}
	}
	s.Cancel() // after Close: must not double-close
	if _, err := b.Publish(ev("late")); !errors.Is(err, ErrClosed) {
		t.Fatalf("want ErrClosed, got %v", err)
	}
}

func TestInvalidEventsRejectedBeforeDelivery(t *testing.T) {
	b, _ := New(1)
	defer b.Close()
	s, _ := b.Subscribe("file.added")
	long := make([]byte, MaxNameLen+1)
	for i := range long {
		long[i] = 'a'
	}
	for _, e := range []Event{
		{ID: "1", Kind: "File Added", Origin: "a", Name: "x"},
		{ID: "", Kind: "file.added", Origin: "a", Name: "x"},
		{ID: "1", Kind: "file.added", Origin: "", Name: "x"},
		{ID: "1", Kind: "file.added", Origin: "a", Name: string(long)},
	} {
		if _, err := b.Publish(e); !errors.Is(err, ErrInvalidEvent) {
			t.Errorf("%+v accepted: %v", e, err)
		}
	}
	select {
	case e := <-s.C:
		t.Fatalf("invalid event delivered: %+v", e)
	default:
	}
}

// Forward retries a failing peer a bounded number of times, then drops and
// moves on to the next event (the documented retry/drop outcome).
func TestForwardRetriesThenDrops(t *testing.T) {
	b, _ := New(4)
	defer b.Close()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var calls atomic.Int32
	results := make(chan error, 4)
	ready := make(chan struct{})
	p := ForwardPolicy{SendTimeout: 50 * time.Millisecond, Attempts: 3, Backoff: time.Millisecond,
		OnResult: func(e Event, n int, err error) { results <- err }}
	done := make(chan error, 1)
	go func() {
		done <- b.ForwardWith(ctx, "file.added", p, func(ctx context.Context, e Event) error {
			calls.Add(1)
			if e.ID == "bad" {
				<-ctx.Done() // a peer that never answers: the deadline must end it
				return ctx.Err()
			}
			return nil
		})
	}()
	go func() {
		for b.Stats().Subscribers == 0 {
			time.Sleep(time.Millisecond)
		}
		close(ready)
	}()
	select {
	case <-ready:
	case <-time.After(time.Second):
		t.Fatal("forward did not subscribe")
	}
	b.Publish(ev("bad"))
	b.Publish(ev("good"))
	if err := <-results; !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("bad event: %v", err)
	}
	if err := <-results; err != nil {
		t.Fatalf("good event after drop: %v", err)
	}
	if calls.Load() != 4 {
		t.Fatalf("want 3 attempts + 1, got %d", calls.Load())
	}
	if sent, dropped := b.ForwardCounters(); sent != 1 || dropped != 1 {
		t.Fatalf("counters %d/%d", sent, dropped)
	}
	cancel()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatal(err)
		}
	case <-time.After(time.Second):
		t.Fatal("forward ignored cancel")
	}
}

func TestForwardReturnsOnBusClose(t *testing.T) {
	b, _ := New(1)
	done := make(chan error, 1)
	go func() {
		done <- b.Forward(context.Background(), "file.added", func(context.Context, Event) error { return nil })
	}()
	for b.Stats().Subscribers == 0 {
		time.Sleep(time.Millisecond)
	}
	b.Close()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(time.Second):
		t.Fatal("forward did not return after Close")
	}
}
