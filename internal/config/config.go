// Package config mirrors core/config.py: defaults → .env → TOML files → env.
// All validation messages are kept verbatim in testdata/config-errors.txt;
// config_test.go cross-checks every literal against that file.
package config

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"

	"github.com/joho/godotenv"
	"github.com/pelletier/go-toml/v2"
)

type LoggingConfig struct {
	Level  string
	File   string
	Format string
}
type AgentConfig struct{ MaxSteps int }
type LlmConfig struct {
	DefaultModel string
	Router       string
}
type TraceConfig struct {
	Enabled           bool
	File              string
	IncludeLLMPayload bool
}
type PermissionConfig struct{ TimeoutS float64 }
type CompactionConfig struct {
	AutoThreshold   float64
	ToolResultLimit int
	ToolResultKeep  int
}
type McpServerConfig struct {
	Name      string
	Transport string
	Command   string
	Args      []string
	Env       map[string]string
	Host      string
	Port      int
}
type McpConfig struct{ Servers []McpServerConfig }

type Config struct {
	Host       string
	Port       int
	Logging    LoggingConfig
	Agent      AgentConfig
	LLM        LlmConfig
	Trace      TraceConfig
	Permission PermissionConfig
	Compaction CompactionConfig
	MCP        McpConfig
}

func Default() *Config {
	return &Config{
		Host: "127.0.0.1",
		Port: 7437,
		Logging: LoggingConfig{
			Level: "INFO", File: "~/.kama/logs/core.log", Format: "text",
		},
		Agent:      AgentConfig{MaxSteps: 20},
		LLM:        LlmConfig{DefaultModel: "claude-sonnet-4-6", Router: "static"},
		Trace:      TraceConfig{Enabled: true, File: "~/.kama/traces/daemon.jsonl", IncludeLLMPayload: true},
		Permission: PermissionConfig{TimeoutS: 60.0},
		Compaction: CompactionConfig{AutoThreshold: 0.0, ToolResultLimit: 8000, ToolResultKeep: 4000},
	}
}

// expandHome implements Python Path.expanduser for the leading "~" component:
// only "~" and "~/" are expanded; "~user" is left untouched.
func expandHome(p, home string) string {
	if p == "~" {
		return home
	}
	if strings.HasPrefix(p, "~/") {
		return filepath.Join(home, p[2:])
	}
	return p
}

// ExpandHome expands a leading "~" with the current user's home directory.
// It is exported for the CLI so path expansion stays identical to the loader.
func ExpandHome(p string) string {
	home, _ := os.UserHomeDir()
	return expandHome(p, home)
}

// environMap snapshots process env into a plain map for deterministic tests.
func environMap() map[string]string {
	out := map[string]string{}
	for _, kv := range os.Environ() {
		if i := strings.IndexByte(kv, '='); i > 0 {
			out[kv[:i]] = kv[i+1:]
		}
	}
	return out
}

// Loader allows tests to inject home/work directories and environment.
type Loader struct {
	HomeDir string
	WorkDir string
	Env     map[string]string
}

// Load builds the effective config using the source precedence order.
func (l *Loader) Load() (*Config, error) {
	cfg := Default()
	env := map[string]string{}
	for k, v := range l.Env {
		env[k] = v
	}

	// .env first (override=False): process env always wins.
	dotenvPath := filepath.Join(l.WorkDir, ".env")
	if dotenv, err := godotenv.Read(dotenvPath); err == nil {
		for k, v := range dotenv {
			if _, exists := env[k]; !exists {
				env[k] = v
			}
		}
	}

	var paths []string
	if explicit := env["KAMA_CONFIG"]; explicit != "" {
		paths = []string{expandHome(explicit, l.HomeDir)}
	} else {
		paths = []string{
			expandHome("~/.kama/config.toml", l.HomeDir),
			filepath.Join(l.WorkDir, ".kama", "config.toml"),
		}
	}

	for _, path := range paths {
		raw, err := os.ReadFile(path)
		if err != nil {
			if os.IsNotExist(err) {
				continue
			}
			return nil, err
		}
		var data map[string]any
		if err := toml.Unmarshal(raw, &data); err != nil {
			return nil, fmt.Errorf("Config parse error (%s): %v", path, err)
		}
		if err := applyTOML(cfg, data); err != nil {
			return nil, err
		}
	}

	if err := applyEnv(cfg, env); err != nil {
		return nil, err
	}
	return cfg, nil
}

// Load uses the real process environment and working directory.
func Load() (*Config, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		home = ""
	}
	wd, err := os.Getwd()
	if err != nil {
		wd = "."
	}
	l := &Loader{HomeDir: home, WorkDir: wd, Env: environMap()}
	return l.Load()
}

func unknownKeys(data map[string]any, allowed ...string) string {
	set := map[string]bool{}
	for _, k := range allowed {
		set[k] = true
	}
	var unknown []string
	for k := range data {
		if !set[k] {
			unknown = append(unknown, k)
		}
	}
	if len(unknown) == 0 {
		return ""
	}
	sort.Strings(unknown)
	return strings.Join(unknown, ", ")
}

func asString(v any) (string, bool) {
	s, ok := v.(string)
	return s, ok
}
func asInt(v any) (int, bool) {
	switch n := v.(type) {
	case int64:
		return int(n), true
	case int:
		return n, true
	default:
		return 0, false // bool is deliberately rejected (no Python bool-is-int quirk)
	}
}
func asNumber(v any) (float64, bool) {
	switch n := v.(type) {
	case float64:
		return n, true
	case int64:
		return float64(n), true
	case int:
		return float64(n), true
	default:
		return 0, false
	}
}
func asBool(v any) (bool, bool) {
	b, ok := v.(bool)
	return b, ok
}
func asTable(v any) (map[string]any, bool) {
	switch t := v.(type) {
	case map[string]any:
		return t, true
	case map[any]any:
		out := map[string]any{}
		for k, val := range t {
			out[fmt.Sprint(k)] = val
		}
		return out, true
	default:
		return nil, false
	}
}

func applyTOML(cfg *Config, data map[string]any) error {
	if unknown := unknownKeys(data, "core", "logging", "agent", "llm", "trace", "permission", "compaction", "mcp"); unknown != "" {
		return fmt.Errorf("Unknown top-level config keys: %s", unknown)
	}
	if v, ok := data["core"]; ok {
		t, ok := asTable(v)
		if !ok {
			return fmt.Errorf("Config error: [core] must be a table")
		}
		if unknown := unknownKeys(t, "host", "port"); unknown != "" {
			return fmt.Errorf("Unknown [core] keys: %s", unknown)
		}
		if v, ok := t["host"]; ok {
			s, ok := asString(v)
			if !ok {
				return fmt.Errorf("Config error: core.host must be a string")
			}
			cfg.Host = s
		}
		if v, ok := t["port"]; ok {
			n, ok := asInt(v)
			if !ok {
				return fmt.Errorf("Config error: core.port must be an integer")
			}
			cfg.Port = n
		}
	}
	if v, ok := data["logging"]; ok {
		t, ok := asTable(v)
		if !ok {
			return fmt.Errorf("Config error: [logging] must be a table")
		}
		if unknown := unknownKeys(t, "level", "file", "format"); unknown != "" {
			return fmt.Errorf("Unknown [logging] keys: %s", unknown)
		}
		for _, key := range []string{"level", "file", "format"} {
			if v, ok := t[key]; ok {
				s, ok := asString(v)
				if !ok {
					return fmt.Errorf("Config error: logging.%s must be a string", key)
				}
				switch key {
				case "level":
					cfg.Logging.Level = s
				case "file":
					cfg.Logging.File = s
				case "format":
					cfg.Logging.Format = s
				}
			}
		}
	}
	if v, ok := data["agent"]; ok {
		t, ok := asTable(v)
		if !ok {
			return fmt.Errorf("Config error: [agent] must be a table")
		}
		if unknown := unknownKeys(t, "max_steps"); unknown != "" {
			return fmt.Errorf("Unknown [agent] keys: %s", unknown)
		}
		if v, ok := t["max_steps"]; ok {
			n, ok := asInt(v)
			if !ok || n <= 0 {
				return fmt.Errorf("Config error: agent.max_steps must be a positive integer")
			}
			cfg.Agent.MaxSteps = n
		}
	}
	if v, ok := data["llm"]; ok {
		t, ok := asTable(v)
		if !ok {
			return fmt.Errorf("Config error: [llm] must be a table")
		}
		if unknown := unknownKeys(t, "default_model", "router"); unknown != "" {
			return fmt.Errorf("Unknown [llm] keys: %s", unknown)
		}
		if v, ok := t["default_model"]; ok {
			s, ok := asString(v)
			if !ok {
				return fmt.Errorf("Config error: llm.default_model must be a string")
			}
			cfg.LLM.DefaultModel = s
		}
		if v, ok := t["router"]; ok {
			s, ok := asString(v)
			if !ok {
				return fmt.Errorf("Config error: llm.router must be a string")
			}
			cfg.LLM.Router = s
		}
	}
	if v, ok := data["trace"]; ok {
		t, ok := asTable(v)
		if !ok {
			return fmt.Errorf("Config error: [trace] must be a table")
		}
		if unknown := unknownKeys(t, "enabled", "file", "include_llm_payload"); unknown != "" {
			return fmt.Errorf("Unknown [trace] keys: %s", unknown)
		}
		if v, ok := t["enabled"]; ok {
			b, ok := asBool(v)
			if !ok {
				return fmt.Errorf("Config error: trace.enabled must be a boolean")
			}
			cfg.Trace.Enabled = b
		}
		if v, ok := t["file"]; ok {
			s, ok := asString(v)
			if !ok {
				return fmt.Errorf("Config error: trace.file must be a string")
			}
			cfg.Trace.File = s
		}
		if v, ok := t["include_llm_payload"]; ok {
			b, ok := asBool(v)
			if !ok {
				return fmt.Errorf("Config error: trace.include_llm_payload must be a boolean")
			}
			cfg.Trace.IncludeLLMPayload = b
		}
	}
	if v, ok := data["permission"]; ok {
		t, ok := asTable(v)
		if !ok {
			return fmt.Errorf("Config error: [permission] must be a table")
		}
		if unknown := unknownKeys(t, "timeout_s"); unknown != "" {
			return fmt.Errorf("Unknown [permission] keys: %s", unknown)
		}
		if v, ok := t["timeout_s"]; ok {
			n, ok := asNumber(v)
			if !ok || n < 0 {
				return fmt.Errorf("Config error: permission.timeout_s must be a non-negative number")
			}
			cfg.Permission.TimeoutS = n
		}
	}
	if v, ok := data["compaction"]; ok {
		t, ok := asTable(v)
		if !ok {
			return fmt.Errorf("Config error: [compaction] must be a table")
		}
		if unknown := unknownKeys(t, "auto_threshold", "tool_result_limit", "tool_result_keep"); unknown != "" {
			return fmt.Errorf("Unknown [compaction] keys: %s", unknown)
		}
		if v, ok := t["auto_threshold"]; ok {
			n, ok := asNumber(v)
			if !ok || n < 0 || n > 1 {
				return fmt.Errorf("Config error: compaction.auto_threshold must be between 0 and 1")
			}
			cfg.Compaction.AutoThreshold = n
		}
		for _, key := range []string{"tool_result_limit", "tool_result_keep"} {
			if v, ok := t[key]; ok {
				n, ok := asInt(v)
				if !ok || n <= 0 {
					return fmt.Errorf("Config error: compaction.%s must be a positive integer", key)
				}
				if key == "tool_result_limit" {
					cfg.Compaction.ToolResultLimit = n
				} else {
					cfg.Compaction.ToolResultKeep = n
				}
			}
		}
	}
	if v, ok := data["mcp"]; ok {
		t, ok := asTable(v)
		if !ok {
			return fmt.Errorf("Config error: [mcp] must be a table")
		}
		if unknown := unknownKeys(t, "servers"); unknown != "" {
			return fmt.Errorf("Unknown [mcp] keys: %s", unknown)
		}
		serversRaw, ok := t["servers"].([]any)
		if !ok && t["servers"] != nil {
			return fmt.Errorf("Config error: mcp.servers must be an array of tables")
		}
		// Unknown keys inside each server entry are silently ignored (source quirk).
		for i, entry := range serversRaw {
			srv, ok := asTable(entry)
			if !ok {
				return fmt.Errorf("Config error: mcp.servers[%d] must be a table", i)
			}
			name, ok := asString(srv["name"])
			if !ok || name == "" {
				return fmt.Errorf("Config error: mcp.servers[%d].name must be a non-empty string", i)
			}
			transport := "stdio"
			if v, ok := srv["transport"]; ok {
				transport, ok = asString(v)
				if !ok || (transport != "stdio" && transport != "tcp") {
					return fmt.Errorf("Config error: mcp.servers[%d].transport must be 'stdio' or 'tcp'", i)
				}
			}
			s := McpServerConfig{Name: name, Transport: transport, Host: "localhost", Port: 3000}
			if v, ok := srv["command"]; ok {
				val, ok := asString(v)
				if !ok {
					return fmt.Errorf("Config error: mcp.servers[%d].command must be a string", i)
				}
				s.Command = val
			}
			if v, ok := srv["args"]; ok {
				args, ok := v.([]any)
				if !ok {
					return fmt.Errorf("Config error: mcp.servers[%d].args must be an array", i)
				}
				for _, a := range args {
					s.Args = append(s.Args, fmt.Sprint(a))
				}
			}
			if v, ok := srv["env"]; ok {
				envTable, ok := asTable(v)
				if !ok {
					return fmt.Errorf("Config error: mcp.servers[%d].env must be a table", i)
				}
				s.Env = map[string]string{}
				for k, val := range envTable {
					s.Env[fmt.Sprint(k)] = fmt.Sprint(val)
				}
			}
			if v, ok := srv["host"]; ok {
				val, ok := asString(v)
				if !ok {
					return fmt.Errorf("Config error: mcp.servers[%d].host must be a string", i)
				}
				s.Host = val
			}
			if v, ok := srv["port"]; ok {
				val, ok := asInt(v)
				if !ok {
					return fmt.Errorf("Config error: mcp.servers[%d].port must be an integer", i)
				}
				s.Port = val
			}
			cfg.MCP.Servers = append(cfg.MCP.Servers, s) // append, never replace
		}
	}
	return nil
}

func envBool(s string) bool {
	return !contains([]string{"0", "false", "no"}, strings.ToLower(s))
}
func contains(list []string, v string) bool {
	for _, x := range list {
		if x == v {
			return true
		}
	}
	return false
}

// pyRepr mirrors Python's repr() for the strings config.py formats with !r:
// single quotes by default, double quotes only when the value contains a
// single quote but no double quote.
func pyRepr(s string) string {
	if strings.Contains(s, "'") && !strings.Contains(s, "\"") {
		return "\"" + strings.ReplaceAll(s, "\"", "\\\"") + "\""
	}
	return "'" + strings.ReplaceAll(s, "'", "\\'") + "'"
}

func applyEnv(cfg *Config, env map[string]string) error {
	if v, ok := env["KAMA_HOST"]; ok {
		cfg.Host = v // empty string is accepted in source
	}
	if v, ok := env["KAMA_PORT"]; ok {
		n, err := strconv.Atoi(strings.TrimSpace(v))
		if err != nil {
			return fmt.Errorf("Config error: KAMA_PORT must be an integer, got: %s", pyRepr(v))
		}
		cfg.Port = n
	}
	if v, ok := env["KAMA_LOG_LEVEL"]; ok {
		cfg.Logging.Level = v
	}
	if v, ok := env["KAMA_LOG_FILE"]; ok {
		cfg.Logging.File = v
	}
	if v, ok := env["KAMA_LOG_FORMAT"]; ok {
		cfg.Logging.Format = v
	}
	if v, ok := env["KAMA_MAX_STEPS"]; ok {
		n, err := strconv.Atoi(strings.TrimSpace(v))
		if err != nil {
			return fmt.Errorf("Config error: KAMA_MAX_STEPS must be an integer, got: %s", pyRepr(v))
		}
		if n <= 0 {
			return fmt.Errorf("Config error: KAMA_MAX_STEPS must be a positive integer, got: %s", pyRepr(v))
		}
		cfg.Agent.MaxSteps = n
	}
	if v, ok := env["KAMA_LLM_DEFAULT_MODEL"]; ok {
		cfg.LLM.DefaultModel = v
	}
	if v, ok := env["KAMA_TRACE_ENABLED"]; ok {
		cfg.Trace.Enabled = envBool(v)
	}
	if v, ok := env["KAMA_TRACE_FILE"]; ok {
		cfg.Trace.File = v
	}
	if v, ok := env["KAMA_TRACE_INCLUDE_LLM_PAYLOAD"]; ok {
		cfg.Trace.IncludeLLMPayload = envBool(v)
	}
	if v, ok := env["KAMA_PERMISSION_TIMEOUT_S"]; ok {
		n, err := strconv.ParseFloat(strings.TrimSpace(v), 64)
		if err != nil {
			return fmt.Errorf("Config error: KAMA_PERMISSION_TIMEOUT_S must be a number, got: %s", pyRepr(v))
		}
		if n < 0 {
			return fmt.Errorf("Config error: KAMA_PERMISSION_TIMEOUT_S must be >= 0, got: %s", pyRepr(v))
		}
		cfg.Permission.TimeoutS = n
	}
	if v, ok := env["KAMA_COMPACT_THRESHOLD"]; ok {
		n, err := strconv.ParseFloat(strings.TrimSpace(v), 64)
		if err != nil {
			return fmt.Errorf("Config error: KAMA_COMPACT_THRESHOLD must be a number, got: %s", pyRepr(v))
		}
		if n < 0 || n > 1 {
			return fmt.Errorf("Config error: KAMA_COMPACT_THRESHOLD must be between 0 and 1, got: %s", pyRepr(v))
		}
		cfg.Compaction.AutoThreshold = n
	}
	for _, spec := range []struct {
		env, errInt, errPos string
		set                 func(int)
	}{
		{"KAMA_COMPACT_TOOL_LIMIT", "Config error: KAMA_COMPACT_TOOL_LIMIT must be an integer, got: %s", "Config error: KAMA_COMPACT_TOOL_LIMIT must be a positive integer, got: %s", func(n int) { cfg.Compaction.ToolResultLimit = n }},
		{"KAMA_COMPACT_TOOL_KEEP", "Config error: KAMA_COMPACT_TOOL_KEEP must be an integer, got: %s", "Config error: KAMA_COMPACT_TOOL_KEEP must be a positive integer, got: %s", func(n int) { cfg.Compaction.ToolResultKeep = n }},
	} {
		if v, ok := env[spec.env]; ok {
			n, err := strconv.Atoi(strings.TrimSpace(v))
			if err != nil {
				return fmt.Errorf(spec.errInt, pyRepr(v))
			}
			if n <= 0 {
				return fmt.Errorf(spec.errPos, pyRepr(v))
			}
			spec.set(n)
		}
	}
	return nil
}
