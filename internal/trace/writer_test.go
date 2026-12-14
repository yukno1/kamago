package trace

import (
	"bufio"
	"encoding/json"
	"os"
	"testing"
)

func strPtr(s string) *string { return &s }

func TestWriterEmitsAllFiveKindsInOrder(t *testing.T) {
	dir := t.TempDir()
	w, path := NewWriterForTest(dir)
	if err := w.Start(); err != nil {
		t.Fatal(err)
	}
	kinds := []string{KindCommand, KindResponse, KindError, KindPush, KindEvent}
	for i, kind := range kinds {
		direction := Core
		switch kind {
		case KindCommand:
			direction = ClientToCore
		case KindResponse, KindError, KindPush:
			direction = CoreToClient
		}
		data, _ := json.Marshal(map[string]any{"i": i})
		w.Emit(Record{
			Ts:        "2026-01-01T00:00:00.000000+00:00",
			Direction: direction,
			Layer:     LayerIPC,
			Kind:      kind,
			RunID:     strPtr("run-1"),
			ClientID:  strPtr("127.0.0.1:1"),
			Data:      data,
		})
	}
	w.Stop()

	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	var got []Record
	for sc.Scan() {
		var r Record
		if err := json.Unmarshal(sc.Bytes(), &r); err != nil {
			t.Fatal(err)
		}
		got = append(got, r)
	}
	if len(got) != len(kinds) {
		t.Fatalf("got %d records, want %d", len(got), len(kinds))
	}
	for i, r := range got {
		if r.Kind != kinds[i] {
			t.Errorf("record %d kind=%q want %q", i, r.Kind, kinds[i])
		}
	}
}

func TestWriterAppendAcrossRestarts(t *testing.T) {
	dir := t.TempDir()
	_, path := NewWriterForTest(dir)
	for cycle := 0; cycle < 2; cycle++ {
		w := NewWriter(path)
		if err := w.Start(); err != nil {
			t.Fatal(err)
		}
		data, _ := json.Marshal(map[string]any{"cycle": cycle})
		w.Emit(Record{Ts: "t", Direction: Core, Layer: LayerEvent, Kind: KindEvent, Data: data})
		w.Stop()
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if len(raw) == 0 {
		t.Fatal("no data written")
	}
	count := 0
	for _, b := range raw {
		if b == '\n' {
			count++
		}
	}
	if count != 2 {
		t.Fatalf("lines=%d want 2", count)
	}
}

func TestWriterOptionalFieldsAreNull(t *testing.T) {
	dir := t.TempDir()
	w, path := NewWriterForTest(dir)
	if err := w.Start(); err != nil {
		t.Fatal(err)
	}
	w.Emit(Record{Ts: "t", Direction: Core, Layer: LayerEvent, Kind: KindEvent, Data: json.RawMessage(`{}`)})
	w.Stop()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"run_id", "step", "client_id"} {
		v, ok := m[key]
		if !ok || v != nil {
			t.Errorf("%s = %v (present=%v), want null", key, v, ok)
		}
	}
}
