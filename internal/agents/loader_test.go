package agents

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestBuiltinProfiles(t *testing.T) {
	l := New(t.TempDir(), t.TempDir())
	for _, name := range []string{"planner", "executor", "reviewer"} {
		p := l.Load(name)
		if p == nil {
			t.Fatalf("builtin profile %s not found", name)
		}
		if p.Name != name || p.Description == "" || p.SystemPrompt == "" || len(p.AllowedTools) == 0 {
			t.Fatalf("profile %s = %+v", name, p)
		}
		if p.Model != "claude-sonnet-4-6" {
			t.Fatalf("profile %s model = %q", name, p.Model)
		}
		if strings.HasSuffix(p.SystemPrompt, "\n") {
			t.Fatalf("profile %s system prompt not trimmed", name)
		}
	}
	if l.Load("unknown") != nil {
		t.Fatal("unknown profile must be nil")
	}
}

func TestSearchOrderAndParseFailure(t *testing.T) {
	home := t.TempDir()
	work := t.TempDir()
	localDir := filepath.Join(work, ".kama", "agents")
	globalDir := filepath.Join(home, ".kama", "agents")
	if err := os.MkdirAll(localDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(globalDir, 0o755); err != nil {
		t.Fatal(err)
	}
	write := func(path, body string) {
		if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write(filepath.Join(globalDir, "custom.toml"), "[agent]\ndescription = 'global'\nsystem_prompt = '''G'''\nallowed_tools = ['read_file']\n")
	write(filepath.Join(localDir, "custom.toml"), "[agent]\ndescription = 'local'\nsystem_prompt = '''L'''\nallowed_tools = ['bash']\nmodel = 'custom-model'\n")

	l := New(home, work)
	p := l.Load("custom")
	if p == nil || p.Description != "local" || p.SystemPrompt != "L" || len(p.AllowedTools) != 1 || p.AllowedTools[0] != "bash" || p.Model != "custom-model" {
		t.Fatalf("local profile = %+v", p)
	}

	// A file that exists but fails to parse: return nil, do not fall through to global/builtin.
	write(filepath.Join(localDir, "planner.toml"), "this is not = valid toml [[[\n")
	if got := l.Load("planner"); got != nil {
		t.Fatalf("parse failure must return nil, got %+v", got)
	}
}

func TestLoadRejectsPathTraversal(t *testing.T) {
	l := New(t.TempDir(), t.TempDir())
	for _, name := range []string{"../secret", `..\secret`, "a/b", ".", "..", ""} {
		if got := l.Load(name); got != nil {
			t.Fatalf("Load(%q) = %+v, want nil", name, got)
		}
	}
}
