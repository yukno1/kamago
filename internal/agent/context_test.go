package agent

import (
	"encoding/json"
	"testing"

	"kama/internal/llm"
)

func msgContent(t *testing.T, m llm.Message) []map[string]any {
	t.Helper()
	var blocks []map[string]any
	if err := json.Unmarshal(m.Content, &blocks); err != nil {
		t.Fatalf("content %s is not a block array: %v", m.Content, err)
	}
	return blocks
}

func TestNewExecutionContextGoalMessage(t *testing.T) {
	ec := NewExecutionContext("r", "do it", 20, nil)
	if len(ec.Messages) != 1 || ec.Messages[0].Role != "user" || string(ec.Messages[0].Content) != `"do it"` {
		t.Fatalf("messages = %#v", ec.Messages)
	}
	if ec.Status != "running" || ec.IsDone() {
		t.Fatalf("initial status = %q", ec.Status)
	}
}

func TestNewExecutionContextPrefillWins(t *testing.T) {
	prefill := []llm.Message{{Role: "user", Content: json.RawMessage(`"cached"`)}}
	ec := NewExecutionContext("r", "goal", 20, prefill)
	if len(ec.Messages) != 1 || string(ec.Messages[0].Content) != `"cached"` {
		t.Fatalf("prefill not used: %#v", ec.Messages)
	}
}

func TestSystemPromptBaseOnly(t *testing.T) {
	ec := NewExecutionContext("r", "g", 20, nil)
	if got := ec.SystemPrompt("BASE"); got != "BASE" {
		t.Fatalf("prompt = %q", got)
	}
}

func TestSystemPromptOverrideSkipsBase(t *testing.T) {
	ec := NewExecutionContext("r", "g", 20, nil)
	ec.SystemPromptOverride = "OVERRIDE"
	if got := ec.SystemPrompt("BASE"); got != "OVERRIDE" {
		t.Fatalf("prompt = %q, want override only", got)
	}
}

func TestSystemPromptMemoryLayersAppended(t *testing.T) {
	ec := NewExecutionContext("r", "g", 20, nil)
	ec.GlobalContext = "  global  "
	ec.ProjectContext = "project"
	ec.SessionNotes = "notes"
	got := ec.SystemPrompt("BASE")
	want := "BASE\n\n## Global Context\nglobal\n\n## Project Context\nproject" +
		"\n\n## Session Notes\nnotes\n\nRemember important durable facts by calling note_save."
	if got != want {
		t.Fatalf("prompt =\n%q\nwant\n%q", got, want)
	}
}

func TestSystemPromptOverrideKeepsMemory(t *testing.T) {
	ec := NewExecutionContext("r", "g", 20, nil)
	ec.SystemPromptOverride = "OVERRIDE"
	ec.GlobalContext = "global"
	if got := ec.SystemPrompt("BASE"); got != "OVERRIDE\n\n## Global Context\nglobal" {
		t.Fatalf("prompt = %q", got)
	}
}

func TestSystemPromptBlankLayersSkipped(t *testing.T) {
	ec := NewExecutionContext("r", "g", 20, nil)
	ec.GlobalContext = "   "
	ec.ProjectContext = ""
	if got := ec.SystemPrompt("BASE"); got != "BASE" {
		t.Fatalf("blank layers must be skipped, got %q", got)
	}
}

func TestAddAssistantMessage(t *testing.T) {
	ec := NewExecutionContext("r", "g", 20, nil)
	ec.AddAssistantMessage(json.RawMessage(`[{"type":"text","text":"hi"}]`))
	if len(ec.Messages) != 2 || ec.Messages[1].Role != "assistant" {
		t.Fatalf("messages = %#v", ec.Messages)
	}
}

func TestAddToolResultSingle(t *testing.T) {
	ec := NewExecutionContext("r", "g", 20, nil)
	ec.AddToolResult("u1", "out", false)
	if len(ec.Messages) != 2 || ec.Messages[1].Role != "user" {
		t.Fatalf("messages = %#v", ec.Messages)
	}
	blocks := msgContent(t, ec.Messages[1])
	if len(blocks) != 1 || blocks[0]["type"] != "tool_result" || blocks[0]["tool_use_id"] != "u1" {
		t.Fatalf("blocks = %#v", blocks)
	}
	if _, ok := blocks[0]["is_error"]; ok {
		t.Fatal("non-error result must not carry is_error")
	}
}

func TestAddToolResultMergesSameStep(t *testing.T) {
	ec := NewExecutionContext("r", "g", 20, nil)
	ec.AddToolResult("u1", "a", false)
	ec.AddToolResult("u2", "b", true)
	if len(ec.Messages) != 2 {
		t.Fatalf("same-step results must share one message, got %d", len(ec.Messages))
	}
	blocks := msgContent(t, ec.Messages[1])
	if len(blocks) != 2 {
		t.Fatalf("blocks = %#v", blocks)
	}
	if blocks[1]["is_error"] != true {
		t.Fatalf("second block must be error: %#v", blocks[1])
	}
}

func TestAddToolResultAfterAssistantStartsNewMessage(t *testing.T) {
	ec := NewExecutionContext("r", "g", 20, nil)
	ec.AddAssistantMessage(json.RawMessage(`[{"type":"text","text":"ok"}]`))
	ec.AddToolResult("u1", "a", false)
	if len(ec.Messages) != 3 || ec.Messages[2].Role != "user" {
		t.Fatalf("messages = %#v", ec.Messages)
	}
}

func TestMarkSuccessFailed(t *testing.T) {
	ec := NewExecutionContext("r", "g", 20, nil)
	ec.MarkSuccess()
	if ec.Status != "success" || !ec.IsDone() {
		t.Fatalf("status = %q", ec.Status)
	}
	ec2 := NewExecutionContext("r", "g", 20, nil)
	ec2.MarkFailed("boom")
	if ec2.Status != "failed" || ec2.Reason != "boom" || !ec2.IsDone() {
		t.Fatalf("status = %q reason = %q", ec2.Status, ec2.Reason)
	}
}
