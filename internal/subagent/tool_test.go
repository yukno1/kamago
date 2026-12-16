package subagent

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"kama/internal/agents"
	"kama/internal/builtin"
	"kama/internal/eventbus"
	"kama/internal/protocol"
	"kama/internal/tools"
)

type fakeRunner struct {
	mu     sync.Mutex
	calls  int
	out    RunOutput
	err    error
	delay  time.Duration
	inputs []RunInput
}

func (f *fakeRunner) RunChild(ctx context.Context, in RunInput) (RunOutput, error) {
	f.mu.Lock()
	f.calls++
	f.inputs = append(f.inputs, in)
	f.mu.Unlock()
	if f.delay > 0 {
		select {
		case <-time.After(f.delay):
		case <-ctx.Done():
			return RunOutput{}, ctx.Err()
		}
	}
	return f.out, f.err
}

func newTestTool(t *testing.T, runner Runner, depth int, tasks *BackgroundTaskRegistry) *SpawnAgentTool {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "runs")
	return NewSpawnAgentTool(SpawnOptions{
		Runner: runner, ParentBus: eventbus.New(nil), ParentRunID: "parent-run",
		MaxSteps: 10, Tasks: tasks, RunsDir: dir, SessionID: "sess-1",
		Depth: depth, Profiles: agents.New(t.TempDir(), t.TempDir()),
		TaskStore: func(dir string) (builtin.TaskStore, error) { return nil, errors.New("no tasks") },
	})
}

func invokeSpawn(t *testing.T, tool *SpawnAgentTool, params map[string]any) tools.Result {
	t.Helper()
	raw, _ := json.Marshal(params)
	p, err := tool.DecodeParams(raw)
	if err != nil {
		t.Fatal(err)
	}
	res, invokeErr := tool.Invoke(context.Background(), p)
	if invokeErr != nil {
		t.Fatal(invokeErr)
	}
	return res
}

func TestSpawnForegroundSuccessAndEvents(t *testing.T) {
	runner := &fakeRunner{out: RunOutput{Status: "success", Result: "done"}}
	tool := newTestTool(t, runner, 0, NewRegistry())
	var events []protocol.Event
	tool.opts.ParentBus.Subscribe(func(ev protocol.Event) { events = append(events, ev) })
	res := invokeSpawn(t, tool, map[string]any{"description": "do task", "prompt": "please do it"})
	if res.IsError || res.Content != "done" {
		t.Fatalf("foreground result = %+v", res)
	}
	if len(events) != 2 || events[0].EventType() != "subagent.started" || events[1].EventType() != "subagent.finished" {
		t.Fatalf("events = %v", events)
	}
	if runner.calls != 1 {
		t.Fatalf("runner calls = %d", runner.calls)
	}
}

func TestSpawnForegroundFailureAndEmptyResult(t *testing.T) {
	cases := []struct {
		out  RunOutput
		want string
	}{
		{RunOutput{Status: "failed", Reason: "llm_error"}, "Subagent failed (status=failed, reason=llm_error)"},
		{RunOutput{Status: "success", Result: ""}, noTextOutput},
	}
	for _, tc := range cases {
		tool := newTestTool(t, &fakeRunner{out: tc.out}, 0, NewRegistry())
		res := invokeSpawn(t, tool, map[string]any{"description": "task", "prompt": "go"})
		wantErr := tc.out.Status != "success"
		if res.IsError != wantErr {
			t.Fatalf("is_error = %v want %v for %+v", res.IsError, wantErr, tc.out)
		}
		if res.Content != tc.want {
			t.Fatalf("content = %q want %q", res.Content, tc.want)
		}
	}
}

func TestSpawnDepthLimitAndChildRegistry(t *testing.T) {
	tool := newTestTool(t, &fakeRunner{}, 2, NewRegistry())
	res := invokeSpawn(t, tool, map[string]any{"description": "task", "prompt": "go"})
	if !res.IsError || res.Content != nestingLimitMessage {
		t.Fatalf("depth limit result = %+v", res)
	}

	// At depth 0 the child registry contains nested spawn/agent_result; at
	// depth 1 it must not (source tool.py:257-272).
	tool0 := newTestTool(t, &fakeRunner{}, 0, NewRegistry())
	child := tool0.buildChildRegistry(eventbus.New(nil), "child", nil)
	if child.Get("spawn_agent") == nil || child.Get("agent_result") == nil {
		t.Fatal("depth-0 child registry missing nested tools")
	}
	tool1 := newTestTool(t, &fakeRunner{}, 1, NewRegistry())
	child1 := tool1.buildChildRegistry(eventbus.New(nil), "child", nil)
	if child1.Get("spawn_agent") != nil || child1.Get("agent_result") != nil {
		t.Fatal("depth-1 child registry must not contain nested tools")
	}

	// Profile allowlist filters child tools (agents loader is embedded).
	profile := agents.New(t.TempDir(), t.TempDir()).Load("planner")
	reg := tool0.buildChildRegistry(eventbus.New(nil), "child", profile)
	if reg.Get("read_file") == nil || reg.Get("write_file") != nil {
		t.Fatal("profile allowlist not applied to child registry")
	}
}

func TestBackgroundAndAgentResultBranches(t *testing.T) {
	tasks := NewRegistry()
	runner := &fakeRunner{out: RunOutput{Status: "success", Result: "bg done"}, delay: 150 * time.Millisecond}
	tool := newTestTool(t, runner, 0, tasks)
	res := invokeSpawn(t, tool, map[string]any{"description": "task", "prompt": "go", "run_in_background": true})
	if res.IsError || !strings.Contains(res.Content, "Subagent started in background. run_id=") {
		t.Fatalf("background result = %+v", res)
	}
	start := strings.Index(res.Content, "run_id=") + len("run_id=")
	id := res.Content[start : strings.Index(res.Content[start:], ".")+start]

	resultTool := NewAgentResultTool(tasks)
	raw, _ := json.Marshal(map[string]any{"run_id": id})
	params, _ := resultTool.DecodeParams(raw)
	got, _ := resultTool.Invoke(context.Background(), params)
	if got.Content != stillRunning {
		t.Fatalf("early agent_result = %+v", got)
	}
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		got, _ = resultTool.Invoke(context.Background(), params)
		if got.Content != stillRunning {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if got.Content != "bg done" {
		t.Fatalf("final agent_result = %+v", got)
	}

	// unknown run id branch
	raw, _ = json.Marshal(map[string]any{"run_id": "unknown"})
	params, _ = resultTool.DecodeParams(raw)
	got, _ = resultTool.Invoke(context.Background(), params)
	if !got.IsError || !strings.Contains(got.Content, "Unknown run_id: unknown") {
		t.Fatalf("unknown branch = %+v", got)
	}
}

func TestAgentResultCancelledAndExceptionBranches(t *testing.T) {
	tasks := NewRegistry()
	e := tasks.register("cancelled")
	e.finish(RunOutput{}, nil, true)
	rt := NewAgentResultTool(tasks)
	res, _ := rt.Invoke(context.Background(), "cancelled")
	if !res.IsError || res.Content != cancelledMessage {
		t.Fatalf("cancelled branch = %+v", res)
	}

	e2 := tasks.register("errored")
	e2.finish(RunOutput{}, errors.New("kaboom"), false)
	res, _ = rt.Invoke(context.Background(), "errored")
	if !res.IsError || !strings.Contains(res.Content, "Subagent raised an exception: kaboom") {
		t.Fatalf("exception branch = %+v", res)
	}

	e3 := tasks.register("empty")
	e3.finish(RunOutput{Status: "success"}, nil, false)
	res, _ = rt.Invoke(context.Background(), "empty")
	if res.Content != noTextResult {
		t.Fatalf("empty result branch = %+v", res)
	}
}

func TestCancelAllCancelsBackgroundChild(t *testing.T) {
	tasks := NewRegistry()
	runner := &fakeRunner{delay: 5 * time.Second, out: RunOutput{Status: "success", Result: "should not win"}}
	tool := newTestTool(t, runner, 0, tasks)
	res, _ := tool.Invoke(context.Background(), spawnParams{
		Description: "bg", Prompt: "work", RunInBackground: true,
	})
	if res.IsError {
		t.Fatalf("spawn = %+v", res)
	}
	start := strings.Index(res.Content, "run_id=") + len("run_id=")
	id := res.Content[start : strings.Index(res.Content[start:], ".")+start]

	tasks.CancelAll()
	rt := NewAgentResultTool(tasks)
	got, _ := rt.Invoke(context.Background(), id)
	if !got.IsError || got.Content != cancelledMessage {
		t.Fatalf("after CancelAll = %+v", got)
	}
}

func TestFinishFirstResultWins(t *testing.T) {
	e := newTaskEntry(context.Background())
	e.finish(RunOutput{Status: "success", Result: "real"}, nil, false)
	// A later CancelAll-style finish must not overwrite the real result.
	e.finish(RunOutput{}, nil, true)
	<-e.done
	if e.cancelled || e.out.Result != "real" {
		t.Fatalf("out=%+v cancelled=%v", e.out, e.cancelled)
	}
}
