package subagent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"kama/internal/agents"
	"kama/internal/builtin"
	"kama/internal/eventbus"
	"kama/internal/protocol"
	"kama/internal/tools"
)

// Fixed strings from testdata/prompts/fixed-strings.txt (subagent/tool.py).
const (
	nestingLimitMessage = "Subagent nesting limit (2) reached; cannot spawn further subagents."
	noTextOutput        = "Subagent completed with no text output."
	noTextResult        = "Subagent completed with no text result."
	cancelledMessage    = "Subagent was cancelled."
	stillRunning        = "still running"
)

// ProfileLoader narrows agents.Loader for the consumer (subagent) so the
// concrete loader is injected at the composition root.
type ProfileLoader interface {
	Load(name string) *agents.AgentProfile
}

// TaskStoreFactory is the same narrow seam agent.RunInput uses; injected so
// subagent never imports internal/task.
type TaskStoreFactory func(dir string) (builtin.TaskStore, error)

// SpawnOptions carries the dependencies of a spawn_agent tool instance.
type SpawnOptions struct {
	Runner        Runner
	ParentBus     *eventbus.Bus
	ParentRunID   string
	Checker       tools.PermissionChecker
	MaxSteps      int
	Tasks         *BackgroundTaskRegistry
	RunsDir       string
	SessionID     string
	Depth         int
	Profiles      ProfileLoader
	TaskStore     TaskStoreFactory
	InvokeOptions tools.InvokeOptions
}

type spawnParams struct {
	Description     string `json:"description"`
	Prompt          string `json:"prompt"`
	RunInBackground bool   `json:"run_in_background"`
	SubagentType    string `json:"subagent_type"`
}

const spawnSchema = `{"type":"object","properties":{"description":{"type":"string","description":"3-5 word task description shown in progress display"},"prompt":{"type":"string","description":"Complete task description including all context the sub-agent needs. The sub-agent cannot see the parent conversation, so be explicit."},"run_in_background":{"type":"boolean","description":"When true, returns immediately with a run_id; use agent_result to poll."},"subagent_type":{"type":"string","description":"Agent role profile (planner/executor/reviewer). Leave empty for default."}},"required":["description","prompt"]}`

const spawnDescription = "Spawn an isolated sub-agent to handle a self-contained sub-task. " +
	"The sub-agent starts with a clean context containing only the provided prompt — " +
	"it does not inherit the current conversation history. " +
	"Use run_in_background=true to run in parallel; retrieve result later with agent_result."

// SpawnAgentTool mirrors core/subagent/tool.py:49-274.
type SpawnAgentTool struct {
	opts SpawnOptions
}

func NewSpawnAgentTool(opts SpawnOptions) *SpawnAgentTool { return &SpawnAgentTool{opts: opts} }

func (t *SpawnAgentTool) Name() string                 { return "spawn_agent" }
func (t *SpawnAgentTool) Description() string          { return spawnDescription }
func (t *SpawnAgentTool) InputSchema() json.RawMessage { return json.RawMessage(spawnSchema) }

func (t *SpawnAgentTool) DecodeParams(raw json.RawMessage) (any, error) {
	var p spawnParams
	if len(raw) > 0 && string(raw) != "null" {
		if err := json.Unmarshal(raw, &p); err != nil {
			return p, fmt.Errorf("invalid params: %v", err)
		}
	}
	// Python's SpawnAgentParams declares plain str fields with no validators,
	// so empty strings are accepted; only key presence is required (schema
	// "required"). Match that contract instead of rejecting blanks.
	var keys map[string]json.RawMessage
	if len(raw) > 0 && string(raw) != "null" {
		if err := json.Unmarshal(raw, &keys); err == nil {
			if _, ok := keys["description"]; !ok {
				return p, errors.New("description is required")
			}
			if _, ok := keys["prompt"]; !ok {
				return p, errors.New("prompt is required")
			}
		}
	}
	return p, nil
}

// Invoke never returns an error; all failures are error-typed results.
func (t *SpawnAgentTool) Invoke(ctx context.Context, params any) (res tools.Result, _ error) {
	defer func() {
		if r := recover(); r != nil {
			res = tools.Result{Content: fmt.Sprintf("spawn_agent error: %v", r), IsError: true, ErrorType: "runtime_error"}
		}
	}()
	p, _ := params.(spawnParams)
	if t.opts.Depth >= 2 {
		return tools.Result{Content: nestingLimitMessage, IsError: true, ErrorType: "runtime_error"}, nil
	}
	if p.RunInBackground && t.opts.Tasks == nil {
		return tools.Result{
			Content: "background subagents unavailable: task registry not configured",
			IsError: true, ErrorType: "runtime_error",
		}, nil
	}

	var profile *agents.AgentProfile
	if p.SubagentType != "" && t.opts.Profiles != nil {
		profile = t.opts.Profiles.Load(p.SubagentType)
	}

	childRunID := newRunID()
	childBus := eventbus.New(nil)
	// Bridge every child event to the parent bus verbatim (tool.py:132-136).
	childBus.Subscribe(func(ev protocol.Event) { t.opts.ParentBus.Publish(ctx, ev) })

	childRegistry := t.buildChildRegistry(childBus, childRunID, profile)
	in := RunInput{
		RunID: childRunID, Goal: p.Prompt, MaxSteps: t.opts.MaxSteps,
		SystemOverride: "",
		Bus:            childBus, Registry: childRegistry, Checker: t.opts.Checker,
		SessionID: t.opts.SessionID, EventsPath: "",
		InvokeOptions: t.opts.InvokeOptions,
	}
	if profile != nil {
		in.SystemOverride = profile.SystemPrompt
	}

	t.opts.ParentBus.Publish(ctx, protocol.SubagentStartedEvent{
		Type: "subagent.started", Run: childRunID, ParentRunID: t.opts.ParentRunID,
		Description: p.Description, Ts: protocol.NowISO(),
	})
	childPath := filepath.Join(t.opts.RunsDir, childRunID)
	if err := os.MkdirAll(childPath, 0o755); err != nil {
		return tools.Result{Content: err.Error(), IsError: true, ErrorType: "runtime_error"}, nil
	}
	in.EventsPath = filepath.Join(childPath, "events.jsonl")

	if p.RunInBackground {
		entry := t.opts.Tasks.register(childRunID)
		go func() {
			// Derive from the registry context so CancelAll can abort the
			// child on daemon shutdown; it is independent of the spawning
			// request ctx by design (background = fire-and-forget).
			bgCtx := entry.ctx
			bgOut, bgErr := t.opts.Runner.RunChild(bgCtx, in)
			if bgCtx.Err() == nil {
				t.publishFinished(bgCtx, childRunID, bgOut)
			}
			entry.finish(bgOut, bgErr, errors.Is(bgErr, context.Canceled))
		}()
		return tools.Result{Content: fmt.Sprintf(
			"Subagent started in background. run_id=%s. Use agent_result(run_id='%s') to retrieve result.",
			childRunID, childRunID)}, nil
	}

	out, err := t.opts.Runner.RunChild(ctx, in)
	_ = err
	t.publishFinished(ctx, childRunID, out)
	if out.Status == "success" {
		result := out.Result
		if result == "" {
			result = noTextOutput
		}
		return tools.Result{Content: result}, nil
	}
	result := out.Result
	if result == "" {
		result = fmt.Sprintf("Subagent failed (status=%s, reason=%s)", out.Status, out.Reason)
	}
	return tools.Result{Content: result, IsError: true, ErrorType: "runtime_error"}, nil
}

func (t *SpawnAgentTool) publishFinished(ctx context.Context, runID string, out RunOutput) {
	t.opts.ParentBus.Publish(ctx, protocol.SubagentFinishedEvent{
		Type: "subagent.finished", Run: runID, ParentRunID: t.opts.ParentRunID,
		Status: out.Status, Ts: protocol.NowISO(),
	})
}

// buildChildRegistry follows tool.py:221-274: the four base tools + four task
// tools filtered by the profile allowlist; nested spawn/agent_result only when
// depth < 1. MCP tools are never included in a child registry.
func (t *SpawnAgentTool) buildChildRegistry(childBus *eventbus.Bus, childRunID string, profile *agents.AgentProfile) *tools.Registry {
	var allowed map[string]bool
	if profile != nil && len(profile.AllowedTools) > 0 {
		allowed = map[string]bool{}
		for _, name := range profile.AllowedTools {
			allowed[name] = true
		}
	}
	ok := func(name string) bool { return allowed == nil || allowed[name] }

	reg := tools.NewRegistry()
	for _, tool := range []tools.Tool{
		builtin.NewReadFileTool(), builtin.NewBashTool(),
		builtin.NewWriteFileTool(), builtin.NewListDirTool(),
	} {
		if ok(tool.Name()) {
			reg.Register(tool)
		}
	}
	if t.opts.TaskStore != nil {
		if store, err := t.opts.TaskStore(filepath.Join(t.opts.RunsDir, childRunID, ".tasks")); err == nil {
			for _, tool := range []tools.Tool{
				builtin.NewTaskCreateTool(store), builtin.NewTaskUpdateTool(store),
				builtin.NewTaskListTool(store), builtin.NewTaskGetTool(store),
			} {
				if ok(tool.Name()) {
					reg.Register(tool)
				}
			}
		}
	}
	if t.opts.Depth < 1 {
		if ok("spawn_agent") {
			nestedOpts := t.opts
			nestedOpts.ParentBus = childBus
			nestedOpts.ParentRunID = childRunID
			nestedOpts.Depth = t.opts.Depth + 1
			reg.Register(NewSpawnAgentTool(nestedOpts))
		}
		if ok("agent_result") {
			reg.Register(NewAgentResultTool(t.opts.Tasks))
		}
	}
	return reg
}

// newRunID delegates to the shared canonical implementation in protocol.
func newRunID() string { return protocol.NewRunID() }

// AgentResultTool mirrors core/subagent/tool.py:282-328.
type AgentResultTool struct {
	tasks *BackgroundTaskRegistry
}

func NewAgentResultTool(tasks *BackgroundTaskRegistry) *AgentResultTool {
	return &AgentResultTool{tasks: tasks}
}

func (t *AgentResultTool) Name() string { return "agent_result" }
func (t *AgentResultTool) Description() string {
	return "Retrieve the result of a background sub-agent previously started with spawn_agent. Returns 'still running' if the sub-agent has not yet completed."
}
func (t *AgentResultTool) InputSchema() json.RawMessage {
	return json.RawMessage(`{"type":"object","properties":{"run_id":{"type":"string","description":"The run_id returned by spawn_agent(run_in_background=true)"}},"required":["run_id"]}`)
}

func (t *AgentResultTool) DecodeParams(raw json.RawMessage) (any, error) {
	var p struct {
		RunID string `json:"run_id"`
	}
	if len(raw) > 0 && string(raw) != "null" {
		if err := json.Unmarshal(raw, &p); err != nil {
			return p, fmt.Errorf("invalid params: %v", err)
		}
	}
	if p.RunID == "" {
		return p, errors.New("run_id is required")
	}
	return p.RunID, nil
}

func (t *AgentResultTool) Invoke(ctx context.Context, params any) (res tools.Result, _ error) {
	runID, _ := params.(string)
	entry, ok := t.tasks.get(runID)
	if !ok {
		return tools.Result{
			Content: fmt.Sprintf("Unknown run_id: %s. Only background subagents can be queried.", runID),
			IsError: true, ErrorType: "runtime_error",
		}, nil
	}
	select {
	case <-entry.done:
		// task finished, collect below
	default:
		// source polls without waiting (tool.py:315-316)
		return tools.Result{Content: stillRunning}, nil
	}
	if entry.cancelled {
		return tools.Result{Content: cancelledMessage, IsError: true, ErrorType: "runtime_error"}, nil
	}
	if entry.err != nil {
		return tools.Result{
			Content: fmt.Sprintf("Subagent raised an exception: %v", entry.err),
			IsError: true, ErrorType: "runtime_error",
		}, nil
	}
	result := entry.out.Result
	if result == "" {
		result = noTextResult
	}
	return tools.Result{Content: result}, nil
}
