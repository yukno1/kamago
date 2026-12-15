package trace

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"os"
	"testing"

	"kama/internal/llm"
)

type fakeProvider struct {
	resp   *llm.Response
	err    error
	gotReq llm.ChatRequest
	calls  int
}

func (f *fakeProvider) Chat(_ context.Context, req llm.ChatRequest) (*llm.Response, error) {
	f.gotReq = req
	f.calls++
	if f.err != nil {
		return nil, f.err
	}
	return f.resp, nil
}

func sampleResponse() *llm.Response {
	return &llm.Response{
		StopReason: "end_turn",
		Text:       "done",
		Usage:      llm.UsageStats{InputTokens: 10, OutputTokens: 5},
	}
}

func readRecords(t *testing.T, path string) []Record {
	t.Helper()
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	var records []Record
	scanner := bufio.NewScanner(f)
	for scanner.Scan() {
		var r Record
		if err := json.Unmarshal(scanner.Bytes(), &r); err != nil {
			t.Fatalf("bad trace line: %v", err)
		}
		records = append(records, r)
	}
	if err := scanner.Err(); err != nil {
		t.Fatal(err)
	}
	return records
}

func setupTrace(t *testing.T, inner llm.Provider, includePayload bool) (*TracingProvider, string, *Writer) {
	t.Helper()
	tw, path := NewWriterForTest(t.TempDir())
	if err := tw.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(tw.Stop)
	return NewTracingProvider(inner, tw, includePayload), path, tw
}

func TestEmitsAPICallAndAPIResponse(t *testing.T) {
	provider, path, tw := setupTrace(t, &fakeProvider{resp: sampleResponse()}, true)
	req := llm.ChatRequest{
		Messages: []llm.Message{{Role: "user", Content: json.RawMessage(`"hi"`)}},
		RunID:    "run-1", Step: 2,
	}
	if _, err := provider.Chat(context.Background(), req); err != nil {
		t.Fatal(err)
	}
	tw.Stop()
	records := readRecords(t, path)
	if len(records) != 2 {
		t.Fatalf("records = %d, want 2", len(records))
	}
	if records[0].Direction != CoreToLLM || records[0].Kind != KindAPICall || records[0].Layer != LayerLLM {
		t.Fatalf("call record = %+v", records[0])
	}
	if records[0].Step == nil || *records[0].Step != 2 || records[0].RunID == nil || *records[0].RunID != "run-1" {
		t.Fatalf("call metadata = step=%v run=%v", records[0].Step, records[0].RunID)
	}
	if records[1].Direction != LLMToCore || records[1].Kind != KindAPIResponse || records[1].Layer != LayerLLM {
		t.Fatalf("response record = %+v", records[1])
	}
}

func TestIncludePayloadTrueEmbedsFullContent(t *testing.T) {
	provider, path, tw := setupTrace(t, &fakeProvider{resp: sampleResponse()}, true)
	req := llm.ChatRequest{
		Messages:    []llm.Message{{Role: "user", Content: json.RawMessage(`"hello"`)}},
		ToolSchemas: []llm.ToolSchema{{Name: "foo"}},
		RunID:       "r", Step: 1,
	}
	if _, err := provider.Chat(context.Background(), req); err != nil {
		t.Fatal(err)
	}
	tw.Stop()
	records := readRecords(t, path)
	var callData, respData map[string]any
	if err := json.Unmarshal(records[0].Data, &callData); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(records[1].Data, &respData); err != nil {
		t.Fatal(err)
	}
	if _, ok := callData["messages"]; !ok {
		t.Fatalf("call data missing messages: %v", callData)
	}
	if _, ok := callData["tool_schemas"]; !ok {
		t.Fatalf("call data missing tool_schemas: %v", callData)
	}
	if _, ok := respData["text"]; !ok {
		t.Fatalf("response data missing text: %v", respData)
	}
	if _, ok := respData["tool_calls"]; !ok {
		t.Fatalf("response data missing tool_calls: %v", respData)
	}
	if _, ok := respData["latency_ms"]; !ok {
		t.Fatalf("response data missing latency_ms: %v", respData)
	}
}

func TestIncludePayloadFalseUsesSummary(t *testing.T) {
	provider, path, tw := setupTrace(t, &fakeProvider{resp: sampleResponse()}, false)
	req := llm.ChatRequest{
		Messages: []llm.Message{
			{Role: "user", Content: json.RawMessage(`"x"`)},
			{Role: "assistant", Content: json.RawMessage(`"y"`)},
		},
		RunID: "r", Step: 1,
	}
	if _, err := provider.Chat(context.Background(), req); err != nil {
		t.Fatal(err)
	}
	tw.Stop()
	records := readRecords(t, path)
	var callData, respData map[string]any
	if err := json.Unmarshal(records[0].Data, &callData); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(records[1].Data, &respData); err != nil {
		t.Fatal(err)
	}
	if _, ok := callData["messages"]; ok {
		t.Fatalf("summary call data must not contain messages: %v", callData)
	}
	if callData["message_count"] != float64(2) || callData["tool_count"] != float64(0) {
		t.Fatalf("call summary = %v", callData)
	}
	if _, ok := respData["text"]; ok {
		t.Fatalf("summary response must not contain text: %v", respData)
	}
	if _, ok := respData["latency_ms"]; !ok {
		t.Fatalf("summary response missing latency_ms: %v", respData)
	}
	usage, ok := respData["usage"].(map[string]any)
	if !ok || usage["input_tokens"] != float64(10) {
		t.Fatalf("summary usage = %v", respData["usage"])
	}
}

func TestStepForwardedToInnerProvider(t *testing.T) {
	inner := &fakeProvider{resp: sampleResponse()}
	provider, _, _ := setupTrace(t, inner, true)
	if _, err := provider.Chat(context.Background(), llm.ChatRequest{RunID: "r", Step: 7}); err != nil {
		t.Fatal(err)
	}
	if inner.calls != 1 || inner.gotReq.Step != 7 {
		t.Fatalf("inner calls=%d step=%d", inner.calls, inner.gotReq.Step)
	}
}

func TestInnerErrorWritesOnlyAPICallAndPropagates(t *testing.T) {
	sentinel := errors.New("provider exploded")
	provider, path, tw := setupTrace(t, &fakeProvider{err: sentinel}, true)
	_, err := provider.Chat(context.Background(), llm.ChatRequest{RunID: "r", Step: 1})
	if !errors.Is(err, sentinel) {
		t.Fatalf("error = %v, want sentinel", err)
	}
	tw.Stop()
	records := readRecords(t, path)
	if len(records) != 1 || records[0].Kind != KindAPICall {
		t.Fatalf("records = %+v, want only api_call", records)
	}
}
