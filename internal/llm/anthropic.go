package llm

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"strings"
	"syscall"
	"time"

	"kama/internal/protocol"
)

// defaultSystemPrompt is the verbatim wording from core/llm/provider.py:33-37
// (also recorded in testdata/prompts/fixed-strings.txt:5). Do not paraphrase.
const defaultSystemPrompt = "You are a helpful AI assistant. Use the available tools to complete the user's goal. When the goal is fully achieved, respond with a final answer and do not call any more tools."

const (
	defaultAnthropicBaseURL = "https://api.anthropic.com"
	anthropicVersion        = "2023-06-01"
	maxStreamRetries        = 3
	defaultMaxTokens        = 8192
)

var defaultBackoff = []time.Duration{time.Second, 2 * time.Second, 4 * time.Second}

var modelContextWindows = map[string]int{
	"claude-sonnet-4-6":         200_000,
	"claude-haiku-4-5-20251001": 200_000,
	"claude-opus-4-7":           200_000,
}

func contextWindow(model string) int {
	if window, ok := modelContextWindows[model]; ok {
		return window
	}
	return 200_000
}

// AnthropicProvider mirrors core/llm/provider.py. It hand-rolls the Anthropic
// streaming HTTP protocol (D7) so token emission, cache_control breakpoints and
// retry classification stay byte-for-byte controllable.
type AnthropicProvider struct {
	model   string
	client  *http.Client
	baseURL string
	apiKey  string
	backoff []time.Duration
}

// NewAnthropicProvider builds a provider. A nil client triggers the
// ANTHROPIC_API_KEY check (mirroring provider.py:47-55); injecting a client
// skips that check for tests. Empty baseURL/backoff fall back to defaults.
func NewAnthropicProvider(model string, client *http.Client, baseURL string, backoff []time.Duration) (*AnthropicProvider, error) {
	key := os.Getenv("ANTHROPIC_API_KEY")
	if client == nil {
		if key == "" {
			return nil, errors.New("ANTHROPIC_API_KEY not set")
		}
		client = &http.Client{}
	}
	if baseURL == "" {
		baseURL = defaultAnthropicBaseURL
	}
	if backoff == nil {
		backoff = defaultBackoff
	}
	return &AnthropicProvider{
		model:   model,
		client:  client,
		baseURL: strings.TrimRight(baseURL, "/"),
		apiKey:  key,
		backoff: backoff,
	}, nil
}

// --- request body types (field order mirrors provider.py:86-93) ---

type anthropicRequest struct {
	Model     string        `json:"model"`
	MaxTokens int           `json:"max_tokens"`
	Stream    bool          `json:"stream"`
	System    []systemBlock `json:"system"`
	Messages  []Message     `json:"messages"`
	Tools     []toolBlock   `json:"tools,omitempty"`
}

type systemBlock struct {
	Type         string       `json:"type"`
	Text         string       `json:"text"`
	CacheControl cacheControl `json:"cache_control"`
}

type cacheControl struct {
	Type string `json:"type"`
}

type toolBlock struct {
	Name         string          `json:"name"`
	Description  string          `json:"description"`
	InputSchema  json.RawMessage `json:"input_schema"`
	CacheControl *cacheControl   `json:"cache_control,omitempty"`
}

func (p *AnthropicProvider) buildBody(req ChatRequest) ([]byte, error) {
	system := req.System
	if system == "" {
		system = defaultSystemPrompt
	}
	body := anthropicRequest{
		Model:     p.model,
		MaxTokens: defaultMaxTokens,
		Stream:    true,
		System: []systemBlock{{
			Type:         "text",
			Text:         system,
			CacheControl: cacheControl{Type: "ephemeral"},
		}},
		Messages: req.Messages,
	}
	// Copy the tool slice; only the last tool gets cache_control, and the
	// caller's slice is never mutated (provider.py:80-84).
	if len(req.ToolSchemas) > 0 {
		body.Tools = make([]toolBlock, 0, len(req.ToolSchemas))
		for i, ts := range req.ToolSchemas {
			tb := toolBlock{Name: ts.Name, Description: ts.Description, InputSchema: ts.InputSchema}
			if i == len(req.ToolSchemas)-1 {
				cc := cacheControl{Type: "ephemeral"}
				tb.CacheControl = &cc
			}
			body.Tools = append(body.Tools, tb)
		}
	}
	return json.Marshal(body)
}

// Chat implements Provider. It publishes model_selected first, then streams
// tokens (first attempt only), and finishes with a usage event.
func (p *AnthropicProvider) Chat(ctx context.Context, req ChatRequest) (*Response, error) {
	p.publish(ctx, req, protocol.LlmModelSelectedEvent{
		Type: "llm.model_selected", Run: req.RunID,
		Model: p.model, Strategy: "static", Ts: protocol.NowISO(),
	})

	body, err := p.buildBody(req)
	if err != nil {
		return nil, err
	}

	var lastErr error
	for attempt := 1; attempt <= maxStreamRetries; attempt++ {
		resp, err := p.attempt(ctx, body, req, attempt)
		if err == nil {
			return resp, nil
		}
		lastErr = err
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		if !isRetryableStreamError(err) {
			return nil, err
		}
		if attempt == maxStreamRetries {
			break
		}
		delay := time.Duration(0)
		if attempt-1 < len(p.backoff) {
			delay = p.backoff[attempt-1]
		}
		if delay > 0 {
			timer := time.NewTimer(delay)
			select {
			case <-ctx.Done():
				timer.Stop()
				return nil, ctx.Err()
			case <-timer.C:
			}
		}
	}
	return nil, lastErr
}

func (p *AnthropicProvider) attempt(ctx context.Context, body []byte, req ChatRequest, attempt int) (*Response, error) {
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, p.baseURL+"/v1/messages", bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	httpReq.Header.Set("content-type", "application/json")
	httpReq.Header.Set("anthropic-version", anthropicVersion)
	if p.apiKey != "" {
		httpReq.Header.Set("x-api-key", p.apiKey)
	}

	httpResp, err := p.client.Do(httpReq)
	if err != nil {
		return nil, err
	}
	defer httpResp.Body.Close()

	if httpResp.StatusCode < 200 || httpResp.StatusCode >= 300 {
		detail, _ := io.ReadAll(io.LimitReader(httpResp.Body, 8192))
		return nil, &statusError{code: httpResp.StatusCode, detail: string(detail)}
	}

	return p.parseStream(ctx, httpResp.Body, req, attempt)
}

// --- SSE parsing ---

type usageJSON struct {
	InputTokens              int `json:"input_tokens"`
	OutputTokens             int `json:"output_tokens"`
	CacheReadInputTokens     int `json:"cache_read_input_tokens"`
	CacheCreationInputTokens int `json:"cache_creation_input_tokens"`
}

type deltaUsageJSON struct {
	InputTokens              *int `json:"input_tokens"`
	OutputTokens             *int `json:"output_tokens"`
	CacheReadInputTokens     *int `json:"cache_read_input_tokens"`
	CacheCreationInputTokens *int `json:"cache_creation_input_tokens"`
}

type streamEvent struct {
	Type    string `json:"type"`
	Message *struct {
		Usage *usageJSON `json:"usage"`
	} `json:"message"`
	Index        int `json:"index"`
	ContentBlock *struct {
		Type      string          `json:"type"`
		ID        string          `json:"id"`
		Name      string          `json:"name"`
		Input     json.RawMessage `json:"input"`
		Thinking  string          `json:"thinking"`
		Signature string          `json:"signature"`
	} `json:"content_block"`
	Delta *struct {
		Type        string `json:"type"`
		Text        string `json:"text"`
		Thinking    string `json:"thinking"`
		Signature   string `json:"signature"`
		PartialJSON string `json:"partial_json"`
		StopReason  string `json:"stop_reason"`
	} `json:"delta"`
	Usage *deltaUsageJSON `json:"usage"`
	Error *struct {
		Type    string `json:"type"`
		Message string `json:"message"`
	} `json:"error"`
}

type contentBlockState struct {
	typ        string
	id         string
	name       string
	inputStart json.RawMessage
	inputParts []string
	thinking   strings.Builder
	signature  strings.Builder
}

type streamState struct {
	usage      usageJSON
	text       strings.Builder
	blocks     []*contentBlockState
	byIndex    map[int]*contentBlockState
	toolCalls  []ToolCallBlock
	thinking   []json.RawMessage
	stopReason string
}

func newStreamState() *streamState {
	return &streamState{byIndex: make(map[int]*contentBlockState)}
}

// consume processes one `data:` payload. It returns (stop=true) on message_stop.
func (s *streamState) consume(ctx context.Context, req ChatRequest, attempt int, payload string, publish func(context.Context, ChatRequest, protocol.Event)) (bool, error) {
	var ev streamEvent
	if err := json.Unmarshal([]byte(payload), &ev); err != nil {
		return false, err
	}
	switch ev.Type {
	case "message_start":
		if ev.Message != nil && ev.Message.Usage != nil {
			s.usage = *ev.Message.Usage
		}
	case "content_block_start":
		if ev.ContentBlock == nil {
			return false, nil
		}
		block := &contentBlockState{
			typ:        ev.ContentBlock.Type,
			id:         ev.ContentBlock.ID,
			name:       ev.ContentBlock.Name,
			inputStart: ev.ContentBlock.Input,
		}
		block.thinking.WriteString(ev.ContentBlock.Thinking)
		block.signature.WriteString(ev.ContentBlock.Signature)
		s.blocks = append(s.blocks, block)
		s.byIndex[ev.Index] = block
	case "content_block_delta":
		if ev.Delta == nil {
			return false, nil
		}
		block := s.byIndex[ev.Index]
		switch ev.Delta.Type {
		case "text_delta":
			s.text.WriteString(ev.Delta.Text)
			// Tokens are published only on the first attempt; a dropped first
			// attempt leaves the client's partial text un-rolled-back (§5.5).
			if attempt == 1 {
				publish(ctx, req, protocol.LlmTokenEvent{
					Type: "llm.token", Run: req.RunID,
					Token: ev.Delta.Text, Ts: protocol.NowISO(),
				})
			}
		case "thinking_delta":
			if block != nil {
				block.thinking.WriteString(ev.Delta.Thinking)
			}
		case "signature_delta":
			if block != nil {
				block.signature.WriteString(ev.Delta.Signature)
			}
		case "input_json_delta":
			if block != nil {
				block.inputParts = append(block.inputParts, ev.Delta.PartialJSON)
			}
		}
	case "content_block_stop":
		if block := s.byIndex[ev.Index]; block != nil {
			s.finalizeBlock(block)
		}
	case "message_delta":
		if ev.Delta != nil && ev.Delta.StopReason != "" {
			s.stopReason = ev.Delta.StopReason
		}
		if ev.Usage != nil {
			if ev.Usage.InputTokens != nil {
				s.usage.InputTokens = *ev.Usage.InputTokens
			}
			if ev.Usage.OutputTokens != nil {
				s.usage.OutputTokens = *ev.Usage.OutputTokens
			}
			if ev.Usage.CacheReadInputTokens != nil {
				s.usage.CacheReadInputTokens = *ev.Usage.CacheReadInputTokens
			}
			if ev.Usage.CacheCreationInputTokens != nil {
				s.usage.CacheCreationInputTokens = *ev.Usage.CacheCreationInputTokens
			}
		}
	case "message_stop":
		return true, nil
	case "error":
		message := "anthropic stream error"
		if ev.Error != nil && ev.Error.Message != "" {
			message = ev.Error.Message
		}
		return false, &streamError{message: message}
	}
	return false, nil
}

func (s *streamState) finalizeBlock(block *contentBlockState) {
	switch block.typ {
	case "tool_use":
		input := block.inputStart
		if len(block.inputParts) > 0 {
			input = json.RawMessage(strings.Join(block.inputParts, ""))
		}
		if len(input) == 0 {
			input = json.RawMessage("{}")
		}
		s.toolCalls = append(s.toolCalls, ToolCallBlock{ID: block.id, Name: block.name, Input: input})
	case "thinking":
		// Build the canonical block with field order type/thinking/signature,
		// matching provider.py:151 verbatim.
		raw, err := json.Marshal(struct {
			Type      string `json:"type"`
			Thinking  string `json:"thinking"`
			Signature string `json:"signature"`
		}{"thinking", block.thinking.String(), block.signature.String()})
		if err == nil {
			s.thinking = append(s.thinking, raw)
		}
	}
}

func (s *streamState) response(model string) *Response {
	stopReason := s.stopReason
	if stopReason == "" {
		stopReason = "end_turn"
	}
	return &Response{
		StopReason:     stopReason,
		Text:           s.text.String(),
		ToolCalls:      s.toolCalls,
		ThinkingBlocks: s.thinking,
		Usage: UsageStats{
			InputTokens:              s.usage.InputTokens,
			OutputTokens:             s.usage.OutputTokens,
			CacheReadInputTokens:     s.usage.CacheReadInputTokens,
			CacheCreationInputTokens: s.usage.CacheCreationInputTokens,
			ContextPct:               float64(s.usage.InputTokens) / float64(contextWindow(model)),
		},
	}
}

func (p *AnthropicProvider) parseStream(ctx context.Context, r io.Reader, req ChatRequest, attempt int) (*Response, error) {
	reader := bufio.NewReader(r)
	state := newStreamState()
	stopped := false
	for {
		line, err := reader.ReadBytes('\n')
		if len(line) > 0 {
			trimmed := strings.TrimRight(string(line), "\r\n")
			if strings.HasPrefix(trimmed, "data: ") {
				payload := strings.TrimPrefix(trimmed, "data: ")
				if payload != "[DONE]" {
					stop, consumeErr := state.consume(ctx, req, attempt, payload, p.publish)
					if consumeErr != nil {
						return nil, consumeErr
					}
					if stop {
						stopped = true
						break
					}
				}
			}
		}
		if err != nil {
			if errors.Is(err, io.EOF) {
				if stopped {
					break
				}
				// Stream dropped before message_stop: a transport failure.
				return nil, io.ErrUnexpectedEOF
			}
			return nil, err
		}
	}

	resp := state.response(p.model)
	p.publish(ctx, req, protocol.LlmUsageEvent{
		Type: "llm.usage", Run: req.RunID,
		InputTokens:              resp.Usage.InputTokens,
		OutputTokens:             resp.Usage.OutputTokens,
		CacheReadInputTokens:     resp.Usage.CacheReadInputTokens,
		CacheCreationInputTokens: resp.Usage.CacheCreationInputTokens,
		ContextPct:               resp.Usage.ContextPct,
		Ts:                       protocol.NowISO(),
	})
	return resp, nil
}

func (p *AnthropicProvider) publish(ctx context.Context, req ChatRequest, ev protocol.Event) {
	if req.Bus != nil {
		req.Bus.Publish(ctx, ev)
	}
}

// --- error classification ---

type statusError struct {
	code   int
	detail string
}

func (e *statusError) Error() string {
	return fmt.Sprintf("anthropic api status %d: %s", e.code, e.detail)
}

type streamError struct{ message string }

func (e *streamError) Error() string { return e.message }

// isRetryableStreamError mirrors the three httpx exceptions caught in
// provider.py:109 (RemoteProtocolError, ReadError, ConnectError). HTTP status
// errors, SSE error events and parse errors are never retried.
func isRetryableStreamError(err error) bool {
	var status *statusError
	if errors.As(err, &status) {
		return false
	}
	var stream *streamError
	if errors.As(err, &stream) {
		return false
	}
	var netErr net.Error
	if errors.As(err, &netErr) {
		return true
	}
	if errors.Is(err, io.ErrUnexpectedEOF) || errors.Is(err, io.EOF) {
		return true
	}
	if errors.Is(err, syscall.ECONNRESET) || errors.Is(err, syscall.ECONNABORTED) {
		return true
	}
	return false
}
