// Package tools defines the tool contract shared by builtins and MCP wrappers.
package tools

import (
	"context"
	"encoding/json"
)

// Tool is the core/tools/base.py BaseTool equivalent.
type Tool interface {
	Name() string
	Description() string
	InputSchema() json.RawMessage
	// DecodeParams replaces pydantic params_model validation (§5.3). Unknown
	// fields are ignored; invalid values return a schema_error.
	DecodeParams(raw json.RawMessage) (any, error)
	Invoke(ctx context.Context, params any) (Result, error)
}
