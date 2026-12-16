package subagent

import (
	"context"
	"sync"
)

// TaskEntry tracks a background child. The source keeps task+context forever
// (registry.py has no cleanup); Go keeps the finished output available to
// agent_result but drops the goroutine handle once done.
type TaskEntry struct {
	done      chan struct{}
	once      sync.Once
	out       RunOutput
	err       error
	cancelled bool
	ctx       context.Context
	cancel    context.CancelFunc
}

func newTaskEntry(parent context.Context) *TaskEntry {
	ctx, cancel := context.WithCancel(parent)
	return &TaskEntry{done: make(chan struct{}), ctx: ctx, cancel: cancel}
}

// finish records the terminal state exactly once. All field writes are inside
// once.Do so a concurrent CancelAll cannot race with the child's own finish.
func (e *TaskEntry) finish(out RunOutput, err error, cancelled bool) {
	e.once.Do(func() {
		e.out = out
		e.err = err
		e.cancelled = cancelled
		close(e.done)
	})
}

func (e *TaskEntry) wait() { <-e.done }

// BackgroundTaskRegistry mirrors core/subagent/registry.py with Go-safe locking.
type BackgroundTaskRegistry struct {
	mu     sync.Mutex
	tasks  map[string]*TaskEntry
	ctx    context.Context
	cancel context.CancelFunc
}

func NewRegistry() *BackgroundTaskRegistry {
	ctx, cancel := context.WithCancel(context.Background())
	return &BackgroundTaskRegistry{tasks: map[string]*TaskEntry{}, ctx: ctx, cancel: cancel}
}

func (r *BackgroundTaskRegistry) register(runID string) *TaskEntry {
	e := newTaskEntry(r.ctx)
	r.mu.Lock()
	r.tasks[runID] = e
	r.mu.Unlock()
	return e
}

func (r *BackgroundTaskRegistry) get(runID string) (*TaskEntry, bool) {
	if r == nil {
		return nil, false
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	e, ok := r.tasks[runID]
	return e, ok
}

// CancelAll cancels every background child and marks it cancelled on daemon
// shutdown (best effort). The child's own finish becomes a no-op via once.Do.
func (r *BackgroundTaskRegistry) CancelAll() {
	if r == nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, e := range r.tasks {
		e.cancel()
		e.finish(RunOutput{}, nil, true)
	}
}
