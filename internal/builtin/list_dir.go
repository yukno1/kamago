package builtin

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"kama/internal/tools"
)

const (
	listDirDefaultDepth = 2
	listDirMaxDepth     = 4
	listDirMaxEntries   = 200
)

// ListDirParams is the decoded parameter model for the list_dir tool.
type ListDirParams struct {
	Path     string `json:"path"`
	MaxDepth int    `json:"max_depth"`
}

// ListDirTool renders a directory as a bounded tree.
type ListDirTool struct{}

func NewListDirTool() *ListDirTool { return &ListDirTool{} }

func (t *ListDirTool) Name() string { return "list_dir" }

func (t *ListDirTool) Description() string {
	return fmt.Sprintf("List the contents of a directory as a tree. Path must be relative to the current "+
		"working directory. Hidden entries (starting with .) are included. Maximum depth is %d, "+
		"maximum total entries is %d.", listDirMaxDepth, listDirMaxEntries)
}

const listDirSchema = `{
  "type": "object",
  "properties": {
    "path": {"type": "string", "description": "Relative path to the directory (default '.')."},
    "max_depth": {"type": "integer", "description": "How many levels deep to recurse (default 2, max 4)."}
  },
  "required": []
}`

func (t *ListDirTool) InputSchema() json.RawMessage { return json.RawMessage(listDirSchema) }

func (t *ListDirTool) DecodeParams(raw json.RawMessage) (any, error) {
	obj, err := decodeObject(raw)
	if err != nil {
		return nil, err
	}
	if err := rejectNull(obj, "path", "max_depth"); err != nil {
		return nil, err
	}
	p := &ListDirParams{Path: ".", MaxDepth: listDirDefaultDepth}
	if err := json.Unmarshal(raw, p); err != nil {
		return nil, fmt.Errorf("invalid list_dir params: %w", err)
	}
	// The Python model rejects out-of-range values; the Go port clamps them
	// per §5.3 of the migration contract (over 4 becomes 4).
	if p.MaxDepth < 1 {
		p.MaxDepth = 1
	}
	if p.MaxDepth > listDirMaxDepth {
		p.MaxDepth = listDirMaxDepth
	}
	return p, nil
}

func (t *ListDirTool) Invoke(_ context.Context, params any) (tools.Result, error) {
	p, ok := params.(*ListDirParams)
	if !ok {
		return tools.Result{}, fmt.Errorf("list_dir: invalid params type %T", params)
	}
	if hasTraversal(p.Path) {
		return traversalResult(p.Path), nil
	}

	info, err := os.Stat(p.Path)
	if err != nil {
		if os.IsNotExist(err) {
			return runtimeErrorf("no such directory: %s", p.Path), nil
		}
		return runtimeError(err.Error()), nil
	}
	if !info.IsDir() {
		return runtimeErrorf("not a directory: %s", p.Path), nil
	}

	lines := []string{p.Path + "/"}
	count := 0
	var walk func(dir string, depth int, prefix string)
	walk = func(dir string, depth int, prefix string) {
		if depth > p.MaxDepth || count >= listDirMaxEntries {
			return
		}
		entries, err := os.ReadDir(dir)
		if err != nil {
			return
		}
		// Python sorts by (entry.is_file(), entry.name): directories first.
		sort.Slice(entries, func(i, j int) bool {
			iDir, jDir := entries[i].IsDir(), entries[j].IsDir()
			if iDir != jDir {
				return iDir
			}
			return entries[i].Name() < entries[j].Name()
		})
		for i, entry := range entries {
			if count >= listDirMaxEntries {
				lines = append(lines, prefix+"... (truncated)")
				return
			}
			connector, extension := "├── ", "│   "
			if i == len(entries)-1 {
				connector, extension = "└── ", "    "
			}
			suffix := ""
			if entry.IsDir() {
				suffix = "/"
			}
			lines = append(lines, prefix+connector+entry.Name()+suffix)
			count++
			if entry.IsDir() && depth < p.MaxDepth {
				walk(filepath.Join(dir, entry.Name()), depth+1, prefix+extension)
			}
		}
	}
	walk(p.Path, 1, "")

	return tools.Result{Content: strings.Join(lines, "\n")}, nil
}
