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
	if !regexp.MustCompile(`^\d{8}-\d{6}-[0-9a-f]{6}$`).MatchString("20261215-120000-abcdef") {
		t.Fatal("bad run id fixture regex")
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
