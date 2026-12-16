// Package task implements the per-run task store (core/task/manager.py).
// P4 provides only the four methods required by builtin.TaskStore; P5 extends
// the same type with the remaining source semantics.
package task

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"

	"kama/internal/protocol"
)

// Task mirrors core/task/model.py:10-18. Field order is the on-disk JSON order.
type Task struct {
	ID          int    `json:"id"`
	Subject     string `json:"subject"`
	Description string `json:"description"`
	Status      string `json:"status"`
	BlockedBy   []int  `json:"blocked_by"`
	CreatedAt   string `json:"created_at"`
	UpdatedAt   string `json:"updated_at"`
}

// Manager persists tasks as <dir>/task_<id>.json and satisfies
// builtin.TaskStore structurally (no import keeps the dependency one-way).
type Manager struct {
	dir    string
	mu     sync.Mutex
	nextID int
}

// NewManager creates (if needed) the tasks directory and scans existing IDs.
func NewManager(dir string) (*Manager, error) {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, err
	}
	m := &Manager{dir: dir}
	m.nextID = m.maxID() + 1
	return m, nil
}

func (m *Manager) maxID() int {
	entries, err := os.ReadDir(m.dir)
	if err != nil {
		return 0
	}
	max := 0
	for _, e := range entries {
		id, ok := taskIDFromName(e.Name())
		if ok && id > max {
			max = id
		}
	}
	return max
}

func taskIDFromName(name string) (int, bool) {
	if !strings.HasPrefix(name, "task_") || !strings.HasSuffix(name, ".json") {
		return 0, false
	}
	stem := strings.TrimSuffix(strings.TrimPrefix(name, "task_"), ".json")
	id, err := strconv.Atoi(stem)
	return id, err == nil && id >= 0
}

func (m *Manager) path(id int) string {
	return filepath.Join(m.dir, fmt.Sprintf("task_%d.json", id))
}

func parseID(s string) (int, error) {
	id, err := strconv.Atoi(strings.TrimSpace(s))
	if err != nil {
		return 0, fmt.Errorf("invalid task id: %s", s)
	}
	return id, nil
}

func parseIDs(values []string) ([]int, error) {
	out := make([]int, 0, len(values))
	for _, v := range values {
		id, err := parseID(v)
		if err != nil {
			return nil, err
		}
		out = append(out, id)
	}
	return out, nil
}

func (m *Manager) load(id int) (*Task, error) {
	raw, err := os.ReadFile(m.path(id))
	if err != nil {
		return nil, fmt.Errorf("task %d not found", id)
	}
	// Task.from_dict (model.py:33-42) requires `id` and `subject` via data[...];
	// a file missing either is skipped by list_all (manager.py:97-101).
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		return nil, err
	}
	if _, ok := fields["id"]; !ok {
		return nil, fmt.Errorf("task %d: missing id", id)
	}
	if _, ok := fields["subject"]; !ok {
		return nil, fmt.Errorf("task %d: missing subject", id)
	}
	var t Task
	if err := json.Unmarshal(raw, &t); err != nil {
		return nil, err
	}
	// from_dict defaults: status="pending" and blocked_by=[] when absent.
	if t.Status == "" {
		t.Status = "pending"
	}
	if t.BlockedBy == nil {
		t.BlockedBy = []int{}
	}
	return &t, nil
}

func writeJSON(path string, v any, indent string) error {
	var b strings.Builder
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", indent)
	if err := enc.Encode(v); err != nil {
		return err
	}
	return os.WriteFile(path, []byte(b.String()), 0o644)
}

func (m *Manager) save(t *Task) error {
	if t.BlockedBy == nil {
		t.BlockedBy = []int{}
	}
	return writeJSON(m.path(t.ID), t, "  ")
}

// Create implements builtin.TaskStore.
func (m *Manager) Create(subject, description string, blockedBy []string) (json.RawMessage, error) {
	deps, err := parseIDs(blockedBy)
	if err != nil {
		return nil, err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, dep := range deps {
		if _, err := os.Stat(m.path(dep)); err != nil {
			return nil, fmt.Errorf("blocked_by task %d not found", dep)
		}
	}
	now := protocol.NowISO()
	t := &Task{
		ID: m.nextID, Subject: subject, Description: description,
		Status: "pending", BlockedBy: deps, CreatedAt: now, UpdatedAt: now,
	}
	if err := m.save(t); err != nil {
		return nil, err
	}
	m.nextID++
	raw, err := json.Marshal(t)
	return raw, err
}

// Get implements builtin.TaskStore.
func (m *Manager) Get(taskID string) (json.RawMessage, error) {
	id, err := parseID(taskID)
	if err != nil {
		return nil, err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	t, err := m.load(id)
	if err != nil {
		return nil, err
	}
	return json.Marshal(t)
}

// List implements builtin.TaskStore. Bad task files are skipped.
func (m *Manager) List() (string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	entries, err := os.ReadDir(m.dir)
	if err != nil {
		return "", err
	}
	ids := make([]int, 0)
	for _, e := range entries {
		if id, ok := taskIDFromName(e.Name()); ok {
			ids = append(ids, id)
		}
	}
	sort.Ints(ids)
	if len(ids) == 0 {
		return "No tasks.", nil
	}
	markers := map[string]string{"pending": "[ ]", "in_progress": "[>]", "completed": "[x]"}
	lines := make([]string, 0, len(ids))
	for _, id := range ids {
		t, err := m.load(id)
		if err != nil {
			continue
		}
		marker := markers[t.Status]
		if marker == "" {
			marker = "[?]"
		}
		line := fmt.Sprintf("%s #%d: %s", marker, t.ID, t.Subject)
		if len(t.BlockedBy) > 0 {
			line += fmt.Sprintf(" (blocked by: %v)", t.BlockedBy)
		}
		lines = append(lines, line)
	}
	if len(lines) == 0 {
		return "No tasks.", nil
	}
	return strings.Join(lines, "\n"), nil
}

// Update implements builtin.TaskStore. Completing a task clears it from every
// other task's blocked_by list (source manager.py:105-115).
func (m *Manager) Update(taskID string, status string, addBlockedBy, removeBlockedBy []string) (json.RawMessage, error) {
	id, err := parseID(taskID)
	if err != nil {
		return nil, err
	}
	add, err := parseIDs(addBlockedBy)
	if err != nil {
		return nil, err
	}
	remove, err := parseIDs(removeBlockedBy)
	if err != nil {
		return nil, err
	}
	if status != "" && status != "pending" && status != "in_progress" && status != "completed" {
		return nil, fmt.Errorf("invalid status: %q", status)
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	t, err := m.load(id)
	if err != nil {
		return nil, err
	}
	if status != "" {
		t.Status = status
		if status == "completed" {
			if err := m.clearDependency(id); err != nil {
				return nil, err
			}
		}
	}
	if len(add) > 0 {
		seen := make(map[int]bool)
		for _, dep := range append(append([]int{}, t.BlockedBy...), add...) {
			seen[dep] = true
		}
		t.BlockedBy = make([]int, 0, len(seen))
		for dep := range seen {
			t.BlockedBy = append(t.BlockedBy, dep)
		}
		sort.Ints(t.BlockedBy)
	}
	if len(remove) > 0 {
		drop := make(map[int]bool, len(remove))
		for _, dep := range remove {
			drop[dep] = true
		}
		kept := make([]int, 0, len(t.BlockedBy))
		for _, dep := range t.BlockedBy {
			if !drop[dep] {
				kept = append(kept, dep)
			}
		}
		t.BlockedBy = kept
	}
	t.UpdatedAt = protocol.NowISO()
	if err := m.save(t); err != nil {
		return nil, err
	}
	return json.Marshal(t)
}

func (m *Manager) clearDependency(completedID int) error {
	entries, err := os.ReadDir(m.dir)
	if err != nil {
		return err
	}
	for _, e := range entries {
		id, ok := taskIDFromName(e.Name())
		if !ok {
			continue
		}
		raw, err := os.ReadFile(m.path(id))
		if err != nil {
			continue
		}
		var data map[string]any
		if err := json.Unmarshal(raw, &data); err != nil {
			continue
		}
		deps, _ := data["blocked_by"].([]any)
		kept := make([]any, 0, len(deps))
		changed := false
		for _, dep := range deps {
			n, err := toInt(dep)
			if err == nil && n == completedID {
				changed = true
				continue
			}
			kept = append(kept, dep)
		}
		if !changed {
			continue
		}
		data["blocked_by"] = kept
		data["updated_at"] = protocol.NowISO()
		if err := writeJSON(m.path(id), data, "  "); err != nil {
			return err
		}
	}
	return nil
}

func toInt(v any) (int, error) {
	switch n := v.(type) {
	case float64:
		return int(n), nil
	case int:
		return n, nil
	case string:
		return strconv.Atoi(n)
	default:
		return 0, fmt.Errorf("not an int: %T", v)
	}
}

// Dir returns the backing directory (useful for tests).
func (m *Manager) Dir() string { return m.dir }
