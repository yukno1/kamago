package session

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"unicode/utf8"

	"kama/internal/compact"
	"kama/internal/llm"
)

func copyFixture(t *testing.T, src, dst string) {
	t.Helper()
	entries, err := os.ReadDir(src)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(dst, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		raw, err := os.ReadFile(filepath.Join(src, e.Name()))
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dst, e.Name()), raw, 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

func stringRaw(s string) json.RawMessage {
	raw, _ := json.Marshal(s)
	return raw
}

// TestC3FixtureIsReadableByGoStore is the P4 interop gate: a Python-created
// session directory (checked into testdata) must replay through Go unchanged,
// including orphan tool_use trimming and note continuation.
func TestC3FixtureIsReadableByGoStore(t *testing.T) {
	root := t.TempDir()
	const sid = "sess-c3fixture0001"
	copyFixture(t, filepath.Join("..", "..", "testdata", "sessions", sid), filepath.Join(root, sid))
	store, err := NewStore(root)
	if err != nil {
		t.Fatal(err)
	}
	meta, err := store.ReadMeta(sid)
	if err != nil {
		t.Fatal(err)
	}
	if meta.Mode != ModeChat || meta.Title != "C3 fixture" || len(meta.RunIDs) != 1 {
		t.Fatalf("meta = %+v", meta)
	}
	msgs, err := store.ReadMessages(sid)
	if err != nil {
		t.Fatal(err)
	}
	if len(msgs) != 3 {
		t.Fatalf("read %d messages, want 3 after orphan trim: %+v", len(msgs), msgs)
	}
	if msgs[0].Role != "user" || string(msgs[0].Content) != `"hello"` {
		t.Fatalf("first message = %+v", msgs[0])
	}
	var lastContent []map[string]any
	if err := json.Unmarshal(msgs[2].Content, &lastContent); err != nil {
		t.Fatal(err)
	}
	if len(lastContent) != 1 || lastContent[0]["type"] != "tool_result" {
		t.Fatalf("unexpected trailing content: %s", msgs[2].Content)
	}
	// The fixture carries an >8000-rune tool_result in Python on-disk format;
	// the C3 gate must prove Go truncates it with the same marker as budget.py.
	truncText, _ := lastContent[0]["content"].(string)
	wantMarker := compact.TruncationMarker(8010 - compact.ToolResultKeep)
	if !strings.Contains(truncText, wantMarker) {
		t.Fatalf("C3 truncation marker missing: suffix=%q", truncText[len(truncText)-60:])
	}
	if utf8.RuneCountInString(truncText) > compact.ToolResultLimit {
		t.Fatalf("C3 tool_result not truncated: %d runes", utf8.RuneCountInString(truncText))
	}
	// Python compaction backup files are not message rows and must be ignored.
	entries, err := os.ReadDir(filepath.Join(root, sid))
	if err != nil {
		t.Fatal(err)
	}
	foundBak := false
	for _, e := range entries {
		if strings.HasSuffix(e.Name(), ".jsonl.bak") {
			foundBak = true
		}
	}
	if !foundBak {
		t.Fatal("C3 fixture backup file not copied; truncation-on-real-data gate weakened")
	}
	if notes := store.ReadNotes(sid); !strings.Contains(notes, "remember me") {
		t.Fatalf("notes = %q", notes)
	}
}

func TestReadMessagesSkipsBrokenRowsAndTruncates(t *testing.T) {
	store, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	const sid = "sess-unit"
	dir := store.SessionDir(sid)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	long := strings.Repeat("中", compact.ToolResultLimit+50)
	blocks, _ := json.Marshal([]map[string]any{{
		"type": "tool_result", "tool_use_id": "t1", "content": long,
	}})
	lines := []string{
		"",
		"not json",
		`{"role":"system","content":"ignored"}`,
		`{"role":"user","content":"hello"}`,
		`{"role":"user","content":` + string(blocks) + `}`,
	}
	if err := os.WriteFile(filepath.Join(dir, "thread.jsonl"), []byte(strings.Join(lines, "\n")+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	msgs, err := store.ReadMessages(sid)
	if err != nil {
		t.Fatal(err)
	}
	if len(msgs) != 2 {
		t.Fatalf("messages = %d", len(msgs))
	}
	var truncated []map[string]any
	if err := json.Unmarshal(msgs[1].Content, &truncated); err != nil {
		t.Fatal(err)
	}
	content, _ := truncated[0]["content"].(string)
	if !strings.Contains(content, compact.TruncationMarker(50+compact.ToolResultLimit-compact.ToolResultKeep)) {
		t.Fatalf("truncation marker missing: %q", content[len(content)-60:])
	}
}

func TestWriteCompactedCreatesBackupAndSyntheticPair(t *testing.T) {
	store, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	const sid = "sess-compact"
	if err := store.AppendMessage(sid, "user", stringRaw("old"), "run-1"); err != nil {
		t.Fatal(err)
	}
	replacement := []llm.Message{
		{Role: "user", Content: stringRaw("summary")},
		{Role: "assistant", Content: stringRaw(compact.Continuation)},
	}
	if err := store.WriteCompacted(sid, replacement); err != nil {
		t.Fatal(err)
	}
	entries, err := os.ReadDir(store.SessionDir(sid))
	if err != nil {
		t.Fatal(err)
	}
	foundBackup := false
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), "thread_") && strings.HasSuffix(e.Name(), ".jsonl.bak") {
			foundBackup = true
		}
	}
	if !foundBackup {
		t.Fatalf("no .bak file in %v", entries)
	}
	msgs, err := store.ReadMessages(sid)
	if err != nil {
		t.Fatal(err)
	}
	if len(msgs) != 2 || string(msgs[0].Content) != `"summary"` {
		t.Fatalf("compacted history = %+v", msgs)
	}
}

func TestAppendNote(t *testing.T) {
	store, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := store.AppendNote("sess-n", "durable fact", "run-9"); err != nil {
		t.Fatal(err)
	}
	got := store.ReadNotes("sess-n")
	if !strings.Contains(got, "## Note (") || !strings.Contains(got, ", run-9)") || !strings.Contains(got, "durable fact") {
		t.Fatalf("note = %q", got)
	}
}
