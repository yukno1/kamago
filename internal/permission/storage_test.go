package permission

import (
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"testing"
)

func TestPolicyPathExpandsTilde(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	// USERPROFILE is the source for os.UserHomeDir on Windows.
	t.Setenv("USERPROFILE", home)

	cases := []struct {
		in   string
		want string
	}{
		{"", filepath.Join(home, ".kama", "policy.toml")},
		{"~/custom.toml", filepath.Join(home, "custom.toml")},
		{`~\custom.toml`, filepath.Join(home, "custom.toml")},
	}
	for _, tc := range cases {
		if got := policyPath(tc.in); got != tc.want {
			t.Errorf("policyPath(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
	// An absolute path is left untouched.
	abs := filepath.Join(t.TempDir(), "policy.toml")
	if got := policyPath(abs); got != abs {
		t.Errorf("policyPath(%q) = %q, want unchanged", abs, got)
	}
}

func TestSavePolicyFileFormatAndRoundTrip(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "policy.toml")
	always := map[string]string{
		"write_file": "deny",
		"bash":       "allow",
		"read_file":  "allow",
	}
	if err := SavePolicyFile(always, path); err != nil {
		t.Fatal(err)
	}
	want := "# ~/.kama/policy.toml\n" +
		"# 由 kama-core 自动管理，手动编辑生效但格式须正确\n" +
		"\n" +
		"[always]\n" +
		"bash = \"allow\"\n" +
		"read_file = \"allow\"\n" +
		"write_file = \"deny\"\n"
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(data) != want {
		t.Errorf("saved file = %q, want %q", string(data), want)
	}
	if got := LoadPolicyFile(path); !reflect.DeepEqual(got, always) {
		t.Errorf("round trip = %v, want %v", got, always)
	}
}

func TestSavePolicyFileCreatesParents(t *testing.T) {
	path := filepath.Join(t.TempDir(), "a", "b", "c", "policy.toml")
	if err := SavePolicyFile(nil, path); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	want := "# ~/.kama/policy.toml\n# 由 kama-core 自动管理，手动编辑生效但格式须正确\n\n[always]\n"
	if string(data) != want {
		t.Errorf("empty save = %q, want %q", string(data), want)
	}
}

func TestLoadPolicyFileSkipsInvalidEntries(t *testing.T) {
	path := filepath.Join(t.TempDir(), "policy.toml")
	content := "# header comment\n" +
		"[other]\n" +
		"bash = \"deny\"\n" +
		"\n" +
		"[always]\n" +
		"# read_file = \"deny\"\n" +
		"read_file = \"allow\"\n" +
		"bash = \"auto_allow\"\n" +
		"note_save = \"deny\"\n" +
		"list_dir = 'allow'\n" +
		"unrelated = \"maybe\"\n" +
		"no_equals_sign\n" +
		"\n" +
		"[another]\n" +
		"write_file = \"allow\"\n"
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	want := map[string]string{
		"read_file": "allow",
		"note_save": "deny",
	}
	if got := LoadPolicyFile(path); !reflect.DeepEqual(got, want) {
		t.Errorf("LoadPolicyFile = %v, want %v", got, want)
	}
}

func TestLoadPolicyFileWhitespaceAndQuotes(t *testing.T) {
	path := filepath.Join(t.TempDir(), "policy.toml")
	content := "  [always]  \n" +
		"   bash   =   \"allow\"   \n" +
		"write_file = \"deny\"\n"
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	want := map[string]string{"bash": "allow", "write_file": "deny"}
	if got := LoadPolicyFile(path); !reflect.DeepEqual(got, want) {
		t.Errorf("LoadPolicyFile = %v, want %v", got, want)
	}
}

func TestLoadPolicyFileMissing(t *testing.T) {
	got := LoadPolicyFile(filepath.Join(t.TempDir(), "missing.toml"))
	if len(got) != 0 {
		t.Errorf("LoadPolicyFile(missing) = %v, want empty map", got)
	}
}

func TestPolicyPathDefaultUsesHome(t *testing.T) {
	home, err := os.UserHomeDir()
	if err != nil {
		t.Skip("no home directory available")
	}
	want := filepath.Join(home, ".kama", "policy.toml")
	if got := policyPath(""); got != want {
		t.Errorf("policyPath(\"\") = %q, want %q", got, want)
	}
}

func TestSavePolicyFileSortedKeys(t *testing.T) {
	path := filepath.Join(t.TempDir(), "policy.toml")
	always := map[string]string{}
	for _, key := range []string{"zeta", "alpha", "mid", "beta"} {
		always[key] = "allow"
	}
	if err := SavePolicyFile(always, path); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	lines := splitLines(string(data))
	var names []string
	for _, line := range lines {
		if len(line) > 0 && line[0] != '#' && line != "[always]" {
			key, _, ok := strings.Cut(line, " = ")
			if !ok {
				t.Fatalf("unexpected line %q", line)
			}
			names = append(names, key)
		}
	}
	sorted := append([]string(nil), names...)
	sort.Strings(sorted)
	if !reflect.DeepEqual(names, sorted) {
		t.Errorf("keys not sorted: %v", names)
	}
}

func splitLines(text string) []string {
	var lines []string
	start := 0
	for i := 0; i < len(text); i++ {
		if text[i] == '\n' {
			lines = append(lines, text[start:i])
			start = i + 1
		}
	}
	return lines
}
