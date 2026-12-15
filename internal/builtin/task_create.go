package builtin

import (
	"context"
	"encoding/json"
	"fmt"

	"kama/internal/tools"
)

// TaskCreateParams is the decoded parameter model for the task_create tool.
type TaskCreateParams struct {
	Subject     string
	Description string
	BlockedBy   []string
}

// TaskCreateTool creates a tracked unit of work.
type TaskCreateTool struct {
	store TaskStore
}

func NewTaskCreateTool(store TaskStore) *TaskCreateTool { return &TaskCreateTool{store: store} }

func (t *TaskCreateTool) Name() string { return "task_create" }

func (t *TaskCreateTool) Description() string {
	return "Create a new task to track a unit of work. Use this to break down a complex goal " +
		"into smaller, trackable steps. Returns the created task as JSON."
}

const taskCreateSchema = `{
  "type": "object",
  "properties": {
    "subject": {"type": "string", "description": "Short title for the task."},
    "description": {"type": "string", "description": "Optional longer description of what needs to be done."},
    "blocked_by": {"type": "array", "items": {"type": "integer"}, "description": "IDs of tasks that must be completed before this one."}
  },
  "required": ["subject"]
}`

func (t *TaskCreateTool) InputSchema() json.RawMessage { return json.RawMessage(taskCreateSchema) }

func (t *TaskCreateTool) DecodeParams(raw json.RawMessage) (any, error) {
	obj, err := decodeObject(raw)
	if err != nil {
		return nil, err
	}
	if err := requireFields(obj, "subject"); err != nil {
		return nil, err
	}
	subject, err := decodeStringish(obj["subject"])
	if err != nil {
		return nil, fmt.Errorf("field subject must be a string or number")
	}
	if err := rejectNull(obj, "description", "blocked_by"); err != nil {
		return nil, err
	}
	p := &TaskCreateParams{Subject: subject, BlockedBy: []string{}}
	if v, ok := obj["description"]; ok {
		p.Description, err = decodeStringish(v)
		if err != nil {
			return nil, err
		}
	}
	if v, ok := obj["blocked_by"]; ok {
		p.BlockedBy, err = decodeStringishArray(v)
		if err != nil {
			return nil, err
		}
	}
	return p, nil
}

func (t *TaskCreateTool) Invoke(_ context.Context, params any) (tools.Result, error) {
	p, ok := params.(*TaskCreateParams)
	if !ok {
		return tools.Result{}, fmt.Errorf("task_create: invalid params type %T", params)
	}
	raw, err := t.store.Create(p.Subject, p.Description, p.BlockedBy)
	if err != nil {
		return runtimeError(err.Error()), nil
	}
	return tools.Result{Content: string(raw)}, nil
}
