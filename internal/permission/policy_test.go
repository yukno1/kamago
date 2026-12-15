package permission

import (
	"strings"
	"testing"
)

func TestMatchesOutsideCwd(t *testing.T) {
	tests := []struct {
		name    string
		command string
		want    bool
	}{
		// pattern 1: (^|\s)/[^\s]
		{"abs at start", "/tmp/a", true},
		{"abs after space", "cat /etc/passwd", true},
		{"slash at end only", "echo /", false},
		// pattern 2: (^|\s)~
		{"tilde at start", "~/bin/tool", true},
		{"tilde after space", "ls ~/docs", true},
		{"tilde inside word", "abc~def", false},
		// pattern 3: (^|\s)\.\.(/|$|\s)
		{"parent at start", "../secret", true},
		{"parent after space", "cat ..", true},
		{"parent inside word", "foo..bar", false},
		{"triple dot", "echo ...", false},
		// pattern 4: \$\{?HOME\b
		{"home variable", "echo $HOME/x", true},
		{"home braced", "echo ${HOME}/x", true},
		{"home prefix of longer word", "echo $HOMER", false},
		// pattern 5: \$\{?PWD\b
		{"pwd variable", "echo $PWD", true},
		{"pwd braced", "echo ${PWD}", true},
		{"pwd inside word", "echo $PWDX", false},
		// pattern 6: (^|\s|;|&&|\|\|)cd(\s|$)
		{"cd at start", "cd sub", true},
		{"cd after semicolon", "ls;cd sub", true},
		{"cd after and", "ls &&cd sub", true},
		{"cd after or", "ls ||cd sub", true},
		{"cd as word suffix", "abcd sub", false},
		{"cd without boundary", "cdx sub", false},
		// benign commands
		{"plain echo", "echo hello", false},
		{"empty", "", false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := MatchesOutsideCwd(tt.command); got != tt.want {
				t.Errorf("MatchesOutsideCwd(%q) = %v, want %v", tt.command, got, tt.want)
			}
		})
	}
}

func TestDefaultPolicies(t *testing.T) {
	policies := DefaultPolicies()
	if len(policies) != 5 {
		t.Fatalf("len(DefaultPolicies()) = %d, want 5", len(policies))
	}
	want := map[string]Decision{
		"bash":       DecisionAsk,
		"write_file": DecisionAsk,
		"read_file":  DecisionAllow,
		"list_dir":   DecisionAllow,
		"note_save":  DecisionAllow,
	}
	for tool, decision := range want {
		if got := policies[tool].Default; got != decision {
			t.Errorf("DefaultPolicies()[%q].Default = %q, want %q", tool, got, decision)
		}
	}
	// Mutating the returned map must not affect later calls.
	policies["bash"] = ToolPolicy{Default: DecisionAllow}
	if DefaultPolicies()["bash"].Default != DecisionAsk {
		t.Error("DefaultPolicies() returned a shared map")
	}
}

func TestEvaluate(t *testing.T) {
	tests := []struct {
		name   string
		tool   string
		params map[string]any
		policy *ToolPolicy
		want   Decision
	}{
		{
			name:   "nil policy is unknown-tool ASK",
			tool:   "unknown",
			params: map[string]any{"command": "echo hi"},
			want:   DecisionAsk,
		},
		{
			name:   "bash default ask",
			tool:   "bash",
			params: map[string]any{"command": "echo hi"},
			policy: &ToolPolicy{Default: DecisionAsk},
			want:   DecisionAsk,
		},
		{
			name:   "deny pattern wins over outside cwd",
			tool:   "bash",
			params: map[string]any{"command": "rm -rf /tmp"},
			policy: &ToolPolicy{Default: DecisionAllow, DenyPatterns: []string{`rm -rf`}},
			want:   DecisionDeny,
		},
		{
			name:   "invalid deny pattern skipped",
			tool:   "bash",
			params: map[string]any{"command": "echo hi"},
			policy: &ToolPolicy{Default: DecisionAllow, DenyPatterns: []string{"["}},
			want:   DecisionAllow,
		},
		{
			name:   "outside cwd beats allow pattern",
			tool:   "bash",
			params: map[string]any{"command": "cat /etc/passwd"},
			policy: &ToolPolicy{Default: DecisionAllow, AllowPatterns: []string{".*"}},
			want:   DecisionAsk,
		},
		{
			name:   "allow pattern hit",
			tool:   "bash",
			params: map[string]any{"command": "echo hi"},
			policy: &ToolPolicy{Default: DecisionAsk, AllowPatterns: []string{`^echo `}},
			want:   DecisionAllow,
		},
		{
			name:   "invalid allow pattern skipped",
			tool:   "bash",
			params: map[string]any{"command": "echo hi"},
			policy: &ToolPolicy{Default: DecisionDeny, AllowPatterns: []string{"("}},
			want:   DecisionDeny,
		},
		{
			name:   "default allow",
			tool:   "bash",
			params: map[string]any{"command": "echo hi"},
			policy: &ToolPolicy{Default: DecisionAllow},
			want:   DecisionAllow,
		},
		{
			name:   "default deny",
			tool:   "bash",
			params: map[string]any{"command": "echo hi"},
			policy: &ToolPolicy{Default: DecisionDeny},
			want:   DecisionDeny,
		},
		{
			name:   "non bash ignores bash patterns",
			tool:   "read_file",
			params: map[string]any{"command": "echo hi"},
			policy: &ToolPolicy{Default: DecisionDeny, AllowPatterns: []string{".*"}},
			want:   DecisionDeny,
		},
		{
			name:   "unknown tool uses supplied default",
			tool:   "mcp_tool",
			params: map[string]any{"command": "echo hi"},
			policy: &ToolPolicy{Default: DecisionAllow, DenyPatterns: []string{".*"}},
			want:   DecisionAllow,
		},
		{
			name:   "missing command defaults",
			tool:   "bash",
			params: map[string]any{},
			policy: &ToolPolicy{Default: DecisionAsk, AllowPatterns: []string{".*"}},
			want:   DecisionAsk,
		},
		{
			name:   "non string command is stringified",
			tool:   "bash",
			params: map[string]any{"command": 42},
			policy: &ToolPolicy{Default: DecisionAsk, AllowPatterns: []string{`^42$`}},
			want:   DecisionAllow,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := Evaluate(tt.tool, tt.params, tt.policy); got != tt.want {
				t.Errorf("Evaluate(%q) = %q, want %q", tt.tool, got, tt.want)
			}
		})
	}
}

func TestParamPreview(t *testing.T) {
	tests := []struct {
		name   string
		tool   string
		params map[string]any
		want   string
	}{
		{"bash command", "bash", map[string]any{"command": "echo hi"}, "command='echo hi'"},
		{"read_file path", "read_file", map[string]any{"path": "/a/b"}, "path='/a/b'"},
		{"write_file path", "write_file", map[string]any{"path": "/a/b"}, "path='/a/b'"},
		{"list_dir path", "list_dir", map[string]any{"path": "/a/b"}, "path='/a/b'"},
		{"note_save content", "note_save", map[string]any{"content": "hello"}, "content='hello'"},
		{"single quote escaped", "bash", map[string]any{"command": "it's ok"}, `command='it\'s ok'`},
		{"integer value", "bash", map[string]any{"command": 42}, "command='42'"},
		{"bool value", "bash", map[string]any{"command": true}, "command='True'"},
		{
			name:   "value truncated to 60 bytes",
			tool:   "bash",
			params: map[string]any{"command": strings.Repeat("a", 61)},
			want:   "command='" + strings.Repeat("a", 60) + "…'",
		},
		{
			name:   "missing key uses sorted whole-map fallback",
			tool:   "bash",
			params: map[string]any{"b": "2", "a": "1"},
			want:   "{'a': '1', 'b': '2'}",
		},
		{
			name:   "fallback truncation has no ellipsis",
			tool:   "mcp_tool",
			params: map[string]any{"other": strings.Repeat("x", 80)},
			want:   "{'other': '" + strings.Repeat("x", 49),
		},
		{"nil params", "unknown", nil, "{}"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := ParamPreview(tt.tool, tt.params); got != tt.want {
				t.Errorf("ParamPreview(%q) = %q, want %q", tt.tool, got, tt.want)
			}
		})
	}
}

func TestParamPreviewDeterministicAcrossInsertionOrders(t *testing.T) {
	a := ParamPreview("mcp_tool", map[string]any{"z": 1, "a": 2, "m": 3})
	for i := 0; i < 20; i++ {
		if got := ParamPreview("mcp_tool", map[string]any{"m": 3, "z": 1, "a": 2}); got != a {
			t.Fatalf("non-deterministic preview: %q vs %q", got, a)
		}
	}
}
