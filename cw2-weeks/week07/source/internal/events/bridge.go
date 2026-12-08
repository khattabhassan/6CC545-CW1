package events

import (
	"context"
	"errors"
	"time"
)

// ForwardPolicy bounds the work done for each event by a Forward worker.
type ForwardPolicy struct {
	SendTimeout time.Duration // finite deadline for one send attempt
	Attempts    int           // total attempts per event (1 = no retry)
	Backoff     time.Duration // wait between attempts, multiplied by attempt number
	// OnResult, if set, observes the outcome of each event (nil = sent).
	OnResult func(e Event, attempts int, err error)
}

// DefaultForwardPolicy: 3 attempts, 2 s each, 100 ms/200 ms backoff. The worst
// case per event is therefore about 6.3 s, after which the event is dropped and
// left for periodic reconciliation to repair.
var DefaultForwardPolicy = ForwardPolicy{SendTimeout: 2 * time.Second, Attempts: 3, Backoff: 100 * time.Millisecond}

// ForwardCounters returns cumulative sent/dropped counts of this bus's Forward
// workers for diagnostics. The counters are atomics because workers update
// them outside b.mu.
func (b *Bus) ForwardCounters() (sent, dropped uint64) {
	return b.forwardSent.Load(), b.forwardDropped.Load()
}

// Forward is an assessed adapter loop. The send callback uses the student's
// current transport; in the final system it MUST authenticate/encrypt peer traffic.
// It uses DefaultForwardPolicy.
func (b *Bus) Forward(ctx context.Context, topic string, send func(context.Context, Event) error) error {
	return b.ForwardWith(ctx, topic, DefaultForwardPolicy, send)
}

// ForwardWith subscribes once, consumes with the caller's context and invokes
// send with a finite per-attempt deadline. After p.Attempts failures the event
// is dropped (counted, reported to OnResult) and the worker continues. It
// returns ctx.Err() on cancellation and nil when the bus closes the queue.
// The caller owns the worker goroutine and waits for this function to return.
func (b *Bus) ForwardWith(ctx context.Context, topic string, p ForwardPolicy, send func(context.Context, Event) error) error {
	if send == nil {
		return errors.New("forward: nil send callback")
	}
	if p.SendTimeout <= 0 || p.Attempts < 1 || p.Attempts > 10 || p.Backoff < 0 {
		return errors.New("forward: invalid policy")
	}
	sub, err := b.Subscribe(topic)
	if err != nil {
		return err
	}
	defer sub.Cancel()
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case e, ok := <-sub.C:
			if !ok {
				return nil // bus closed
			}
			n, err := forwardOne(ctx, p, send, e)
			if ctx.Err() != nil {
				return ctx.Err()
			}
			if err != nil {
				b.forwardDropped.Add(1)
			} else {
				b.forwardSent.Add(1)
			}
			if p.OnResult != nil {
				p.OnResult(e, n, err)
			}
		}
	}
}

func forwardOne(ctx context.Context, p ForwardPolicy, send func(context.Context, Event) error, e Event) (int, error) {
	var err error
	for attempt := 1; attempt <= p.Attempts; attempt++ {
		attemptCtx, cancel := context.WithTimeout(ctx, p.SendTimeout)
		err = send(attemptCtx, e)
		cancel()
		if err == nil {
			return attempt, nil
		}
		if attempt == p.Attempts {
			break
		}
		t := time.NewTimer(p.Backoff * time.Duration(attempt))
		select {
		case <-ctx.Done():
			t.Stop()
			return attempt, ctx.Err()
		case <-t.C:
		}
	}
	return p.Attempts, err
}
