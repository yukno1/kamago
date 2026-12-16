// Package agents implements core/agents/loader.py: TOML [agent] profile
// loading with the three-tier search order. Builtin profiles are copied
// verbatim from the Python source and embedded via assets.
package agents

import (
	"os"
	"path/filepath"
	"strings"

	"github.com/pelletier/go-toml/v2"
	assets "kama/assets/builtin"
)

// AgentProfile mirrors core/agents/loader.py:8-15.
type AgentProfile struct {
	Name         string
	Description  string
	SystemPrompt string
	AllowedTools []string
	Model        string
}

// Loader searches .kama/agents (cwd) > ~/.kama/agents > builtin.
type Loader struct {
	HomeDir string
	WorkDir string
}

func New(homeDir, workDir string) *Loader {
	if homeDir == "" {
		homeDir, _ = os.UserHomeDir()
	}
	if workDir == "" {
		workDir, _ = os.Getwd()
	}
	return &Loader{HomeDir: homeDir, WorkDir: workDir}
}

// Load mirrors AgentProfileLoader.load: the first existing file is parsed;
// a parse failure returns nil immediately without falling back (loader.py:22-29).
func (l *Loader) Load(name string) *AgentProfile {
	// subagent_type is model-controlled; reject separators and traversal so
	// it cannot read .toml files outside the agent search roots.
	if name == "" || strings.ContainsAny(name, `/\`) || name == "." || name == ".." {
		return nil
	}
	localPath := filepath.Join(l.WorkDir, ".kama", "agents", name+".toml")
	globalPath := filepath.Join(l.HomeDir, ".kama", "agents", name+".toml")
	for _, path := range []string{localPath, globalPath} {
		raw, err := os.ReadFile(path)
		if err != nil {
			continue
		}
		return parseProfile(raw, name)
	}
	raw, err := assets.Builtin.ReadFile("agents/" + name + ".toml")
	if err != nil {
		return nil
	}
	return parseProfile(raw, name)
}

// parseProfile decodes the [agent] table with the source defaults. A malformed
// TOML document maps to nil, matching the source's "exception -> None".
func parseProfile(raw []byte, name string) *AgentProfile {
	var doc struct {
		Agent struct {
			Description  string   `toml:"description"`
			SystemPrompt string   `toml:"system_prompt"`
			AllowedTools []string `toml:"allowed_tools"`
			Model        string   `toml:"model"`
		} `toml:"agent"`
	}
	if err := toml.Unmarshal(raw, &doc); err != nil {
		return nil
	}
	return &AgentProfile{
		Name:         name,
		Description:  doc.Agent.Description,
		SystemPrompt: strings.TrimSpace(doc.Agent.SystemPrompt),
		AllowedTools: doc.Agent.AllowedTools,
		Model:        doc.Agent.Model,
	}
}
