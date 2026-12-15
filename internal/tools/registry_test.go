package tools

import (
	"context"
	"encoding/json"
	"testing"

	"kama/internal/llm"
)

type fakeTool struct {
	name   string
	desc   string
	schema json.RawMessage
}

func (f *fakeTool) Name() string                                  { return f.name }
func (f *fakeTool) Description() string                           { return f.desc }
func (f *fakeTool) InputSchema() json.RawMessage                  { return f.schema }
func (f *fakeTool) DecodeParams(raw json.RawMessage) (any, error) { return raw, nil }
func (f *fakeTool) Invoke(context.Context, any) (Result, error)   { return Result{}, nil }

func TestRegistryRegisterGet(t *testing.T) {
	r := NewRegistry()
	t1 := &fakeTool{name: "a", desc: "first", schema: json.RawMessage(`{"type":"object"}`)}
	t2 := &fakeTool{name: "b", desc: "second", schema: json.RawMessage(`{"type":"object"}`)}
	r.Register(t1)
	r.Register(t2)
	if r.Get("a") != t1 || r.Get("b") != t2 {
		t.Fatal("Get returned wrong tool")
	}
	if r.Get("missing") != nil {
		t.Fatal("missing tool must be nil")
	}
}

func TestRegistryOverwriteKeepsPosition(t *testing.T) {
	r := NewRegistry()
	r.Register(&fakeTool{name: "a", desc: "v1"})
	r.Register(&fakeTool{name: "b", desc: "b"})
	r.Register(&fakeTool{name: "a", desc: "v2"})
	schemas := r.ToolSchemas()
	if len(schemas) != 2 {
		t.Fatalf("schemas len = %d, want 2", len(schemas))
	}
	if schemas[0].Name != "a" || schemas[0].Description != "v2" {
		t.Fatalf("overwrite must keep position and update value: %#v", schemas[0])
	}
	if r.Get("a").Description() != "v2" {
		t.Fatal("Get after overwrite returned stale tool")
	}
}

func TestRegistryToolSchemasOrderAndFields(t *testing.T) {
	r := NewRegistry()
	r.Register(&fakeTool{name: "z", desc: "Z desc", schema: json.RawMessage(`{"type":"object","properties":{}}`)})
	r.Register(&fakeTool{name: "a", desc: "A desc", schema: json.RawMessage(`{"type":"object"}`)})
	schemas := r.ToolSchemas()
	want := []llm.ToolSchema{
		{Name: "z", Description: "Z desc", InputSchema: json.RawMessage(`{"type":"object","properties":{}}`)},
		{Name: "a", Description: "A desc", InputSchema: json.RawMessage(`{"type":"object"}`)},
	}
	if len(schemas) != len(want) {
		t.Fatalf("len = %d want %d", len(schemas), len(want))
	}
	for i := range want {
		if schemas[i].Name != want[i].Name || schemas[i].Description != want[i].Description ||
			string(schemas[i].InputSchema) != string(want[i].InputSchema) {
			t.Fatalf("schema[%d] = %#v want %#v", i, schemas[i], want[i])
		}
	}
}

func TestRegistryEmpty(t *testing.T) {
	r := NewRegistry()
	if r.ToolSchemas() == nil || len(r.ToolSchemas()) != 0 {
		t.Fatal("empty registry must return empty (non-nil) schema slice")
	}
}
