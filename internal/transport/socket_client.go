package transport

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"sync"
	"time"

	"kama/internal/protocol"
)

// IpcError mirrors socket_client.IpcError.
type IpcError struct {
	Code    int
	Message string
}

func (e *IpcError) Error() string { return fmt.Sprintf("[%d] %s", e.Code, e.Message) }

// ErrConnectionClosed resolves pending commands when the client or its event
// loop shuts down without a more specific cause. Exported so callers can use
// errors.Is instead of matching the message text.
var ErrConnectionClosed = errors.New("connection closed")

type pending struct {
	ch chan pendingResult
}
type pendingResult struct {
	result json.RawMessage
	err    error
}

// SocketClient implements the frozen transport.Client interface.
type SocketClient struct {
	addr       string
	nc         net.Conn
	mu         sync.Mutex
	pending    map[string]*pending
	muHandlers sync.RWMutex
	handlers   []EventHandler
	closed     bool
}

func NewClient(addr string) *SocketClient {
	return &SocketClient{addr: addr, pending: map[string]*pending{}}
}

func (c *SocketClient) Connect(ctx context.Context) error {
	var d net.Dialer
	nc, err := d.DialContext(ctx, "tcp", c.addr)
	if err != nil {
		return err
	}
	c.nc = nc
	return nil
}

func newUUID() string {
	b := make([]byte, 16)
	_, _ = rand.Read(b)
	b[6] = (b[6] & 0x0f) | 0x40
	b[8] = (b[8] & 0x3f) | 0x80
	h := fmt.Sprintf("%x", b)
	return h[:8] + "-" + h[8:12] + "-" + h[12:16] + "-" + h[16:20] + "-" + h[20:]
}

// SendCommand registers a pending id and writes one request line. It has no
// built-in timeout; the caller supplies ctx (source Future has no timeout).
func (c *SocketClient) SendCommand(ctx context.Context, method string, params json.RawMessage) (json.RawMessage, error) {
	c.mu.Lock()
	notConnected := c.nc == nil || c.closed
	c.mu.Unlock()
	if notConnected {
		return nil, errors.New("not connected — call connect() first")
	}
	if len(params) == 0 {
		params = json.RawMessage("{}")
	}
	id := newUUID()
	req := protocol.Request{JSONRPC: "2.0", ID: json.RawMessage(fmt.Sprintf("%q", id)), Method: method, Params: params}
	line, err := json.Marshal(req)
	if err != nil {
		return nil, err
	}
	p := &pending{ch: make(chan pendingResult, 1)}
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return nil, errors.New("client closed")
	}
	c.pending[id] = p
	_, writeErr := c.nc.Write(append(line, '\n'))
	c.mu.Unlock()
	if writeErr != nil {
		c.finishPending(id, pendingResult{err: writeErr})
		return nil, writeErr
	}
	select {
	case res := <-p.ch:
		return res.result, res.err
	case <-ctx.Done():
		c.finishPending(id, pendingResult{err: ctx.Err()})
		return nil, ctx.Err()
	}
}

func (c *SocketClient) finishPending(id string, res pendingResult) {
	c.mu.Lock()
	p := c.pending[id]
	delete(c.pending, id)
	c.mu.Unlock()
	if p != nil {
		select {
		case p.ch <- res:
		default:
		}
	}
}

func (c *SocketClient) OnEvent(handler EventHandler) Unsubscribe {
	c.muHandlers.Lock()
	c.handlers = append(c.handlers, handler)
	idx := len(c.handlers) - 1
	c.muHandlers.Unlock()
	var once sync.Once
	return func() {
		once.Do(func() {
			c.muHandlers.Lock()
			if idx >= 0 && idx < len(c.handlers) {
				c.handlers[idx] = nil
			}
			c.muHandlers.Unlock()
		})
	}
}

// RunEventLoop reads lines until EOF/context cancel, dispatching responses and
// event pushes. Oversize lines are discarded and reading continues (asymmetric
// with the server, which closes the connection on an oversize request).
func (c *SocketClient) RunEventLoop(ctx context.Context) (retErr error) {
	c.mu.Lock()
	nc := c.nc
	c.mu.Unlock()
	if nc == nil {
		return errors.New("not connected — call connect() first")
	}

	done := make(chan struct{})
	defer close(done)
	defer func() {
		err := ErrConnectionClosed
		if ctxErr := ctx.Err(); ctxErr != nil {
			err = ctxErr
		}
		if retErr != nil {
			err = retErr
		}
		c.failPending(err)
	}()
	go func() {
		select {
		case <-ctx.Done():
			_ = nc.SetReadDeadline(time.Now())
		case <-done:
		}
	}()

	reader := bufio.NewReader(nc)
	for {
		line, err := reader.ReadBytes('\n')
		if len(line) > maxLineBytes {
			// discard the remainder of this oversize line, then continue
			for {
				b, e := reader.ReadBytes('\n')
				if e != nil || len(b) < maxLineBytes {
					break
				}
			}
			continue
		}
		if err != nil {
			if errors.Is(err, io.EOF) {
				return nil
			}
			if ne, ok := err.(net.Error); ok && ne.Timeout() && ctx.Err() != nil {
				return ctx.Err()
			}
			return err
		}
		if err := c.dispatch(line); err != nil {
			return err
		}
	}
}

// failPending resolves every outstanding request and removes it from the map.
// It is the shared cleanup used by Close and by RunEventLoop exit paths.
func (c *SocketClient) failPending(err error) {
	c.mu.Lock()
	pending := make([]*pending, 0, len(c.pending))
	for id, p := range c.pending {
		pending = append(pending, p)
		delete(c.pending, id)
	}
	c.mu.Unlock()
	for _, p := range pending {
		select {
		case p.ch <- pendingResult{err: err}:
		default:
		}
	}
}

func (c *SocketClient) dispatch(line []byte) error {
	var msg map[string]json.RawMessage
	if err := json.Unmarshal(line, &msg); err != nil {
		return nil
	}
	if _, isRPC := msg["jsonrpc"]; isRPC {
		var id string
		if err := json.Unmarshal(msg["id"], &id); err != nil || id == "" {
			return nil
		}
		var res pendingResult
		if errRaw, hasError := msg["error"]; hasError {
			var errObj map[string]json.RawMessage
			// Unmarshal of JSON null leaves errObj nil with no error. Treat it
			// (and any non-object) as a bad frame: socket_client.py's err.get()
			// raises on None, which aborts the loop and clears all pending.
			if err := json.Unmarshal(errRaw, &errObj); err != nil || errObj == nil {
				return fmt.Errorf("invalid error object: %s", string(errRaw))
			}
			code := -1
			if raw, ok := errObj["code"]; ok {
				var n int
				if err := json.Unmarshal(raw, &n); err == nil {
					code = n
				}
			}
			message := "unknown"
			if raw, ok := errObj["message"]; ok {
				var s string
				if err := json.Unmarshal(raw, &s); err == nil {
					message = s
				} else {
					message = string(raw)
				}
			}
			res.err = &IpcError{Code: code, Message: message}
		} else {
			res.result = foldRawResult(msg["result"])
		}
		c.finishPending(id, res)
		return nil
	}
	if rawKind, ok := msg["kind"]; ok {
		var kind string
		if err := json.Unmarshal(rawKind, &kind); err == nil && kind == "event" {
			raw := msg["event"]
			if len(raw) == 0 {
				raw = json.RawMessage("{}")
			}
			ev, err := protocol.DecodeRawEvent(raw)
			if err != nil {
				return nil
			}
			c.muHandlers.RLock()
			handlers := append([]EventHandler(nil), c.handlers...)
			c.muHandlers.RUnlock()
			for _, h := range handlers {
				if h != nil {
					h(ev)
				}
			}
		}
	}
	return nil
}

// foldRawResult reproduces `msg.get("result") or {}` in socket_client.py:102:
// every falsy JSON value becomes {}, while truthy values keep their original
// bytes so large integers do not lose precision through float64.
func foldRawResult(raw json.RawMessage) json.RawMessage {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return json.RawMessage("{}")
	}
	dec := json.NewDecoder(bytes.NewReader(trimmed))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		return json.RawMessage("{}")
	}
	truthy := false
	switch x := v.(type) {
	case nil:
	case bool:
		truthy = x
	case json.Number:
		f, err := x.Float64()
		truthy = err != nil || f != 0
	case string:
		truthy = x != ""
	case []any:
		truthy = len(x) > 0
	case map[string]any:
		truthy = len(x) > 0
	default:
		truthy = true
	}
	if !truthy {
		return json.RawMessage("{}")
	}
	return json.RawMessage(append([]byte(nil), trimmed...))
}

func (c *SocketClient) Close() error {
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return nil
	}
	c.closed = true
	nc := c.nc
	c.mu.Unlock()
	c.failPending(ErrConnectionClosed)
	if nc != nil {
		return nc.Close()
	}
	return nil
}
