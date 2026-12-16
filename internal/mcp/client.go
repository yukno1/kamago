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
	go c.releaseOnExit(ctx, cmd)
	if err := c.initialize(); err != nil {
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
	if err := c.initialize(); err != nil {
		_ = c.Close()
		return nil, err
	}
	return c, nil
}

func newClient(r io.Reader, w io.Writer, closer io.Closer, logger *slog.Logger) *Client {
	c := &Client{
		reader: bufio.NewReader(r), writer: w, closer: closer, logger: logger,
		lines: make(chan lineResult, 1), done: make(chan struct{}),
	}
	go c.readLoop()
	return c
}

func (c *Client) readLoop() {
	defer close(c.lines)
	for {
		line, err := c.reader.ReadBytes('\n')
		if err != nil {
			select {
			case c.lines <- lineResult{err: err}:
			case <-c.done:
			}
			return
		}
		if len(line) > streamLimit {
			select {
			case c.lines <- lineResult{err: fmt.Errorf("MCP response too large (>%dMB)", streamLimit/1024/1024)}:
			case <-c.done:
			}
			return
		}
		select {
		case c.lines <- lineResult{line: line}:
		case <-c.done:
			return
		}
	}
}

func (c *Client) releaseOnExit(ctx context.Context, cmd *exec.Cmd) {
	waitDone := make(chan struct{})
	go func() { _ = cmd.Wait(); close(waitDone) }()
	select {
	case <-waitDone:
		c.signalDone()
	case <-ctx.Done():
		_ = c.Close()
		<-waitDone
		c.signalDone()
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

func (c *Client) initialize() error {
	if _, err := c.call("initialize", map[string]any{
		"protocolVersion": "2024-11-05",
		"capabilities":    map[string]any{},
		"clientInfo":      map[string]any{"name": "kama-claude", "version": "0.1"},
	}); err != nil {
		return err
	}
	return c.notify("notifications/initialized", map[string]any{})
}

// ListTools returns the tools advertised by the server (client.py:82-91).
func (c *Client) ListTools() ([]ToolDef, error) {
	result, err := c.call("tools/list", map[string]any{})
	if err != nil {
		return nil, err
	}
	raw, _ := json.Marshal(result["tools"])
	if len(raw) == 0 || string(raw) == "null" {
		return nil, nil
	}
	var items []struct {
		Name        string          `json:"name"`
		Description string          `json:"description"`
		InputSchema json.RawMessage `json:"inputSchema"`
	}
	if err := json.Unmarshal(raw, &items); err != nil {
		return nil, err
	}
	out := make([]ToolDef, 0, len(items))
	for _, it := range items {
		out = append(out, ToolDef{Name: it.Name, Description: it.Description, InputSchema: it.InputSchema})
	}
	return out, nil
}

// CallTool calls a tool and joins all text content blocks with newlines
// (client.py:94-100).
func (c *Client) CallTool(name string, args map[string]any) (string, error) {
	result, err := c.call("tools/call", map[string]any{"name": name, "arguments": args})
	if err != nil {
		return "", err
	}
	raw, _ := json.Marshal(result["content"])
	var items []struct {
		Type string `json:"type"`
		Text any    `json:"text"`
	}
	if len(raw) > 0 && string(raw) != "null" {
		_ = json.Unmarshal(raw, &items)
	}
	parts := make([]string, 0, len(items))
	for _, it := range items {
		if it.Type == "text" {
			if s, ok := it.Text.(string); ok {
				parts = append(parts, s)
			} else {
				parts = append(parts, fmt.Sprint(it.Text))
			}
		}
	}
	return strings.Join(parts, "\n"), nil
}

func (c *Client) call(method string, params map[string]any) (map[string]any, error) {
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
		line, err := c.nextLine()
		if err != nil {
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

func (c *Client) nextLine() ([]byte, error) {
	timer := time.NewTimer(readTimeout)
	defer timer.Stop()
	select {
	case res := <-c.lines:
		if res.err != nil {
			return nil, res.err
		}
		return res.line, nil
	case <-timer.C:
		return nil, fmt.Errorf("MCP server read timeout")
	}
}

// Close terminates the stdio subprocess or closes the TCP connection.
func (c *Client) Close() error {
	var err error
	c.closeOnce.Do(func() {
		c.signalDone()
		if c.proc != nil {
			err = terminateProcess(c.proc)
		} else if c.closer != nil {
			err = c.closer.Close()
		}
	})
	return err
}

func terminateProcess(proc *os.Process) error {
	if proc == nil {
		return nil
	}
	if runtime.GOOS != "windows" {
		_ = proc.Signal(syscall.SIGTERM)
		done := make(chan error, 1)
		go func() { _, e := proc.Wait(); done <- e }()
		select {
		case err := <-done:
			return err
		case <-time.After(5 * time.Second):
		}
	}
	// Windows has no SIGTERM; taskkill /T also terminates descendants.
	if runtime.GOOS == "windows" {
		cmd := exec.Command("taskkill", "/PID", strconv.Itoa(proc.Pid), "/T", "/F")
		_ = cmd.Run()
	}
	return proc.Kill()
}

func min(a, b int) int {
	if a < b {
		return a
	}
	return b
}
