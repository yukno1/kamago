package session

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"kama/internal/compact"
	"kama/internal/llm"
	"kama/internal/protocol"
)

// Store mirrors core/session/store.py. It owns all on-disk session I/O;
// managers hold the in-memory index and per-session locks.
type Store struct {
	root string
}

// NewStore creates the sessions root (expanduser for a leading "~").
func NewStore(root string) (*Store, error) {
	dir := expandHome(root)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, err
	}
	return &Store{root: dir}, nil
}

func (s *Store) SessionDir(sid string) string { return filepath.Join(s.root, sid) }
func (s *Store) RunsDir(sid string) string    { return filepath.Join(s.SessionDir(sid), "runs") }
func (s *Store) Root() string                 { return s.root }

// writeJSONLines encodes with ensure_ascii=False semantics: Go's encoder
// escapes <, > and & by default, so SetEscapeHTML(false) is required to match
// Python's json.dumps output used by golden fixtures.
func writeJSONLines(v any, indent string) ([]byte, error) {
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", indent)
	if err := enc.Encode(v); err != nil {
		return nil, err
	}
	return b.Bytes(), nil
}

func jsonLine(v any) ([]byte, error) {
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return nil, err
	}
	return b.Bytes(), nil
}

// WriteMeta mirrors store.py:36-42 (indent-2 JSON plus trailing newline).
func (s *Store) WriteMeta(sess *Session) error {
	dir := s.SessionDir(sess.ID)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	raw, err := writeJSONLines(sess, "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(dir, "meta.json"), raw, 0o644)
}

// ReadMeta restores a session from meta.json (used by fixtures/tests; normal
// operation intentionally does not rehydrate sessions after restart, D4).
func (s *Store) ReadMeta(sid string) (*Session, error) {
	raw, err := os.ReadFile(filepath.Join(s.SessionDir(sid), "meta.json"))
	if err != nil {
		return nil, err
	}
	var sess Session
	if err := json.Unmarshal(raw, &sess); err != nil {
		return nil, err
	}
	return &sess, nil
}

type threadRow struct {
	Ts      string          `json:"ts"`
	Role    string          `json:"role"`
	Content json.RawMessage `json:"content"`
	RunID   string          `json:"run_id,omitempty"`
}

// AppendMessage appends one thread row. runID is omitted when empty (the raw
// /cmd user message is archived without a run id, source manager.py:88).
func (s *Store) AppendMessage(sid, role string, content json.RawMessage, runID string) error {
	dir := s.SessionDir(sid)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	raw, err := jsonLine(threadRow{Ts: protocol.NowISO(), Role: role, Content: content, RunID: runID})
	if err != nil {
		return err
	}
	f, err := os.OpenFile(filepath.Join(dir, "thread.jsonl"), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		return err
	}
	defer f.Close()
	_, err = f.Write(raw)
	return err
}

// AppendMessages writes every new run message with the same run_id.
func (s *Store) AppendMessages(sid string, messages []llm.Message, runID string) error {
	for _, msg := range messages {
		if err := s.AppendMessage(sid, msg.Role, msg.Content, runID); err != nil {
			return err
		}
	}
	return nil
}

// ReadMessages mirrors store.py:81-108: skip broken rows, trim a trailing
// orphan tool_use, then apply the fixed 8000/4000 truncation budget (D3).
func (s *Store) ReadMessages(sid string) ([]llm.Message, error) {
	path := filepath.Join(s.SessionDir(sid), "thread.jsonl")
	f, err := os.Open(path)
	if err != nil {
		if os.IsNotExist(err) {
			return []llm.Message{}, nil
		}
		return nil, err
	}
	defer f.Close()

	messages := make([]llm.Message, 0)
	scanner := bufio.NewScanner(f)
	scanner.Buffer(make([]byte, 0, 64*1024), 64*1024*1024)
	lineNo := 0
	for scanner.Scan() {
		lineNo++
		line := scanner.Bytes()
		if len(bytes.TrimSpace(line)) == 0 {
			continue
		}
		var row struct {
			Role    string          `json:"role"`
			Content json.RawMessage `json:"content"`
		}
		if err := json.Unmarshal(line, &row); err != nil {
			continue
		}
		if row.Role != "user" && row.Role != "assistant" {
			continue
		}
		content := row.Content
		if len(content) == 0 {
			content = json.RawMessage(`""`)
		}
		messages = append(messages, llm.Message{Role: row.Role, Content: content})
	}
	if err := scanner.Err(); err != nil {
		return nil, err
	}
	return compact.TruncateToolResults(trimOrphanToolUse(messages)), nil
}

// trimOrphanToolUse mirrors store.py:111-130. It keeps every message up to
// the last point where no tool_use id is left unmatched.
func trimOrphanToolUse(messages []llm.Message) []llm.Message {
	pending := map[string]bool{}
	lastBalanced := 0
	for idx, msg := range messages {
		ids := blockIDs(msg)
		if msg.Role == "assistant" {
			for _, id := range ids.toolUse {
				pending[id] = true
			}
		} else if msg.Role == "user" {
			for _, id := range ids.toolResult {
				delete(pending, id)
			}
		}
		if len(pending) == 0 {
			lastBalanced = idx + 1
		}
	}
	if len(pending) > 0 {
		return messages[:lastBalanced]
	}
	return messages
}

type blockIDsResult struct {
	toolUse    []string
	toolResult []string
}

func blockIDs(msg llm.Message) blockIDsResult {
	var out blockIDsResult
	var blocks []struct {
		Type      string `json:"type"`
		ID        string `json:"id"`
		ToolUseID string `json:"tool_use_id"`
	}
	if json.Unmarshal(msg.Content, &blocks) != nil {
		return out
	}
	for _, b := range blocks {
		switch b.Type {
		case "tool_use":
			out.toolUse = append(out.toolUse, b.ID)
		case "tool_result":
			out.toolResult = append(out.toolResult, b.ToolUseID)
		}
	}
	return out
}

// WriteCompacted mirrors store.py:132-142: rename the old thread to a
// timestamped .bak, then rewrite the whole table as the synthetic pair.
func (s *Store) WriteCompacted(sid string, messages []llm.Message) error {
	dir := s.SessionDir(sid)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	path := filepath.Join(dir, "thread.jsonl")
	ts := time.Now().UTC().Format("20060102_150405")
	if _, err := os.Stat(path); err == nil {
		if err := os.Rename(path, filepath.Join(dir, "thread_"+ts+".jsonl.bak")); err != nil {
			return err
		}
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o644)
	if err != nil {
		return err
	}
	defer f.Close()
	for _, msg := range messages {
		raw, err := jsonLine(threadRow{Ts: protocol.NowISO(), Role: msg.Role, Content: msg.Content})
		if err != nil {
			return err
		}
		if _, err := f.Write(raw); err != nil {
			return err
		}
	}
	return nil
}

// ReadNotes returns the full notes.md, or "" when absent.
func (s *Store) ReadNotes(sid string) string {
	raw, err := os.ReadFile(filepath.Join(s.SessionDir(sid), "notes.md"))
	if err != nil {
		return ""
	}
	return string(raw)
}

// AppendNote mirrors store.py:151-156.
func (s *Store) AppendNote(sid, content, runID string) error {
	dir := s.SessionDir(sid)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	entry := fmt.Sprintf("## Note (%s, %s)\n%s\n\n", protocol.NowISO(), runID, content)
	f, err := os.OpenFile(filepath.Join(dir, "notes.md"), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		return err
	}
	defer f.Close()
	_, err = f.WriteString(entry)
	return err
}

// noteSink binds a run_id to the narrow interface used by builtin.NoteSaveTool.
type noteSink struct {
	store *Store
	sid   string
	runID string
}

func (n *noteSink) AppendNote(content string) error {
	return n.store.AppendNote(n.sid, content, n.runID)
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
