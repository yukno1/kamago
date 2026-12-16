// Package skills implements core/skills/loader.py: hand-written frontmatter
// parsing, the three-tier search order and $ARGUMENTS rendering. Builtin skill
// files are copied verbatim from the Python source and embedded via assets.
package skills

import (
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"unicode/utf8"

	assets "kama/assets/builtin"
)

// Skill mirrors core/skills/loader.py:8-14.
type Skill struct {
	Name         string
	Description  string
	Template     string // body, after frontmatter, trimmed (Python body.strip())
	AllowedTools []string
}

// Loader resolves skills from .kama/skills (cwd) > ~/.kama/skills > builtin.
// Empty HomeDir/WorkDir fall back to the OS home and current directory.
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

var frontmatterRE = regexp.MustCompile(`(?s)^---\s*\n(.*?)\n---\s*\n`)

// ParseSkillText mirrors _parse_skill_file (loader.py:20-63). Any "- " line in
// the frontmatter is collected into AllowedTools — the source quirk is kept.
func ParseSkillText(text string) Skill {
	name := ""
	description := ""
	var allowed []string
	body := text

	if m := frontmatterRE.FindStringSubmatchIndex(text); m != nil {
		front := text[m[2]:m[3]]
		body = text[m[1]:]
		lines := strings.Split(front, "\n")
		for i := 0; i < len(lines); {
			stripped := strings.TrimSpace(lines[i])
			switch {
			case strings.HasPrefix(stripped, "name:"):
				name = unquote(strings.TrimSpace(strings.TrimPrefix(stripped, "name:")))
			case strings.HasPrefix(stripped, "description:"):
				val := unquote(strings.TrimSpace(strings.TrimPrefix(stripped, "description:")))
				if val == ">" || val == "|" {
					fold := val == ">"
					var parts []string
					i++
					for i < len(lines) && (strings.HasPrefix(lines[i], " ") || strings.HasPrefix(lines[i], "\t")) {
						parts = append(parts, strings.TrimSpace(lines[i]))
						i++
					}
					if fold {
						description = strings.TrimSpace(strings.Join(parts, " "))
					} else {
						description = strings.TrimSpace(strings.Join(parts, "\n"))
					}
					continue
				}
				description = val
			case strings.HasPrefix(stripped, "allowed_tools:"):
				// marker only, matching the source (loader.py:52-53)
			case strings.HasPrefix(stripped, "- "):
				allowed = append(allowed, strings.TrimSpace(strings.TrimPrefix(stripped, "- ")))
			}
			i++
		}
	}
	return Skill{
		Name: name, Description: description,
		Template: strings.TrimSpace(body), AllowedTools: allowed,
	}
}

func unquote(s string) string {
	return strings.Trim(strings.Trim(s, `"`), "'")
}

// safeName rejects path separators and traversal segments so a slash-command
// or subagent_type cannot read files outside the skill/agent search roots.
func safeName(name string) bool {
	if name == "" || strings.ContainsAny(name, `/\`) {
		return false
	}
	return name != "." && name != ".."
}

// Resolve follows the source search order. If a candidate file exists but
// cannot be parsed, the source returns None immediately (no further fallback).
func (l *Loader) Resolve(name string) *Skill {
	if !safeName(name) {
		return nil
	}
	for _, candidate := range l.searchPaths(name) {
		raw, ok := candidate.read()
		if !ok {
			continue
		}
		// The source calls Path.read_text(encoding="utf-8") and returns None
		// (without falling back) when decoding fails. Match that by stopping
		// on invalid UTF-8 rather than continuing to a lower-priority tier.
		if !utf8.Valid(raw) {
			return nil
		}
		skill := ParseSkillText(string(raw))
		if skill.Name == "" {
			// A file with no name frontmatter keeps the path stem (loader.py:22).
			skill.Name = candidate.stem
		}
		return &skill
	}
	return nil
}

type candidate struct {
	osPath    string // non-empty for local/global files
	embedPath string // non-empty for builtin files
	stem      string
}

func (c candidate) read() ([]byte, bool) {
	if c.osPath != "" {
		raw, err := os.ReadFile(c.osPath)
		return raw, err == nil
	}
	raw, err := assets.Builtin.ReadFile(c.embedPath)
	return raw, err == nil
}

func (l *Loader) searchPaths(name string) []candidate {
	localDir := filepath.Join(l.WorkDir, ".kama", "skills")
	globalDir := filepath.Join(l.HomeDir, ".kama", "skills")
	return []candidate{
		{osPath: filepath.Join(localDir, name+".md"), stem: name},
		{osPath: filepath.Join(localDir, name, "SKILL.md"), stem: name},
		{osPath: filepath.Join(globalDir, name+".md"), stem: name},
		{osPath: filepath.Join(globalDir, name, "SKILL.md"), stem: name},
		{embedPath: "skills/" + name + ".md", stem: name},
		{embedPath: "skills/" + name + "/SKILL.md", stem: name},
	}
}

// ListAll mirrors SkillLoader.list_all: builtin -> global -> local, with
// project-local names overriding earlier ones while preserving insertion order.
func (l *Loader) ListAll() []string {
	seen := map[string]bool{}
	var order []string
	add := func(name string) {
		if !seen[name] {
			seen[name] = true
			order = append(order, name)
		}
	}
	for _, c := range l.allCandidates() {
		add(c.stem)
	}
	return order
}

// ListAllSkills mirrors list_all_skills (loader.py:109-129): the last
// successfully parsed skill for a given name wins, in first-seen order.
func (l *Loader) ListAllSkills() []Skill {
	seen := map[string]int{}
	var out []Skill
	for _, c := range l.allCandidates() {
		raw, ok := c.read()
		if !ok {
			continue
		}
		s := ParseSkillText(string(raw))
		if s.Name == "" {
			s.Name = c.stem
		}
		if idx, exists := seen[s.Name]; exists {
			out[idx] = s
		} else {
			seen[s.Name] = len(out)
			out = append(out, s)
		}
	}
	return out
}

func (l *Loader) allCandidates() []candidate {
	localDir := filepath.Join(l.WorkDir, ".kama", "skills")
	globalDir := filepath.Join(l.HomeDir, ".kama", "skills")
	var out []candidate
	// builtin first (embed.FS paths use forward slashes)
	entries, _ := fs.ReadDir(assets.Builtin, "skills")
	var builtinCandidates []candidate
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		if strings.HasSuffix(e.Name(), ".md") {
			builtinCandidates = append(builtinCandidates, candidate{
				embedPath: "skills/" + e.Name(), stem: strings.TrimSuffix(e.Name(), ".md"),
			})
		}
	}
	// directory-style builtin <name>/SKILL.md
	for _, e := range entries {
		if e.IsDir() {
			if _, err := assets.Builtin.ReadFile("skills/" + e.Name() + "/SKILL.md"); err == nil {
				builtinCandidates = append(builtinCandidates, candidate{
					embedPath: "skills/" + e.Name() + "/SKILL.md", stem: e.Name(),
				})
			}
		}
	}
	out = append(out, builtinCandidates...)
	out = append(out, osDirCandidates(globalDir)...)
	out = append(out, osDirCandidates(localDir)...)
	return out
}

func osDirCandidates(dir string) []candidate {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil
	}
	var out []candidate
	for _, e := range entries {
		if !e.IsDir() && strings.HasSuffix(e.Name(), ".md") {
			out = append(out, candidate{
				osPath: filepath.Join(dir, e.Name()),
				stem:   strings.TrimSuffix(e.Name(), ".md"),
			})
		}
	}
	for _, e := range entries {
		if e.IsDir() {
			p := filepath.Join(dir, e.Name(), "SKILL.md")
			if st, err := os.Stat(p); err == nil && !st.IsDir() {
				out = append(out, candidate{osPath: p, stem: e.Name()})
			}
		}
	}
	return out
}
