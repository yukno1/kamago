package eventbus

import (
	"encoding/json"
	"log/slog"
	"os"
	"path/filepath"
	"sync"

	"kama/internal/protocol"
)

// EventWriter mirrors core/events/writer.py:14-43. Unlike trace.Writer it is
// synchronous: every event is written and flushed before Publish returns, so
// events.jsonl is complete by the time run.finished is emitted (C6 replay).
// Write failures are logged and swallowed, never propagated to the bus.
type EventWriter struct {
	path   string
	mu     sync.Mutex
	file   *os.File
	logger *slog.Logger
}

// NewEventWriter constructs a writer for path without opening it.
func NewEventWriter(path string) *EventWriter {
	return NewEventWriterWithLogger(path, nil)
}

// NewEventWriterWithLogger allows the caller to supply a logger.
func NewEventWriterWithLogger(path string, logger *slog.Logger) *EventWriter {
	return &EventWriter{path: path, logger: logger}
}

// Open creates parent directories and opens the file in append mode.
func (w *EventWriter) Open() error {
	if err := os.MkdirAll(filepath.Dir(w.path), 0o755); err != nil {
		return err
	}
	f, err := os.OpenFile(w.path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		return err
	}
	w.file = f
	return nil
}

// Close flushes and closes the file. It is safe to call more than once.
func (w *EventWriter) Close() error {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.file == nil {
		return nil
	}
	err := w.file.Close()
	w.file = nil
	return err
}

// Handle implements Subscriber; it writes one JSON line per event.
func (w *EventWriter) Handle(ev protocol.Event) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.file == nil {
		return
	}
	raw, err := json.Marshal(ev.AsMap())
	if err != nil {
		if w.logger != nil {
			w.logger.Error("EventWriter: failed to encode event", "error", err)
		}
		return
	}
	if _, err := w.file.Write(append(raw, '\n')); err != nil {
		if w.logger != nil {
			w.logger.Error("EventWriter: failed to write event", "error", err)
		}
		return
	}
	if err := w.file.Sync(); err != nil && w.logger != nil {
		w.logger.Error("EventWriter: failed to flush event", "error", err)
	}
}

// Subscribe registers Handle on bus and returns the unsubscribe function.
// The caller must Open() before events arrive and Close() when done.
func (w *EventWriter) Subscribe(bus *Bus) Unsubscribe {
	return bus.Subscribe(w.Handle)
}
