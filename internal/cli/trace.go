package cli

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"sort"
	"strconv"
	"strings"
	"time"

	"kama/internal/config"
	"kama/internal/trace"
)

type traceOptions struct {
	RunID     *string
	Layer     string
	Direction string
	Raw       bool
	Follow    bool
}

var traceColors = map[string]string{
	trace.ClientToCore: "\x1b[36m",
	trace.CoreToClient: "\x1b[33m",
	trace.Core:         "\x1b[32m",
	trace.CoreToLLM:    "\x1b[35m",
	trace.LLMToCore:    "\x1b[34m",
}

const traceReset = "\x1b[0m"
const traceBold = "\x1b[1m"

func cmdTrace(ctx context.Context, cfg *config.Config, opts traceOptions, out, errOut io.Writer) int {
	path := config.ExpandHome(cfg.Trace.File)
	f, err := os.Open(path)
	if err != nil {
		fmt.Fprintf(errOut, "trace file not found: %s\n", path)
		return 1
	}
	defer f.Close()

	reader := bufio.NewReader(f)
	for {
		line, readErr := reader.ReadString('\n')
		if len(line) > 0 {
			processTraceLine(line, opts, out)
		}
		if readErr != nil {
			break
		}
	}
	if !opts.Follow {
		return 0
	}

	// Python reopens and seeks to end before polling; use the same 50ms cadence.
	tail, err := os.Open(path)
	if err != nil {
		return 1
	}
	defer tail.Close()
	_, _ = tail.Seek(0, io.SeekEnd)
	tailReader := bufio.NewReader(tail)
	ticker := time.NewTicker(50 * time.Millisecond)
	defer ticker.Stop()
	for {
		line, readErr := tailReader.ReadString('\n')
		if len(line) > 0 {
			processTraceLine(line, opts, out)
		}
		if readErr == io.EOF || readErr == nil {
			select {
			case <-ctx.Done():
				return 0
			case <-ticker.C:
			}
			continue
		}
		select {
		case <-ctx.Done():
			return 0
		case <-ticker.C:
		}
	}
}

func processTraceLine(line string, opts traceOptions, out io.Writer) {
	line = strings.TrimSpace(line)
	if line == "" {
		return
	}
	var rec trace.Record
	if err := json.Unmarshal([]byte(line), &rec); err != nil {
		return
	}
	if opts.RunID != nil && (rec.RunID == nil || *rec.RunID != *opts.RunID) {
		return
	}
	if opts.Layer != "" && rec.Layer != opts.Layer {
		return
	}
	if opts.Direction != "" && rec.Direction != opts.Direction {
		return
	}
	if opts.Raw {
		fmt.Fprintln(out, line)
		return
	}
	fmt.Fprintln(out, formatTraceRecord(rec))
}

func formatTraceRecord(rec trace.Record) string {
	color := traceColors[rec.Direction]
	ts := rec.Ts
	if len(ts) >= 23 {
		ts = ts[11:23]
	}
	direction := fmt.Sprintf("%s%s%-14s%s", color, traceBold, rec.Direction, traceReset)
	kind := fmt.Sprintf("%-13s", rec.Kind)

	parts := make([]string, 0, 3)
	if rec.RunID != nil && *rec.RunID != "" {
		parts = append(parts, "run="+truncateRunID(*rec.RunID))
	}
	if rec.Step != nil {
		parts = append(parts, "step="+strconv.Itoa(*rec.Step))
	}
	parts = append(parts, summarizeTrace(rec))

	return fmt.Sprintf("%s  %s  %s  %s", ts, direction, kind, strings.Join(parts, "  "))
}

func truncateRunID(id string) string {
	if len(id) > 8 {
		return id[:8]
	}
	return id
}

func truncateRunes(s string, n int) string {
	r := []rune(s)
	if len(r) > n {
		return string(r[:n])
	}
	return s
}

func traceData(rec trace.Record) map[string]any {
	var m map[string]any
	_ = json.Unmarshal(rec.Data, &m)
	if m == nil {
		m = map[string]any{}
	}
	return m
}

func nestedMap(v any) map[string]any {
	if m, ok := v.(map[string]any); ok {
		return m
	}
	return map[string]any{}
}

func mapWithDefault(v any, def map[string]any) map[string]any {
	if m, ok := v.(map[string]any); ok {
		return m
	}
	return def
}

func strDefault(m map[string]any, key, def string) string {
	if v, ok := m[key]; ok {
		return pyStr(v)
	}
	return def
}

// pyStr renders JSON values like Python's str()/repr() for the small set of
// values that appear in trace summaries. Nested strings are quoted with single
// quotes, matching Python's repr() of strings inside containers.
func pyStr(v any) string {
	switch x := v.(type) {
	case nil:
		return "None"
	case bool:
		if x {
			return "True"
		}
		return "False"
	case string:
		return x
	case float64:
		return strconv.FormatFloat(x, 'g', -1, 64)
	case []any:
		parts := make([]string, 0, len(x))
		for _, item := range x {
			parts = append(parts, pyRepr(item))
		}
		return "[" + strings.Join(parts, ", ") + "]"
	case map[string]any:
		keys := make([]string, 0, len(x))
		for k := range x {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		parts := make([]string, 0, len(keys))
		for _, k := range keys {
			parts = append(parts, fmt.Sprintf("'%s': %s", k, pyRepr(x[k])))
		}
		return "{" + strings.Join(parts, ", ") + "}"
	default:
		return fmt.Sprint(v)
	}
}

// pyRepr renders a JSON value nested in a container the way Python repr()
// does: strings are single-quoted. Top-level scalars use pyStr (no quotes).
func pyRepr(v any) string {
	if s, ok := v.(string); ok {
		return "'" + s + "'"
	}
	return pyStr(v)
}

// pyStrRaw renders raw JSON the way Python's str() does: object insertion
// order is preserved (map[string]any loses it) and nested strings are quoted.
// Only used for the small fallback summaries; the structured branches above
// read fields directly and are unaffected.
func pyStrRaw(raw json.RawMessage) string {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	tok, err := dec.Token()
	if err != nil {
		return ""
	}
	return pyRawValue(dec, tok)
}

func pyRawValue(dec *json.Decoder, tok json.Token) string {
	switch t := tok.(type) {
	case json.Delim:
		switch t {
		case '{':
			parts := []string{}
			for dec.More() {
				kt, err := dec.Token()
				if err != nil {
					break
				}
				key, _ := kt.(string)
				vt, err := dec.Token()
				if err != nil {
					break
				}
				parts = append(parts, fmt.Sprintf("'%s': %s", key, pyRawValue(dec, vt)))
			}
			_, _ = dec.Token() // closing '}'
			return "{" + strings.Join(parts, ", ") + "}"
		case '[':
			parts := []string{}
			for dec.More() {
				vt, err := dec.Token()
				if err != nil {
					break
				}
				parts = append(parts, pyRawValue(dec, vt))
			}
			_, _ = dec.Token() // closing ']'
			return "[" + strings.Join(parts, ", ") + "]"
		}
	case nil:
		return "None"
	case bool:
		if t {
			return "True"
		}
		return "False"
	case string:
		return "'" + t + "'"
	case json.Number:
		return string(t)
	}
	return fmt.Sprint(tok)
}

func rawField(data json.RawMessage, key string) json.RawMessage {
	var m map[string]json.RawMessage
	if err := json.Unmarshal(data, &m); err != nil {
		return nil
	}
	return m[key]
}

func pyCount(data map[string]any, listKey, countKey, fallback string) string {
	if items, ok := data[listKey].([]any); ok {
		return strconv.Itoa(len(items))
	}
	return strDefault(data, countKey, fallback)
}

func summarizeTrace(rec trace.Record) string {
	data := traceData(rec)
	switch rec.Kind {
	case trace.KindCommand:
		goal := strDefault(mapWithDefault(data["params"], map[string]any{}), "goal", "")
		suffix := ""
		if goal != "" {
			suffix = fmt.Sprintf("  goal=\"%s\"", truncateRunes(goal, 50))
		}
		return fmt.Sprintf("method=%s%s", pyStr(data["method"]), suffix)
	case trace.KindResponse:
		result := mapWithDefault(data["result"], map[string]any{})
		if id, exists := result["run_id"]; exists {
			return "run_id=" + truncateRunID(pyStr(id))
		}
		raw := rawField(rec.Data, "result")
		if len(raw) == 0 {
			return "{}"
		}
		return truncateRunes(pyStrRaw(raw), 60)
	case trace.KindError:
		err := nestedMap(data["error"])
		return fmt.Sprintf("code=%s  %s", pyStr(err["code"]), strDefault(err, "message", ""))
	case trace.KindPush:
		return fmt.Sprintf("event=%s  sub=%s", pyStr(data["event_type"]), pyStr(data["sub_id"]))
	case trace.KindEvent:
		return fmt.Sprintf("type=%s", pyStr(data["type"]))
	case trace.KindAPICall:
		return fmt.Sprintf("msgs=%s  tools=%s",
			pyCount(data, "messages", "message_count", "?"),
			pyCount(data, "tool_schemas", "tool_count", "?"))
	case trace.KindAPIResponse:
		return fmt.Sprintf("stop=%s  latency=%sms  out_tokens=%s",
			pyStr(data["stop_reason"]), pyStr(data["latency_ms"]),
			strDefault(mapWithDefault(data["usage"], map[string]any{}), "output_tokens", "?"))
	default:
		return truncateRunes(pyStrRaw(rec.Data), 60)
	}
}
