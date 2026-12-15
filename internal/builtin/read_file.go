package builtin

import (
	"context"
	"encoding/json"
	"fmt"
	"os"

	"kama/internal/tools"
)

const maxReadFileBytes = 512 * 1024

// ReadFileParams is the decoded parameter model for the read_file tool.
type ReadFileParams struct {
	Path string `json:"path"`
}

// ReadFileTool reads a text file, truncated at 512 KB.
type ReadFileTool struct{}

func NewReadFileTool() *ReadFileTool { return &ReadFileTool{} }

func (t *ReadFileTool) Name() string { return "read_file" }

func (t *ReadFileTool) Description() string {
	return "Read the text content of a file. Path must be relative to the current working directory. " +
		"Files larger than 512 KB are truncated."
}

const readFileSchema = `{
  "type": "object",
  "properties": {
    "path": {"type": "string", "description": "Relative path to the file (relative to current working directory)."}
  },
  "required": ["path"]
}`

func (t *ReadFileTool) InputSchema() json.RawMessage { return json.RawMessage(readFileSchema) }

func (t *ReadFileTool) DecodeParams(raw json.RawMessage) (any, error) {
	obj, err := decodeObject(raw)
	if err != nil {
		return nil, err
	}
	path, err := decodeRequiredString(obj, "path")
	if err != nil {
		return nil, err
	}
	return &ReadFileParams{Path: path}, nil
}

func (t *ReadFileTool) Invoke(_ context.Context, params any) (tools.Result, error) {
	p, ok := params.(*ReadFileParams)
	if !ok {
		return tools.Result{}, fmt.Errorf("read_file: invalid params type %T", params)
	}
	if hasTraversal(p.Path) {
		return traversalResult(p.Path), nil
	}
	raw, err := os.ReadFile(p.Path)
	if err != nil {
		return runtimeError(err.Error()), nil
	}
	return tools.Result{Content: truncateBytes(raw, maxReadFileBytes)}, nil
}
