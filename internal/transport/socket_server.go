package transport

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"kama/internal/protocol"
	"kama/internal/trace"
)

const maxLineBytes = 64 * 1024 * 1024

var ErrAlreadyRunning = errors.New("core already running")

type connCtxKey struct{}

// ConnectionFromContext returns the connection injected by the server,
// mirroring socket_server.get_connection_writer() (source raises LookupError
// when called outside a handler; Go returns ok=false).
func ConnectionFromContext(ctx context.Context) (*Conn, bool) {
	c, ok := ctx.Value(connCtxKey{}).(*Conn)
	return c, ok
}

// SocketServer implements the frozen transport.Server interface.
type SocketServer struct {
	host  string
	port  int
	bcast *Broadcaster
	trace *trace.Writer

	mu       sync.RWMutex
	handlers map[string]Handler
	ln       net.Listener

	connsMu  sync.Mutex
	conns    map[*Conn]struct{}
	acceptWg sync.WaitGroup
	connWg   sync.WaitGroup
	nextID   atomic.Int64
	closed   atomic.Bool
}

func NewServer(host string, port int, bcast *Broadcaster, tw *trace.Writer) *SocketServer {
	return &SocketServer{
		host: host, port: port, bcast: bcast, trace: tw,
		handlers: map[string]Handler{}, conns: map[*Conn]struct{}{},
	}
}

func (s *SocketServer) Register(method string, handler Handler) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.handlers[method] = handler
}

// Start probes host:port first; an open port means another core is running.
func (s *SocketServer) Start() error {
	addr := net.JoinHostPort(s.host, fmt.Sprint(s.port))
	if c, err := net.DialTimeout("tcp", addr, 500*time.Millisecond); err == nil {
		_ = c.Close()
		return fmt.Errorf("%w at %s", ErrAlreadyRunning, addr)
	}
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return err
	}
	s.ln = ln
	s.acceptWg.Add(1)
	go s.acceptLoop()
	return nil
}

func (s *SocketServer) acceptLoop() {
	defer s.acceptWg.Done()
	for {
		nc, err := s.ln.Accept()
		if err != nil {
			if s.closed.Load() || errors.Is(err, net.ErrClosed) {
				return
			}
			continue
		}
		s.nextID.Add(1)
		c := newConn(nc, fmt.Sprintf("conn-%d", s.nextID.Load()))
		s.connsMu.Lock()
		s.conns[c] = struct{}{}
		s.connsMu.Unlock()
		s.serveConn(c)
	}
}

// serveConn tracks the pump plus in-flight handlers in one WaitGroup. The
// read-loop goroutine is NOT a member: it is the one that waits during
// teardown, so including itself would self-deadlock.
func (s *SocketServer) serveConn(c *Conn) {
	var wg sync.WaitGroup
	wg.Add(1) // pump
	go func() {
		defer wg.Done()
		c.pump()
	}()

	s.connWg.Add(1)
	go func() {
		defer s.connWg.Done()
		s.readLoop(c, &wg)
		s.connsMu.Lock()
		delete(s.conns, c)
		s.connsMu.Unlock()
		if s.bcast != nil {
			s.bcast.Unsubscribe(c)
		}
		c.close() // wake pump and unblock writes
		wg.Wait() // pump + in-flight handlers only
	}()
}

// Stop closes listeners/connections and waits up to 2s, mirroring source.
// In-flight handlers are not awaited beyond that window.
func (s *SocketServer) Stop() error {
	if s.closed.Swap(true) {
		return nil
	}
	s.connsMu.Lock()
	conns := make([]*Conn, 0, len(s.conns))
	for c := range s.conns {
		conns = append(conns, c)
	}
	s.connsMu.Unlock()
	for _, c := range conns {
		if s.bcast != nil {
			s.bcast.Unsubscribe(c)
		}
		c.close()
	}
	if s.ln != nil {
		_ = s.ln.Close()
	}
	done := make(chan struct{})
	go func() {
		s.acceptWg.Wait()
		s.connWg.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
	}
	return nil
}

func (s *SocketServer) readLoop(c *Conn, wg *sync.WaitGroup) {
	reader := bufio.NewReader(c.nc)
	for {
		line, tooLong, err := readLineBounded(reader)
		if tooLong {
			msg, _ := json.Marshal(newErrorMsg(nil, protocol.InvalidRequest, "Request too large", nil))
			c.Enqueue(append(msg, '\n'))
			return
		}
		wg.Add(1)
		go func(payload []byte) {
			defer wg.Done()
			s.handleLine(c, payload)
		}(line)
		if err != nil {
			return
		}
	}
}

// readLineBounded reads one '\n'-terminated frame while capping accumulation
// at maxLineBytes, mirroring asyncio's readline(limit=...) LimitOverrunError.
func readLineBounded(r *bufio.Reader) ([]byte, bool, error) {
	var acc []byte
	for {
		chunk, err := r.ReadSlice('\n')
		if len(acc)+len(chunk) > maxLineBytes {
			return nil, true, nil
		}
		acc = append(acc, chunk...)
		if err == nil {
			return acc, false, nil
		}
		if errors.Is(err, bufio.ErrBufferFull) {
			continue
		}
		if errors.Is(err, io.EOF) {
			return acc, false, io.EOF
		}
		return acc, false, err
	}
}

func newErrorMsg(id json.RawMessage, code int, message string, data any) protocol.Error {
	if id == nil {
		id = json.RawMessage("null")
	}
	return protocol.Error{
		JSONRPC: "2.0",
		ID:      id,
		Error: protocol.ErrorObject{
			Code: code, Message: message, Data: marshalData(data),
		},
	}
}

func marshalData(data any) json.RawMessage {
	if data == nil {
		return json.RawMessage("null")
	}
	raw, err := json.Marshal(data)
	if err != nil {
		return json.RawMessage("null")
	}
	return raw
}

func (s *SocketServer) send(c *Conn, msg any, kind string) {
	line, err := json.Marshal(msg)
	if err != nil {
		return
	}
	c.Enqueue(append(line, '\n'))
	if s.trace != nil {
		payload, _ := json.Marshal(msg)
		clientID := c.Remote
		s.trace.Emit(trace.Record{
			Ts: protocol.NowISO(), Direction: trace.CoreToClient, Layer: trace.LayerIPC,
			Kind: kind, ClientID: &clientID, Data: payload,
		})
	}
}

// invokeHandler isolates panics so a buggy handler cannot crash the daemon.
func invokeHandler(handler Handler, ctx context.Context, params json.RawMessage) (result json.RawMessage, err error) {
	defer func() {
		if r := recover(); r != nil {
			result = nil
			err = &protocol.HandlerError{Code: protocol.InternalError, Message: "Internal error"}
		}
	}()
	return handler(ctx, params)
}

func (s *SocketServer) handleLine(c *Conn, line []byte) {
	// Decode into raw fields so params keeps exact bytes (>2^53 integers).
	var envelope map[string]json.RawMessage
	if err := json.Unmarshal(line, &envelope); err != nil {
		s.send(c, newErrorMsg(nil, protocol.ParseError, "Parse error: "+err.Error(), nil), trace.KindError)
		return
	}

	// jsonrpc defaults to "2.0" in pydantic; only a present wrong value errors.
	if raw, ok := envelope["jsonrpc"]; ok {
		var version string
		if err := json.Unmarshal(raw, &version); err != nil || version != "2.0" {
			s.send(c, newErrorMsg(nil, protocol.InvalidRequest, "Invalid Request", "jsonrpc must be '2.0'"), trace.KindError)
			return
		}
	}

	idRaw, ok := envelope["id"]
	if !ok {
		s.send(c, newErrorMsg(nil, protocol.InvalidRequest, "Invalid Request", "id is required"), trace.KindError)
		return
	}
	var idStr string
	if err := json.Unmarshal(idRaw, &idStr); err != nil {
		s.send(c, newErrorMsg(nil, protocol.InvalidRequest, "Invalid Request", "id must be a string"), trace.KindError)
		return
	}
	idJSON, _ := json.Marshal(idStr)

	methodRaw, ok := envelope["method"]
	if !ok {
		s.send(c, newErrorMsg(nil, protocol.InvalidRequest, "Invalid Request", "method is required"), trace.KindError)
		return
	}
	var method string
	if err := json.Unmarshal(methodRaw, &method); err != nil {
		s.send(c, newErrorMsg(nil, protocol.InvalidRequest, "Invalid Request", "method must be a string"), trace.KindError)
		return
	}

	params := json.RawMessage("{}")
	if raw, exists := envelope["params"]; exists {
		trimmed := strings.TrimSpace(string(raw))
		if trimmed == "" || trimmed[0] != '{' {
			// params: dict[str, Any] → envelope ValidationError, id=null.
			s.send(c, newErrorMsg(nil, protocol.InvalidRequest, "Invalid Request", "params must be an object"), trace.KindError)
			return
		}
		params = raw
	}

	if s.trace != nil {
		payload, _ := json.Marshal(map[string]any{"method": method, "id": idStr, "params": json.RawMessage(params)})
		clientID := c.Remote
		s.trace.Emit(trace.Record{
			Ts: protocol.NowISO(), Direction: trace.ClientToCore, Layer: trace.LayerIPC,
			Kind: trace.KindCommand, ClientID: &clientID, Data: payload,
		})
	}

	s.mu.RLock()
	handler, found := s.handlers[method]
	s.mu.RUnlock()
	if !found {
		// Empty method is a valid string in pydantic; echo the request id.
		s.send(c, newErrorMsg(idJSON, protocol.MethodNotFound, "Method not found: "+method, nil), trace.KindError)
		return
	}

	ctx := context.WithValue(context.Background(), connCtxKey{}, c)
	result, err := invokeHandler(handler, ctx, params)
	if err != nil {
		var he *protocol.HandlerError
		var pe *protocol.ParamError
		switch {
		case errors.As(err, &he):
			s.send(c, newErrorMsg(idJSON, he.Code, he.Message, he.Data), trace.KindError)
		case errors.As(err, &pe):
			s.send(c, newErrorMsg(idJSON, protocol.InvalidRequest, "Invalid params", pe.Detail), trace.KindError)
		default:
			s.send(c, newErrorMsg(idJSON, protocol.InternalError, "Internal error", nil), trace.KindError)
		}
		return
	}
	if len(result) == 0 {
		result = json.RawMessage("{}")
	}
	success := protocol.Success{JSONRPC: "2.0", ID: idJSON, Result: result}
	s.send(c, success, trace.KindResponse)
}
