// Package protocol defines the wire types shared by the daemon and clients.
// Field order in these structs mirrors pydantic's declaration order, which is
// the order used by model_dump_json() in the Python source.
package protocol

import "encoding/json"

// JSON-RPC error codes (core/bus/envelope.py:38-42).
const (
	ParseError     = -32700
	InvalidRequest = -32600
	MethodNotFound = -32601
	InvalidParams  = -32602 // defined in source but never emitted
	InternalError  = -32603
)

// Application error codes (core/session/manager.py:28-30,168,177).
const (
	SessionNotFound   = -32010
	SessionClosed     = -32011
	SessionBusy       = -32012
	CompactNoProvider = -32020
	CompactFailed     = -32021
)

// Request is {"jsonrpc":"2.0","id":<string>,"method":...,"params":{...}}.
// ID is RawMessage so a non-string id can be rejected during validation
// (Python's id: str rejects numbers and booleans).
type Request struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params"`
}

// Success is {"jsonrpc":"2.0","id":...,"result":...}. The jsonrpc field is
// mandatory: the Python client routes responses on its presence.
type Success struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Result  json.RawMessage `json:"result"`
}

// ErrorObject always emits "data", using null when there is no payload.
type ErrorObject struct {
	Code    int             `json:"code"`
	Message string          `json:"message"`
	Data    json.RawMessage `json:"data"`
}

// Error is {"jsonrpc":"2.0","id":...|null,"error":{...}}.
type Error struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Error   ErrorObject     `json:"error"`
}

// EventPush is the non-JSON-RPC server push envelope.
type EventPush struct {
	Kind  string          `json:"kind"`
	Event json.RawMessage `json:"event"`
}

// HandlerError is returned by RPC handlers and mapped to Error by transport.
type HandlerError struct {
	Code    int
	Message string
	Data    json.RawMessage
}

func (e *HandlerError) Error() string { return e.Message }
