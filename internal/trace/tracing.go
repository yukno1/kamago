package trace

import (
	"context"
	"encoding/json"
	"time"

	"kama/internal/llm"

	"kama/internal/protocol"
)

// TracingProvider mirrors core/trace/provider.py: it wraps an llm.Provider and
// emits an api_call record before each Chat and an api_response record after.
// If the inner call fails, api_call is already written but api_response is not,
// and the error is propagated verbatim.
type TracingProvider struct {
	inner          llm.Provider
	trace          *Writer
	includePayload bool
}

// NewTracingProvider wraps inner with trace emission. includePayload=false
// keeps only counts on the call and stop_reason/usage/latency on the response.
func NewTracingProvider(inner llm.Provider, tw *Writer, includePayload bool) *TracingProvider {
	return &TracingProvider{inner: inner, trace: tw, includePayload: includePayload}
}

type apiCallPayloadFull struct {
	Messages    []llm.Message    `json:"messages"`
	ToolSchemas []llm.ToolSchema `json:"tool_schemas"`
	System      string           `json:"system"`
}

type apiCallPayloadSummary struct {
	MessageCount int `json:"message_count"`
	ToolCount    int `json:"tool_count"`
}

type apiResponsePayloadFull struct {
	StopReason string              `json:"stop_reason"`
	Text       string              `json:"text"`
	ToolCalls  []llm.ToolCallBlock `json:"tool_calls"`
	Usage      llm.UsageStats      `json:"usage"`
	LatencyMS  int                 `json:"latency_ms"`
}

type apiResponsePayloadSummary struct {
	StopReason string         `json:"stop_reason"`
	Usage      llm.UsageStats `json:"usage"`
	LatencyMS  int            `json:"latency_ms"`
}

// Chat implements llm.Provider.
func (p *TracingProvider) Chat(ctx context.Context, req llm.ChatRequest) (*llm.Response, error) {
	callData := p.callData(req)
	p.emit(protocol.NowISO(), CoreToLLM, KindAPICall, req, callData)

	t0 := time.Now()
	result, err := p.inner.Chat(ctx, req)
	latencyMS := int(time.Since(t0).Milliseconds())
	if err != nil {
		return nil, err
	}

	p.emit(protocol.NowISO(), LLMToCore, KindAPIResponse, req, p.responseData(result, latencyMS))
	return result, nil
}

func (p *TracingProvider) callData(req llm.ChatRequest) json.RawMessage {
	var payload any
	if p.includePayload {
		messages := req.Messages
		if messages == nil {
			messages = []llm.Message{}
		}
		tools := req.ToolSchemas
		if tools == nil {
			tools = []llm.ToolSchema{}
		}
		payload = apiCallPayloadFull{Messages: messages, ToolSchemas: tools, System: req.System}
	} else {
		payload = apiCallPayloadSummary{MessageCount: len(req.Messages), ToolCount: len(req.ToolSchemas)}
	}
	raw, _ := json.Marshal(payload)
	return raw
}

func (p *TracingProvider) responseData(result *llm.Response, latencyMS int) json.RawMessage {
	var payload any
	if p.includePayload {
		calls := result.ToolCalls
		if calls == nil {
			calls = []llm.ToolCallBlock{}
		}
		payload = apiResponsePayloadFull{
			StopReason: result.StopReason,
			Text:       result.Text,
			ToolCalls:  calls,
			Usage:      result.Usage,
			LatencyMS:  latencyMS,
		}
	} else {
		payload = apiResponsePayloadSummary{
			StopReason: result.StopReason,
			Usage:      result.Usage,
			LatencyMS:  latencyMS,
		}
	}
	raw, _ := json.Marshal(payload)
	return raw
}

func (p *TracingProvider) emit(ts, direction, kind string, req llm.ChatRequest, data json.RawMessage) {
	if p.trace == nil {
		return
	}
	runID := req.RunID
	step := req.Step
	p.trace.Emit(Record{
		Ts:        ts,
		Direction: direction,
		Layer:     LayerLLM,
		Kind:      kind,
		RunID:     &runID,
		Step:      &step,
		Data:      data,
	})
}
