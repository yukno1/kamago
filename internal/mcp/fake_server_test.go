package mcp

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"strings"
	"testing"

	"kama/internal/config"
)

// fakeServer speaks just enough MCP JSON-RPC for the tests. It records the
// initialize frame, emits a bad line + notification before every response,
// and returns configurable tool definitions/errors.
type fakeServer struct {
	init      map[string]any
	toolError bool
}

func (s *fakeServer) serve(r io.Reader, w io.Writer) {
	scanner := bufio.NewScanner(r)
	writer := bufio.NewWriter(w)
	defer writer.Flush()
	for scanner.Scan() {
		var req map[string]any
		if err := json.Unmarshal(scanner.Bytes(), &req); err != nil {
			continue
		}
		method, _ := req["method"].(string)
		id, hasID := req["id"]
		if !hasID {
			continue // notification
		}
		if method == "initialize" {
			s.init = req
		}
		// send a bad line and a server notification before the response
		_, _ = writer.WriteString("not json\n")
		_, _ = writer.WriteString(`{"jsonrpc":"2.0","method":"notifications/progress"}` + "\n")
		var result map[string]any
		switch method {
		case "initialize":
			result = map[string]any{"protocolVersion": "2024-11-05", "capabilities": map[string]any{}}
		case "tools/list":
			result = map[string]any{"tools": []map[string]any{
				{"name": "echo", "description": "echo tool", "inputSchema": map[string]any{"type": "object"}},
			}}
		case "tools/call":
			if s.toolError {
				resp := map[string]any{"jsonrpc": "2.0", "id": id, "error": map[string]any{"code": -32000, "message": "boom"}}
				raw, _ := json.Marshal(resp)
				_, _ = writer.WriteString(string(raw) + "\n")
				_ = writer.Flush()
				continue
			}
			text := ""
			if params, ok := req["params"].(map[string]any); ok {
				if args, ok := params["arguments"].(map[string]any); ok {
					text = fmt.Sprint(args["value"])
				}
			}
			result = map[string]any{"content": []map[string]any{
				{"type": "text", "text": "first"},
				{"type": "image", "data": "ignored"},
				{"type": "text", "text": text},
			}}
		default:
			result = map[string]any{}
		}
		// use string id to exercise str(id) matching
		resp := map[string]any{"jsonrpc": "2.0", "id": fmt.Sprint(id), "result": result}
		raw, _ := json.Marshal(resp)
		_, _ = writer.WriteString(string(raw) + "\n")
		_ = writer.Flush()
	}
}

func startFakeTCP(t *testing.T, s *fakeServer) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go func() {
				defer conn.Close()
				s.serve(conn, conn)
			}()
		}
	}()
	return ln.Addr().String()
}

func TestClientTCPHandshakeListCall(t *testing.T) {
	fake := &fakeServer{}
	addr := startFakeTCP(t, fake)
	host, portStr, _ := net.SplitHostPort(addr)
	var port int
	fmt.Sscan(portStr, &port)
	c, err := ConnectTCP(context.Background(), host, port, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()

	initParams, _ := fake.init["params"].(map[string]any)
	if initParams["protocolVersion"] != "2024-11-05" {
		t.Fatalf("init frame = %+v", fake.init)
	}
	clientInfo, _ := initParams["clientInfo"].(map[string]any)
	if clientInfo["name"] != "kama-claude" || clientInfo["version"] != "0.1" {
		t.Fatalf("clientInfo = %+v", clientInfo)
	}
	defs, err := c.ListTools()
	if err != nil || len(defs) != 1 || defs[0].Name != "echo" {
		t.Fatalf("tools = %+v err=%v", defs, err)
	}
	text, err := c.CallTool("echo", map[string]any{"value": "hello"})
	if err != nil {
		t.Fatal(err)
	}
	if text != "first\nhello" {
		t.Fatalf("call text = %q", text)
	}
}

func TestClientToolErrorAndUnavailable(t *testing.T) {
	fake := &fakeServer{toolError: true}
	addr := startFakeTCP(t, fake)
	host, portStr, _ := net.SplitHostPort(addr)
	var port int
	fmt.Sscan(portStr, &port)
	c, err := ConnectTCP(context.Background(), host, port, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	_, err = c.CallTool("echo", map[string]any{})
	var toolErr *ToolError
	if !errors.As(err, &toolErr) || !strings.Contains(err.Error(), "boom (code=-32000)") {
		t.Fatalf("tool error = %v", err)
	}

	tool := NewTool(c, "srv", ToolDef{Name: "echo"})
	res, invokeErr := tool.Invoke(context.Background(), map[string]any{})
	if invokeErr != nil || !res.IsError || !strings.Contains(res.Content, "mcp tool 'srv__echo' error:") {
		t.Fatalf("tool invoke = %+v err=%v", res, invokeErr)
	}
	if tool.Name() != "srv__echo" || tool.Description() != "MCP tool from srv" {
		t.Fatalf("wrapper = %s / %s", tool.Name(), tool.Description())
	}
}

func TestManagerStartAllSkipsFailures(t *testing.T) {
	fake := &fakeServer{}
	addr := startFakeTCP(t, fake)
	host, portStr, _ := net.SplitHostPort(addr)
	var port int
	fmt.Sscan(portStr, &port)
	m := NewManager()
	m.StartAll(context.Background(), []config.McpServerConfig{
		{Name: "bad", Transport: "tcp", Host: "127.0.0.1", Port: 1},
		{Name: "bad-transport", Transport: "bogus"},
		{Name: "good", Transport: "tcp", Host: host, Port: port},
	}, nil)
	defer m.StopAll()
	all := m.Tools()
	if len(all) != 1 || all[0].Name() != "good__echo" {
		t.Fatalf("tools = %v", all)
	}
}

// TestHelperProcess is a self-spawning fake stdio MCP server.
func TestHelperProcess(t *testing.T) {
	if os.Getenv("KAMA_MCP_HELPER") != "1" {
		return
	}
	s := &fakeServer{}
	s.serve(os.Stdin, os.Stdout)
	os.Exit(0)
}

func TestClientStdioHandshake(t *testing.T) {
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	c, err := ConnectStdio(context.Background(), exe, []string{"-test.run=TestHelperProcess", "--"},
		map[string]string{"KAMA_MCP_HELPER": "1"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	defs, err := c.ListTools()
	if err != nil || len(defs) != 1 {
		t.Fatalf("stdio tools = %+v err=%v", defs, err)
	}
}
