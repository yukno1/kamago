// Package agent implements the ExecutionContext and main loop (core/context.py
// and core/loop.py). It is pure execution logic: assembly and RPC handlers stay
// in internal/app (migration plan §3.1 note).
package agent

import (
	"encoding/json"
	"strings"

	"kama/internal/llm"
)

// ExecutionContext mirrors core/context.py:7-22. Message content is kept as
// json.RawMessage so thinking signatures and tool inputs round-trip verbatim.
type ExecutionContext struct {
	RunID                string
	Goal                 string
	MaxSteps             int
	PrefillMessages      []llm.Message
	SessionNotes         string
	GlobalContext        string
	ProjectContext       string
	Messages             []llm.Message
	Step                 int
	Status               string // running | success | failed
	Reason               string
	Result               string
	SystemPromptOverride string
}

// NewExecutionContext initializes message history: prefill messages win; else
// a single user message with the goal is added (core/context.py:25-29).
func NewExecutionContext(runID, goal string, maxSteps int, prefill []llm.Message) *ExecutionContext {
	ec := &ExecutionContext{
		RunID: runID, Goal: goal, MaxSteps: maxSteps,
		PrefillMessages: prefill, Status: "running",
	}
	if len(prefill) > 0 {
		ec.Messages = prefill
	} else {
		ec.Messages = []llm.Message{{Role: "user", Content: json.RawMessage(mustJSON(goal))}}
	}
	return ec
}

func mustJSON(s string) string {
	raw, _ := json.Marshal(s)
	return string(raw)
}

// SystemPrompt returns the active system prompt with memory layers appended.
// An override replaces the base but never suppresses the memory layers
// (core/context.py:32-44).
func (c *ExecutionContext) SystemPrompt(base string) string {
	first := base
	if c.SystemPromptOverride != "" {
		first = c.SystemPromptOverride
	}
	parts := []string{first}
	if strings.TrimSpace(c.GlobalContext) != "" {
		parts = append(parts, "\n\n## Global Context\n"+strings.TrimSpace(c.GlobalContext))
	}
	if strings.TrimSpace(c.ProjectContext) != "" {
		parts = append(parts, "\n\n## Project Context\n"+strings.TrimSpace(c.ProjectContext))
	}
	if strings.TrimSpace(c.SessionNotes) != "" {
		parts = append(parts, "\n\n## Session Notes\n"+strings.TrimSpace(c.SessionNotes)+
			"\n\nRemember important durable facts by calling note_save.")
	}
	return strings.Join(parts, "")
}

// AddAssistantMessage appends a fully-formed assistant content block array.
func (c *ExecutionContext) AddAssistantMessage(content json.RawMessage) {
	c.Messages = append(c.Messages, llm.Message{Role: "assistant", Content: content})
}

// AddToolResult appends a tool_result block. Multiple results in the same step
// share one user message when the last message is an all-tool_result user turn
// (core/context.py:51-72).
func (c *ExecutionContext) AddToolResult(toolUseID, content string, isError bool) {
	block := map[string]any{
		"type": "tool_result", "tool_use_id": toolUseID, "content": content,
	}
	if isError {
		block["is_error"] = true
	}
	blockRaw, _ := json.Marshal(block)

	if len(c.Messages) > 0 {
		last := &c.Messages[len(c.Messages)-1]
		if last.Role == "user" && allToolResultBlocks(last.Content) {
			var blocks []json.RawMessage
			if json.Unmarshal(last.Content, &blocks) == nil && len(blocks) > 0 {
				blocks = append(blocks, blockRaw)
				merged, _ := json.Marshal(blocks)
				last.Content = merged
				return
			}
		}
	}
	c.Messages = append(c.Messages, llm.Message{
		Role: "user", Content: json.RawMessage(mustJSONBlocks(blockRaw)),
	})
}

func mustJSONBlocks(blocks ...json.RawMessage) string {
	raw, _ := json.Marshal(blocks)
	return string(raw)
}

func allToolResultBlocks(content json.RawMessage) bool {
	var blocks []struct {
		Type string `json:"type"`
	}
	if json.Unmarshal(content, &blocks) != nil || len(blocks) == 0 {
		return false
	}
	for _, b := range blocks {
		if b.Type != "tool_result" {
			return false
		}
	}
	return true
}

func (c *ExecutionContext) IsDone() bool { return c.Status != "running" }
func (c *ExecutionContext) MarkSuccess() { c.Status = "success" }
func (c *ExecutionContext) MarkFailed(reason string) {
	c.Status = "failed"
	c.Reason = reason
}
