package compact

import (
	"context"
	"encoding/json"
	"log/slog"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"kama/internal/agent"
	"kama/internal/eventbus"
	"kama/internal/llm"
	"kama/internal/protocol"
)

// Verbatim literals from core/compact/compactor.py; testdata/prompts/* is the
// SSOT that the tests compare against. Never paraphrase these strings.
const CompactPrompt = `You are compressing an agent conversation into a handoff summary.
Another LLM instance will continue this task from your summary alone — make it complete.

Structure your response with exactly these six sections:

## 1. Original Goal
One sentence describing what the user asked the agent to accomplish.

## 2. Completed Steps
Bullet list of what has been done. Be specific (file paths, commands run, decisions made).

## 3. Key Constraints & Discoveries
Facts learned during the run that affect future decisions (e.g., API limitations, file formats, user preferences stated mid-conversation).

## 4. Current File State
For each file that was created or modified: path, a one-line description of its current state.

## 5. Remaining TODOs
Ordered list of what still needs to be done to complete the original goal.

## 6. Critical Data
Any values the next LLM needs verbatim: IDs, tokens, exact error messages, config values discovered during the run.

Be concise. Omit reasoning steps and intermediate attempts. Keep conclusions.`

const (
	CompactSystem      = "You are a helpful assistant that summarizes conversations."
	Continuation       = "Understood, I'll continue from this summary."
	CompactRunID       = "compact"
	compactHistoryJoin = "\n\n"
)

// Result mirrors core/compact/compactor.py:58-62.
type Result struct {
	SummaryText           string
	OriginalTokenEstimate int
	SummaryTokens         int
}

// CompactMessages mirrors compactor.py:105-151. A provider error or an empty
// summary yields (nil, nil) so callers leave history unchanged, matching the
// source's "return None" failure path.
func CompactMessages(ctx context.Context, messages []llm.Message, provider llm.Provider, focus string) (*Result, error) {
	original := tokenEstimate(messages)
	prompt := CompactPrompt
	if trimmed := strings.TrimSpace(focus); trimmed != "" {
		prompt += "\n\nIMPORTANT: Pay special attention to: " + trimmed
	}
	userText := prompt + "\n\n---\n\n" + MessagesToText(messages)
	req := llm.ChatRequest{
		Messages:    []llm.Message{{Role: "user", Content: jsonStringRaw(userText)}},
		ToolSchemas: []llm.ToolSchema{},
		RunID:       CompactRunID,
		Step:        0,
		System:      CompactSystem,
	}
	resp, err := provider.Chat(ctx, req)
	if err != nil {
		return nil, nil
	}
	summary := strings.TrimSpace(resp.Text)
	if summary == "" {
		return nil, nil
	}
	tokens := resp.Usage.OutputTokens
	if tokens == 0 {
		tokens = utf8.RuneCountInString(summary) / 4
	}
	return &Result{
		SummaryText:           summary,
		OriginalTokenEstimate: original,
		SummaryTokens:         tokens,
	}, nil
}

// Compactor implements agent.Compactor for automatic in-loop compaction.
type Compactor struct {
	Bus        *eventbus.Bus
	SessionDir string
	SessionID  string
	Logger     *slog.Logger
}

var _ agent.Compactor = (*Compactor)(nil)

// Compact rewrites ec.Messages on success and emits context.compacted.
func (c *Compactor) Compact(ctx context.Context, ec *agent.ExecutionContext, provider llm.Provider) error {
	result, err := CompactMessages(ctx, ec.Messages, provider, "")
	if err != nil || result == nil {
		// Source logs before leaving history unchanged (compactor.py:137,142).
		// Without this auto-compaction silently no-ops on an LLM failure.
		if c.Logger != nil {
			c.Logger.Warn("compactor: LLM call failed or empty summary, skipping compaction",
				"source", "kama.compact.compactor",
				"session_id", c.SessionID, "run_id", ec.RunID, "error", err)
		}
		return nil
	}
	ec.Messages = []llm.Message{
		{Role: "user", Content: jsonStringRaw(result.SummaryText)},
		{Role: "assistant", Content: jsonStringRaw(Continuation)},
	}
	c.writeSummary(result.SummaryText)
	c.Bus.Publish(ctx, protocol.ContextCompactedEvent{
		Type:           "context.compacted",
		SessionID:      c.SessionID,
		Run:            ec.RunID,
		OriginalTokens: result.OriginalTokenEstimate,
		SummaryTokens:  result.SummaryTokens,
		Ts:             protocol.NowISO(),
	})
	return nil
}

func (c *Compactor) writeSummary(text string) {
	if c.SessionDir == "" {
		return
	}
	dir := expandHome(c.SessionDir)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		c.logError(err)
		return
	}
	name := "summary_" + time.Now().UTC().Format("20060102_150405") + ".md"
	if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0o644); err != nil {
		c.logError(err)
	}
}

func (c *Compactor) logError(err error) {
	if c.Logger != nil {
		c.Logger.Error("compactor: failed to write summary", "error", err)
	}
}

func expandHome(p string) string {
	if p == "~" {
		home, _ := os.UserHomeDir()
		return home
	}
	if strings.HasPrefix(p, "~/") {
		home, _ := os.UserHomeDir()
		return filepath.Join(home, p[2:])
	}
	return p
}

// MessagesToText mirrors compactor.py:164-188. Thinking blocks are dropped,
// tool_use/tool_result are rendered as tagged text.
func MessagesToText(messages []llm.Message) string {
	parts := make([]string, 0, len(messages))
	for _, msg := range messages {
		role := strings.ToUpper(msg.Role)
		content := decodeContent(msg.Content)
		switch v := content.(type) {
		case string:
			parts = append(parts, "["+role+"]\n"+v)
		case []any:
			blocks := make([]string, 0, len(v))
			for _, item := range v {
				block, ok := item.(map[string]any)
				if !ok {
					continue
				}
				switch block["type"] {
				case "text":
					blocks = append(blocks, stringValue(block["text"]))
				case "tool_use":
					blocks = append(blocks, "<tool_call name="+stringValue(block["name"])+
						" id="+stringValue(block["id"])+">\n"+pythonRepr(block["input"])+
						"\n</tool_call>")
				case "tool_result":
					blocks = append(blocks, "<tool_result id="+stringValue(block["tool_use_id"])+
						">\n"+stringValue(block["content"])+"\n</tool_result>")
				}
			}
			parts = append(parts, "["+role+"]\n"+strings.Join(blocks, "\n"))
		}
	}
	return strings.Join(parts, compactHistoryJoin)
}

func tokenEstimate(messages []llm.Message) int {
	total := 0
	for _, msg := range messages {
		total += utf8.RuneCountInString(pythonStr(decodeContent(msg.Content)))
	}
	return total / 4
}

func decodeContent(raw json.RawMessage) any {
	if len(raw) == 0 {
		return ""
	}
	var v any
	if json.Unmarshal(raw, &v) != nil {
		return ""
	}
	return v
}

func jsonStringRaw(s string) json.RawMessage {
	raw, _ := json.Marshal(s)
	return raw
}

func stringValue(v any) string {
	if s, ok := v.(string); ok {
		return s
	}
	return pythonRepr(v)
}

// pythonStr matches Python str() for the content shapes used in history.
func pythonStr(v any) string {
	if s, ok := v.(string); ok {
		return s
	}
	return pythonRepr(v)
}

// pythonRepr approximates Python's repr for JSON-derived values so the
// compaction prompt matches the source's f-strings (single-quoted strings,
// {'key': value} dicts).
func pythonRepr(v any) string {
	switch x := v.(type) {
	case nil:
		return "None"
	case bool:
		if x {
			return "True"
		}
		return "False"
	case string:
		return "'" + strings.ReplaceAll(strings.ReplaceAll(x, `\`, `\\`), `'`, `\'`) + "'"
	case float64:
		return strconv.FormatFloat(x, 'g', -1, 64)
	case int:
		return strconv.Itoa(x)
	case []any:
		items := make([]string, len(x))
		for i, item := range x {
			items[i] = pythonRepr(item)
		}
		return "[" + strings.Join(items, ", ") + "]"
	case map[string]any:
		keys := make([]string, 0, len(x))
		for k := range x {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		items := make([]string, 0, len(keys))
		for _, k := range keys {
			items = append(items, pythonRepr(k)+": "+pythonRepr(x[k]))
		}
		return "{" + strings.Join(items, ", ") + "}"
	default:
		raw, _ := json.Marshal(x)
		return string(raw)
	}
}
