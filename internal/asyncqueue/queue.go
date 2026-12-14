// Package asyncqueue provides the unbounded FIFO used by the trace writer and
// per-connection outbound pumps. P1 deliberately keeps it unbounded for wire
// parity; bounding it is D5, deferred to P8.
package asyncqueue

import "sync"

type Queue[T any] struct {
	mu     sync.Mutex
	cond   *sync.Cond
	items  []T
	closed bool
}

func New[T any]() *Queue[T] {
	q := &Queue[T]{}
	q.cond = sync.NewCond(&q.mu)
	return q
}

// Push enqueues v without blocking. It returns false once Close has been called.
func (q *Queue[T]) Push(v T) bool {
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.closed {
		return false
	}
	q.items = append(q.items, v)
	q.cond.Signal()
	return true
}

// Pop blocks until an item is available or the queue is closed and drained.
func (q *Queue[T]) Pop() (T, bool) {
	q.mu.Lock()
	defer q.mu.Unlock()
	for len(q.items) == 0 {
		if q.closed {
			var zero T
			return zero, false
		}
		q.cond.Wait()
	}
	v := q.items[0]
	q.items[0] = *new(T)
	q.items = q.items[1:]
	return v, true
}

// Close stops accepting new items and wakes blocked consumers so they can
// drain the remainder before exiting.
func (q *Queue[T]) Close() {
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.closed {
		return
	}
	q.closed = true
	q.cond.Broadcast()
}
