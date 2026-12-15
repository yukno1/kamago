package builtin

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"kama/internal/tools"
)

// NoteSaveParams is the decoded parameter model for the note_save tool.
type NoteSaveParams struct {
	Content string `json:"content"`
}

// NoteSaveTool appends a durable fact to the current session's notes.
type NoteSaveTool struct {
	sink NoteSink
}

func NewNoteSaveTool(sink NoteSink) *NoteSaveTool { return &NoteSaveTool{sink: sink} }

func (t *NoteSaveTool) Name() string { return "note_save" }

func (t *NoteSaveTool) Description() string {
	return "Save a concise fact or decision to this session's notes. " +
		"These notes are visible in future turns of the same session."
}

const noteSaveSchema = `{
  "type": "object",
  "properties": {
    "content": {"type": "string", "description": "The durable fact or decision to remember."}
  },
  "required": ["content"]
}`

func (t *NoteSaveTool) InputSchema() json.RawMessage { return json.RawMessage(noteSaveSchema) }

func (t *NoteSaveTool) DecodeParams(raw json.RawMessage) (any, error) {
	obj, err := decodeObject(raw)
	if err != nil {
		return nil, err
	}
	content, err := decodeRequiredString(obj, "content")
	if err != nil {
		return nil, err
	}
	return &NoteSaveParams{Content: content}, nil
}

func (t *NoteSaveTool) Invoke(_ context.Context, params any) (tools.Result, error) {
	p, ok := params.(*NoteSaveParams)
	if !ok {
		return tools.Result{}, fmt.Errorf("note_save: invalid params type %T", params)
	}
	content := strings.TrimSpace(p.Content)
	if content == "" {
		return runtimeError("empty content"), nil
	}
	if err := t.sink.AppendNote(content); err != nil {
		return runtimeError(err.Error()), nil
	}
	return tools.Result{Content: "saved"}, nil
}
