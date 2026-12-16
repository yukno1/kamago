package compact

import (
	"encoding/json"
	"strings"
	"testing"
	"unicode/utf8"

	"kama/internal/llm"
)

func rawString(s string) json.RawMessage {
	raw, _ := json.Marshal(s)
	return raw
}

func rawBlocks(blocks ...any) json.RawMessage {
	raw, _ := json.Marshal(blocks)
	return raw
}

func TestTruncateToolResultsKeepsShortAndNonUserMessages(t *testing.T) {
	text := strings.Repeat("短", ToolResultLimit)
	thinking := json.RawMessage(`[{"type":"thinking","thinking":"signature","signature":"sig"}]`)
	messages := []llm.Message{
		{Role: "assistant", Content: thinking},
		{Role: "user", Content: rawBlocks(map[string]any{
			"type": "tool_result", "tool_use_id": "t1", "content": text,
		})},
	}
	out := TruncateToolResults(messages)
	if string(out[0].Content) != string(thinking) {
		t.Fatal("assistant/thinking content must be preserved byte-for-byte")
	}
	var blocks []map[string]any
	if err := json.Unmarshal(out[1].Content, &blocks); err != nil {
		t.Fatal(err)
	}
	if got := blocks[0]["content"]; got != text {
		t.Fatalf("exactly-at-limit content was modified: %v", got)
	}
	if !strings.Contains(string(out[1].Content), `"tool_use_id":"t1"`) {
		t.Fatalf("tool_result fields lost: %s", out[1].Content)
	}
}

func TestTruncateToolResultsUsesRunesAndFixedMarker(t *testing.T) {
	text := strings.Repeat("中", ToolResultLimit+100)
	in := []llm.Message{{Role: "user", Content: rawBlocks(map[string]any{
		"type": "tool_result", "tool_use_id": "t2", "content": text,
	})}}
	out := TruncateToolResults(in)
	var blocks []map[string]any
	if err := json.Unmarshal(out[0].Content, &blocks); err != nil {
		t.Fatal(err)
	}
	got, ok := blocks[0]["content"].(string)
	if !ok {
		t.Fatalf("content is not a string: %T", blocks[0]["content"])
	}
	if !strings.HasPrefix(got, strings.Repeat("中", ToolResultKeep)) {
		t.Fatalf("kept prefix is wrong: %q", got[:20])
	}
	if !strings.HasSuffix(got, TruncationMarker(100+ToolResultLimit-ToolResultKeep)) {
		t.Fatalf("marker is wrong: %q", got[len(got)-40:])
	}
	if utf8.RuneCountInString(got) != ToolResultKeep+utf8.RuneCountInString(TruncationMarker(100+ToolResultLimit-ToolResultKeep)) {
		t.Fatalf("unexpected rune count %d", utf8.RuneCountInString(got))
	}
}

func TestTruncateToolResultsIgnoresArrayContent(t *testing.T) {
	in := []llm.Message{{Role: "user", Content: rawBlocks(map[string]any{
		"type": "tool_result", "tool_use_id": "t3", "content": []string{"a", "b"},
	})}}
	out := TruncateToolResults(in)
	if string(out[0].Content) != string(in[0].Content) {
		t.Fatal("array-valued tool_result must not be truncated")
	}
}
