// Package session mirrors core/session/model.py, store.py and manager.py.
// It depends on agent only for the runner contract and ID helpers; agent
// itself never imports session, so no import cycle is possible.
package session

// Session mirrors core/session/model.py:15-23. Field order is the on-disk
// meta.json order used by both Python and Go versions.
type Session struct {
	ID        string   `json:"id"`
	Mode      string   `json:"mode"`
	Status    string   `json:"status"`
	Title     string   `json:"title"`
	CreatedAt string   `json:"created_at"`
	UpdatedAt string   `json:"updated_at"`
	RunIDs    []string `json:"run_ids"`
}

const (
	ModeOneShot = "one_shot"
	ModeChat    = "chat"

	StatusActive          = "active"
	StatusWaitingForInput = "waiting_for_input"
	StatusClosed          = "closed"
)
