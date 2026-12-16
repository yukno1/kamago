// Package eventbus mirrors core/events/bus.py: synchronous, ordered fan-out.
package eventbus

import (
	"context"
	"log/slog"
	"sync"

	"kama/internal/protocol"
)

// Subscriber receives events in registration order.
type Subscriber func(protocol.Event)

type subscription struct {
	id int
	fn Subscriber
}

// Unsubscribe removes the registration it was returned from (decision D6).
type Unsubscribe func()

// Bus publishes events to all subscribers in registration order. A panic in
// one subscriber is recovered and logged so later subscribers still run (D6).
type Bus struct {
	mu     sync.RWMutex
	subs   []subscription
	nextID int
	logger *slog.Logger
}

// New returns an empty bus. A nil logger discards recovery logs.
func New(logger *slog.Logger) *Bus {
	return &Bus{logger: logger}
}

// Subscribe appends fn to the subscriber list and returns an unsubscribe func.
func (b *Bus) Subscribe(fn Subscriber) Unsubscribe {
	b.mu.Lock()
	b.nextID++
	id := b.nextID
	b.subs = append(b.subs, subscription{id: id, fn: fn})
	b.mu.Unlock()
	return func() {
		b.mu.Lock()
		defer b.mu.Unlock()
		for i, s := range b.subs {
			if s.id == id {
				b.subs = append(b.subs[:i], b.subs[i+1:]...)
				return
			}
		}
	}
}

// Publish delivers ev to every current subscriber in registration order.
// ctx is carried for parity with the Go call shape; cancellation does not
// alter delivery, matching the source's synchronous dispatch. A nil *Bus is a
// valid no-op sink so callers (and the "never throws" tool pipeline) can
// publish unconditionally before P4 wires a real bus.
func (b *Bus) Publish(_ context.Context, ev protocol.Event) {
	if b == nil {
		return
	}
	// Snapshot under the lock: a subscriber may subscribe/unsubscribe while we
	// deliver, and concurrent agent runs publish from their own goroutines.
	b.mu.RLock()
	subs := append([]subscription(nil), b.subs...)
	b.mu.RUnlock()
	for _, s := range subs {
		b.deliver(s, ev)
	}
}

func (b *Bus) deliver(s subscription, ev protocol.Event) {
	defer func() {
		if r := recover(); r != nil && b.logger != nil {
			b.logger.Error("event subscriber panicked", "subscriber", s.id, "panic", r)
		}
	}()
	s.fn(ev)
}
