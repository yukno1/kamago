package agent

import (
	"context"
	"encoding/json"
	"errors"

	"kama/internal/eventbus"
	"kama/internal/llm"
	"kama/internal/protocol"
	"kama/internal/tools"
)

const baseSystemPrompt = "You are a helpful AI assistant. " +
	"Use the available tools to complete the user's goal. " +
	"When the goal is fully achieved, respond with a final answer " +
	"and do not call any more tools."

const maxTokensToolError = "Error: output token limit reached before this tool call could be completed. " +
	"Please break the task into smaller steps and try again."

// Compactor is the narrow seam for context compaction. P3 only defines it;
// the real compactor lands in P4. Compact is called after tool results are
// appended so the [user_summary, assistant_ack] pair is valid LLM input.
type Compactor interface {
	Compact(ctx context.Context, ec *ExecutionContext, provider llm.Provider) error
}

// AgentLoop drives the plan→act→observe loop (core/loop.py:69-175).
type AgentLoop struct {
	Provider         llm.Provider
	Registry         *tools.Registry
	Bus              *eventbus.Bus
	Checker          tools.PermissionChecker
	Compactor        Compactor
	CompactThreshold float64
	SessionID        string
	InvokeOptions    tools.InvokeOptions
}

// Run executes until the context is done. A cancelled context marks the run
// failed/cancelled and re-raises the error; other LLM errors end the run with
// failed/llm_error without an error return (mirrors core/loop.py:95-105).
func (l *AgentLoop) Run(ctx context.Context, ec *ExecutionContext) error {
	for !ec.IsDone() {
		ec.Step++
		l.Bus.Publish(ctx, protocol.StepStartedEvent{
			Type: "step.started", Run: ec.RunID, Step: ec.Step, Ts: protocol.NowISO(),
		})

		resp, err := l.Provider.Chat(ctx, llm.ChatRequest{
			Messages:    ec.Messages,
			ToolSchemas: l.Registry.ToolSchemas(),
			Bus:         l.Bus,
			RunID:       ec.RunID,
			Step:        ec.Step,
			System:      ec.SystemPrompt(baseSystemPrompt),
		})
		if err != nil {
			if errors.Is(err, context.Canceled) || ctx.Err() != nil {
				ec.MarkFailed("cancelled")
				return err
			}
			ec.MarkFailed("llm_error")
			break
		}

		// thinking blocks first and verbatim, then text, then tool_use blocks.
		ec.AddAssistantMessage(buildAssistantContent(resp))

		switch resp.StopReason {
		case "tool_use":
			for _, tc := range resp.ToolCalls {
				res := tools.InvokeTool(ctx, l.Registry, tc, l.Bus, ec.RunID, l.InvokeOptions)
				if ctx.Err() != nil {
					// Cancellation during a tool call escapes invoke_tool in the
					// Python source; mark cancelled and re-raise rather than
					// feeding a synthetic result back to the model.
					ec.MarkFailed("cancelled")
					return ctx.Err()
				}
				ec.AddToolResult(tc.ID, res.Content, res.IsError)
			}
		case "max_tokens":
			if len(resp.ToolCalls) > 0 {
				for _, tc := range resp.ToolCalls {
					ec.AddToolResult(tc.ID, maxTokensToolError, true)
				}
			}
		}

		// end_turn wins over max_steps on the same step (loop.py:150-156).
		if resp.StopReason == "end_turn" {
			ec.Result = resp.Text
			ec.MarkSuccess()
		} else if ec.Step >= ec.MaxSteps {
			ec.MarkFailed("exceeded_max_steps")
		}

		if !ec.IsDone() && resp.StopReason == "tool_use" &&
			l.Compactor != nil && l.CompactThreshold > 0 &&
			resp.Usage.ContextPct >= l.CompactThreshold {
			if err := l.Compactor.Compact(ctx, ec, l.Provider); err != nil {
				return err
			}
		}

		l.Bus.Publish(ctx, protocol.StepFinishedEvent{
			Type: "step.finished", Run: ec.RunID, Step: ec.Step, Ts: protocol.NowISO(),
		})
	}
	return nil
}

func buildAssistantContent(resp *llm.Response) json.RawMessage {
	blocks := append([]json.RawMessage(nil), resp.ThinkingBlocks...)
	if resp.Text != "" {
		textBlock, _ := json.Marshal(map[string]any{"type": "text", "text": resp.Text})
		blocks = append(blocks, textBlock)
	}
	for _, tc := range resp.ToolCalls {
		toolBlock, _ := json.Marshal(map[string]any{
			"type": "tool_use", "id": tc.ID, "name": tc.Name, "input": tc.Input,
		})
		blocks = append(blocks, toolBlock)
	}
	raw, _ := json.Marshal(blocks)
	return raw
}
