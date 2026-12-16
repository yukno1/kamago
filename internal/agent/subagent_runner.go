package agent

import (
	"context"
	"errors"
	"log/slog"

	"kama/internal/config"
	"kama/internal/eventbus"
	"kama/internal/llm"
	"kama/internal/subagent"
	"kama/internal/trace"
)

// SubagentRunner is the composition-root adapter that lets subagent spawn
// child loops without importing this package (dependency stays one-way:
// agent -> subagent).
type SubagentRunner struct {
	ProviderFactory func() (llm.Provider, error)
	Config          *config.Config
	Trace           *trace.Writer
	Logger          *slog.Logger
}

var _ subagent.Runner = (*SubagentRunner)(nil)

// RunChild executes a child execution context with its own bus and event file,
// then reduces the terminal state to the fields the spawn tool needs.
func (s *SubagentRunner) RunChild(ctx context.Context, in subagent.RunInput) (subagent.RunOutput, error) {
	provider, err := s.ProviderFactory()
	if err != nil {
		return subagent.RunOutput{Status: "failed", Reason: "llm_error"}, err
	}
	if s.Trace != nil {
		provider = trace.NewTracingProvider(provider, s.Trace, s.Config.Trace.IncludeLLMPayload)
	}
	ec := NewExecutionContext(in.RunID, in.Goal, in.MaxSteps, nil)
	ec.SystemPromptOverride = in.SystemOverride
	loop := &AgentLoop{
		Provider: provider, Registry: in.Registry, Bus: in.Bus,
		Checker: in.Checker, SessionID: in.SessionID, InvokeOptions: in.InvokeOptions,
	}

	if in.EventsPath != "" {
		writer := eventbus.NewEventWriter(in.EventsPath)
		if err := writer.Open(); err == nil {
			unsub := writer.Subscribe(in.Bus)
			defer func() { unsub(); _ = writer.Close() }()
		}
	}

	err = loop.Run(ctx, ec)
	if errors.Is(err, context.Canceled) {
		ec.MarkFailed("cancelled")
	}
	return subagent.RunOutput{Status: ec.Status, Result: ec.Result, Reason: ec.Reason}, err
}
