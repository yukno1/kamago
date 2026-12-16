package agent

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"kama/internal/builtin"
	"kama/internal/config"
	"kama/internal/eventbus"
	"kama/internal/llm"
	"kama/internal/protocol"
	"kama/internal/task"
	"kama/internal/tools"
)

type runnerFakeProvider struct {
	responses []*llm.Response
	reqs      []llm.ChatRequest
	err       error
}

func (p *runnerFakeProvider) Chat(_ context.Context, req llm.ChatRequest) (*llm.Response, error) {
	p.reqs = append(p.reqs, req)
	if p.err != nil {
		return nil, p.err
	}
	if len(p.responses) == 0 {
		return &llm.Response{StopReason: "end_turn", Text: "done"}, nil
	}
	resp := p.responses[0]
	p.responses = p.responses[1:]
	return resp, nil
}

func resultText(text string) json.RawMessage {
	raw, _ := json.Marshal(text)
	return raw
}

func newTestRunner(t *testing.T, provider llm.Provider) (*Runner, *eventbus.Bus) {
	t.Helper()
	bus := eventbus.New(nil)
	cfg := config.Default()
	cfg.Trace.Enabled = false
	r := &Runner{
		Config: cfg, Bus: bus, RunsDir: filepath.Join(t.TempDir(), "runs"),
		ProviderFactory: func() (llm.Provider, error) { return provider, nil },
	}
	return r, bus
}

func testRunInput(goal, runID string) RunInput {
	return RunInput{
		Goal: goal, RunID: runID,
		TaskStoreFactory: func(dir string) (builtin.TaskStore, error) { return task.NewManager(dir) },
	}
}

func TestRunRegistersToolsInSourceOrder(t *testing.T) {
	provider := &runnerFakeProvider{}
	r, _ := newTestRunner(t, provider)
	outcome, err := r.Run(context.Background(), testRunInput("goal", "run-order"))
	if err != nil {
		t.Fatal(err)
	}
	if outcome.Status != "success" || outcome.Result != "done" {
		t.Fatalf("outcome = %+v", outcome)
	}
	if len(provider.reqs) != 1 {
		t.Fatalf("provider calls = %d", len(provider.reqs))
	}
	names := make([]string, 0)
	for _, s := range provider.reqs[0].ToolSchemas {
		names = append(names, s.Name)
	}
	want := []string{"read_file", "bash", "write_file", "list_dir",
		"task_create", "task_update", "task_list", "task_get"}
	if strings.Join(names, ",") != strings.Join(want, ",") {
		t.Fatalf("tool order = %v", names)
	}
	if !regexp.MustCompile(`^\d{8}-\d{6}-[0-9a-f]{6}$`).MatchString(NewRunID()) {
		t.Fatalf("run id = %q", NewRunID())
	}
}

func TestRunEmitsEventsAndEventFile(t *testing.T) {
	provider := &runnerFakeProvider{}
	r, bus := newTestRunner(t, provider)
	events := make([]string, 0)
	bus.Subscribe(func(ev protocol.Event) { events = append(events, ev.EventType()) })

	outcome, err := r.Run(context.Background(), testRunInput("goal", "run-events"))
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"run.started", "step.started", "step.finished", "run.finished"}
	if strings.Join(events, ",") != strings.Join(want, ",") {
		t.Fatalf("events = %v", events)
	}
	runDir := filepath.Join(r.RunsDir, "run-events")
	path := filepath.Join(runDir, "events.jsonl")
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), `"type":"run.finished"`) {
		t.Fatalf("events.jsonl = %s", raw)
	}
	if _, err := os.Stat(filepath.Join(runDir, ".tasks")); err != nil {
		t.Fatalf("task dir missing: %v", err)
	}
	if len(outcome.NewMessages) != 1 {
		t.Fatalf("new messages = %+v", outcome.NewMessages)
	}
}

func TestRunWhitelistAndNoteSinkRegistration(t *testing.T) {
	provider := &runnerFakeProvider{}
	r, _ := newTestRunner(t, provider)
	in := testRunInput("goal", "run-filter")
	in.Whitelist = []string{"read_file", "note_save"}
	in.NoteSink = &countingSink{}
	if _, err := r.Run(context.Background(), in); err != nil {
		t.Fatal(err)
	}
	names := make([]string, 0)
	for _, s := range provider.reqs[0].ToolSchemas {
		names = append(names, s.Name)
	}
	if strings.Join(names, ",") != "read_file,note_save" {
		t.Fatalf("filtered tools = %v", names)
	}
}

type countingSink struct{ calls int }

func (s *countingSink) AppendNote(string) error { s.calls++; return nil }

func TestRunProviderFailureMarksFailedButDoesNotFailRPC(t *testing.T) {
	provider := &runnerFakeProvider{err: errors.New("no key")}
	r, _ := newTestRunner(t, provider)
	outcome, err := r.Run(context.Background(), testRunInput("goal", "run-fail"))
	if err != nil {
		t.Fatalf("provider failure must be reflected in outcome: %v", err)
	}
	if outcome.Status != "failed" || outcome.Reason != "llm_error" {
		t.Fatalf("outcome = %+v", outcome)
	}
}

// shrinkingCompactor mirrors compact.Compactor.Compact: it replaces the whole
// history with the 2-message summary pair. This is what used to make the
// NewMessages slice go out of range.
type shrinkingCompactor struct{}

func (shrinkingCompactor) Compact(_ context.Context, ec *ExecutionContext, _ llm.Provider) error {
	ec.Messages = []llm.Message{
		{Role: "user", Content: resultText("summary")},
		{Role: "assistant", Content: resultText("continue")},
	}
	return nil
}

// TestMessageSuffixClampsOutOfRange pins Python's list[n:] semantics that the
// panic fix relies on: an out-of-range start yields an empty slice.
func TestMessageSuffixClampsOutOfRange(t *testing.T) {
	msgs := []llm.Message{{Role: "user"}, {Role: "assistant"}}
	if got := messageSuffix(msgs, 5); len(got) != 0 {
		t.Fatalf("out-of-range suffix = %v, want empty", got)
	}
	if got := messageSuffix(msgs, 1); len(got) != 1 || got[0].Role != "assistant" {
		t.Fatalf("in-range suffix = %v", got)
	}
}

// TestRunCompactionWithLongHistoryDoesNotPanic is the fault-injection
// regression for M1: a session with >2 history messages triggers auto-
// compaction, which shrinks ec.Messages to 2; computing NewMessages by raw
// slicing used to panic here.
func TestRunCompactionWithLongHistoryDoesNotPanic(t *testing.T) {
	provider := &runnerFakeProvider{responses: []*llm.Response{
		{StopReason: "tool_use", Usage: llm.UsageStats{ContextPct: 0.9}},
		{StopReason: "end_turn", Text: "done"},
	}}
	r, _ := newTestRunner(t, provider)
	r.Config.Compaction.AutoThreshold = 0.5
	r.Compactor = shrinkingCompactor{}

	in := testRunInput("goal", "run-compact-panic")
	in.History = []llm.Message{
		{Role: "user", Content: resultText("h1")},
		{Role: "assistant", Content: resultText("h2")},
		{Role: "user", Content: resultText("h3")},
		{Role: "assistant", Content: resultText("h4")},
	}
	outcome, err := r.Run(context.Background(), in)
	if err != nil {
		t.Fatal(err)
	}
	if outcome.Status != "success" {
		t.Fatalf("outcome = %+v", outcome)
	}
	// History (4) outlives the post-compaction list (3 after the final
	// assistant turn), so Python would yield [] and Go must not panic.
	if len(outcome.NewMessages) != 0 {
		t.Fatalf("new messages = %+v, want empty after compaction", outcome.NewMessages)
	}
}

func TestP5ToolsRegisteredInOrderAndWhitelisted(t *testing.T) {
	provider := &runnerFakeProvider{}
	r, _ := newTestRunner(t, provider)
	r.SubagentRunner = &SubagentRunner{ProviderFactory: func() (llm.Provider, error) { return provider, nil }, Config: config.Default()}

	// A minimal MCP-like tool supplied through the injected seam.
	fakeMCP := &stubTool{name: "srv__echo"}
	r.MCPTools = func() []tools.Tool { return []tools.Tool{fakeMCP} }

	in := testRunInput("goal", "run-p5")
	in.NoteSink = &stubNoteSink{}
	reg := r.buildRegistry(in, filepath.Join(t.TempDir(), ".tasks"), t.TempDir())
	var names []string
	for _, schema := range reg.ToolSchemas() {
		names = append(names, schema.Name)
	}
	want := []string{
		"read_file", "bash", "write_file", "list_dir",
		"task_create", "task_update", "task_list", "task_get", "note_save",
		"spawn_agent", "agent_result", "srv__echo",
	}
	if len(names) != len(want) {
		t.Fatalf("tool names = %v want %v", names, want)
	}
	for i := range want {
		if names[i] != want[i] {
			t.Fatalf("tool names = %v want %v", names, want)
		}
	}

	// Whitelist restricts P5 tools too.
	in.Whitelist = []string{"spawn_agent", "srv__echo"}
	reg = r.buildRegistry(in, filepath.Join(t.TempDir(), ".tasks"), t.TempDir())
	names = nil
	for _, schema := range reg.ToolSchemas() {
		names = append(names, schema.Name)
	}
	if len(names) != 2 || names[0] != "spawn_agent" || names[1] != "srv__echo" {
		t.Fatalf("whitelisted names = %v", names)
	}
}

type stubTool struct{ name string }

func (s *stubTool) Name() string                                      { return s.name }
func (s *stubTool) Description() string                               { return "stub" }
func (s *stubTool) InputSchema() json.RawMessage                      { return json.RawMessage(`{}`) }
func (s *stubTool) DecodeParams(json.RawMessage) (any, error)         { return map[string]any{}, nil }
func (s *stubTool) Invoke(context.Context, any) (tools.Result, error) { return tools.Result{}, nil }

type stubNoteSink struct{}

func (s *stubNoteSink) AppendNote(string) error { return nil }

func TestRunCancellationPropagatesAfterFinishedEvent(t *testing.T) {
	provider := &runnerFakeProvider{}
	r, bus := newTestRunner(t, provider)
	events := make([]string, 0)
	bus.Subscribe(func(ev protocol.Event) { events = append(events, ev.EventType()) })
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err := r.Run(ctx, testRunInput("goal", "run-cancel"))
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("error = %v", err)
	}
	if len(events) == 0 || events[len(events)-1] != "run.finished" {
		t.Fatalf("events = %v", events)
	}
}
