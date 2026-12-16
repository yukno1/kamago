// Package subagent implements core/subagent/{tool,registry}.go: spawning
// isolated child agents with a depth limit, event bridging and background
// result retrieval. All cross-package dependencies are narrow interfaces so
// this package never imports agent, session, task or app (migration plan §11).
package subagent

import (
	"context"

	"kama/internal/eventbus"
	"kama/internal/tools"
)

// RunInput is the leaf-typed payload handed to a child-agent runner. It is
// intentionally defined here (not in agent) to keep the dependency one-way.
type RunInput struct {
	RunID          string
	Goal           string
	MaxSteps       int
	SystemOverride string
	Bus            *eventbus.Bus
	Registry       *tools.Registry
	Checker        tools.PermissionChecker
	SessionID      string
	EventsPath     string
	InvokeOptions  tools.InvokeOptions
}

// RunOutput is the child loop's terminal state (agent.RunOutcome trimmed to
// the fields the tool needs).
type RunOutput struct {
	Status string
	Result string
	Reason string
}

// Runner executes a child agent loop. agent.SubagentRunner supplies the
// concrete implementation at the composition root.
type Runner interface {
	RunChild(ctx context.Context, in RunInput) (RunOutput, error)
}
