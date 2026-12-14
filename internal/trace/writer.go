// Package trace mirrors core/trace/writer.py: a non-blocking emit API backed
// by one drain goroutine that appends and flushes every record.
package trace

import (
	"encoding/json"
	"os"
	"path/filepath"
	"sync"

	"kama/internal/asyncqueue"
)

type Writer struct {
	path string
	q    *asyncqueue.Queue[Record]
	done chan struct{}
	mu   sync.Mutex
	open bool
}

func NewWriter(path string) *Writer {
	return &Writer{path: path, q: asyncqueue.New[Record](), done: make(chan struct{})}
}

// Start creates parent directories and launches the drain goroutine.
func (w *Writer) Start() error {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.open {
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(w.path), 0o755); err != nil {
		return err
	}
	w.open = true
	go w.drain()
	return nil
}

// Emit never blocks: P1 uses an unbounded queue (D5 deferred to P8).
func (w *Writer) Emit(r Record) {
	w.q.Push(r)
}

// Stop closes the queue and waits for all queued records to be written.
func (w *Writer) Stop() {
	w.mu.Lock()
	open := w.open
	w.mu.Unlock()
	if !open {
		return
	}
	w.q.Close()
	<-w.done
	w.mu.Lock()
	w.open = false
	w.mu.Unlock()
}

func (w *Writer) drain() {
	defer close(w.done)
	f, err := os.OpenFile(w.path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		// Source swallows writer errors; keep draining so producers never block.
		for {
			if _, ok := w.q.Pop(); !ok {
				return
			}
		}
	}
	defer f.Close()
	for {
		r, ok := w.q.Pop()
		if !ok {
			return
		}
		raw, err := json.Marshal(r)
		if err != nil {
			continue
		}
		_, _ = f.Write(append(raw, '\n'))
		_ = f.Sync()
	}
}

// NewWriterForTest creates a writer whose output is a temp file.
func NewWriterForTest(dir string) (*Writer, string) {
	path := filepath.Join(dir, "daemon.jsonl")
	return NewWriter(path), path
}
