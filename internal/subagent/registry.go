package subagent

import "sync"

// TaskEntry tracks a background child. The source keeps task+context forever
// (registry.py has no cleanup); Go keeps the finished output available to
// agent_result but drops the goroutine handle once done.
type TaskEntry struct {
	done      chan struct{}
	once      sync.Once
	out       RunOutput
	err       error
	cancelled bool
}

func newTaskEntry() *TaskEntry { return &TaskEntry{done: make(chan struct{})} }

func (e *TaskEntry) finish(out RunOutput, err error, cancelled bool) {
	e.out = out
	e.err = err
	e.cancelled = cancelled
	e.once.Do(func() { close(e.done) })
}

func (e *TaskEntry) wait() { <-e.done }

// BackgroundTaskRegistry mirrors core/subagent/registry.py with Go-safe locking.
type BackgroundTaskRegistry struct {
	mu    sync.Mutex
	tasks map[string]*TaskEntry
}

func NewRegistry() *BackgroundTaskRegistry {
	return &BackgroundTaskRegistry{tasks: map[string]*TaskEntry{}}
}

func (r *BackgroundTaskRegistry) register(runID string) *TaskEntry {
	e := newTaskEntry()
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

// CancelAll rejects every pending child on daemon shutdown (best effort).
func (r *BackgroundTaskRegistry) CancelAll() {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, e := range r.tasks {
		e.finish(RunOutput{}, nil, true)
	}
}
