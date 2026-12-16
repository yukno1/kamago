// Package mcp implements core/mcp/{client,server,tool}.py: a JSON-RPC 2.0
// client over stdio or TCP with handshake, frame synchronisation and tool
// wrappers that never throw (migration plan §5.9).
package mcp

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"os"
	"os/exec"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

const streamLimit = 64 * 1024 * 1024
const readTimeout = 30 * time.Second

// ErrUnavailable mirrors McpServerUnavailableError (transport/timeout/bad state).
var ErrUnavailable = errors.New("mcp server unavailable")

// errReadTimeout is deliberately non-sticky: a slow response must not
// permanently disable an otherwise healthy server (client.py retries).
var errReadTimeout = errors.New("MCP server read timeout")

// ToolError mirrors McpToolError (application-level error from the server).
type ToolError struct{ Message string }

func (e *ToolError) Error() string { return e.Message }

// ToolDef mirrors McpToolDef (client.py:21-26).
type ToolDef struct {
	Name        string
	Description string
	InputSchema json.RawMessage
}

type lineResult struct {
	line []byte
	err  error
}

// Client is the Go equivalent of McpClient. A single mutex serialises a full
// request/response pair (client.py:153), matching the source frame discipline.
type Client struct {
	mu        sync.Mutex
	id        int
	reader    *bufio.Reader
	writer    io.Writer
	closer    io.Closer
	proc      *os.Process
	waitDone  chan struct{} // closed by the single cmd.Wait() owner
	readDone  chan struct{} // closed by readLoop before cmd.Wait() is called
	logger    *slog.Logger
	lines     chan lineResult
	done      chan struct{}
	broken    error
	closeOnce sync.Once
	doneOnce  sync.Once
}

func (c *Client) signalDone() { c.doneOnce.Do(func() { close(c.done) }) }

// ConnectStdio starts a subprocess with the merged environment, drains its
// stderr in the background, then performs the MCP initialize handshake.
func ConnectStdio(ctx context.Context, command string, args []string, env map[string]string, logger *slog.Logger) (*Client, error) {
	if command == "" {
		return nil, fmt.Errorf("stdio transport requires 'command'")
	}
	cmd := exec.CommandContext(ctx, command, args...)
	merged := os.Environ()
	for k, v := range env {
		merged = append(merged, k+"="+v)
	}
	cmd.Env = merged
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	stderr, err := cmd.StderrPipe()
	if err != nil {
		return nil, err
	}
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	go drainStderr(stderr, logger)
	c := newClient(stdout, stdin, stdout, logger)
	c.proc = cmd.Process
	c.waitDone = make(chan struct{})
	go c.releaseOnExit(ctx, cmd)
	if err := c.initialize(ctx); err != nil {
		_ = c.Close()
		return nil, err
	}
	return c, nil
}

// ConnectTCP dials host:port then performs the MCP initialize handshake.
func ConnectTCP(ctx context.Context, host string, port int, logger *slog.Logger) (*Client, error) {
	if host == "" {
		host = "localhost"
	}
	addr := fmt.Sprintf("%s:%d", host, port)
	var d net.Dialer
	conn, err := d.DialContext(ctx, "tcp", addr)
	if err != nil {
		return nil, err
	}
	c := newClient(conn, conn, conn, logger)
	if err := c.initialize(ctx); err != nil {
		_ = c.Close()
		return nil, err
	}
	return c, nil
}

func newClient(r io.Reader, w io.Writer, closer io.Closer, logger *slog.Logger) *Client {
	c := &Client{
		reader: bufio.NewReader(r), writer: w, closer: closer, logger: logger,
		lines: make(chan lineResult, 1), done: make(chan struct{}),
		readDone: make(chan struct{}),
	}
	go c.readLoop()
	return c
}

// readLoop never closes c.lines: a closed channel would make nextLine spin on
// zero values forever while call() holds c.mu. Terminal conditions are sent as
// lineResult errors, and done is signalled so waiters exit promptly.
func (c *Client) readLoop() {
	defer close(c.readDone)
	for {
		line, err := c.readLimitedLine()
		if err != nil {
			c.deliver(lineResult{err: err})
			c.signalDone()
			return
		}
		if !c.deliver(lineResult{line: line}) {
			return
		}
	}
}

// deliver returns false when the client is closing; the caller then stops.
func (c *Client) deliver(res lineResult) bool {
	select {
	case c.lines <- res:
		return true
	case <-c.done:
		return false
	}
}

// readLimitedLine enforces streamLimit while reading, so a hostile server
// cannot allocate an unbounded line before the size check (client.py uses
// open_connection(limit=64MB) for the same guarantee).
func (c *Client) readLimitedLine() ([]byte, error) {
	var buf []byte
	for {
		frag, err := c.reader.ReadSlice('\n')
		if len(buf)+len(frag) > streamLimit {
			return nil, fmt.Errorf("MCP response too large (>%dMB)", streamLimit/1024/1024)
		}
		buf = append(buf, frag...)
		if err == nil {
			return buf, nil
		}
		if err != bufio.ErrBufferFull {
			return nil, err
		}
	}
}

// releaseOnExit owns the single cmd.Wait(). It waits for readLoop to finish
// before reaping, so Cmd.Wait never closes stdout under an active reader.
func (c *Client) releaseOnExit(ctx context.Context, cmd *exec.Cmd) {
	go func() {
		<-c.readDone
		_ = cmd.Wait()
		close(c.waitDone)
		c.signalDone()
	}()
	select {
	case <-ctx.Done():
		_ = c.Close()
	case <-c.done:
		// Close() was called elsewhere; the wait goroutine above reaps.
	}
}

func drainStderr(r io.Reader, logger *slog.Logger) {
	scanner := bufio.NewScanner(r)
	for scanner.Scan() {
		if line := strings.TrimSpace(scanner.Text()); line != "" && logger != nil {
			logger.Debug("mcp stderr", "line", line)
		}
	}
}

func (c *Client) initialize(ctx context.Context) error {
	if _, err := c.call(ctx, "initialize", map[string]any{
		"protocolVersion": "2024-11-05",
		"capabilities":    map[string]any{},
		"clientInfo":      map[string]any{"name": "kama-claude", "version": "0.1"},
	}); err != nil {
		return err
	}
	return c.notify("notifications/initialized", map[string]any{})
}

// ListTools returns the tools advertised by the server (client.py:82-91).
func (c *Client) ListTools(ctx context.Context) ([]ToolDef, error) {
	result, err := c.call(ctx, "tools/list", map[string]any{})
	if err != nil {
		return nil, err
	}
	raw, ok := result["tools"].([]any)
	if !ok {
		return nil, fmt.Errorf("mcp tools/list: missing tools array")
	}
	out := make([]ToolDef, 0, len(raw))
	for _, item := range raw {
		m, _ := item.(map[string]any)
		if m == nil {
			continue
		}
		name, _ := m["name"].(string)
		desc, _ := m["description"].(string)
		schema, err := json.Marshal(m["inputSchema"])
		if err != nil {
			return nil, fmt.Errorf("mcp tools/list: schema: %w", err)
		}
		out = append(out, ToolDef{Name: name, Description: desc, InputSchema: schema})
	}
	return out, nil
}

// CallTool calls a tool and joins all text content blocks with newlines
// (client.py:94-100).
func (c *Client) CallTool(ctx context.Context, name string, args map[string]any) (string, error) {
	result, err := c.call(ctx, "tools/call", map[string]any{"name": name, "arguments": args})
	if err != nil {
		return "", err
	}
	raw, ok := result["content"].([]any)
	if !ok {
		return "", fmt.Errorf("mcp tools/call: missing content array")
	}
	parts := make([]string, 0, len(raw))
	for _, item := range raw {
		m, _ := item.(map[string]any)
		if m == nil || m["type"] != "text" {
			continue
		}
		switch v := m["text"].(type) {
		case string:
			parts = append(parts, v)
		case nil:
		default:
			parts = append(parts, fmt.Sprint(v))
		}
	}
	return strings.Join(parts, "\n"), nil
}

func (c *Client) call(ctx context.Context, method string, params map[string]any) (map[string]any, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.broken != nil {
		return nil, c.broken
	}
	c.id++
	id := strconv.Itoa(c.id)
	req := map[string]any{
		"jsonrpc": "2.0", "id": c.id, "method": method, "params": params,
	}
	if err := c.writeLine(req); err != nil {
		c.broken = fmt.Errorf("%w: %v", ErrUnavailable, err)
		return nil, c.broken
	}
	for {
		line, err := c.nextLine(ctx)
		if err != nil {
			// Cancellation and a single slow response are not transport
			// failures; keep the connection usable (client.py parity).
			if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) || errors.Is(err, errReadTimeout) {
				return nil, err
			}
			c.broken = fmt.Errorf("%w: %v", ErrUnavailable, err)
			return nil, c.broken
		}
		var msg map[string]any
		if err := json.Unmarshal(line, &msg); err != nil {
			if c.logger != nil {
				c.logger.Debug("mcp: ignoring non-JSON line", "line", string(line[:min(len(line), 200)]))
			}
			continue
		}
		msgID, present := msg["id"]
		if !present || msgID == nil {
			continue // server notification
		}
		if fmt.Sprint(msgID) != id { // str(id) parity, including string ids
			continue
		}
		if errObj, ok := msg["error"].(map[string]any); ok {
			message := fmt.Sprint(errObj["message"])
			if message == "<nil>" {
				message = fmt.Sprint(errObj)
			}
			return nil, &ToolError{Message: fmt.Sprintf("%s (code=%v)", message, errObj["code"])}
		}
		result, _ := msg["result"].(map[string]any)
		if result == nil {
			result = map[string]any{}
		}
		return result, nil
	}
}

func (c *Client) notify(method string, params map[string]any) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.writeLine(map[string]any{"jsonrpc": "2.0", "method": method, "params": params})
}

func (c *Client) writeLine(v any) error {
	if c.writer == nil {
		return fmt.Errorf("writer unavailable")
	}
	raw, err := json.Marshal(v)
	if err != nil {
		return err
	}
	_, err = c.writer.Write(append(raw, '\n'))
	return err
}

func (c *Client) nextLine(ctx context.Context) ([]byte, error) {
	timer := time.NewTimer(readTimeout)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-c.done:
		return nil, fmt.Errorf("%w: connection closed", ErrUnavailable)
	case res := <-c.lines:
		if res.err != nil {
			return nil, res.err
		}
		return res.line, nil
	case <-timer.C:
		return nil, errReadTimeout
	}
}

// Close terminates the stdio subprocess or closes the TCP connection.
func (c *Client) Close() error {
	var err error
	c.closeOnce.Do(func() {
		c.signalDone()
		if c.proc != nil {
			err = c.terminateProcess()
		} else if c.closer != nil {
			err = c.closer.Close()
		}
	})
	return err
}

// terminateProcess asks the child to stop and waits for the sole cmd.Wait()
// owner in releaseOnExit. It never calls Wait itself (no double reap).
func (c *Client) terminateProcess() error {
	if c.proc == nil {
		return nil
	}
	if runtime.GOOS != "windows" {
		_ = c.proc.Signal(syscall.SIGTERM)
		select {
		case <-c.waitDone:
			return nil
		case <-time.After(2 * time.Second):
		}
	} else {
		// Windows has no SIGTERM; taskkill /T also terminates descendants.
		cmd := exec.Command("taskkill", "/PID", strconv.Itoa(c.proc.Pid), "/T", "/F")
		_ = cmd.Run()
	}
	if err := c.proc.Kill(); err != nil && !errors.Is(err, os.ErrProcessDone) {
		return err
	}
	return nil
}

func min(a, b int) int {
	if a < b {
		return a
	}
	return b
}
