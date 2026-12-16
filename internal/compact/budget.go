// Package compact mirrors core/compact/budget.py and core/compact/compactor.py.
package compact

import (
	"encoding/json"
	"fmt"
	"strings"
	"unicode/utf8"

	"kama/internal/llm"
)

// D3: these constants are the effective truncation budget. The config fields
// ToolResultLimit/ToolResultKeep are parsed but unused in the source, so P4
// deliberately consumes only AutoThreshold.
const (
	ToolResultLimit = 8000
	ToolResultKeep  = 4000
)

// TruncationMarker matches budget.py:33. Python len() counts Unicode code
// points, so all counts here are rune counts rather than byte lengths.
func TruncationMarker(omitted int) string {
	return fmt.Sprintf("\n[... %d chars omitted. Full output in run events.]", omitted)
}

type resultBlock struct {
	Type    string          `json:"type"`
	Content json.RawMessage `json:"content"`
}

// TruncateToolResults mirrors budget.py:10-37. Messages whose content is not a
// block array, and blocks other than string-valued tool_result, are preserved
// byte-for-byte so thinking signatures never round-trip through a map.
func TruncateToolResults(messages []llm.Message) []llm.Message {
	out := make([]llm.Message, len(messages))
	copy(out, messages)
	for i := range out {
		if out[i].Role != "user" || !isJSONArray(out[i].Content) {
			continue
		}
		var blocks []json.RawMessage
		if json.Unmarshal(out[i].Content, &blocks) != nil || len(blocks) == 0 {
			continue
		}
		changed := false
		for j, raw := range blocks {
			var probe resultBlock
			if json.Unmarshal(raw, &probe) != nil || probe.Type != "tool_result" || isJSONArray(probe.Content) {
				continue
			}
			var text string
			if json.Unmarshal(probe.Content, &text) != nil {
				continue
			}
			n := utf8.RuneCountInString(text)
			if n <= ToolResultLimit {
				continue
			}
			chars := []rune(text)
			omitted := n - ToolResultKeep
			truncated := string(chars[:ToolResultKeep]) + TruncationMarker(omitted)
			replacement, err := replaceJSONKey(raw, "content", truncated)
			if err != nil {
				continue
			}
			blocks[j] = replacement
			changed = true
		}
		if changed {
			merged, err := json.Marshal(blocks)
			if err != nil {
				continue
			}
			out[i].Content = merged
		}
	}
	return out
}

func isJSONArray(raw json.RawMessage) bool {
	s := strings.TrimSpace(string(raw))
	return strings.HasPrefix(s, "[")
}

// replaceJSONKey preserves the original key set while replacing one string
// value. Map ordering is acceptable here: only truncated tool_result blocks
// go through it, and D1 requires semantic rather than byte-level parity.
func replaceJSONKey(raw json.RawMessage, key, value string) (json.RawMessage, error) {
	var obj map[string]json.RawMessage
	if err := json.Unmarshal(raw, &obj); err != nil {
		return nil, err
	}
	v, err := json.Marshal(value)
	if err != nil {
		return nil, err
	}
	obj[key] = v
	return json.Marshal(obj)
}
