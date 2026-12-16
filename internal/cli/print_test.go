package cli

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"kama/internal/protocol"
)

func rawEvent(t *testing.T, line string) protocol.Event {
	t.Helper()
	ev, err := protocol.DecodeRawEvent(json.RawMessage(line))
	if err != nil {
		t.Fatalf("decode event: %v", err)
	}
	return ev
}

func TestStdoutPrinterCases(t *testing.T) {
	tests := []struct {
		name    string
		events  []string
		wantOut string
		wantErr string
	}{
		{
			name:    "run.started",
			events:  []string{`{"type":"run.started","run_id":"r-1","goal":"g","ts":"t"}`},
			wantOut: "[run] r-1\n",
		},
		{
			name:    "step.started",
			events:  []string{`{"type":"step.started","run_id":"r","step":3,"ts":"t"}`},
			wantOut: "[step 3] planning...\n",
		},
		{
			name: "llm token then newline",
			events: []string{
				`{"type":"llm.token","run_id":"r","token":"hello","ts":"t"}`,
				`{"type":"step.started","run_id":"r","step":2,"ts":"t"}`,
			},
			wantOut: "hello\n[step 2] planning...\n",
		},
		{
			name:    "tool.call_started unicode",
			events:  []string{`{"type":"tool.call_started","run_id":"r","tool_use_id":"u","tool_name":"read_file","params":{"path":"中文.md"},"ts":"t"}`},
			wantOut: "[tool] read_file {\"path\": \"中文.md\"}\n",
		},
		{
			name:    "tool.call_finished",
			events:  []string{`{"type":"tool.call_finished","run_id":"r","tool_use_id":"u","tool_name":"bash","elapsed_ms":12,"output":"","ts":"t"}`},
			wantOut: "[tool] bash ✓  12ms\n",
		},
		{
			name:    "tool.call_failed",
			events:  []string{`{"type":"tool.call_failed","run_id":"r","tool_use_id":"u","tool_name":"bash","error_class":"runtime_error","error_message":"boom","elapsed_ms":1,"attempt":1,"ts":"t"}`},
			wantErr: "[tool] bash ✗  boom\n",
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			var out, errOut bytes.Buffer
			p := newStdoutPrinter(&out, &errOut)
			for _, line := range tc.events {
				p.Handle(rawEvent(t, line))
			}
			if out.String() != tc.wantOut {
				t.Errorf("stdout = %q, want %q", out.String(), tc.wantOut)
			}
			if errOut.String() != tc.wantErr {
				t.Errorf("stderr = %q, want %q", errOut.String(), tc.wantErr)
			}
		})
	}
}

func TestStdoutPrinterRunFinishedElapsed(t *testing.T) {
	var out, errOut bytes.Buffer
	p := newStdoutPrinter(&out, &errOut)
	base := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	now := base
	p.clock = func() time.Time { return now }
	p.Handle(rawEvent(t, `{"type":"run.started","run_id":"r","goal":"g","ts":"t"}`))
	now = base.Add(2500 * time.Millisecond)
	p.Handle(rawEvent(t, `{"type":"run.finished","run_id":"r","status":"success","steps":4,"ts":"t"}`))
	if got := out.String(); !strings.Contains(got, "[run] success  4 steps  2.5s") {
		t.Fatalf("output = %q", got)
	}
}

func TestPythonJSON(t *testing.T) {
	got := pythonJSON(json.RawMessage(`{"path":"a<b","n":1}`))
	want := `{"path": "a<b", "n": 1}`
	if got != want {
		t.Fatalf("pythonJSON = %q, want %q", got, want)
	}
}
