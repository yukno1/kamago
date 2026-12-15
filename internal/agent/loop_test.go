package agent

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"kama/internal/eventbus"
	"kama/internal/llm"
	"kama/internal/protocol"
	"kama/internal/tools"
)

// ssotString loads a verbatim fixed string from the shared baseline, so a
// drift in a production constant is caught instead of mirrored by the test.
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

type fakeProvider struct {
	responses []*llm.Response
	err       error
	calls     int
	lastReq   llm.ChatRequest
}

func (f *fakeProvider) Chat(ctx context.Context, req llm.ChatRequest) (*llm.Response, error) {
	f.calls++
	f.lastReq = req
	if f.err != nil {
		return nil, f.err
	}
	i := f.calls - 1
	if i >= len(f.responses) {
		i = len(f.responses) - 1
	}
	if i < 0 {
		return &llm.Response{StopReason: "end_turn"}, nil
	}
	return f.responses[i], nil
}

func newLoop(p llm.Provider, bus *eventbus.Bus) *AgentLoop {
	reg := tools.NewRegistry()
	reg.Register(&noopTool{})
	return &AgentLoop{Provider: p, Registry: reg, Bus: bus}
}

type noopTool struct{}

func (*noopTool) Name() string                                  { return "echo" }
func (*noopTool) Description() string                           { return "echo" }
func (*noopTool) InputSchema() json.RawMessage                  { return json.RawMessage(`{"type":"object"}`) }
func (*noopTool) DecodeParams(raw json.RawMessage) (any, error) { return raw, nil }
func (*noopTool) Invoke(context.Context, any) (tools.Result, error) {
	return tools.Result{Content: "echoed"}, nil
}

func TestLoopEndTurnSuccess(t *testing.T) {
	bus := eventbus.New(nil)
	p := &fakeProvider{responses: []*llm.Response{{StopReason: "end_turn", Text: "final"}}}
	ec := NewExecutionContext("r", "g", 20, nil)
	if err := newLoop(p, bus).Run(context.Background(), ec); err != nil {
		t.Fatal(err)
	}
	if ec.Status != "success" || ec.Result != "final" || ec.Step != 1 {
		t.Fatalf("ec = %#v", ec)
	}
	if want := ssotString(t, "core/loop.py:89 => "); p.lastReq.System != want {
		t.Fatalf("system prompt = %q, want %q", p.lastReq.System, want)
	}
}

func TestLoopThinkingBlocksPreservedVerbatim(t *testing.T) {
	bus := eventbus.New(nil)
	thinking := json.RawMessage(`{"type":"thinking","thinking":"secret","signature":"sig=="}`)
	p := &fakeProvider{responses: []*llm.Response{{
		StopReason: "end_turn", Text: "ok", ThinkingBlocks: []json.RawMessage{thinking},
	}}}
	ec := NewExecutionContext("r", "g", 20, nil)
	if err := newLoop(p, bus).Run(context.Background(), ec); err != nil {
		t.Fatal(err)
	}
	blocks := msgContent(t, ec.Messages[1])
	if len(blocks) != 2 {
		t.Fatalf("blocks len = %d", len(blocks))
	}
	sig, _ := blocks[0]["signature"].(string)
	if blocks[0]["type"] != "thinking" || sig != "sig==" {
		t.Fatalf("thinking block not preserved: %#v", blocks[0])
	}
	if blocks[1]["type"] != "text" {
		t.Fatalf("second block = %#v", blocks[1])
	}
}

func TestLoopToolUseThenEndTurn(t *testing.T) {
	bus := eventbus.New(nil)
	tc := llm.ToolCallBlock{ID: "tu1", Name: "echo", Input: json.RawMessage(`{"x":1}`)}
	p := &fakeProvider{responses: []*llm.Response{
		{StopReason: "tool_use", ToolCalls: []llm.ToolCallBlock{tc}},
		{StopReason: "end_turn", Text: "done"},
	}}
	ec := NewExecutionContext("r", "g", 20, nil)
	if err := newLoop(p, bus).Run(context.Background(), ec); err != nil {
		t.Fatal(err)
	}
	if ec.Status != "success" || ec.Step != 2 {
		t.Fatalf("ec = %#v", ec)
	}
	// user message with a single tool_result must be appended after assistant
	found := false
	for _, m := range ec.Messages {
		if m.Role == "user" && string(m.Content) != `"g"` {
			blocks := msgContent(t, m)
			if len(blocks) == 1 && blocks[0]["type"] == "tool_result" {
				found = true
			}
		}
	}
	if !found {
		t.Fatalf("no tool_result message in %#v", ec.Messages)
	}
}

func TestLoopMaxSteps(t *testing.T) {
	bus := eventbus.New(nil)
	p := &fakeProvider{responses: []*llm.Response{{StopReason: "tool_use"}}}
	ec := NewExecutionContext("r", "g", 2, nil)
	if err := newLoop(p, bus).Run(context.Background(), ec); err != nil {
		t.Fatal(err)
	}
	if ec.Status != "failed" || ec.Reason != "exceeded_max_steps" || ec.Step != 2 {
		t.Fatalf("ec = %#v", ec)
	}
}

func TestLoopEndTurnWinsOverMaxSteps(t *testing.T) {
	bus := eventbus.New(nil)
	p := &fakeProvider{responses: []*llm.Response{{StopReason: "end_turn", Text: "win"}}}
	ec := NewExecutionContext("r", "g", 1, nil)
	if err := newLoop(p, bus).Run(context.Background(), ec); err != nil {
		t.Fatal(err)
	}
	if ec.Status != "success" || ec.Result != "win" {
		t.Fatalf("ec = %#v", ec)
	}
}

func TestLoopLLMErrorEndsRun(t *testing.T) {
	bus := eventbus.New(nil)
	p := &fakeProvider{err: errors.New("api down")}
	ec := NewExecutionContext("r", "g", 20, nil)
	if err := newLoop(p, bus).Run(context.Background(), ec); err != nil {
		t.Fatal(err)
	}
	if ec.Status != "failed" || ec.Reason != "llm_error" {
		t.Fatalf("ec = %#v", ec)
	}
}

func TestLoopCancellationRaised(t *testing.T) {
	bus := eventbus.New(nil)
	p := &fakeProvider{err: context.Canceled}
	ec := NewExecutionContext("r", "g", 20, nil)
	err := newLoop(p, bus).Run(context.Background(), ec)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want context.Canceled", err)
	}
	if ec.Status != "failed" || ec.Reason != "cancelled" {
		t.Fatalf("ec = %#v", ec)
	}
}

func TestLoopMaxTokensSyntheticResult(t *testing.T) {
	bus := eventbus.New(nil)
	tc := llm.ToolCallBlock{ID: "tu2", Name: "echo", Input: json.RawMessage(`{}`)}
	p := &fakeProvider{responses: []*llm.Response{
		{StopReason: "max_tokens", ToolCalls: []llm.ToolCallBlock{tc}},
		{StopReason: "end_turn", Text: "ok"},
	}}
	ec := NewExecutionContext("r", "g", 20, nil)
	if err := newLoop(p, bus).Run(context.Background(), ec); err != nil {
		t.Fatal(err)
	}
	wantMaxTokensError := ssotString(t, "core/loop.py:143 => ")
	found := false
	for _, m := range ec.Messages {
		var blocks []map[string]any
		if json.Unmarshal(m.Content, &blocks) != nil {
			continue // e.g. the initial string-content goal message
		}
		for _, b := range blocks {
			if s, _ := b["content"].(string); s == wantMaxTokensError {
				found = true
			}
		}
	}
	if !found {
		t.Fatalf("synthetic max_tokens result missing: %#v", ec.Messages)
	}
}

func TestLoopPublishesStepEvents(t *testing.T) {
	bus := eventbus.New(nil)
	var got []string
	bus.Subscribe(func(ev protocol.Event) { got = append(got, ev.EventType()) })
	p := &fakeProvider{responses: []*llm.Response{{StopReason: "end_turn", Text: "x"}}}
	ec := NewExecutionContext("r", "g", 20, nil)
	if err := newLoop(p, bus).Run(context.Background(), ec); err != nil {
		t.Fatal(err)
	}
	if len(got) < 2 || got[0] != "step.started" || got[len(got)-1] != "step.finished" {
		t.Fatalf("events = %v", got)
	}
}
