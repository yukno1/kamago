package builtin

import (
	"context"
	"encoding/json"
	"fmt"

	"kama/internal/tools"
)

// TaskListParams is the (empty) decoded parameter model for task_list.
type TaskListParams struct{}

// TaskListTool returns the formatted task summary.
type TaskListTool struct {
	store TaskStore
}

func NewTaskListTool(store TaskStore) *TaskListTool { return &TaskListTool{store: store} }

func (t *TaskListTool) Name() string { return "task_list" }

func (t *TaskListTool) Description() string {
	return "List all tasks with their current status and blocking dependencies. " +
		"Use this to check what work remains and what can be started next."
}

const taskListSchema = `{
  "type": "object",
  "properties": {},
  "required": []
}`

func (t *TaskListTool) InputSchema() json.RawMessage { return json.RawMessage(taskListSchema) }

func (t *TaskListTool) DecodeParams(raw json.RawMessage) (any, error) {
	if _, err := decodeObject(raw); err != nil {
		return nil, err
	}
	return &TaskListParams{}, nil
}

func (t *TaskListTool) Invoke(_ context.Context, params any) (tools.Result, error) {
	if _, ok := params.(*TaskListParams); !ok {
		return tools.Result{}, fmt.Errorf("task_list: invalid params type %T", params)
	}
	text, err := t.store.List()
	if err != nil {
		return runtimeError(err.Error()), nil
	}
	return tools.Result{Content: text}, nil
}
