package builtin

import (
	"context"
	"encoding/json"
	"fmt"

	"kama/internal/tools"
)

// TaskUpdateParams is the decoded parameter model for the task_update tool.
// An empty Status means "leave unchanged" (the Python tool passes None).
type TaskUpdateParams struct {
	TaskID          string
	Status          string
	AddBlockedBy    []string
	RemoveBlockedBy []string
}

// TaskUpdateTool changes a task's status or dependency list.
type TaskUpdateTool struct {
	store TaskStore
}

func NewTaskUpdateTool(store TaskStore) *TaskUpdateTool { return &TaskUpdateTool{store: store} }

func (t *TaskUpdateTool) Name() string { return "task_update" }

func (t *TaskUpdateTool) Description() string {
	return "Update a task's status or dependency list. Set status to 'in_progress' when starting " +
		"work on a task, 'completed' when finished (automatically clears it from other tasks' " +
		"blocked_by). Returns the updated task as JSON."
}

const taskUpdateSchema = `{
  "type": "object",
  "properties": {
    "task_id": {"type": "integer", "description": "ID of the task to update."},
    "status": {"type": "string", "enum": ["pending", "in_progress", "completed"], "description": "New status for the task."},
    "add_blocked_by": {"type": "array", "items": {"type": "integer"}, "description": "Task IDs to add to blocked_by."},
    "remove_blocked_by": {"type": "array", "items": {"type": "integer"}, "description": "Task IDs to remove from blocked_by."}
  },
  "required": ["task_id"]
}`

func (t *TaskUpdateTool) InputSchema() json.RawMessage { return json.RawMessage(taskUpdateSchema) }

func (t *TaskUpdateTool) DecodeParams(raw json.RawMessage) (any, error) {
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
	if err := rejectNull(obj, "status", "add_blocked_by", "remove_blocked_by"); err != nil {
		return nil, err
	}
	p := &TaskUpdateParams{
		TaskID:          id,
		AddBlockedBy:    []string{},
		RemoveBlockedBy: []string{},
	}
	if v, ok := obj["status"]; ok {
		p.Status, err = decodeStringish(v)
		if err != nil {
			return nil, fmt.Errorf("field status must be a string")
		}
	}
	if v, ok := obj["add_blocked_by"]; ok {
		p.AddBlockedBy, err = decodeStringishArray(v)
		if err != nil {
			return nil, err
		}
	}
	if v, ok := obj["remove_blocked_by"]; ok {
		p.RemoveBlockedBy, err = decodeStringishArray(v)
		if err != nil {
			return nil, err
		}
	}
	return p, nil
}

func (t *TaskUpdateTool) Invoke(_ context.Context, params any) (tools.Result, error) {
	p, ok := params.(*TaskUpdateParams)
	if !ok {
		return tools.Result{}, fmt.Errorf("task_update: invalid params type %T", params)
	}
	// The Python manager raises ValueError for an unknown status, caught as a
	// runtime_error in the tool; keep that classification here.
	if p.Status != "" && p.Status != "pending" && p.Status != "in_progress" && p.Status != "completed" {
		return runtimeErrorf("invalid status: %s", p.Status), nil
	}
	raw, err := t.store.Update(p.TaskID, p.Status, p.AddBlockedBy, p.RemoveBlockedBy)
	if err != nil {
		return runtimeError(err.Error()), nil
	}
	return tools.Result{Content: string(raw)}, nil
}
