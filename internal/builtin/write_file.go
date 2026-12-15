package builtin

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"

	"kama/internal/tools"
)

const maxWriteFileBytes = 1 * 1024 * 1024

// WriteFileParams is the decoded parameter model for the write_file tool.
type WriteFileParams struct {
	Path    string `json:"path"`
	Content string `json:"content"`
}

// WriteFileTool writes UTF-8 text, creating parent directories as needed.
type WriteFileTool struct{}

func NewWriteFileTool() *WriteFileTool { return &WriteFileTool{} }

func (t *WriteFileTool) Name() string { return "write_file" }

func (t *WriteFileTool) Description() string {
	return "Write text content to a file, creating it (and any parent directories) if it " +
		"does not exist, or overwriting it if it does. Path must be relative to the current " +
		"working directory. Content size is limited to 1 MB."
}

const writeFileSchema = `{
  "type": "object",
  "properties": {
    "path": {"type": "string", "description": "Relative path to the file (relative to current working directory)."},
    "content": {"type": "string", "description": "Text content to write."}
  },
  "required": ["path", "content"]
}`

func (t *WriteFileTool) InputSchema() json.RawMessage { return json.RawMessage(writeFileSchema) }

func (t *WriteFileTool) DecodeParams(raw json.RawMessage) (any, error) {
	obj, err := decodeObject(raw)
	if err != nil {
		return nil, err
	}
	path, err := decodeRequiredString(obj, "path")
	if err != nil {
		return nil, err
	}
	content, err := decodeRequiredString(obj, "content")
	if err != nil {
		return nil, err
	}
	return &WriteFileParams{Path: path, Content: content}, nil
}

func (t *WriteFileTool) Invoke(_ context.Context, params any) (tools.Result, error) {
	p, ok := params.(*WriteFileParams)
	if !ok {
		return tools.Result{}, fmt.Errorf("write_file: invalid params type %T", params)
	}
	if hasTraversal(p.Path) {
		return traversalResult(p.Path), nil
	}

	size := len(p.Content) // Go strings are UTF-8; this is the encoded byte count.
	if size > maxWriteFileBytes {
		return runtimeErrorf("content too large: %d bytes (limit 1 MB)", size), nil
	}
	if err := os.MkdirAll(filepath.Dir(p.Path), 0755); err != nil {
		return runtimeError(err.Error()), nil
	}
	if err := os.WriteFile(p.Path, []byte(p.Content), 0644); err != nil {
		return runtimeError(err.Error()), nil
	}
	return tools.Result{Content: fmt.Sprintf("wrote %d bytes to %s", size, p.Path)}, nil
}
