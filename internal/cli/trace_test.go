package cli

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"

	"kama/internal/trace"
)

func rec(kind string, data string) trace.Record {
	return trace.Record{
		Ts:        "2026-12-16T10:11:12.123456+00:00",
		Direction: trace.Core, Layer: trace.LayerEvent, Kind: kind,
		Data: json.RawMessage(data),
	}
}

func TestSummarizeTrace(t *testing.T) {
	tests := []struct{ name, kind, data, want string }{
		{"command", trace.KindCommand, `{"method":"agent.run","params":{"goal":"hello"}}`, `method=agent.run  goal="hello"`},
		{"response", trace.KindResponse, `{"result":{"run_id":"20261216-abcdef"}}`, `run_id=20261216`},
		{"error", trace.KindError, `{"error":{"code":-32010,"message":"missing"}}`, `code=-32010  missing`},
		{"push", trace.KindPush, `{"event_type":"run.started","sub_id":"sub-1"}`, `event=run.started  sub=sub-1`},
		{"event", trace.KindEvent, `{"type":"step.started"}`, `type=step.started`},
		{"api_call", trace.KindAPICall, `{"message_count":3,"tool_count":8}`, `msgs=3  tools=8`},
		{"api_response", trace.KindAPIResponse, `{"stop_reason":"end_turn","latency_ms":120,"usage":{"output_tokens":9}}`, `stop=end_turn  latency=120ms  out_tokens=9`},
		{"fallback", "other", `{"a":1}`, `{'a': 1}`},
		{"fallback strings and order", "other", `{"z":"hello","a":1,"m":null}`, `{'z': 'hello', 'a': 1, 'm': None}`},
		{"response no run_id", trace.KindResponse, `{"result":{"z":"v","a":2}}`, `{'z': 'v', 'a': 2}`},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := summarizeTrace(rec(tc.kind, tc.data)); got != tc.want {
				t.Fatalf("summarize = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestProcessTraceLineFilters(t *testing.T) {
	runID := "20261216-abcdef"
	lines := []string{
		`{"ts":"2026-12-16T10:11:12.123456+00:00","direction":"CORE","layer":"event","kind":"event","run_id":"20261216-abcdef","step":2,"data":{"type":"step.started"}}`,
		`{"ts":"2026-12-16T10:11:13.123456+00:00","direction":"CORE","layer":"llm","kind":"event","run_id":"other","data":{"type":"llm.token"}}`,
		`not-json`,
	}
	var out bytes.Buffer
	opts := traceOptions{RunID: &runID, Layer: "event", Direction: trace.Core}
	for _, line := range lines {
		processTraceLine(line, opts, &out)
	}
	got := out.String()
	if !strings.Contains(got, "run=20261216") || !strings.Contains(got, "step=2") {
		t.Fatalf("stdout = %q", got)
	}
	if strings.Contains(got, "llm.token") || strings.Contains(got, "other") {
		t.Fatalf("filter leaked: %q", got)
	}
	if !strings.Contains(got, "10:11:12.123") {
		t.Fatalf("timestamp not sliced: %q", got)
	}
	if !strings.Contains(got, traceBold+"CORE"+strings.Repeat(" ", 10)+traceReset) {
		t.Fatalf("ANSI formatting missing: %q", got)
	}

	out.Reset()
	for _, line := range lines[:1] {
		processTraceLine(line, traceOptions{Raw: true}, &out)
	}
	if strings.TrimSpace(out.String()) != strings.TrimSpace(lines[0]) {
		t.Fatalf("raw output = %q", out.String())
	}
}
