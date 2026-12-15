package tools

import (
	"kama/internal/llm"
)

// Registry is the core/tools/registry.py ToolRegistry equivalent. Tools are
// keyed by name while insertion order is kept so ToolSchemas is deterministic.
type Registry struct {
	tools map[string]Tool
	order []string
}

func NewRegistry() *Registry {
	return &Registry{tools: make(map[string]Tool)}
}

// Register adds a tool. A later tool with the same name overwrites the earlier
// one but keeps its original position, matching Python dict assignment.
func (r *Registry) Register(t Tool) {
	name := t.Name()
	if _, exists := r.tools[name]; !exists {
		r.order = append(r.order, name)
	}
	r.tools[name] = t
}

// Get returns the named tool or nil when absent.
func (r *Registry) Get(name string) Tool {
	return r.tools[name]
}

// ToolSchemas returns the Anthropic input_schema list in registration order.
func (r *Registry) ToolSchemas() []llm.ToolSchema {
	schemas := make([]llm.ToolSchema, 0, len(r.order))
	for _, name := range r.order {
		t := r.tools[name]
		schemas = append(schemas, llm.ToolSchema{
			Name:        t.Name(),
			Description: t.Description(),
			InputSchema: t.InputSchema(),
		})
	}
	return schemas
}
