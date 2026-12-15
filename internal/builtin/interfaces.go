package builtin

import "encoding/json"

// NoteSink is the narrow dependency required by NoteSaveTool. The session
// layer supplies the adapter, keeping this package free of session imports.
type NoteSink interface {
	AppendNote(content string) error
}

// TaskStore is the narrow dependency required by the four task tools. The task
// layer supplies the adapter, keeping this package free of task imports.
type TaskStore interface {
	Create(subject, description string, blockedBy []string) (json.RawMessage, error)
	Get(taskID string) (json.RawMessage, error)
	List() (string, error)
	Update(taskID string, status string, addBlockedBy, removeBlockedBy []string) (json.RawMessage, error)
}
