package llm

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"kama/internal/eventbus"
	"kama/internal/protocol"
)

// --- fake SSE server helpers ---

type sseScript struct {
	tokens     []string
	stopReason string
	usage      usageJSON
	toolBlocks []toolBlockSSE
	thinking   *thinkingSSE
	emitStop   bool
	forceDrop  bool // end stream with no message_delta/message_stop → transport error
	statusCode int  // non-zero → HTTP error instead of SSE
}

type toolBlockSSE struct {
	id    string
	name  string
	input string // raw JSON object
}

type thinkingSSE struct {
	thinking  string
	signature string
}

func defaultScript() sseScript {
	return sseScript{
		stopReason: "end_turn",
		usage:      usageJSON{InputTokens: 100, OutputTokens: 50},
		emitStop:   true,
	}
}

// serveScript builds an httptest server that emits one scripted SSE stream per
// request. attempts counts requests; bodies captures each request body.
func serveScript(t *testing.T, scripts []sseScript, bodies *[][]byte) *httptest.Server {
	t.Helper()
	var n int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(io.LimitReader(r.Body, 1<<20))
		if bodies != nil {
			*bodies = append(*bodies, body)
		}
		i := int(atomic.AddInt64(&n, 1)) - 1
		if i >= len(scripts) {
			i = len(scripts) - 1
		}
		s := scripts[i]
		if s.statusCode != 0 {
			w.WriteHeader(s.statusCode)
			_, _ = w.Write([]byte(`{"type":"error","error":{"type":"overloaded_error","message":"busy"}}`))
			return
		}

		w.Header().Set("Content-Type", "text/event-stream")
		flusher, _ := w.(http.Flusher)
		emit := func(v any) {
			raw, _ := json.Marshal(v)
			_, _ = fmt.Fprintf(w, "data: %s\n\n", raw)
			if flusher != nil {
				flusher.Flush()
			}
		}

		emit(map[string]any{
			"type": "message_start",
			"message": map[string]any{
				"usage": map[string]any{
					"input_tokens":                s.usage.InputTokens,
					"output_tokens":               0,
					"cache_read_input_tokens":     s.usage.CacheReadInputTokens,
					"cache_creation_input_tokens": s.usage.CacheCreationInputTokens,
				},
			},
		})

		idx := 0
		if s.thinking != nil {
			emit(map[string]any{
				"type": "content_block_start", "index": idx,
				"content_block": map[string]any{
					"type": "thinking", "thinking": s.thinking.thinking, "signature": s.thinking.signature,
				},
			})
			emit(map[string]any{"type": "content_block_stop", "index": idx})
			idx++
		}

		if len(s.tokens) > 0 {
			textIdx := idx
			emit(map[string]any{
				"type": "content_block_start", "index": textIdx,
				"content_block": map[string]any{"type": "text", "text": ""},
			})
			for _, text := range s.tokens {
				emit(map[string]any{
					"type": "content_block_delta", "index": textIdx,
					"delta": map[string]any{"type": "text_delta", "text": text},
				})
			}
			emit(map[string]any{"type": "content_block_stop", "index": textIdx})
			idx++
		}

		for _, tb := range s.toolBlocks {
			emit(map[string]any{
				"type": "content_block_start", "index": idx,
				"content_block": map[string]any{
					"type": "tool_use", "id": tb.id, "name": tb.name,
					"input": json.RawMessage(tb.input),
				},
			})
			if tb.input != "" && tb.input != "{}" {
				emit(map[string]any{
					"type": "content_block_delta", "index": idx,
					"delta": map[string]any{"type": "input_json_delta", "partial_json": tb.input},
				})
			}
			emit(map[string]any{"type": "content_block_stop", "index": idx})
			idx++
		}

		if s.forceDrop {
			return
		}
		emit(map[string]any{
			"type":  "message_delta",
			"delta": map[string]any{"stop_reason": s.stopReason},
			"usage": map[string]any{"output_tokens": s.usage.OutputTokens},
		})
		if s.emitStop {
			emit(map[string]any{"type": "message_stop"})
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

func newTestProvider(t *testing.T, baseURL string, backoff []time.Duration) *AnthropicProvider {
	t.Helper()
	p, err := NewAnthropicProvider("test-model", &http.Client{Timeout: 5 * time.Second}, baseURL, backoff)
	if err != nil {
		t.Fatalf("NewAnthropicProvider: %v", err)
	}
	return p
}

func zeroBackoff() []time.Duration { return []time.Duration{0, 0, 0} }

func chatCollect(t *testing.T, p *AnthropicProvider, req ChatRequest) (*Response, []protocol.Event, error) {
	t.Helper()
	bus := eventbus.New(nil)
	var events []protocol.Event
	unsub := bus.Subscribe(func(ev protocol.Event) { events = append(events, ev) })
	defer unsub()
	req.RunID = "r1"
	req.Bus = bus
	resp, err := p.Chat(context.Background(), req)
	return resp, events, err
}

func eventTypes(events []protocol.Event) []string {
	types := make([]string, 0, len(events))
	for _, e := range events {
		types = append(types, e.EventType())
	}
	return types
}

func tokensOf(events []protocol.Event) []string {
	var tokens []string
	for _, e := range events {
		if e.EventType() == "llm.token" {
			tokens = append(tokens, e.AsMap()["token"].(string))
		}
	}
	return tokens
}

func findEvent(events []protocol.Event, typ string) protocol.Event {
	for _, e := range events {
		if e.EventType() == typ {
			return e
		}
	}
	return nil
}

// --- Python test_llm_provider.py: 9 scenarios ---

func TestModelSelectedEventPublished(t *testing.T) {
	srv := serveScript(t, []sseScript{defaultScript()}, nil)
	p := newTestProvider(t, srv.URL, zeroBackoff())
	_, events, err := chatCollect(t, p, ChatRequest{})
	if err != nil {
		t.Fatal(err)
	}
	var sel []protocol.Event
	for _, e := range events {
		if e.EventType() == "llm.model_selected" {
			sel = append(sel, e)
		}
	}
	if len(sel) != 1 {
		t.Fatalf("model_selected count = %d, want 1", len(sel))
	}
	m := sel[0].AsMap()
	if m["model"] != "test-model" || m["strategy"] != "static" || m["run_id"] != "r1" {
		t.Fatalf("model_selected = %v", m)
	}
}

func TestTokenEventsPublishedPerChunk(t *testing.T) {
	s := defaultScript()
	s.tokens = []string{"Hello", " world"}
	srv := serveScript(t, []sseScript{s}, nil)
	p := newTestProvider(t, srv.URL, zeroBackoff())
	_, events, err := chatCollect(t, p, ChatRequest{})
	if err != nil {
		t.Fatal(err)
	}
	tokens := tokensOf(events)
	if len(tokens) != 2 || tokens[0] != "Hello" || tokens[1] != " world" {
		t.Fatalf("tokens = %v, want [Hello  world]", tokens)
	}
}

func TestUsageEventPublishedAfterStream(t *testing.T) {
	s := defaultScript()
	s.usage = usageJSON{InputTokens: 200, OutputTokens: 75, CacheReadInputTokens: 150}
	srv := serveScript(t, []sseScript{s}, nil)
	p := newTestProvider(t, srv.URL, zeroBackoff())
	_, events, err := chatCollect(t, p, ChatRequest{})
	if err != nil {
		t.Fatal(err)
	}
	ue := findEvent(events, "llm.usage")
	if ue == nil {
		t.Fatal("no llm.usage event")
	}
	m := ue.AsMap()
	if m["input_tokens"] != float64(200) || m["output_tokens"] != float64(75) || m["cache_read_input_tokens"] != float64(150) {
		t.Fatalf("usage = %v", m)
	}
}

func TestEventOrderModelSelectedFirstUsageLast(t *testing.T) {
	s := defaultScript()
	s.tokens = []string{"hi"}
	srv := serveScript(t, []sseScript{s}, nil)
	p := newTestProvider(t, srv.URL, zeroBackoff())
	_, events, err := chatCollect(t, p, ChatRequest{})
	if err != nil {
		t.Fatal(err)
	}
	types := eventTypes(events)
	if len(types) == 0 || types[0] != "llm.model_selected" || types[len(types)-1] != "llm.usage" {
		t.Fatalf("event order = %v", types)
	}
}

func TestToolUseParsedFromFinalMessage(t *testing.T) {
	s := defaultScript()
	s.stopReason = "tool_use"
	s.toolBlocks = []toolBlockSSE{{id: "toolu_01", name: "read_file", input: `{"path":"README.md"}`}}
	srv := serveScript(t, []sseScript{s}, nil)
	p := newTestProvider(t, srv.URL, zeroBackoff())
	resp, _, err := chatCollect(t, p, ChatRequest{})
	if err != nil {
		t.Fatal(err)
	}
	if resp.StopReason != "tool_use" || len(resp.ToolCalls) != 1 {
		t.Fatalf("stop=%s tool_calls=%d", resp.StopReason, len(resp.ToolCalls))
	}
	tc := resp.ToolCalls[0]
	if tc.ID != "toolu_01" || tc.Name != "read_file" || string(tc.Input) != `{"path":"README.md"}` {
		t.Fatalf("tool call = %#v", tc)
	}
}

func TestEndTurnProducesNoToolCalls(t *testing.T) {
	srv := serveScript(t, []sseScript{defaultScript()}, nil)
	p := newTestProvider(t, srv.URL, zeroBackoff())
	resp, _, err := chatCollect(t, p, ChatRequest{})
	if err != nil {
		t.Fatal(err)
	}
	if resp.StopReason != "end_turn" || len(resp.ToolCalls) != 0 {
		t.Fatalf("stop=%s tool_calls=%d", resp.StopReason, len(resp.ToolCalls))
	}
}

func TestTextAccumulatedFromTokens(t *testing.T) {
	s := defaultScript()
	s.tokens = []string{"foo", "bar", "baz"}
	srv := serveScript(t, []sseScript{s}, nil)
	p := newTestProvider(t, srv.URL, zeroBackoff())
	resp, _, err := chatCollect(t, p, ChatRequest{})
	if err != nil {
		t.Fatal(err)
	}
	if resp.Text != "foobarbaz" {
		t.Fatalf("text = %q, want foobarbaz", resp.Text)
	}
}

func TestMissingAPIKeyFailsFast(t *testing.T) {
	t.Setenv("ANTHROPIC_API_KEY", "")
	if _, err := NewAnthropicProvider("any", nil, "", zeroBackoff()); err == nil {
		t.Fatal("expected error when ANTHROPIC_API_KEY is unset")
	} else if err.Error() != "ANTHROPIC_API_KEY not set" {
		t.Fatalf("error = %q", err.Error())
	}
}

func TestNoTokensWhenResponseIsEmpty(t *testing.T) {
	srv := serveScript(t, []sseScript{defaultScript()}, nil)
	p := newTestProvider(t, srv.URL, zeroBackoff())
	resp, events, err := chatCollect(t, p, ChatRequest{})
	if err != nil {
		t.Fatal(err)
	}
	if len(tokensOf(events)) != 0 || resp.Text != "" {
		t.Fatalf("tokens=%v text=%q", tokensOf(events), resp.Text)
	}
}

// --- red lines the Python suite does NOT cover ---

func TestCacheControlDoubleBreakpoint(t *testing.T) {
	var bodies [][]byte
	srv := serveScript(t, []sseScript{defaultScript()}, &bodies)
	p := newTestProvider(t, srv.URL, zeroBackoff())
	tools := []ToolSchema{
		{Name: "a", Description: "A", InputSchema: json.RawMessage(`{"type":"object"}`)},
		{Name: "b", Description: "B", InputSchema: json.RawMessage(`{"type":"object"}`)},
	}
	if _, _, err := chatCollect(t, p, ChatRequest{ToolSchemas: tools, System: "custom"}); err != nil {
		t.Fatal(err)
	}
	if len(bodies) != 1 {
		t.Fatalf("requests = %d, want 1", len(bodies))
	}
	var body struct {
		Model     string `json:"model"`
		MaxTokens int    `json:"max_tokens"`
		Stream    bool   `json:"stream"`
		System    []struct {
			Type         string        `json:"type"`
			Text         string        `json:"text"`
			CacheControl *cacheControl `json:"cache_control"`
		} `json:"system"`
		Tools []struct {
			Name         string        `json:"name"`
			CacheControl *cacheControl `json:"cache_control"`
		} `json:"tools"`
	}
	if err := json.Unmarshal(bodies[0], &body); err != nil {
		t.Fatal(err)
	}
	if body.Model != "test-model" || body.MaxTokens != 8192 || !body.Stream {
		t.Fatalf("request head = %+v", body)
	}
	if len(body.System) != 1 || body.System[0].CacheControl == nil || body.System[0].CacheControl.Type != "ephemeral" || body.System[0].Text != "custom" {
		t.Fatalf("system breakpoint wrong: %+v", body.System)
	}
	if len(body.Tools) != 2 {
		t.Fatalf("tools = %d, want 2", len(body.Tools))
	}
	if body.Tools[0].CacheControl != nil {
		t.Fatalf("first tool must not have cache_control: %+v", body.Tools[0])
	}
	if body.Tools[1].CacheControl == nil || body.Tools[1].CacheControl.Type != "ephemeral" {
		t.Fatalf("last tool missing cache_control: %+v", body.Tools[1])
	}
}

func TestDefaultSystemPromptMatchesSSOT(t *testing.T) {
	data, err := os.ReadFile(filepath.Join("..", "..", "testdata", "prompts", "fixed-strings.txt"))
	if err != nil {
		t.Fatal(err)
	}
	const marker = "core/loop.py:89 => "
	for _, line := range strings.Split(string(data), "\n") {
		if strings.HasPrefix(line, marker) {
			want := strings.TrimPrefix(line, marker)
			if defaultSystemPrompt != want {
				t.Fatalf("defaultSystemPrompt = %q, want %q", defaultSystemPrompt, want)
			}
			return
		}
	}
	t.Fatal("fixed-strings.txt:5 default system prompt not found")
}

func TestThinkingSignaturePreservedVerbatim(t *testing.T) {
	const sig = "c2lnbmF0dXJlLWxpdmV"
	s := defaultScript()
	s.thinking = &thinkingSSE{thinking: "plan", signature: sig}
	s.toolBlocks = []toolBlockSSE{{id: "toolu_1", name: "bash", input: `{"command":"echo hi"}`}}
	srv := serveScript(t, []sseScript{s}, nil)
	p := newTestProvider(t, srv.URL, zeroBackoff())
	resp, _, err := chatCollect(t, p, ChatRequest{})
	if err != nil {
		t.Fatal(err)
	}
	if len(resp.ThinkingBlocks) != 1 || !strings.Contains(string(resp.ThinkingBlocks[0]), sig) {
		t.Fatalf("thinking blocks = %s", resp.ThinkingBlocks)
	}
	// A subsequent request carrying the thinking block must round-trip verbatim.
	outer := Message{Role: "assistant", Content: resp.ThinkingBlocks[0]}
	encoded, err := json.Marshal(outer)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(encoded), sig) {
		t.Fatalf("signature lost on request round-trip: %s", encoded)
	}
}

func TestTokenPublishedOnlyOnFirstAttempt(t *testing.T) {
	drop := defaultScript()
	drop.tokens = []string{"partial"}
	drop.forceDrop = true
	success := defaultScript()
	success.tokens = []string{"final"}
	srv := serveScript(t, []sseScript{drop, success}, nil)
	p := newTestProvider(t, srv.URL, zeroBackoff())
	resp, events, err := chatCollect(t, p, ChatRequest{})
	if err != nil {
		t.Fatal(err)
	}
	tokens := tokensOf(events)
	if len(tokens) != 1 || tokens[0] != "partial" {
		t.Fatalf("tokens = %v, want only first-attempt [partial]", tokens)
	}
	if resp.Text != "final" {
		t.Fatalf("text = %q, want final", resp.Text)
	}
}

func TestRetryClassification(t *testing.T) {
	cases := []struct {
		name      string
		err       error
		retryable bool
	}{
		{"net error", &net.OpError{Op: "read", Err: errors.New("connection reset by peer")}, true},
		{"unexpected EOF", io.ErrUnexpectedEOF, true},
		{"EOF", io.EOF, true},
		{"http 429", &statusError{code: 429, detail: "busy"}, false},
		{"http 500", &statusError{code: 500, detail: "oops"}, false},
		{"sse error event", &streamError{message: "overloaded"}, false},
		{"parse error", errors.New("invalid json"), false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := isRetryableStreamError(tc.err); got != tc.retryable {
				t.Fatalf("retryable = %v, want %v", got, tc.retryable)
			}
		})
	}
}

func TestHTTP429NotRetried(t *testing.T) {
	var bodies [][]byte
	srv := serveScript(t, []sseScript{{statusCode: 429}}, &bodies)
	p := newTestProvider(t, srv.URL, zeroBackoff())
	_, _, err := chatCollect(t, p, ChatRequest{})
	if err == nil {
		t.Fatal("expected error on HTTP 429")
	}
	if len(bodies) != 1 {
		t.Fatalf("requests = %d, want 1 (no retry)", len(bodies))
	}
}

func TestTransportErrorRetriedThreeTimes(t *testing.T) {
	drop := defaultScript()
	drop.forceDrop = true
	var bodies [][]byte
	srv := serveScript(t, []sseScript{drop}, &bodies)
	p := newTestProvider(t, srv.URL, zeroBackoff())
	_, _, err := chatCollect(t, p, ChatRequest{})
	if err == nil {
		t.Fatal("expected error after three transport failures")
	}
	if len(bodies) != 3 {
		t.Fatalf("requests = %d, want 3", len(bodies))
	}
}

func TestSSEParserHandlesMultibyteToolInput(t *testing.T) {
	s := defaultScript()
	s.toolBlocks = []toolBlockSSE{{id: "toolu_2", name: "write_file", input: `{"path":"你好.md"}`}}
	srv := serveScript(t, []sseScript{s}, nil)
	p := newTestProvider(t, srv.URL, zeroBackoff())
	resp, _, err := chatCollect(t, p, ChatRequest{})
	if err != nil {
		t.Fatal(err)
	}
	if len(resp.ToolCalls) != 1 || !strings.Contains(string(resp.ToolCalls[0].Input), "你好") {
		t.Fatalf("tool input = %s", resp.ToolCalls[0].Input)
	}
}
