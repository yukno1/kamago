package eventbus

import (
	"context"
	"encoding/json"
	"os"
	"strings"
	"testing"

	"kama/internal/protocol"
)

func TestEventWriterFlushesEveryEventSynchronously(t *testing.T) {
	path := t.TempDir() + "/runs/r1/events.jsonl" // parent does not exist yet
	w := NewEventWriter(path)
	if err := w.Open(); err != nil {
		t.Fatal(err)
	}
	defer w.Close()
	bus := New(nil)
	unsub := w.Subscribe(bus)
	defer unsub()

	bus.Publish(context.Background(), protocol.RunStartedEvent{
		Type: "run.started", Run: "r1", Goal: "g", Ts: "ts1",
	})
	// Read before Close: the event must already be on disk.
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(string(raw)), "\n")
	if len(lines) != 1 {
		t.Fatalf("lines = %d", len(lines))
	}
	var got map[string]any
	if err := json.Unmarshal([]byte(lines[0]), &got); err != nil {
		t.Fatal(err)
	}
	if got["type"] != "run.started" || got["run_id"] != "r1" || got["goal"] != "g" {
		t.Fatalf("event = %#v", got)
	}
}

func TestEventWriterSwallowsWriteErrorsAfterClose(t *testing.T) {
	w := NewEventWriter(t.TempDir() + "/events.jsonl")
	if err := w.Open(); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	// Handle after close is a no-op, not a panic (source writer.py:33-34).
	w.Handle(protocol.RunStartedEvent{Type: "run.started", Run: "r", Ts: "t"})
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
}

func TestBusConcurrentPublishAndSubscribeIsRaceFree(t *testing.T) {
	bus := New(nil)
	done := make(chan struct{})
	go func() {
		for i := 0; i < 100; i++ {
			bus.Subscribe(func(protocol.Event) {})
		}
		close(done)
	}()
	for i := 0; i < 100; i++ {
		bus.Publish(context.Background(), protocol.RunStartedEvent{Type: "run.started", Run: "r"})
	}
	<-done
}
