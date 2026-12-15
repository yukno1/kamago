package builtin

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

var testCtx = context.Background()

func TestWriteFileTool(t *testing.T) {
	tool := NewWriteFileTool()
	tmp := t.TempDir()

	t.Run("creates file and returns size", func(t *testing.T) {
		target := filepath.Join(tmp, "out.txt")
		params := decodeForTest(t, tool, fmt.Sprintf(`{"path":%q,"content":"hello world"}`, target))
		res, err := tool.Invoke(testCtx, params)
		if err != nil || res.IsError {
			t.Fatalf("unexpected failure: res=%+v err=%v", res, err)
		}
		if !strings.Contains(res.Content, "11 bytes") {
			t.Fatalf("content = %q, want byte count 11", res.Content)
		}
		got, err := os.ReadFile(target)
		if err != nil || string(got) != "hello world" {
			t.Fatalf("file content = %q, err = %v", got, err)
		}
	})

	t.Run("creates parent dirs", func(t *testing.T) {
		target := filepath.Join(tmp, "a", "b", "file.txt")
		params := decodeForTest(t, tool, fmt.Sprintf(`{"path":%q,"content":"x"}`, target))
		res, err := tool.Invoke(testCtx, params)
		if err != nil || res.IsError {
			t.Fatalf("unexpected failure: res=%+v err=%v", res, err)
		}
		if _, err := os.Stat(target); err != nil {
			t.Fatalf("file was not created: %v", err)
		}
	})

	t.Run("rejects oversize content", func(t *testing.T) {
		target := filepath.Join(tmp, "large.txt")
		raw, _ := json.Marshal(map[string]string{
			"path":    target,
			"content": strings.Repeat("x", maxWriteFileBytes+1),
		})
		params, err := tool.DecodeParams(raw)
		if err != nil {
			t.Fatalf("DecodeParams failed: %v", err)
		}
		res, err := tool.Invoke(testCtx, params)
		if err != nil {
			t.Fatalf("unexpected go error: %v", err)
		}
		if !res.IsError || res.ErrorType != errorTypeRuntime || !strings.Contains(res.Content, "content too large") {
			t.Fatalf("unexpected result: %+v", res)
		}
		if _, err := os.Stat(target); !os.IsNotExist(err) {
			t.Fatalf("oversize content must not create a file, stat err = %v", err)
		}
	})

	t.Run("rejects traversal", func(t *testing.T) {
		for _, path := range []string{"../secret.txt", `a\..\b\secret.txt`, "a/../b"} {
			params := decodeForTest(t, tool, fmt.Sprintf(`{"path":%q,"content":"x"}`, path))
			res, err := tool.Invoke(testCtx, params)
			if err != nil {
				t.Fatalf("unexpected go error: %v", err)
			}
			if !res.IsError || res.ErrorType != errorTypeRuntime || !strings.Contains(res.Content, "path traversal not allowed") {
				t.Fatalf("path %q: unexpected result %+v", path, res)
			}
		}
	})
}

func TestReadFileTool(t *testing.T) {
	tool := NewReadFileTool()
	tmp := t.TempDir()

	t.Run("truncates at 512KB", func(t *testing.T) {
		target := filepath.Join(tmp, "big.bin")
		if err := os.WriteFile(target, []byte(strings.Repeat("a", 600*1024)), 0644); err != nil {
			t.Fatal(err)
		}
		params := decodeForTest(t, tool, fmt.Sprintf(`{"path":%q}`, target))
		res, err := tool.Invoke(testCtx, params)
		if err != nil || res.IsError {
			t.Fatalf("unexpected failure: res=%+v err=%v", res, err)
		}
		if !strings.HasPrefix(res.Content, strings.Repeat("a", 512*1024)) ||
			!strings.HasSuffix(res.Content, "\n[truncated]") {
			t.Fatalf("truncation marker or prefix missing: len=%d", len(res.Content))
		}
	})

	t.Run("rejects traversal components only", func(t *testing.T) {
		for _, path := range []string{"../secret.txt", `a\..\b`, "a/../b"} {
			params := decodeForTest(t, tool, fmt.Sprintf(`{"path":%q}`, path))
			res, err := tool.Invoke(testCtx, params)
			if err != nil {
				t.Fatalf("unexpected go error: %v", err)
			}
			if !res.IsError || res.ErrorType != errorTypeRuntime || !strings.Contains(res.Content, "path traversal not allowed") {
				t.Fatalf("path %q: unexpected result %+v", path, res)
			}
		}
	})

	t.Run("absolute path with ..foo component is allowed", func(t *testing.T) {
		dir := filepath.Join(tmp, "..foo")
		if err := os.MkdirAll(dir, 0755); err != nil {
			t.Fatal(err)
		}
		target := filepath.Join(dir, "note.txt")
		if err := os.WriteFile(target, []byte("kept"), 0644); err != nil {
			t.Fatal(err)
		}
		params := decodeForTest(t, tool, fmt.Sprintf(`{"path":%q}`, target))
		res, err := tool.Invoke(testCtx, params)
		if err != nil || res.IsError {
			t.Fatalf("unexpected failure: res=%+v err=%v", res, err)
		}
		if res.Content != "kept" {
			t.Fatalf("content = %q, want kept", res.Content)
		}
	})

	t.Run("missing file is runtime error", func(t *testing.T) {
		params := decodeForTest(t, tool, fmt.Sprintf(`{"path":%q}`, filepath.Join(tmp, "missing")))
		res, err := tool.Invoke(testCtx, params)
		if err != nil || !res.IsError || res.ErrorType != errorTypeRuntime {
			t.Fatalf("unexpected result: res=%+v err=%v", res, err)
		}
	})
}

func TestListDirTool(t *testing.T) {
	tool := NewListDirTool()
	tmp := t.TempDir()

	t.Run("shows files including hidden", func(t *testing.T) {
		for _, name := range []string{"foo.py", "bar.md", ".hidden"} {
			if err := os.WriteFile(filepath.Join(tmp, name), []byte("x"), 0644); err != nil {
				t.Fatal(err)
			}
		}
		params := decodeForTest(t, tool, fmt.Sprintf(`{"path":%q}`, tmp))
		res, err := tool.Invoke(testCtx, params)
		if err != nil || res.IsError {
			t.Fatalf("unexpected failure: res=%+v err=%v", res, err)
		}
		for _, want := range []string{"foo.py", "bar.md", ".hidden"} {
			if !strings.Contains(res.Content, want) {
				t.Fatalf("content missing %q: %s", want, res.Content)
			}
		}
	})

	t.Run("respects max depth", func(t *testing.T) {
		root := filepath.Join(tmp, "depth")
		child := filepath.Join(root, "child")
		grandchild := filepath.Join(child, "grandchild")
		if err := os.MkdirAll(grandchild, 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(grandchild, "deep.txt"), []byte("x"), 0644); err != nil {
			t.Fatal(err)
		}
		params := decodeForTest(t, tool, fmt.Sprintf(`{"path":%q,"max_depth":1}`, root))
		res, err := tool.Invoke(testCtx, params)
		if err != nil || res.IsError {
			t.Fatalf("unexpected failure: res=%+v err=%v", res, err)
		}
		if !strings.Contains(res.Content, "child") || strings.Contains(res.Content, "deep.txt") {
			t.Fatalf("depth limit not honored: %s", res.Content)
		}
	})

	t.Run("entry cap marks truncation", func(t *testing.T) {
		root := filepath.Join(tmp, "many")
		if err := os.MkdirAll(root, 0755); err != nil {
			t.Fatal(err)
		}
		for i := 0; i < 205; i++ {
			if err := os.WriteFile(filepath.Join(root, fmt.Sprintf("f%03d.txt", i)), []byte("x"), 0644); err != nil {
				t.Fatal(err)
			}
		}
		params := decodeForTest(t, tool, fmt.Sprintf(`{"path":%q,"max_depth":1}`, root))
		res, err := tool.Invoke(testCtx, params)
		if err != nil || res.IsError {
			t.Fatalf("unexpected failure: res=%+v err=%v", res, err)
		}
		if !strings.Contains(res.Content, "... (truncated)") {
			t.Fatalf("missing truncation marker: %s", res.Content)
		}
	})

	t.Run("missing path and traversal", func(t *testing.T) {
		for _, tc := range []struct{ path, want string }{
			{filepath.Join(tmp, "nope"), "no such directory"},
			{"../", "path traversal not allowed"},
		} {
			params := decodeForTest(t, tool, fmt.Sprintf(`{"path":%q}`, tc.path))
			res, err := tool.Invoke(testCtx, params)
			if err != nil || !res.IsError || res.ErrorType != errorTypeRuntime || !strings.Contains(res.Content, tc.want) {
				t.Fatalf("path %q: result=%+v err=%v", tc.path, res, err)
			}
		}
	})

	t.Run("depth clamp and default", func(t *testing.T) {
		for _, tc := range []struct {
			raw  string
			want int
		}{
			{`{}`, 2},
			{`{"max_depth":9}`, 4},
			{`{"max_depth":0}`, 1},
		} {
			got := decodeForTest(t, tool, tc.raw).(*ListDirParams)
			if got.MaxDepth != tc.want {
				t.Fatalf("raw %s: MaxDepth=%d want %d", tc.raw, got.MaxDepth, tc.want)
			}
		}
	})
}
