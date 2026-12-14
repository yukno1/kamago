package config

import (
	"bufio"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func tempLoader(t *testing.T, env map[string]string) (*Loader, string, string) {
	t.Helper()
	root := t.TempDir()
	home := filepath.Join(root, "home")
	work := filepath.Join(root, "work")
	for _, d := range []string{home, filepath.Join(home, ".kama"), work, filepath.Join(work, ".kama")} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	base := map[string]string{}
	for k, v := range env {
		base[k] = v
	}
	return &Loader{HomeDir: home, WorkDir: work, Env: base}, home, work
}

func writeFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestDefaults(t *testing.T) {
	l, _, _ := tempLoader(t, nil)
	cfg, err := l.Load()
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Host != "127.0.0.1" || cfg.Port != 7437 || cfg.Agent.MaxSteps != 20 {
		t.Fatalf("defaults wrong: %+v", cfg)
	}
	if cfg.LLM.DefaultModel != "claude-sonnet-4-6" || cfg.LLM.Router != "static" {
		t.Fatalf("llm defaults wrong: %+v", cfg.LLM)
	}
	if !cfg.Trace.Enabled || cfg.Permission.TimeoutS != 60 || cfg.Compaction.ToolResultLimit != 8000 {
		t.Fatalf("trace/permission/compaction defaults wrong: %+v", cfg)
	}
}

func TestEnvPriorityChain(t *testing.T) {
	t.Run("dotenv base", func(t *testing.T) {
		l, _, work := tempLoader(t, nil)
		writeFile(t, filepath.Join(work, ".env"), "KAMA_PORT=9999\n")
		cfg, err := l.Load()
		if err != nil || cfg.Port != 9999 {
			t.Fatalf("port=%d err=%v", cfg.Port, err)
		}
	})
	t.Run("system overrides dotenv", func(t *testing.T) {
		l, _, work := tempLoader(t, map[string]string{"KAMA_PORT": "8888"})
		writeFile(t, filepath.Join(work, ".env"), "KAMA_PORT=9999\n")
		cfg, err := l.Load()
		if err != nil || cfg.Port != 8888 {
			t.Fatalf("port=%d err=%v", cfg.Port, err)
		}
	})
	t.Run("missing env silent", func(t *testing.T) {
		l, _, _ := tempLoader(t, nil)
		cfg, err := l.Load()
		if err != nil || cfg.Port != 7437 {
			t.Fatalf("port=%d err=%v", cfg.Port, err)
		}
	})
	t.Run("dotenv before KAMA_CONFIG", func(t *testing.T) {
		l, _, work := tempLoader(t, nil)
		custom := filepath.Join(work, "custom.toml")
		writeFile(t, filepath.Join(work, ".env"), "KAMA_CONFIG="+custom+"\n")
		writeFile(t, custom, "[core]\nport = 5555\n")
		cfg, err := l.Load()
		if err != nil || cfg.Port != 5555 {
			t.Fatalf("port=%d err=%v", cfg.Port, err)
		}
	})
	t.Run("full chain", func(t *testing.T) {
		l, home, work := tempLoader(t, map[string]string{"KAMA_PORT": "8000"})
		writeFile(t, filepath.Join(home, ".kama", "config.toml"), "[core]\nport = 6000\n")
		writeFile(t, filepath.Join(work, ".kama", "config.toml"), "[core]\nport = 7000\n")
		writeFile(t, filepath.Join(work, ".env"), "KAMA_PORT=7000\n")
		cfg, err := l.Load()
		if err != nil || cfg.Port != 8000 {
			t.Fatalf("port=%d err=%v", cfg.Port, err)
		}
	})
	t.Run("home to cwd overlay", func(t *testing.T) {
		l, home, work := tempLoader(t, nil)
		writeFile(t, filepath.Join(home, ".kama", "config.toml"), "[core]\nhost = \"global\"\nport = 6000\n")
		writeFile(t, filepath.Join(work, ".kama", "config.toml"), "[core]\nport = 7000\n")
		cfg, err := l.Load()
		if err != nil {
			t.Fatal(err)
		}
		if cfg.Host != "global" || cfg.Port != 7000 {
			t.Fatalf("overlay = %s:%d", cfg.Host, cfg.Port)
		}
	})
}

func TestMCPServersAppendAndIgnoreUnknown(t *testing.T) {
	l, home, work := tempLoader(t, nil)
	writeFile(t, filepath.Join(home, ".kama", "config.toml"), `[[mcp.servers]]
name = "a"
unknown_in_entry = 1
`)
	writeFile(t, filepath.Join(work, ".kama", "config.toml"), `[[mcp.servers]]
name = "b"
transport = "tcp"
host = "h"
port = 9
`)
	cfg, err := l.Load()
	if err != nil {
		t.Fatal(err)
	}
	if len(cfg.MCP.Servers) != 2 || cfg.MCP.Servers[0].Name != "a" || cfg.MCP.Servers[1].Name != "b" {
		t.Fatalf("servers = %+v", cfg.MCP.Servers)
	}
	if cfg.MCP.Servers[1].Transport != "tcp" || cfg.MCP.Servers[1].Port != 9 {
		t.Fatalf("second server = %+v", cfg.MCP.Servers[1])
	}
}

func TestKAMAConfigExclusive(t *testing.T) {
	l, home, work := tempLoader(t, nil)
	l.Env["KAMA_CONFIG"] = filepath.Join(work, "explicit.toml")
	writeFile(t, filepath.Join(home, ".kama", "config.toml"), "[core]\nhost = \"global\"\n")
	writeFile(t, filepath.Join(work, ".kama", "config.toml"), "[core]\nhost = \"local\"\n")
	writeFile(t, filepath.Join(work, "explicit.toml"), "[core]\nhost = \"explicit\"\n")
	cfg, err := l.Load()
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Host != "explicit" {
		t.Fatalf("host = %q, want explicit", cfg.Host)
	}
}

func TestEnvBoolParsing(t *testing.T) {
	cases := map[string]bool{"0": false, "false": false, "NO": false, "": true, "off": true, "2": true}
	for val, want := range cases {
		l, _, _ := tempLoader(t, map[string]string{"KAMA_TRACE_ENABLED": val})
		cfg, err := l.Load()
		if err != nil {
			t.Fatalf("val=%q: %v", val, err)
		}
		if cfg.Trace.Enabled != want {
			t.Errorf("val=%q got %v want %v", val, cfg.Trace.Enabled, want)
		}
	}
}

func TestTOMLValidationErrors(t *testing.T) {
	cases := []struct {
		name, toml, want string
	}{
		{"unknown top", "bogus = 1\n", "Unknown top-level config keys: bogus"},
		{"unknown core", "[core]\nbogus = 1\n", "Unknown [core] keys: bogus"},
		{"core host type", "[core]\nhost = 1\n", "Config error: core.host must be a string"},
		{"core port type", "[core]\nport = true\n", "Config error: core.port must be an integer"},
		{"agent max steps", "[agent]\nmax_steps = 0\n", "Config error: agent.max_steps must be a positive integer"},
		{"trace bool", "[trace]\nenabled = 1\n", "Config error: trace.enabled must be a boolean"},
		{"perm timeout", "[permission]\ntimeout_s = -1\n", "Config error: permission.timeout_s must be a non-negative number"},
		{"compaction range", "[compaction]\nauto_threshold = 1.5\n", "Config error: compaction.auto_threshold must be between 0 and 1"},
		{"mcp name", "[[mcp.servers]]\ntransport = \"tcp\"\n", "Config error: mcp.servers[0].name must be a non-empty string"},
		{"mcp transport", "[[mcp.servers]]\nname = \"a\"\ntransport = \"http\"\n", "Config error: mcp.servers[0].transport must be 'stdio' or 'tcp'"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			l, _, work := tempLoader(t, nil)
			writeFile(t, filepath.Join(work, ".kama", "config.toml"), tc.toml)
			_, err := l.Load()
			if err == nil || err.Error() != tc.want {
				t.Fatalf("err=%v want %q", err, tc.want)
			}
		})
	}
}

func TestEnvValidationErrors(t *testing.T) {
	cases := []struct{ env, val, want string }{
		{"KAMA_PORT", "abc", "Config error: KAMA_PORT must be an integer, got: 'abc'"},
		{"KAMA_MAX_STEPS", "0", "Config error: KAMA_MAX_STEPS must be a positive integer, got: '0'"},
		{"KAMA_MAX_STEPS", "x", "Config error: KAMA_MAX_STEPS must be an integer, got: 'x'"},
		{"KAMA_PERMISSION_TIMEOUT_S", "-1", "Config error: KAMA_PERMISSION_TIMEOUT_S must be >= 0, got: '-1'"},
		{"KAMA_PERMISSION_TIMEOUT_S", "x", "Config error: KAMA_PERMISSION_TIMEOUT_S must be a number, got: 'x'"},
		{"KAMA_COMPACT_THRESHOLD", "2", "Config error: KAMA_COMPACT_THRESHOLD must be between 0 and 1, got: '2'"},
		{"KAMA_COMPACT_THRESHOLD", "x", "Config error: KAMA_COMPACT_THRESHOLD must be a number, got: 'x'"},
		{"KAMA_COMPACT_TOOL_LIMIT", "0", "Config error: KAMA_COMPACT_TOOL_LIMIT must be a positive integer, got: '0'"},
		{"KAMA_COMPACT_TOOL_LIMIT", "x", "Config error: KAMA_COMPACT_TOOL_LIMIT must be an integer, got: 'x'"},
		{"KAMA_COMPACT_TOOL_KEEP", "0", "Config error: KAMA_COMPACT_TOOL_KEEP must be a positive integer, got: '0'"},
		{"KAMA_COMPACT_TOOL_KEEP", "x", "Config error: KAMA_COMPACT_TOOL_KEEP must be an integer, got: 'x'"},
	}
	for _, tc := range cases {
		t.Run(tc.env+"="+tc.val, func(t *testing.T) {
			l, _, _ := tempLoader(t, map[string]string{tc.env: tc.val})
			_, err := l.Load()
			if err == nil || err.Error() != tc.want {
				t.Fatalf("err=%v want %q", err, tc.want)
			}
		})
	}
}

// TestErrorLiteralsMatchGoldenFile enforces the SSOT: every Go error literal
// covered above must still appear verbatim in testdata/config-errors.txt.
func TestErrorLiteralsMatchGoldenFile(t *testing.T) {
	root, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	f, err := os.Open(filepath.Join(root, "testdata", "config-errors.txt"))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	var b strings.Builder
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		b.WriteString(sc.Text())
		b.WriteByte('\n')
	}
	golden := b.String()

	literals := []string{
		"Unknown top-level config keys: ",
		"Config error: [core] must be a table",
		"Unknown [core] keys: ",
		"Config error: core.host must be a string",
		"Config error: core.port must be an integer",
		"Config error: agent.max_steps must be a positive integer",
		"Config error: trace.enabled must be a boolean",
		"Config error: permission.timeout_s must be a non-negative number",
		"Config error: compaction.auto_threshold must be between 0 and 1",
		"Config error: mcp.servers[{i}].name must be a non-empty string",
		"Config error: KAMA_PORT must be an integer, got: ",
		"Config error: KAMA_MAX_STEPS must be a positive integer, got: ",
		"Config error: KAMA_PERMISSION_TIMEOUT_S must be >= 0, got: ",
		"Config error: KAMA_COMPACT_THRESHOLD must be between 0 and 1, got: ",
		"Config error: KAMA_COMPACT_TOOL_LIMIT must be an integer, got: ",
		"Config error: KAMA_COMPACT_TOOL_KEEP must be a positive integer, got: ",
	}
	for _, lit := range literals {
		// The golden file records placeholders ({i}) and f-string repr suffixes;
		// compare only the stable literal prefix before those placeholders.
		check := lit
		if i := strings.Index(check, "{i}"); i >= 0 {
			check = check[:i]
		}
		if i := strings.Index(check, "got: "); i >= 0 {
			check = check[:i]
		}
		if !strings.Contains(golden, check) {
			t.Errorf("literal %q not found in config-errors.txt", lit)
		}
	}
}

func TestExpandHome(t *testing.T) {
	home := filepath.Join(string(filepath.Separator), "home", "u")
	cases := map[string]string{
		"~":         home,
		"~/a/b":     filepath.Join(home, "a", "b"),
		"~other/a":  "~other/a",
		"/abs/path": "/abs/path",
	}
	for in, want := range cases {
		if got := expandHome(in, home); got != want {
			t.Errorf("expandHome(%q)=%q want %q", in, got, want)
		}
	}
}

func TestEmptyHostAccepted(t *testing.T) {
	l, _, _ := tempLoader(t, map[string]string{"KAMA_HOST": ""})
	cfg, err := l.Load()
	if err != nil || cfg.Host != "" {
		t.Fatalf("host=%q err=%v", cfg.Host, err)
	}
}
