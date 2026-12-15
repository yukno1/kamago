package builtin

import (
	"context"
	"encoding/json"
	"fmt"

	"kama/internal/tools"
)

// TaskGetParams is the decoded parameter model for the task_get tool.
type TaskGetParams struct {
	TaskID string
}

// TaskGetTool returns the full JSON of a single task.
type TaskGetTool struct {
	store TaskStore
}

func NewTaskGetTool(store TaskStore) *TaskGetTool { return &TaskGetTool{store: store} }

func (t *TaskGetTool) Name() string { return "task_get" }

func (t *TaskGetTool) Description() string {
	return "Get full details of a task by its integer ID. Returns the task as JSON."
}

const taskGetSchema = `{
  "type": "object",
  "properties": {
    "task_id": {"type": "integer", "description": "ID of the task to retrieve."}
  },
  "required": ["task_id"]
}`

func (t *TaskGetTool) InputSchema() json.RawMessage { return json.RawMessage(taskGetSchema) }

func (t *TaskGetTool) DecodeParams(raw json.RawMessage) (any, error) {
	obj, err := decodeObject(raw)
	if err != nil {
		return nil, err
	}
	if err := requireFields(obj, "task_id"); err != nil {
		return nil, err
	}
	id, err := decodeStringish(obj["task_id"])
	if err != nil {
		return nil, fmt.Errorf("field task_id must be a string or number")
	}
	return &TaskGetParams{TaskID: id}, nil
}

func (t *TaskGetTool) Invoke(_ context.Context, params any) (tools.Result, error) {
	p, ok := params.(*TaskGetParams)
	if !ok {
		return tools.Result{}, fmt.Errorf("task_get: invalid params type %T", params)
	}
	raw, err := t.store.Get(p.TaskID)
	if err != nil {
		return runtimeError(err.Error()), nil
	}
	return tools.Result{Content: string(raw)}, nil
}
