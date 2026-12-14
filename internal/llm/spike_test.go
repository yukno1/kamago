package llm

import (
	"bufio"
	"bytes"
	"encoding/json"
	"strings"
	"testing"
)

// TestSpikeSSEAndRawMessage is the D7 spike: prove that a minimal stdlib SSE
// parser preserves thinking signatures and tool-input bytes through the wire.
// If the decision moves to anthropic-sdk-go, this fidelity requirement still
// applies at the adapter boundary, so the test remains as a regression guard.
func TestSpikeSSEAndRawMessage(t *testing.T) {
	const signature = "c2lnbmF0dXJlLWJ5dGVz"
	stream := strings.Join([]string{
		"event: message_start",
		`data: {"type":"message_start","message":{"usage":{"input_tokens":11,"output_tokens":0,"cache_read_input_tokens":0,"cache_creation_input_tokens":0}}}`,
		"",
		"event: content_block_start",
		`data: {"type":"content_block_start","index":0,"content_block":{"type":"thinking","thinking":"plan","signature":"` + signature + `"}}`,
		"",
		"event: content_block_delta",
		`data: {"type":"content_block_delta","index":0,"delta":{"type":"thinking_delta","thinking":" more"}}`,
		"",
		"event: content_block_start",
		`data: {"type":"content_block_start","index":1,"content_block":{"type":"tool_use","id":"toolu_01","name":"bash","input":{}}}`,
		"",
		"event: content_block_delta",
		`data: {"type":"content_block_delta","index":1,"delta":{"type":"input_json_delta","partial_json":"{\"command\":\"echo "}}`,
		"",
		"event: content_block_delta",
		`data: {"type":"content_block_delta","index":1,"delta":{"type":"input_json_delta","partial_json":"\u4f60\u597d\"}"}}`,
		"",
		"event: content_block_stop",
		`data: {"type":"content_block_stop","index":1}`,
		"",
		"event: message_delta",
		`data: {"type":"message_delta","delta":{"stop_reason":"tool_use"},"usage":{"output_tokens":7}}`,
		"",
		"event: message_stop",
		`data: {"type":"message_stop"}`,
		"",
	}, "\n")

	// Minimal SSE reader: only "data: " lines are decoded; event lines and
	// blank separators are ignored. This mirrors the source's line-based parse.
	var thinking []byte
	var inputFragments []string
	var stopReason string
	scanner := bufio.NewScanner(strings.NewReader(stream))
	for scanner.Scan() {
		line := scanner.Text()
		if !strings.HasPrefix(line, "data: ") {
			continue
		}
		var ev struct {
			Type         string `json:"type"`
			ContentBlock struct {
				Type      string `json:"type"`
				Thinking  string `json:"thinking"`
				Signature string `json:"signature"`
			} `json:"content_block"`
			Delta struct {
				Type        string `json:"type"`
				PartialJSON string `json:"partial_json"`
				StopReason  string `json:"stop_reason"`
			} `json:"delta"`
		}
		if err := json.Unmarshal([]byte(strings.TrimPrefix(line, "data: ")), &ev); err != nil {
			t.Fatalf("bad SSE payload %q: %v", line, err)
		}
		switch ev.Type {
		case "content_block_start":
			if ev.ContentBlock.Type == "thinking" {
				raw, err := json.Marshal(struct {
					Type      string `json:"type"`
					Thinking  string `json:"thinking"`
					Signature string `json:"signature"`
				}{"thinking", ev.ContentBlock.Thinking, ev.ContentBlock.Signature})
				if err != nil {
					t.Fatal(err)
				}
				thinking = raw
			}
		case "content_block_delta":
			if ev.Delta.Type == "input_json_delta" {
				inputFragments = append(inputFragments, ev.Delta.PartialJSON)
			}
		case "message_delta":
			stopReason = ev.Delta.StopReason
		}
	}
	if err := scanner.Err(); err != nil {
		t.Fatal(err)
	}
	toolInput := json.RawMessage(strings.Join(inputFragments, ""))

	if stopReason != "tool_use" {
		t.Fatalf("stop_reason = %q, want tool_use", stopReason)
	}
	if !bytes.Contains(thinking, []byte(signature)) {
		t.Fatalf("thinking signature lost: %s", thinking)
	}
	var input struct {
		Command string `json:"command"`
	}
	if err := json.Unmarshal(toolInput, &input); err != nil {
		t.Fatalf("tool input invalid after fragment join: %v (%q)", err, toolInput)
	}
	if input.Command != "echo 你好" {
		t.Fatalf("tool input command = %q, want %q", input.Command, "echo 你好")
	}

	// RawMessage must survive an outer Message envelope unchanged.
	outer := Message{Role: "assistant", Content: toolInput}
	encoded, err := json.Marshal(outer)
	if err != nil {
		t.Fatal(err)
	}
	var got Message
	if err := json.Unmarshal(encoded, &got); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got.Content, toolInput) {
		t.Fatalf("RawMessage drift: %q != %q", got.Content, toolInput)
	}
}
