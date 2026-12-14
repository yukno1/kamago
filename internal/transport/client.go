package transport

import (
	"context"
	"encoding/json"

	"kama/internal/protocol"
)

// EventHandler is invoked for each kind=="event" push.
type EventHandler func(protocol.Event)

// Client is the caller-side contract (core/transport/socket_client.py).
// SendCommand registers a pending id and waits for its response; RunEventLoop
// reads lines and dispatches responses and event pushes to registered handlers.
type Client interface {
	SendCommand(ctx context.Context, method string, params json.RawMessage) (json.RawMessage, error)
	RunEventLoop(ctx context.Context) error
	OnEvent(handler EventHandler) Unsubscribe
	Close() error
}

// Unsubscribe removes an event handler registration.
type Unsubscribe func()
