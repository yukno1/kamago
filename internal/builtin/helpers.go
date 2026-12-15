// Package builtin implements the nine built-in tools ported from KamaClaude's
// core/tools/builtin package. Each tool satisfies the tools.Tool contract.
package builtin

import (
	"encoding/json"
	"fmt"
	"strings"

	"kama/internal/tools"
)

const (
	errorTypeRuntime = "runtime_error"
	errorTypeTimeout = "timeout"
)

// decodeObject rejects non-object JSON so a bad payload becomes a schema_error
// instead of silently decoding into a zero-valued params struct.
func decodeObject(raw json.RawMessage) (map[string]json.RawMessage, error) {
	var obj map[string]json.RawMessage
	if err := json.Unmarshal(raw, &obj); err != nil {
		return nil, err
	}
	if obj == nil {
		return nil, fmt.Errorf("expected a JSON object")
	}
	return obj, nil
}

// requireFields treats a missing or explicit null value as a missing required
// field, matching pydantic's validation of required scalar fields.
func requireFields(obj map[string]json.RawMessage, names ...string) error {
	for _, name := range names {
		v, ok := obj[name]
		if !ok || string(v) == "null" {
			return fmt.Errorf("missing required field: %s", name)
		}
	}
	return nil
}

func rejectNull(obj map[string]json.RawMessage, names ...string) error {
	for _, name := range names {
		if v, ok := obj[name]; ok && string(v) == "null" {
			return fmt.Errorf("field %s must not be null", name)
		}
	}
	return nil
}

func decodeRequiredString(obj map[string]json.RawMessage, name string) (string, error) {
	if err := requireFields(obj, name); err != nil {
		return "", err
	}
	var s string
	if err := json.Unmarshal(obj[name], &s); err != nil {
		return "", fmt.Errorf("field %s must be a string", name)
	}
	return s, nil
}

// decodeStringish accepts a JSON string or a JSON number. The Python task
// tools use bare dicts with int(str(x)) coercion and declare integer IDs; this
// keeps IDs as strings on the Go side while accepting either wire form.
func decodeStringish(raw json.RawMessage) (string, error) {
	var s string
	if err := json.Unmarshal(raw, &s); err == nil {
		return s, nil
	}
	var n json.Number
	if err := json.Unmarshal(raw, &n); err == nil {
		return n.String(), nil
	}
	return "", fmt.Errorf("expected a string or number")
}

func decodeStringishArray(raw json.RawMessage) ([]string, error) {
	var items []json.RawMessage
	if err := json.Unmarshal(raw, &items); err != nil {
		return nil, fmt.Errorf("expected an array")
	}
	out := make([]string, 0, len(items))
	for _, item := range items {
		s, err := decodeStringish(item)
		if err != nil {
			return nil, err
		}
		out = append(out, s)
	}
	return out, nil
}

func runtimeError(content string) tools.Result {
	return tools.Result{Content: content, IsError: true, ErrorType: errorTypeRuntime}
}

func runtimeErrorf(format string, args ...any) tools.Result {
	return runtimeError(fmt.Sprintf(format, args...))
}

// hasTraversal mirrors Python's `".." in Path(path).parts`: only a complete
// component is rejected, on either separator. "..foo" is allowed and absolute
// paths are deliberately allowed (migration quirk D2).
func hasTraversal(path string) bool {
	for _, part := range strings.FieldsFunc(path, func(r rune) bool { return r == '/' || r == '\\' }) {
		if part == ".." {
			return true
		}
	}
	return false
}

func traversalResult(path string) tools.Result {
	return runtimeErrorf("path traversal not allowed: %s", path)
}

// truncateBytes decodes with replacement and appends the marker only when the
// raw byte length exceeds limit, matching Python's raw[:limit] slicing.
func truncateBytes(raw []byte, limit int) string {
	if len(raw) > limit {
		return strings.ToValidUTF8(string(raw[:limit]), "\uFFFD") + "\n[truncated]"
	}
	return strings.ToValidUTF8(string(raw), "\uFFFD")
}

// truncateBashOutput mirrors bash.py:69-72: the truncation decision uses the
// raw byte length, but the slice is taken over the decoded string by character
// count (Python str slicing is by code point, not byte).
func truncateBashOutput(raw []byte, limit int) string {
	if len(raw) <= limit {
		return strings.ToValidUTF8(string(raw), "\uFFFD")
	}
	runes := []rune(strings.ToValidUTF8(string(raw), "\uFFFD"))
	if len(runes) > limit {
		runes = runes[:limit]
	}
	return string(runes) + "\n[truncated]"
}
