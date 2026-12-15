package permission

import (
	"bufio"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// policyPath resolves an empty path to ~/.kama/policy.toml and expands a
// leading ~ on any explicit path, matching Path.expanduser() in storage.py:10,34.
func policyPath(path string) string {
	home, err := os.UserHomeDir()

	if path == "" {
		if err != nil {
			return filepath.Join(".kama", "policy.toml")
		}
		return filepath.Join(home, ".kama", "policy.toml")
	}
	if path == "~" || strings.HasPrefix(path, "~/") || strings.HasPrefix(path, `~\`) {
		if err != nil {
			return path
		}
		return filepath.Join(home, strings.TrimLeft(path[1:], `/\`))
	}
	return path
}

// LoadPolicyFile reads only the [always] section of a policy.toml and keeps
// values exactly equal to "allow" or "deny". Missing files yield an empty map.
func LoadPolicyFile(path string) map[string]string {
	result := make(map[string]string)
	file, err := os.Open(policyPath(path))
	if err != nil {
		return result
	}
	defer file.Close()

	inAlways := false
	scanner := bufio.NewScanner(file)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "[always]" {
			inAlways = true
			continue
		}
		if strings.HasPrefix(line, "[") {
			inAlways = false
			continue
		}
		if !inAlways || strings.HasPrefix(line, "#") || !strings.Contains(line, "=") {
			continue
		}
		key, value, _ := strings.Cut(line, "=")
		key = strings.TrimSpace(key)
		value = strings.Trim(strings.TrimSpace(value), `"`)
		if value == "allow" || value == "deny" {
			result[key] = value
		}
	}
	return result
}

// SavePolicyFile rewrites the whole policy.toml in the exact minimal format
// used by storage.py: two comment lines, a blank line, [always], then sorted
// tool = "decision" lines and a trailing newline.
func SavePolicyFile(always map[string]string, path string) error {
	target := policyPath(path)
	if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
		return err
	}

	keys := make([]string, 0, len(always))
	for key := range always {
		keys = append(keys, key)
	}
	sort.Strings(keys)

	var builder strings.Builder
	builder.WriteString("# ~/.kama/policy.toml\n")
	builder.WriteString("# 由 kama-core 自动管理，手动编辑生效但格式须正确\n")
	builder.WriteString("\n")
	builder.WriteString("[always]\n")
	for _, key := range keys {
		fmt.Fprintf(&builder, "%s = \"%s\"\n", key, always[key])
	}
	return os.WriteFile(target, []byte(builder.String()), 0o644)
}
