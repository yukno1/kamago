package skills

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestParseSkillText(t *testing.T) {
	cases := []struct {
		name        string
		text        string
		wantName    string
		wantDesc    string
		wantAllowed []string
		wantBody    string
	}{
		{
			name:     "frontmatter with folded description and tools",
			text:     "---\nname: 'demo'\ndescription: >\n  first line\n  second line\nallowed_tools:\n  - read_file\n  - bash\n---\nHello $ARGUMENTS\n",
			wantName: "demo", wantDesc: "first line second line",
			wantAllowed: []string{"read_file", "bash"}, wantBody: "Hello $ARGUMENTS",
		},
		{
			name:     "literal description keeps newlines",
			text:     "---\nname: lit\ndescription: |\n  a\n  b\n---\nbody\n",
			wantName: "lit", wantDesc: "a\nb", wantBody: "body",
		},
		{
			name:     "no frontmatter keeps full body",
			text:     "plain body\n- stray line\n",
			wantName: "", wantBody: "plain body\n- stray line",
		},
		{
			name:     "any dash line in frontmatter is collected (source quirk)",
			text:     "---\nname: q\nother:\n  - unexpected\n---\nx\n",
			wantName: "q", wantAllowed: []string{"unexpected"}, wantBody: "x",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := ParseSkillText(tc.text)
			if got.Name != tc.wantName || got.Description != tc.wantDesc || got.Template != tc.wantBody {
				t.Fatalf("parsed = %+v, want name=%q desc=%q body=%q", got, tc.wantName, tc.wantDesc, tc.wantBody)
			}
			if len(got.AllowedTools) != len(tc.wantAllowed) {
				t.Fatalf("allowed = %v, want %v", got.AllowedTools, tc.wantAllowed)
			}
			for i := range tc.wantAllowed {
				if got.AllowedTools[i] != tc.wantAllowed[i] {
					t.Fatalf("allowed = %v, want %v", got.AllowedTools, tc.wantAllowed)
				}
			}
		})
	}
}

func TestBuiltinResolveAndRender(t *testing.T) {
	l := New(t.TempDir(), t.TempDir())
	s := l.Resolve("init")
	if s == nil {
		t.Fatal("builtin init skill not found")
	}
	if s.Name != "init" || !strings.Contains(s.Template, "$ARGUMENTS") {
		t.Fatalf("builtin init = %+v", s)
	}
	if len(s.AllowedTools) != 4 {
		t.Fatalf("init allowed_tools = %v", s.AllowedTools)
	}
	rendered := strings.ReplaceAll(s.Template, "$ARGUMENTS", "analyze repo")
	if strings.Contains(rendered, "$ARGUMENTS") || !strings.Contains(rendered, "analyze repo") {
		t.Fatalf("render = %q", rendered)
	}
	if l.Resolve("does-not-exist") != nil {
		t.Fatal("unknown skill must resolve to nil")
	}
	// builtin skill names from list_all
	names := strings.Join(l.ListAll(), ",")
	for _, want := range []string{"init", "orchestrate", "review", "summarize"} {
		if !strings.Contains(names, want) {
			t.Fatalf("list_all = %q missing %s", names, want)
		}
	}
}

func TestSearchOrderAndListAllOverride(t *testing.T) {
	home := t.TempDir()
	work := t.TempDir()
	localDir := filepath.Join(work, ".kama", "skills")
	globalDir := filepath.Join(home, ".kama", "skills")
	if err := os.MkdirAll(filepath.Join(localDir, "demo"), 0o755); err != nil {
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
	write(filepath.Join(globalDir, "demo.md"), "---\nname: demo\ndescription: global\n---\nglobal body\n")
	write(filepath.Join(localDir, "demo", "SKILL.md"), "---\nname: demo\ndescription: local\n---\nlocal body\n")
	write(filepath.Join(localDir, "only-local.md"), "---\nname: only-local\n---\nlocal only\n")

	l := New(home, work)
	if got := l.Resolve("demo").Description; got != "local" {
		t.Fatalf("resolve demo description = %q, want local", got)
	}
	all := l.ListAllSkills()
	byName := map[string]Skill{}
	for _, s := range all {
		byName[s.Name] = s
	}
	if byName["demo"].Description != "local" {
		t.Fatalf("list_all_skills demo = %+v", byName["demo"])
	}
	if _, ok := byName["only-local"]; !ok {
		t.Fatalf("list_all_skills missing only-local: %+v", all)
	}
	// directory-style builtin lookup still works when no local override exists
	if got := l.Resolve("init"); got == nil || got.Name != "init" {
		t.Fatalf("builtin init after local override = %+v", got)
	}
}

func TestResolveFileWithoutFrontmatterKeepsStem(t *testing.T) {
	home := t.TempDir()
	work := t.TempDir()
	localDir := filepath.Join(work, ".kama", "skills")
	if err := os.MkdirAll(localDir, 0o755); err != nil {
		t.Fatal(err)
	}
	// A local file with no frontmatter still parses; the path stem is kept as
	// the skill name (loader.py:22).
	if err := os.WriteFile(filepath.Join(localDir, "init.md"), []byte("no frontmatter body\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	l := New(home, work)
	s := l.Resolve("init")
	if s == nil || s.Name != "init" || s.Template != "no frontmatter body" {
		t.Fatalf("override without frontmatter = %+v", s)
	}
}

func TestResolveInvalidUTF8StopsFallback(t *testing.T) {
	home := t.TempDir()
	work := t.TempDir()
	localDir := filepath.Join(work, ".kama", "skills")
	if err := os.MkdirAll(localDir, 0o755); err != nil {
		t.Fatal(err)
	}
	// A higher-priority file that cannot be decoded makes the source return
	// None immediately instead of falling back to the builtin "init" skill.
	if err := os.WriteFile(filepath.Join(localDir, "init.md"), []byte{0xff, 0xfe, 0xfd}, 0o644); err != nil {
		t.Fatal(err)
	}
	l := New(home, work)
	if got := l.Resolve("init"); got != nil {
		t.Fatalf("invalid UTF-8 must stop fallback, got %+v", got)
	}
}

func TestResolveRejectsPathTraversal(t *testing.T) {
	l := New(t.TempDir(), t.TempDir())
	for _, name := range []string{"../secret", `..\secret`, "a/b", ".", "..", ""} {
		if got := l.Resolve(name); got != nil {
			t.Fatalf("Resolve(%q) = %+v, want nil", name, got)
		}
	}
}
