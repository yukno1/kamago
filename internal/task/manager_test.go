package task

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestManagerCreateGetListUpdate(t *testing.T) {
	m, err := NewManager(filepath.Join(t.TempDir(), "tasks"))
	if err != nil {
		t.Fatal(err)
	}
	if got, _ := m.List(); got != "No tasks." {
		t.Fatalf("empty list = %q", got)
	}

	created, err := m.Create("first", "desc", nil)
	if err != nil {
		t.Fatal(err)
	}
	var t1 Task
	if err := json.Unmarshal(created, &t1); err != nil {
		t.Fatal(err)
	}
	if t1.ID != 1 || t1.Status != "pending" || t1.CreatedAt == "" {
		t.Fatalf("created = %+v", t1)
	}
	created2, _ := m.Create("second", "", []string{"1"})
	var t2 Task
	_ = json.Unmarshal(created2, &t2)
	if t2.ID != 2 || len(t2.BlockedBy) != 1 || t2.BlockedBy[0] != 1 {
		t.Fatalf("second = %+v", t2)
	}

	listed, err := m.List()
	if err != nil {
		t.Fatal(err)
	}
	if listed != "[ ] #1: first\n[ ] #2: second (blocked by: [1])" {
		t.Fatalf("list = %q", listed)
	}

	updated, err := m.Update("1", "completed", nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	var done Task
	_ = json.Unmarshal(updated, &done)
	if done.Status != "completed" {
		t.Fatalf("update status = %q", done.Status)
	}
	got2, _ := m.Get("2")
	var after Task
	_ = json.Unmarshal(got2, &after)
	if len(after.BlockedBy) != 0 {
		t.Fatalf("completion did not clear dependency: %+v", after)
	}
}

func TestManagerRejectsInvalidInput(t *testing.T) {
	m, err := NewManager(filepath.Join(t.TempDir(), "tasks"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := m.Create("bad", "", []string{"99"}); err == nil || !strings.Contains(err.Error(), "not found") {
		t.Fatalf("missing dep error = %v", err)
	}
	if _, err := m.Update("1", "bogus", nil, nil); err == nil {
		t.Fatal("invalid status must fail")
	}
	if _, err := m.Get("404"); err == nil {
		t.Fatal("missing task must fail")
	}
}

func TestManagerBadFilesSkippedAndDependencyTimestampRefreshed(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "tasks")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	// Bad JSON and a missing-field file must be tolerated by list (manager.py:95-102).
	files := map[string]string{
		"task_1.json": `{"id":1,"subject":"first","description":"","status":"pending","blocked_by":[],"created_at":"old","updated_at":"old"}`,
		"task_2.json": `{"id":2,"subject":"second","description":"","status":"pending","blocked_by":[1],"created_at":"old","updated_at":"old"}`,
		"task_3.json": `{broken json`,
		"task_4.json": `{"id":4}`,
	}
	for name, body := range files {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	m, err := NewManager(dir)
	if err != nil {
		t.Fatal(err)
	}
	listed, err := m.List()
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(listed, "#1: first") || !strings.Contains(listed, "#2: second (blocked by: [1])") {
		t.Fatalf("list did not skip bad files: %q", listed)
	}
	if strings.Contains(listed, "#3:") || strings.Contains(listed, "#4:") {
		t.Fatalf("bad files leaked into list: %q", listed)
	}

	// Completing #1 must clear it from #2's blocked_by AND refresh #2's updated_at,
	// while leaving the two malformed files untouched (manager.py:104-115).
	if _, err := m.Update("1", "completed", nil, nil); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(filepath.Join(dir, "task_2.json"))
	if err != nil {
		t.Fatal(err)
	}
	var dep Task
	if err := json.Unmarshal(raw, &dep); err != nil {
		t.Fatal(err)
	}
	if len(dep.BlockedBy) != 0 {
		t.Fatalf("dependency not cleared: %+v", dep)
	}
	if dep.UpdatedAt == "old" {
		t.Fatal("dependency updated_at was not refreshed")
	}
	if _, err := os.Stat(filepath.Join(dir, "task_3.json")); err != nil {
		t.Fatalf("bad file must remain untouched: %v", err)
	}
}

func TestManagerScansExistingIDs(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "tasks")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"task_7.json", "task_3.json", "junk.json"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(`{"id":7,"subject":"x","status":"pending","blocked_by":[]}`), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	m, err := NewManager(dir)
	if err != nil {
		t.Fatal(err)
	}
	created, err := m.Create("next", "", nil)
	if err != nil {
		t.Fatal(err)
	}
	var next Task
	_ = json.Unmarshal(created, &next)
	if next.ID != 8 {
		t.Fatalf("next id = %d, want 8", next.ID)
	}
}
