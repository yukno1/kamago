package protocol

import (
	"bufio"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

// goldenRoot locates the repo-level testdata/golden from any package cwd.
func goldenRoot(t *testing.T) string {
	t.Helper()
	dir, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 6; i++ {
		candidate := filepath.Join(dir, "testdata", "golden")
		if _, err := os.Stat(candidate); err == nil {
			return candidate
		}
		dir = filepath.Dir(dir)
	}
	t.Fatal("testdata/golden not found")
	return ""
}

func readLines(t *testing.T, path string) []string {
	t.Helper()
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	var out []string
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 64*1024), 1024*1024)
	for sc.Scan() {
		if line := sc.Text(); line != "" {
			out = append(out, line)
		}
	}
	if err := sc.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}

func asAnyMap(t *testing.T, v any) map[string]any {
	t.Helper()
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatal(err)
	}
	return m
}

func TestGoldenEventsRoundTrip(t *testing.T) {
	lines := readLines(t, filepath.Join(goldenRoot(t), "events.jsonl"))
	if len(lines) != 24 {
		t.Fatalf("golden events = %d lines, want 24", len(lines))
	}
	for i, line := range lines {
		var probe struct {
			Type string `json:"type"`
		}
		if err := json.Unmarshal([]byte(line), &probe); err != nil {
			t.Fatalf("line %d: %v", i+1, err)
		}
		ev, err := DecodeEvent(probe.Type, json.RawMessage(line))
		if err != nil {
			t.Fatalf("line %d (%s): decode: %v", i+1, probe.Type, err)
		}
		if ev.EventType() != probe.Type {
			t.Fatalf("line %d: EventType=%q want %q", i+1, ev.EventType(), probe.Type)
		}
		var want map[string]any
		if err := json.Unmarshal([]byte(line), &want); err != nil {
			t.Fatal(err)
		}
		got := ev.AsMap()
		if !reflect.DeepEqual(want, got) {
			t.Errorf("line %d (%s):\n got  %v\n want %v", i+1, probe.Type, got, want)
		}
	}
	if got := len(EventTypes()); got != 24 {
		t.Fatalf("registered event types = %d, want 24", got)
	}
}

func TestGoldenCommandsAndResultsRoundTrip(t *testing.T) {
	lines := readLines(t, filepath.Join(goldenRoot(t), "commands.jsonl"))
	if len(lines) != 18 {
		t.Fatalf("golden commands = %d lines, want 18", len(lines))
	}
	for i := 0; i < len(lines); i += 2 {
		method, err := MethodOfCommand(json.RawMessage(lines[i]))
		if err != nil {
			t.Fatalf("line %d: %v", i+1, err)
		}
		params, err := DecodeCommand(method, json.RawMessage(lines[i]))
		if err != nil {
			t.Fatalf("line %d (%s): decode params: %v", i+1, method, err)
		}
		gotParams := asAnyMap(t, params)
		var wantCommand map[string]any
		if err := json.Unmarshal([]byte(lines[i]), &wantCommand); err != nil {
			t.Fatal(err)
		}
		delete(wantCommand, "type") // param structs deliberately have no type field
		if !reflect.DeepEqual(wantCommand, gotParams) {
			t.Errorf("line %d (%s) params:\n got  %v\n want %v", i+1, method, gotParams, wantCommand)
		}

		result, err := DecodeResult(method, json.RawMessage(lines[i+1]))
		if err != nil {
			t.Fatalf("line %d (%s): decode result: %v", i+2, method, err)
		}
		gotResult := asAnyMap(t, result)
		var wantResult map[string]any
		if err := json.Unmarshal([]byte(lines[i+1]), &wantResult); err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(wantResult, gotResult) {
			t.Errorf("line %d (%s) result:\n got  %v\n want %v", i+2, method, gotResult, wantResult)
		}
	}
}

func TestNowISOFormat(t *testing.T) {
	got := NowISO()
	// Python isoformat: 2026-01-01T00:00:00.000000+00:00 (26 chars, fixed suffix).
	if len(got) != 32 {
		t.Fatalf("NowISO() = %q, len=%d want 32", got, len(got))
	}
	if got[len(got)-6:] != "+00:00" {
		t.Fatalf("NowISO() = %q, want +00:00 suffix", got)
	}
}

func TestDecodeCommandIgnoresTypeAndAppliesDefaults(t *testing.T) {
	// Source routes on method only; params.type must have no effect.
	raw := json.RawMessage(`{"type":"bogus.type","client":123}`)
	got, err := DecodeCommand(MethodPing, raw)
	if err != nil {
		t.Fatal(err)
	}
	p := got.(PingParams)
	if p.Client != "unknown" {
		t.Fatalf("client = %q, want 'unknown' when wrong type", p.Client)
	}

	raw = json.RawMessage(`{"topics":["run.*"]}`)
	got, err = DecodeCommand(MethodSubscribe, raw)
	if err != nil {
		t.Fatal(err)
	}
	s := got.(SubscribeParams)
	if s.Scope != "global" || s.ReplayFromRun != nil {
		t.Fatalf("subscribe defaults = %+v", s)
	}
}
