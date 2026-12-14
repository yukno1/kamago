// Package transport defines the NDJSON socket contracts.
package transport

import (
	"context"
	"encoding/json"
)

// Handler processes one decoded RPC request. params is the raw params object;
// handlers validate it themselves (matching pydantic model_validate in source).
type Handler func(ctx context.Context, params json.RawMessage) (result json.RawMessage, err error)

// Server is the daemon-side listener contract (core/transport/socket_server.py).
type Server interface {
	Register(method string, handler Handler)
	Start() error
	Stop() error
}
