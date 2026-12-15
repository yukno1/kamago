package tools

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"kama/internal/eventbus"
	"kama/internal/llm"
	"kama/internal/protocol"
)

// ssotString loads a verbatim fixed string from the shared baseline, so a
// drift in the production constant is caught instead of mirrored by the test.
func ssotString(t *testing.T, marker string) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("..", "..", "testdata", "prompts", "fixed-strings.txt"))
	if err != nil {
		t.Fatal(err)
	}
	for _, line := range strings.Split(string(data), "\n") {
		if strings.HasPrefix(line, marker) {
			return strings.TrimPrefix(line, marker)
		}
	}
	t.Fatalf("fixed-strings.txt: marker %q not found", marker)
	return ""
}

// scriptTool is a Tool whose Invoke calls a scripted function and counts calls.
type scriptTool struct {
	name   string
	calls  int64 // atomic: Invoke may still be running when a timeout returns
	invoke func(ctx context.Context, n int) (Result, error)
}

func (s *scriptTool) callCount() int { return int(atomic.LoadInt64(&s.calls)) }

func (s *scriptTool) Name() string                 { return s.name }
func (s *scriptTool) Description() string          { return s.name }
func (s *scriptTool) InputSchema() json.RawMessage { return json.RawMessage(`{"type":"object"}`) }
func (s *scriptTool) DecodeParams(raw json.RawMessage) (any, error) {
	if string(raw) == `{"bad":true}` {
		return nil, errors.New("invalid params")
	}
	return raw, nil
}
func (s *scriptTool) Invoke(ctx context.Context, _ any) (Result, error) {
	n := int(atomic.AddInt64(&s.calls, 1))
	if s.invoke != nil {
		return s.invoke(ctx, n)
	}
	return Result{Content: "ok"}, nil
}

type fakeChecker struct {
	allowed  bool
	decision string
	awaited  bool
}

func (f *fakeChecker) CheckAndWait(ctx context.Context, runID, toolUseID, toolName, sessionID string, params map[string]any, emit func(protocol.Event)) (bool, string) {
	f.awaited = true
	emit(protocol.PermissionRequestedEvent{
		Type: "permission.requested", Run: runID, ToolUseID: toolUseID, Ts: protocol.NowISO(),
	})
	return f.allowed, f.decision
}

func noBackoff() []time.Duration { return []time.Duration{0, 0} }

func collectEvents(bus *eventbus.Bus) *[]string {
	var got []string
	bus.Subscribe(func(ev protocol.Event) { got = append(got, ev.EventType()) })
	return &got
}

func hasEvent(got *[]string, want string) bool {
	for _, e := range *got {
		if e == want {
			return true
		}
	}
	return false
}

func countEvent(got *[]string, want string) int {
	n := 0
	for _, e := range *got {
		if e == want {
			n++
		}
	}
	return n
}

func call(name string) llm.ToolCallBlock {
	return llm.ToolCallBlock{ID: "u1", Name: name, Input: json.RawMessage(`{"x":1}`)}
}

func TestInvokeToolUnknownTool(t *testing.T) {
	bus := eventbus.New(nil)
	got := collectEvents(bus)
	res := InvokeTool(context.Background(), NewRegistry(), call("nope"), bus, "r1", InvokeOptions{})
	if !res.IsError || res.ErrorType != "runtime_error" || res.Content != "unknown tool: nope" {
		t.Fatalf("res = %#v", res)
	}
	if !hasEvent(got, "tool.call_started") || !hasEvent(got, "tool.call_failed") {
		t.Fatalf("events = %v", *got)
	}
}

func TestInvokeToolSchemaErrorNoRetry(t *testing.T) {
	bus := eventbus.New(nil)
	tool := &scriptTool{name: "t"}
	reg := NewRegistry()
	reg.Register(tool)
	res := InvokeTool(context.Background(), reg, llm.ToolCallBlock{
		ID: "u1", Name: "t", Input: json.RawMessage(`{"bad":true}`),
	}, bus, "r1", InvokeOptions{Backoff: noBackoff()})
	if res.ErrorType != "schema_error" {
		t.Fatalf("error type = %q", res.ErrorType)
	}
	if tool.callCount() != 0 {
		t.Fatalf("schema error must not invoke tool, calls=%d", tool.callCount())
	}
}

func TestInvokeToolSuccess(t *testing.T) {
	bus := eventbus.New(nil)
	got := collectEvents(bus)
	tool := &scriptTool{name: "t", invoke: func(context.Context, int) (Result, error) {
		return Result{Content: "hello"}, nil
	}}
	reg := NewRegistry()
	reg.Register(tool)
	res := InvokeTool(context.Background(), reg, call("t"), bus, "r1", InvokeOptions{})
	if res.IsError || res.Content != "hello" {
		t.Fatalf("res = %#v", res)
	}
	if !hasEvent(got, "tool.call_finished") {
		t.Fatalf("missing finished event: %v", *got)
	}
}

func TestInvokeToolPermissionAutoAllowNoEvent(t *testing.T) {
	bus := eventbus.New(nil)
	got := collectEvents(bus)
	tool := &scriptTool{name: "t"}
	reg := NewRegistry()
	reg.Register(tool)
	checker := &fakeChecker{allowed: true, decision: "auto_allow"}
	res := InvokeTool(context.Background(), reg, call("t"), bus, "r1", InvokeOptions{Checker: checker})
	if res.IsError {
		t.Fatalf("res = %#v", res)
	}
	if !checker.awaited {
		t.Fatal("permission check not awaited")
	}
	if hasEvent(got, "permission.granted") {
		t.Fatalf("auto_allow must not emit permission.granted: %v", *got)
	}
}

func TestInvokeToolPermissionGrantedEvent(t *testing.T) {
	bus := eventbus.New(nil)
	got := collectEvents(bus)
	reg := NewRegistry()
	reg.Register(&scriptTool{name: "t"})
	checker := &fakeChecker{allowed: true, decision: "allow_once"}
	InvokeTool(context.Background(), reg, call("t"), bus, "r1", InvokeOptions{Checker: checker})
	if !hasEvent(got, "permission.granted") {
		t.Fatalf("allow_once must emit permission.granted: %v", *got)
	}
}

func TestInvokeToolPermissionAutoDenyNoEvent(t *testing.T) {
	bus := eventbus.New(nil)
	got := collectEvents(bus)
	reg := NewRegistry()
	reg.Register(&scriptTool{name: "t"})
	checker := &fakeChecker{allowed: false, decision: "auto_deny"}
	InvokeTool(context.Background(), reg, call("t"), bus, "r1", InvokeOptions{Checker: checker})
	if hasEvent(got, "permission.denied") {
		t.Fatalf("auto_deny must not emit permission.denied: %v", *got)
	}
}

func TestInvokeToolPermissionDenied(t *testing.T) {
	bus := eventbus.New(nil)
	got := collectEvents(bus)
	tool := &scriptTool{name: "t"}
	reg := NewRegistry()
	reg.Register(tool)
	checker := &fakeChecker{allowed: false, decision: "deny_once"}
	res := InvokeTool(context.Background(), reg, call("t"), bus, "r1", InvokeOptions{Checker: checker})
	wantDenial := ssotString(t, "core/tools/invocation.py:139 => ")
	if res.ErrorType != "permission_denied" || res.Content != wantDenial {
		t.Fatalf("res = %#v, want denial text %q", res, wantDenial)
	}
	if tool.callCount() != 0 {
		t.Fatalf("denied tool must not run, calls=%d", tool.callCount())
	}
	if !hasEvent(got, "permission.denied") {
		t.Fatalf("deny_once must emit permission.denied: %v", *got)
	}
}

func TestInvokeToolRuntimeRetryExhausted(t *testing.T) {
	bus := eventbus.New(nil)
	got := collectEvents(bus)
	tool := &scriptTool{name: "t", invoke: func(context.Context, int) (Result, error) {
		return Result{Content: "boom", IsError: true, ErrorType: "runtime_error"}, nil
	}}
	reg := NewRegistry()
	reg.Register(tool)
	res := InvokeTool(context.Background(), reg, call("t"), bus, "r1", InvokeOptions{Backoff: noBackoff()})
	if res.ErrorType != "runtime_error" {
		t.Fatalf("error type = %q", res.ErrorType)
	}
	if tool.callCount() != 3 {
		t.Fatalf("bash-style failure must be executed 3 times, calls=%d", tool.callCount())
	}
	if n := countEvent(got, "tool.call_failed"); n != 3 {
		t.Fatalf("tool.call_failed count = %d, want 3", n)
	}
}

func TestInvokeToolRateLimitedRetryThenSuccess(t *testing.T) {
	bus := eventbus.New(nil)
	tool := &scriptTool{name: "t", invoke: func(_ context.Context, n int) (Result, error) {
		if n == 1 {
			return Result{}, &RateLimitedError{Message: "slow down"}
		}
		return Result{Content: "done"}, nil
	}}
	reg := NewRegistry()
	reg.Register(tool)
	res := InvokeTool(context.Background(), reg, call("t"), bus, "r1", InvokeOptions{Backoff: noBackoff()})
	if res.IsError || res.Content != "done" {
		t.Fatalf("res = %#v", res)
	}
	if tool.callCount() != 2 {
		t.Fatalf("calls = %d, want 2", tool.callCount())
	}
}

func TestInvokeToolTimeoutNoRetry(t *testing.T) {
	bus := eventbus.New(nil)
	got := collectEvents(bus)
	tool := &scriptTool{name: "t", invoke: func(ctx context.Context, _ int) (Result, error) {
		<-ctx.Done()
		return Result{}, ctx.Err()
	}}
	reg := NewRegistry()
	reg.Register(tool)
	res := InvokeTool(context.Background(), reg, call("t"), bus, "r1", InvokeOptions{
		Timeout: 30 * time.Millisecond, Backoff: noBackoff(),
	})
	if res.ErrorType != "timeout" {
		t.Fatalf("error type = %q, want timeout", res.ErrorType)
	}
	if tool.callCount() != 1 {
		t.Fatalf("timeout must not be retried, calls=%d", tool.callCount())
	}
	if !hasEvent(got, "tool.call_failed") {
		t.Fatalf("missing failed event: %v", *got)
	}
}

type panicDecodeTool struct{ scriptTool }

func (p *panicDecodeTool) DecodeParams(json.RawMessage) (any, error) { panic("decode exploded") }

func TestInvokeToolNeverThrowsOnPanic(t *testing.T) {
	bus := eventbus.New(nil)
	got := collectEvents(bus)
	reg := NewRegistry()
	reg.Register(&panicDecodeTool{scriptTool{name: "t"}})
	res := InvokeTool(context.Background(), reg, call("t"), bus, "r1", InvokeOptions{})
	if !res.IsError || res.ErrorType != "runtime_error" {
		t.Fatalf("res = %#v, want runtime_error Result", res)
	}
	if !hasEvent(got, "tool.call_failed") {
		t.Fatalf("missing failed event after panic: %v", *got)
	}
}

func TestInvokeToolParentCancelIsNotTimeout(t *testing.T) {
	bus := eventbus.New(nil)
	ctx, cancel := context.WithCancel(context.Background())
	// Cancel while the tool is in flight (long per-attempt timeout).
	go func() {
		time.Sleep(20 * time.Millisecond)
		cancel()
	}()
	tool := &scriptTool{name: "t", invoke: func(ctx context.Context, _ int) (Result, error) {
		<-ctx.Done()
		return Result{}, ctx.Err()
	}}
	reg := NewRegistry()
	reg.Register(tool)
	res := InvokeTool(ctx, reg, call("t"), bus, "r1", InvokeOptions{
		Timeout: time.Second, Backoff: noBackoff(),
	})
	if res.ErrorType != "cancelled" {
		t.Fatalf("error type = %q, want cancelled", res.ErrorType)
	}
	if tool.callCount() != 1 {
		t.Fatalf("cancel must not be retried, calls=%d", tool.callCount())
	}
}

func TestInvokeToolCancelDuringBackoffNoNextAttempt(t *testing.T) {
	bus := eventbus.New(nil)
	var failures []protocol.ToolCallFailedEvent
	bus.Subscribe(func(ev protocol.Event) {
		if f, ok := ev.(protocol.ToolCallFailedEvent); ok {
			failures = append(failures, f)
		}
	})
	ctx, cancel := context.WithCancel(context.Background())
	tool := &scriptTool{name: "t", invoke: func(context.Context, int) (Result, error) {
		return Result{Content: "boom", IsError: true, ErrorType: "runtime_error"}, nil
	}}
	reg := NewRegistry()
	reg.Register(tool)
	// Cancel while waiting in retry backoff; a next attempt must not run.
	go func() {
		time.Sleep(20 * time.Millisecond)
		cancel()
	}()
	res := InvokeTool(ctx, reg, call("t"), bus, "r1", InvokeOptions{
		Backoff: []time.Duration{200 * time.Millisecond},
	})
	if res.ErrorType != "cancelled" {
		t.Fatalf("error type = %q, want cancelled", res.ErrorType)
	}
	if tool.callCount() != 1 {
		t.Fatalf("cancel during backoff must not run a 2nd attempt, calls=%d", tool.callCount())
	}
	// Deterministic proof no attempt 2 started: the terminal failure must be
	// tagged with attempt 1 (the goroutine/counter check alone can race).
	if len(failures) == 0 || failures[len(failures)-1].Attempt != 1 {
		t.Fatalf("terminal failure attempt = %v, want 1 (a 2nd attempt ran): %+v",
			failures[len(failures)-1].Attempt, failures)
	}
}
