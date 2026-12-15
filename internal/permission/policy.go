// Package permission ports KamaClaude's core/permissions: static policy
// evaluation, interactive approval waiting, and policy.toml persistence.
package permission

import (
	"fmt"
	"regexp"
	"sort"
	"strings"
)

// Decision is the outcome of a static policy evaluation.
type Decision string

const (
	DecisionAllow Decision = "allow"
	DecisionDeny  Decision = "deny"
	DecisionAsk   Decision = "ask"
)

// ToolPolicy is the per-tool static policy (policy.py:33-38).
type ToolPolicy struct {
	Default       Decision
	AllowPatterns []string // regular expression strings
	DenyPatterns  []string // regular expression strings
}

// outsideCwdPatterns is copied verbatim from policy.py:16-23. Every pattern
// is RE2-compatible, so regexp.MustCompile is safe here.
var outsideCwdPatterns = []string{
	`(^|\s)/[^\s]`,
	`(^|\s)~`,
	`(^|\s)\.\.(/|$|\s)`,
	`\$\{?HOME\b`,
	`\$\{?PWD\b`,
	`(^|\s|;|&&|\|\|)cd(\s|$)`,
}

var outsideCwdRegexps = compileAll(outsideCwdPatterns)

func compileAll(patterns []string) []*regexp.Regexp {
	out := make([]*regexp.Regexp, 0, len(patterns))
	for _, pattern := range patterns {
		out = append(out, regexp.MustCompile(pattern))
	}
	return out
}

// MatchesOutsideCwd reports whether a bash command touches a path outside
// the working directory according to the six heuristics in policy.py.
func MatchesOutsideCwd(command string) bool {
	for _, re := range outsideCwdRegexps {
		if re.MatchString(command) {
			return true
		}
	}
	return false
}

// DefaultPolicies mirrors DEFAULT_POLICIES in policy.py:40-46. Each call
// returns a fresh map so callers may mutate it freely.
func DefaultPolicies() map[string]ToolPolicy {
	return map[string]ToolPolicy{
		"bash":       {Default: DecisionAsk},
		"write_file": {Default: DecisionAsk},
		"read_file":  {Default: DecisionAllow},
		"list_dir":   {Default: DecisionAllow},
		"note_save":  {Default: DecisionAllow},
	}
}

// Evaluate applies the four static policy tiers (policy.py:75-105). A nil
// policy means "unknown tool" and falls back to ASK. Invalid user-supplied
// regexes are skipped rather than aborting the evaluation.
func Evaluate(toolName string, params map[string]any, pol *ToolPolicy) Decision {
	if pol == nil {
		return DecisionAsk
	}

	command := ""
	if toolName == "bash" {
		command = commandParam(params)
	}

	// Tier 1: deny_patterns (bash only), cannot be bypassed.
	if command != "" {
		for _, pattern := range pol.DenyPatterns {
			re, err := regexp.Compile(pattern)
			if err != nil {
				continue
			}
			if re.MatchString(command) {
				return DecisionDeny
			}
		}
	}

	// Tier 2: outside-cwd heuristics force ASK and ignore allow_patterns.
	if command != "" && MatchesOutsideCwd(command) {
		return DecisionAsk
	}

	// Tier 3: allow_patterns (bash only).
	if command != "" {
		for _, pattern := range pol.AllowPatterns {
			re, err := regexp.Compile(pattern)
			if err != nil {
				continue
			}
			if re.MatchString(command) {
				return DecisionAllow
			}
		}
	}

	// Tier 4: tool default.
	return pol.Default
}

// commandParam reproduces str(params.get("command", "")) for bash.
func commandParam(params map[string]any) string {
	value, ok := params["command"]
	if !ok {
		return ""
	}
	return stringify(value)
}

const previewMax = 60

var previewKeys = map[string]string{
	"bash":       "command",
	"read_file":  "path",
	"write_file": "path",
	"list_dir":   "path",
	"note_save":  "content",
}

// ParamPreview builds the human-readable parameter summary attached to a
// permission.requested event (policy.py:52-71). Known tools render their
// single key field as key='value'; other tools render the whole map with
// sorted keys so the result is deterministic.
func ParamPreview(toolName string, params map[string]any) string {
	if key, ok := previewKeys[toolName]; ok {
		if value, exists := params[key]; exists {
			text := stringify(value)
			if len(text) > previewMax {
				text = text[:previewMax] + "…"
			}
			return fmt.Sprintf("%s='%s'", key, escapeQuote(text))
		}
	}

	snippet := paramsString(params)
	if len(snippet) > previewMax {
		return snippet[:previewMax]
	}
	return snippet
}

// stringify mirrors Python's str() for the scalar values typically found in
// tool parameters.
func stringify(value any) string {
	if value == nil {
		return "None"
	}
	if text, ok := value.(string); ok {
		return text
	}
	if flag, ok := value.(bool); ok {
		if flag {
			return "True"
		}
		return "False"
	}
	return fmt.Sprintf("%v", value)
}

// escapeQuote matches the task's single-quoted !r form: always use single
// quotes and escape any embedded single quote.
func escapeQuote(text string) string {
	return strings.ReplaceAll(text, "'", `\'`)
}

// paramsString renders a map deterministically as a Python-dict-like string.
func paramsString(params map[string]any) string {
	if len(params) == 0 {
		return "{}"
	}
	keys := make([]string, 0, len(params))
	for key := range params {
		keys = append(keys, key)
	}
	sort.Strings(keys)

	parts := make([]string, 0, len(keys))
	for _, key := range keys {
		parts = append(parts, fmt.Sprintf("'%s': %s", key, valueRepr(params[key])))
	}
	return "{" + strings.Join(parts, ", ") + "}"
}

func valueRepr(value any) string {
	if value == nil {
		return "None"
	}
	if text, ok := value.(string); ok {
		return "'" + escapeQuote(text) + "'"
	}
	if flag, ok := value.(bool); ok {
		if flag {
			return "True"
		}
		return "False"
	}
	return stringify(value)
}
