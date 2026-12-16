package compact

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"kama/internal/agent"
	"kama/internal/eventbus"
	"kama/internal/llm"
	"kama/internal/protocol"
)

type fakeProvider struct {
	responses []*llm.Response
	err       error
	reqs      []llm.ChatRequest
}

func (f *fakeProvider) Chat(_ context.Context, req llm.ChatRequest) (*llm.Response, error) {
	f.reqs = append(f.reqs, req)
	if f.err != nil {
		return nil, f.err
	}
	return f.responses[0], nil
}

func ssotFile(t *testing.T, name string) string {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("..", "..", "testdata", "prompts", name))
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

func TestPromptLiteralsMatchSSOT(t *testing.T) {
	if CompactPrompt != ssotFile(t, "compact-prompt.txt") {
		t.Fatal("CompactPrompt drifted from testdata/prompts/compact-prompt.txt")
	}
	fixed := ssotFile(t, "fixed-strings.txt")
	for _, lit := range []string{CompactSystem, Continuation} {
		if !strings.Contains(fixed, lit) {
			t.Fatalf("literal %q missing from fixed-strings.txt", lit)
		}
	}
	if TruncationMarker(7) != "\n[... 7 chars omitted. Full output in run events.]" {
		t.Fatal("truncation marker drifted from budget.py")
	}
}

func TestCompactMessagesRequestShapeAndFocus(t *testing.T) {
	p := &fakeProvider{responses: []*llm.Response{{Text: "  summary\n", Usage: llm.UsageStats{OutputTokens: 12}}}}
	msgs := []llm.Message{{Role: "user", Content: rawString("hello")}}
	result, err := CompactMessages(context.Background(), msgs, p, "  files  ")
	if err != nil || result == nil {
		t.Fatalf("result=%v err=%v", result, err)
	}
	if result.SummaryText != "summary" || result.SummaryTokens != 12 {
		t.Fatalf("unexpected result %+v", result)
	}
	if len(p.reqs) != 1 {
		t.Fatalf("provider calls=%d", len(p.reqs))
	}
	req := p.reqs[0]
	if req.RunID != "compact" || req.Step != 0 || req.System != CompactSystem || req.Bus != nil {
		t.Fatalf("request shape wrong: %+v", req)
	}
	if len(req.ToolSchemas) != 0 {
		t.Fatalf("compaction must send empty tools: %d", len(req.ToolSchemas))
	}
	var userText string
	if err := jsonUnmarshalString(req.Messages[0].Content, &userText); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(userText, "\n\nIMPORTANT: Pay special attention to: files") {
		t.Fatalf("focus line missing: %q", userText)
	}
	if !strings.Contains(userText, "\n\n---\n\n[USER]\nhello") {
		t.Fatalf("history separator missing: %q", userText)
	}
}

func TestCompactMessagesFailurePaths(t *testing.T) {
	p := &fakeProvider{err: errors.New("boom")}
	got, err := CompactMessages(context.Background(), nil, p, "")
	if got != nil || err != nil {
		t.Fatalf("provider error must map to (nil, nil): %v %v", got, err)
	}
	p = &fakeProvider{responses: []*llm.Response{{Text: "   "}}}
	got, err = CompactMessages(context.Background(), nil, p, "")
	if got != nil || err != nil {
		t.Fatalf("empty summary must map to (nil, nil): %v %v", got, err)
	}
}

func TestCompactMessagesTokenFallback(t *testing.T) {
	p := &fakeProvider{responses: []*llm.Response{{Text: "abcdefgh"}}}
	got, err := CompactMessages(context.Background(), nil, p, "")
	if err != nil || got == nil {
		t.Fatalf("result=%v err=%v", got, err)
	}
	if got.SummaryTokens != 2 {
		t.Fatalf("summary tokens = %d, want 2", got.SummaryTokens)
	}
}

func jsonUnmarshalString(raw json.RawMessage, out *string) error {
	return json.Unmarshal(raw, out)
}

func TestMessagesToTextDropsThinkingAndRendersBlocks(t *testing.T) {
	msgs := []llm.Message{
		{Role: "assistant", Content: rawBlocks(
			map[string]any{"type": "thinking", "thinking": "secret"},
			map[string]any{"type": "tool_use", "id": "tu1", "name": "bash", "input": map[string]any{"cmd": "ls"}},
		)},
		{Role: "user", Content: rawBlocks(
			map[string]any{"type": "tool_result", "tool_use_id": "tu1", "content": "out"},
		)},
	}
	got := MessagesToText(msgs)
	if strings.Contains(got, "secret") || strings.Contains(got, "thinking") {
		t.Fatalf("thinking leaked: %q", got)
	}
	if !strings.Contains(got, "<tool_call name=bash id=tu1>") {
		t.Fatalf("tool_use rendering wrong: %q", got)
	}
	if !strings.Contains(got, "<tool_result id=tu1>\nout\n</tool_result>") {
		t.Fatalf("tool_result rendering wrong: %q", got)
	}
}

func TestCompactorRewritesContextWritesFileAndPublishes(t *testing.T) {
	dir := t.TempDir()
	bus := eventbus.New(nil)
	events := make([]protocol.Event, 0)
	bus.Subscribe(func(ev protocol.Event) { events = append(events, ev) })
	c := &Compactor{Bus: bus, SessionDir: dir, SessionID: "sess-x"}

	ec := agent.NewExecutionContext("run-1", "goal", 5, []llm.Message{{Role: "user", Content: rawString("hi")}})
	p := &fakeProvider{responses: []*llm.Response{{Text: "handoff", Usage: llm.UsageStats{OutputTokens: 3}}}}
	if err := c.Compact(context.Background(), ec, p); err != nil {
		t.Fatal(err)
	}
	if len(ec.Messages) != 2 || ec.Messages[0].Role != "user" || ec.Messages[1].Role != "assistant" {
		t.Fatalf("messages not replaced: %+v", ec.Messages)
	}
	var continuation string
	if err := jsonUnmarshalString(ec.Messages[1].Content, &continuation); err != nil || continuation != Continuation {
		t.Fatalf("continuation = %q err=%v", continuation, err)
	}
	entries, err := os.ReadDir(dir)
	if err != nil || len(entries) != 1 || !strings.HasPrefix(entries[0].Name(), "summary_") {
		t.Fatalf("summary file missing: %v %v", entries, err)
	}
	if len(events) != 1 || events[0].EventType() != "context.compacted" {
		t.Fatalf("events = %+v", events)
	}
}
