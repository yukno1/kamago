package agent

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"time"

	"kama/internal/builtin"
	"kama/internal/config"
	"kama/internal/eventbus"
	"kama/internal/llm"
	"kama/internal/protocol"
	"kama/internal/subagent"
	"kama/internal/tools"
	"kama/internal/trace"
)

// RunInput carries everything AgentRunner.run_and_capture receives from the
// composition root. It deliberately uses only leaf types: agent must not
// import internal/session, internal/task or internal/app.
type RunInput struct {
	RunID            string
	Goal             string
	SessionID        string
	SessionDir       string // compaction summary target for session runs
	RunDir           string // optional; defaults to <runsRoot>/<run_id>
	SystemOverride   string
	Whitelist        []string
	History          []llm.Message
	Notes            string
	GlobalContext    string
	ProjectContext   string
	NoteSink         builtin.NoteSink
	TaskStoreFactory func(dir string) (builtin.TaskStore, error)
}

// RunOutcome mirrors core/runner.py:47-51. NewMessages are the messages
// appended after prefill; the session layer persists them with the run_id.
type RunOutcome struct {
	Status      string
	Result      string
	Reason      string
	NewMessages []llm.Message
}

// Runner assembles one run: paths, context, tools, provider and event writer.
type Runner struct {
	Config           *config.Config
	Bus              *eventbus.Bus
	ProviderFactory  func() (llm.Provider, error)
	RunsDir          string
	Trace            *trace.Writer
	Checker          tools.PermissionChecker
	Compactor        Compactor
	CompactorFactory func(sessionID, sessionDir string) Compactor
	Logger           *slog.Logger

	// P5 seams. All are leaf-typed interfaces injected by app; nil means the
	// corresponding capability is disabled (keeps P0-P4 callers compiling).
	SubagentRunner   subagent.Runner
	SubagentTasks    *subagent.BackgroundTaskRegistry
	ProfileLoader    subagent.ProfileLoader
	TaskStoreFactory func(dir string) (builtin.TaskStore, error)
	MCPTools         func() []tools.Tool
}

// NewRunID returns the UTC "YYYYMMDD-HHMMSS-<6 hex>" form from core/runs.py.
func NewRunID() string {
	raw := make([]byte, 4)
	if _, err := rand.Read(raw); err != nil {
		return time.Now().UTC().Format("20060102-150405") + "-000000"
	}
	return time.Now().UTC().Format("20060102-150405") + "-" + hex.EncodeToString(raw)[:6]
}

// NewUUIDHex returns a 32-char hex string with uuid4 version/variant bits,
// matching uuid.uuid4().hex used by the Python session manager.
func NewUUIDHex() string {
	raw := make([]byte, 16)
	if _, err := rand.Read(raw); err != nil {
		for i := range raw {
			raw[i] = byte(time.Now().UnixNano() >> uint(i*7))
		}
	}
	raw[6] = (raw[6] & 0x0f) | 0x40
	raw[8] = (raw[8] & 0x3f) | 0x80
	return hex.EncodeToString(raw)
}

// Run executes one full run and returns its outcome. Cancellation is returned
// as an error only after run.finished has been published, matching the
// source's "emit then re-raise" order (runner.py:242-256).
func (r *Runner) Run(ctx context.Context, in RunInput) (RunOutcome, error) {
	runID := in.RunID
	if runID == "" {
		runID = NewRunID()
	}
	runDir := in.RunDir
	if runDir == "" {
		runDir = filepath.Join(r.RunsDir, runID)
	}
	if err := os.MkdirAll(runDir, 0o755); err != nil {
		return RunOutcome{}, err
	}

	// Non-session runs treat the goal as the first history message, so it is
	// never counted as a new message (runner.py:160 and :183).
	history := in.History
	if len(history) == 0 {
		history = []llm.Message{{Role: "user", Content: json.RawMessage(mustJSON(in.Goal))}}
	}
	ec := NewExecutionContext(runID, in.Goal, r.Config.Agent.MaxSteps, history)
	ec.SessionNotes = in.Notes
	ec.GlobalContext = in.GlobalContext
	ec.ProjectContext = in.ProjectContext
	ec.SystemPromptOverride = in.SystemOverride

	writer := eventbus.NewEventWriter(filepath.Join(runDir, "events.jsonl"))
	if err := writer.Open(); err != nil {
		return RunOutcome{}, err
	}
	unsubscribe := writer.Subscribe(r.Bus)
	defer func() {
		unsubscribe()
		_ = writer.Close()
	}()

	r.Bus.Publish(ctx, protocol.RunStartedEvent{
		Type: "run.started", Run: runID, Goal: in.Goal, Ts: protocol.NowISO(),
	})

	var runErr error
	if ctx.Err() != nil {
		runErr = ctx.Err()
	} else {
		runErr = r.execute(ctx, runID, runDir, in, ec)
	}
	if errors.Is(runErr, context.Canceled) && !ec.IsDone() {
		ec.MarkFailed("cancelled")
	} else if runErr != nil && !ec.IsDone() {
		ec.MarkFailed("llm_error")
	}

	r.Bus.Publish(ctx, protocol.RunFinishedEvent{
		Type:   "run.finished",
		Run:    runID,
		Status: ec.Status,
		Reason: stringPtrOrNil(ec.Reason),
		Steps:  ec.Step,
		Ts:     protocol.NowISO(),
	})

	// Python's context.messages[prefill_len:] yields [] when the slice was
	// shrunk by compaction (compactor.go rewrites to a 2-message pair). Go
	// would panic on an out-of-range start, so clamp like Python instead.
	outcome := RunOutcome{
		Status: ec.Status, Result: ec.Result, Reason: ec.Reason,
		NewMessages: messageSuffix(ec.Messages, len(history)),
	}
	if errors.Is(runErr, context.Canceled) {
		return outcome, runErr
	}
	if runErr != nil {
		// Source logs the exception before returning the failed outcome
		// (runner.py:235-240); keep the same diagnostic on this critical path.
		logger := r.Logger
		if logger == nil {
			logger = slog.Default()
		}
		logger.Error("agent run failed", "source", "kama.agent.runner",
			"run_id", runID, "step", ec.Step, "error", runErr)
	}
	// A provider/loop failure is reflected in outcome.Status; it does not
	// fail the RPC (source runner.py catches Exception and returns outcome).
	return outcome, nil
}

// messageSuffix mirrors Python's msgs[n:] including the out-of-range case:
// when n >= len it returns an empty slice rather than panicking.
func messageSuffix(msgs []llm.Message, n int) []llm.Message {
	if n >= len(msgs) {
		return nil
	}
	return msgs[n:]
}

func (r *Runner) execute(ctx context.Context, runID, runDir string, in RunInput, ec *ExecutionContext) error {
	provider, err := r.ProviderFactory()
	if err != nil {
		return err
	}
	if r.Trace != nil {
		provider = trace.NewTracingProvider(provider, r.Trace, r.Config.Trace.IncludeLLMPayload)
	}

	registry := r.buildRegistry(in, filepath.Join(runDir, ".tasks"))
	compactor := r.Compactor
	if r.CompactorFactory != nil {
		dir := in.SessionDir
		if dir == "" {
			dir = runDir
		}
		compactor = r.CompactorFactory(in.SessionID, dir)
	}
	loop := &AgentLoop{
		Provider:         provider,
		Registry:         registry,
		Bus:              r.Bus,
		Checker:          r.Checker,
		Compactor:        compactor,
		CompactThreshold: r.Config.Compaction.AutoThreshold,
		SessionID:        in.SessionID,
		InvokeOptions: tools.InvokeOptions{
			Checker: r.Checker, SessionID: in.SessionID,
		},
	}
	return loop.Run(ctx, ec)
}

// buildRegistry follows runner.py:95-136: base tools, task tools, note_save,
// then spawn_agent/agent_result and MCP tools (P5).
func (r *Runner) buildRegistry(in RunInput, tasksDir string) *tools.Registry {
	allowed := map[string]bool{}
	if len(in.Whitelist) > 0 {
		for _, name := range in.Whitelist {
			allowed[name] = true
		}
	}
	ok := func(name string) bool { return len(allowed) == 0 || allowed[name] }

	registry := tools.NewRegistry()
	simple := []tools.Tool{
		builtin.NewReadFileTool(),
		builtin.NewBashTool(),
		builtin.NewWriteFileTool(),
		builtin.NewListDirTool(),
	}
	for _, t := range simple {
		if ok(t.Name()) {
			registry.Register(t)
		}
	}

	if in.TaskStoreFactory != nil {
		if store, err := in.TaskStoreFactory(tasksDir); err == nil {
			for _, t := range []tools.Tool{
				builtin.NewTaskCreateTool(store),
				builtin.NewTaskUpdateTool(store),
				builtin.NewTaskListTool(store),
				builtin.NewTaskGetTool(store),
			} {
				if ok(t.Name()) {
					registry.Register(t)
				}
			}
		}
	}

	if in.NoteSink != nil {
		note := builtin.NewNoteSaveTool(in.NoteSink)
		if ok(note.Name()) {
			registry.Register(note)
		}
	}

	// P5: sub-agent tools are available only when the composition root wires
	// a child runner. MCP tools are appended last (runner.py:136).
	if r.SubagentRunner != nil {
		opts := subagent.SpawnOptions{
			Runner: r.SubagentRunner, ParentBus: r.Bus, ParentRunID: in.RunID,
			Checker: r.Checker, MaxSteps: r.Config.Agent.MaxSteps,
			Tasks: r.SubagentTasks, RunsDir: r.RunsDir, SessionID: in.SessionID,
			Profiles: r.ProfileLoader, TaskStore: r.TaskStoreFactory,
			InvokeOptions: tools.InvokeOptions{Checker: r.Checker, SessionID: in.SessionID},
		}
		if ok("spawn_agent") {
			spawnOpts := opts
			spawnOpts.Depth = 0
			registry.Register(subagent.NewSpawnAgentTool(spawnOpts))
		}
		if ok("agent_result") {
			registry.Register(subagent.NewAgentResultTool(r.SubagentTasks))
		}
	}
	if r.MCPTools != nil {
		for _, tool := range r.MCPTools() {
			if ok(tool.Name()) {
				registry.Register(tool)
			}
		}
	}
	return registry
}

func stringPtrOrNil(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}
