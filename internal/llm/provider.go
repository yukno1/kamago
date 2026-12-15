// Package llm defines the provider contract shared by the agent loop and tools.
package llm

import (
	"context"
	"encoding/json"

	"kama/internal/eventbus"
)

// Message.Content is RawMessage so thinking signatures and tool_use blocks
// round-trip byte-for-byte (see migration plan §5.5 / §13).
type Message struct {
	Role    string          `json:"role"`
	Content json.RawMessage `json:"content"`
}

// ToolSchema is an Anthropic input_schema object kept as raw JSON.
type ToolSchema struct {
	Name        string          `json:"name"`
	Description string          `json:"description"`
	InputSchema json.RawMessage `json:"input_schema"`
}

// UsageStats mirrors types.py usage counters. JSON tags match dataclasses.asdict
// keys so TracingProvider embeds the same field names as core/trace/provider.py.
type UsageStats struct {
	InputTokens              int     `json:"input_tokens"`
	OutputTokens             int     `json:"output_tokens"`
	CacheReadInputTokens     int     `json:"cache_read_input_tokens"`
	CacheCreationInputTokens int     `json:"cache_creation_input_tokens"`
	ContextPct               float64 `json:"context_pct"`
}

// ToolCallBlock is one tool_use block returned by the model.
type ToolCallBlock struct {
	ID    string          `json:"id"`
	Name  string          `json:"name"`
	Input json.RawMessage `json:"input"`
}

// Response is the provider result. ThinkingBlocks preserves signature bytes.
type Response struct {
	StopReason     string
	Text           string
	ToolCalls      []ToolCallBlock
	ThinkingBlocks []json.RawMessage
	Usage          UsageStats
}

// ChatRequest carries the per-call bus/run/step/system explicitly instead of
// via a constructed provider instance (see migration plan §3.2).
type ChatRequest struct {
	Messages    []Message
	ToolSchemas []ToolSchema
	Bus         *eventbus.Bus
	RunID       string
	Step        int
	System      string
}

// Provider is the llm/base.py Protocol equivalent.
type Provider interface {
	Chat(ctx context.Context, req ChatRequest) (*Response, error)
}
