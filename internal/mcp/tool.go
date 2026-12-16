package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"kama/internal/tools"
)

// Tool wraps one MCP tool as a tools.Tool so it can be registered transparently.
// It mirrors core/mcp/tool.py: McpTool has no params_model and Invoke never throws.
type Tool struct {
	client     *Client
	serverName string
	def        ToolDef
	name       string
	desc       string
	schema     json.RawMessage
}

func NewTool(client *Client, serverName string, def ToolDef) *Tool {
	desc := def.Description
	if desc == "" {
		desc = "MCP tool from " + serverName
	}
	schema := def.InputSchema
	if len(schema) == 0 || string(schema) == "null" {
		schema = json.RawMessage(`{"type":"object","properties":{}}`)
	}
	return &Tool{
		client: client, serverName: serverName, def: def,
		name: serverName + "__" + def.Name, desc: desc, schema: schema,
	}
}

func (t *Tool) Name() string                 { return t.name }
func (t *Tool) Description() string          { return t.desc }
func (t *Tool) InputSchema() json.RawMessage { return t.schema }

// DecodeParams passes the raw arguments through unchanged (params_model=None).
func (t *Tool) DecodeParams(raw json.RawMessage) (any, error) {
	if len(raw) == 0 || string(raw) == "null" {
		return map[string]any{}, nil
	}
	var params map[string]any
	if err := json.Unmarshal(raw, &params); err != nil {
		return map[string]any{}, nil // MCP tools do not validate, mirroring extra=ignore
	}
	if params == nil {
		return map[string]any{}, nil
	}
	return params, nil
}

// Invoke never returns an error: all failures become is_error results.
func (t *Tool) Invoke(ctx context.Context, params any) (res tools.Result, _ error) {
	defer func() {
		if r := recover(); r != nil {
			res = tools.Result{
				Content: fmt.Sprintf("mcp tool '%s' unexpected error: %v", t.name, r),
				IsError: true, ErrorType: "runtime_error",
			}
		}
	}()
	args, _ := params.(map[string]any)
	if args == nil {
		args = map[string]any{}
	}
	content, err := t.client.CallTool(ctx, t.def.Name, args)
	if err == nil {
		return tools.Result{Content: content}, nil
	}
	var toolErr *ToolError
	switch {
	case errors.Is(err, ErrUnavailable):
		return tools.Result{
			Content: fmt.Sprintf("mcp server '%s' unavailable: %v", t.serverName, err),
			IsError: true, ErrorType: "runtime_error",
		}, nil
	case errors.As(err, &toolErr):
		return tools.Result{
			Content: fmt.Sprintf("mcp tool '%s' error: %v", t.name, err),
			IsError: true, ErrorType: "runtime_error",
		}, nil
	default:
		return tools.Result{
			Content: fmt.Sprintf("mcp tool '%s' unexpected error: %v", t.name, err),
			IsError: true, ErrorType: "runtime_error",
		}, nil
	}
}
