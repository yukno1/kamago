package transport

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"kama/internal/protocol"
	"kama/internal/trace"
)

func freeAddr(t *testing.T) string {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := l.Addr().String()
	_ = l.Close()
	return addr
}

func splitHostPort(t *testing.T, addr string) (string, int) {
	t.Helper()
	host, portStr, err := net.SplitHostPort(addr)
	if err != nil {
		t.Fatal(err)
	}
	var port int
	if _, err := fmt.Sscanf(portStr, "%d", &port); err != nil {
		t.Fatal(err)
	}
	return host, port
}

func startTestServer(t *testing.T, register func(*SocketServer)) (*SocketServer, string) {
	t.Helper()
	addr := freeAddr(t)
	host, port := splitHostPort(t, addr)
	tw := trace.NewWriter(filepath.Join(t.TempDir(), "trace.jsonl"))
	if err := tw.Start(); err != nil {
		t.Fatal(err)
	}
	s := NewServer(host, port, NewBroadcaster(tw), tw)
	if register != nil {
		register(s)
	}
	if err := s.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Stop(); tw.Stop() })
	return s, addr
}

func rawRequest(t *testing.T, addr, method string, params any) map[string]any {
	t.Helper()
	conn, err := net.Dial("tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	req := map[string]any{"jsonrpc": "2.0", "id": "req-1", "method": method}
	if params != nil {
		req["params"] = params
	}
	line, _ := json.Marshal(req)
	if _, err := conn.Write(append(line, '\n')); err != nil {
		t.Fatal(err)
	}
	_ = conn.SetReadDeadline(time.Now().Add(3 * time.Second))
	respLine, err := bufio.NewReader(conn).ReadBytes('\n')
	if err != nil {
		t.Fatal(err)
	}
	var resp map[string]any
	if err := json.Unmarshal(respLine, &resp); err != nil {
		t.Fatal(err)
	}
	return resp
}

func TestTopicMatch(t *testing.T) {
	cases := []struct {
		pattern, topic string
		want           bool
	}{
		{"run.*", "run.started", true},
		{"run.*", "step.started", false},
		{"step.*", "step.finished", true},
		{"*", "anything.with.dots", true},
		{"run.?tarted", "run.started", true},
		{"run.[st]tarted", "run.started", true},
		{"run.[!s]tarted", "run.started", false},
		{"run.[!s]tarted", "run.finished", false},
		{"tool.call_*", "tool.call_started", true},
		{"session.*", "session.created", true},
		{"exact", "exact", true},
		{"exact", "Exact", false}, // POSIX; Windows overrides in dedicated test
	}
	for _, tc := range cases {
		if runtimeWindows() {
			// Windows fnmatch is case-insensitive; flip the one case-sensitive row.
			if tc.pattern == "exact" && tc.topic == "Exact" {
				tc.want = true
			}
		}
		if got := topicMatch(tc.pattern, tc.topic); got != tc.want {
			t.Errorf("topicMatch(%q,%q)=%v want %v", tc.pattern, tc.topic, got, tc.want)
		}
	}
}

func runtimeWindows() bool {
	return strings.EqualFold(os.Getenv("OS"), "Windows_NT") || runtime.GOOS == "windows"
}

func TestServerErrorLayering(t *testing.T) {
	_, addr := startTestServer(t, func(s *SocketServer) {
		s.Register(protocol.MethodPing, func(ctx context.Context, params json.RawMessage) (json.RawMessage, error) {
			return json.RawMessage(`{"pong":true}`), nil
		})
	})

	t.Run("bad json", func(t *testing.T) {
		resp := rawLine(t, addr, "not json\n")
		assertError(t, resp, protocol.ParseError)
		if !strings.HasPrefix(strValue(resp["error"], "message"), "Parse error: ") {
			t.Fatalf("message = %v", resp["error"])
		}
	})
	t.Run("bad envelope", func(t *testing.T) {
		resp := rawLine(t, addr, `{"jsonrpc":"2.0","id":123,"method":"core.ping"}`+"\n")
		assertError(t, resp, protocol.InvalidRequest)
		if resp["id"] != nil {
			t.Fatalf("id = %v, want null", resp["id"])
		}
	})
	t.Run("unknown method", func(t *testing.T) {
		resp := rawRequest(t, addr, "no.such.method", nil)
		assertError(t, resp, protocol.MethodNotFound)
		if resp["id"] != "req-1" {
			t.Fatalf("id = %v", resp["id"])
		}
	})
	t.Run("success shape", func(t *testing.T) {
		resp := rawRequest(t, addr, protocol.MethodPing, map[string]any{"client": "x"})
		if resp["jsonrpc"] != "2.0" || resp["id"] != "req-1" {
			t.Fatalf("envelope = %v", resp)
		}
		if _, ok := resp["result"]; !ok {
			t.Fatalf("no result: %v", resp)
		}
	})
	t.Run("param error", func(t *testing.T) {
		_, addr2 := startTestServer(t, func(s *SocketServer) {
			s.Register("x.bad", func(ctx context.Context, params json.RawMessage) (json.RawMessage, error) {
				return nil, &protocol.ParamError{Detail: "bad goal"}
			})
		})
		resp := rawRequest(t, addr2, "x.bad", nil)
		assertError(t, resp, protocol.InvalidRequest)
		errObj := resp["error"].(map[string]any)
		if errObj["message"] != "Invalid params" {
			t.Fatalf("message = %v", errObj["message"])
		}
	})
	t.Run("handler error data", func(t *testing.T) {
		_, addr2 := startTestServer(t, func(s *SocketServer) {
			s.Register("x.handler", func(ctx context.Context, params json.RawMessage) (json.RawMessage, error) {
				return nil, &protocol.HandlerError{Code: -32010, Message: "gone", Data: json.RawMessage(`{"k":1}`)}
			})
		})
		resp := rawRequest(t, addr2, "x.handler", nil)
		assertError(t, resp, -32010)
		errObj := resp["error"].(map[string]any)
		if _, ok := errObj["data"].(map[string]any); !ok {
			t.Fatalf("data = %v", errObj["data"])
		}
	})
	t.Run("internal error", func(t *testing.T) {
		_, addr2 := startTestServer(t, func(s *SocketServer) {
			s.Register("x.panic", func(ctx context.Context, params json.RawMessage) (json.RawMessage, error) {
				return nil, fmt.Errorf("secret detail")
			})
		})
		resp := rawRequest(t, addr2, "x.panic", nil)
		assertError(t, resp, protocol.InternalError)
		errObj := resp["error"].(map[string]any)
		if errObj["message"] != "Internal error" || strings.Contains(fmt.Sprint(errObj), "secret") {
			t.Fatalf("leaked detail: %v", errObj)
		}
	})
	t.Run("handler panic", func(t *testing.T) {
		_, addr2 := startTestServer(t, func(s *SocketServer) {
			s.Register("x.boom", func(ctx context.Context, params json.RawMessage) (json.RawMessage, error) {
				panic("boom")
			})
		})
		resp := rawRequest(t, addr2, "x.boom", nil)
		assertError(t, resp, protocol.InternalError)
		errObj := resp["error"].(map[string]any)
		if errObj["message"] != "Internal error" {
			t.Fatalf("message = %v", errObj["message"])
		}
	})
}

func rawLine(t *testing.T, addr, line string) map[string]any {
	t.Helper()
	conn, err := net.Dial("tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	_, _ = conn.Write([]byte(line))
	_ = conn.SetReadDeadline(time.Now().Add(3 * time.Second))
	respLine, err := bufio.NewReader(conn).ReadBytes('\n')
	if err != nil {
		t.Fatal(err)
	}
	var resp map[string]any
	if err := json.Unmarshal(respLine, &resp); err != nil {
		t.Fatal(err)
	}
	return resp
}

func assertError(t *testing.T, resp map[string]any, code int) {
	t.Helper()
	errObj, ok := resp["error"].(map[string]any)
	if !ok {
		t.Fatalf("no error object: %v", resp)
	}
	if int(errObj["code"].(float64)) != code {
		t.Fatalf("code=%v want %d", errObj["code"], code)
	}
	if _, ok := errObj["data"]; !ok {
		t.Fatalf("error.data missing: %v", errObj)
	}
}

func strValue(v any, key string) string {
	m, ok := v.(map[string]any)
	if !ok {
		return ""
	}
	s, _ := m[key].(string)
	return s
}

func TestConnectionFromContext(t *testing.T) {
	if _, ok := ConnectionFromContext(context.Background()); ok {
		t.Fatal("unexpected connection outside handler")
	}
	var seen *Conn
	_, addr := startTestServer(t, func(s *SocketServer) {
		s.Register("ctx.test", func(ctx context.Context, params json.RawMessage) (json.RawMessage, error) {
			c, ok := ConnectionFromContext(ctx)
			if !ok {
				return nil, fmt.Errorf("no connection")
			}
			seen = c
			return json.RawMessage(`{"ok":true}`), nil
		})
	})
	resp := rawRequest(t, addr, "ctx.test", nil)
	if _, ok := resp["result"]; !ok {
		t.Fatalf("handler failed: %v", resp)
	}
	if seen == nil || seen.Remote == "" {
		t.Fatalf("connection not captured: %+v", seen)
	}
}

func TestFoldRawResult(t *testing.T) {
	cases := []struct {
		in   string
		want string
	}{
		{"null", "{}"},
		{"false", "{}"},
		{"0", "{}"},
		{"0.0", "{}"},
		{`""`, "{}"},
		{"[]", "{}"},
		{"{}", "{}"},
		{"  null  ", "{}"},
		{"true", "true"},
		{"1", "1"},
		{"9007199254740993", "9007199254740993"},
		{`"x"`, `"x"`},
		{"[1]", "[1]"},
		{`{"a":1}`, `{"a":1}`},
		{`  {"a":9007199254740993}  `, `{"a":9007199254740993}`},
	}
	for _, tc := range cases {
		if got := string(foldRawResult(json.RawMessage(tc.in))); got != tc.want {
			t.Errorf("foldRawResult(%s)=%s want %s", tc.in, got, tc.want)
		}
	}
}

func newPendingClient() (*SocketClient, *pending) {
	c := NewClient("127.0.0.1:0")
	p := &pending{ch: make(chan pendingResult, 1)}
	c.pending["req-1"] = p
	return c, p
}

func TestSocketClientDispatch(t *testing.T) {
	t.Run("ipc error defaults", func(t *testing.T) {
		c, p := newPendingClient()
		if err := c.dispatch([]byte(`{"jsonrpc":"2.0","id":"req-1","error":{}}`)); err != nil {
			t.Fatal(err)
		}
		res := <-p.ch
		ipc, ok := res.err.(*IpcError)
		if !ok || ipc.Code != -1 || ipc.Message != "unknown" {
			t.Fatalf("error = %#v", res.err)
		}
	})
	t.Run("empty message stays empty", func(t *testing.T) {
		c, p := newPendingClient()
		line := `{"jsonrpc":"2.0","id":"req-1","error":{"code":-32010,"message":""}}`
		if err := c.dispatch([]byte(line)); err != nil {
			t.Fatal(err)
		}
		res := <-p.ch
		ipc, ok := res.err.(*IpcError)
		if !ok || ipc.Code != -32010 || ipc.Message != "" {
			t.Fatalf("error = %#v", res.err)
		}
	})
	t.Run("non-object error", func(t *testing.T) {
		c, p := newPendingClient()
		if err := c.dispatch([]byte(`{"jsonrpc":"2.0","id":"req-1","error":"boom"}`)); err == nil {
			t.Fatal("want dispatch error for non-object error")
		}
		select {
		case res := <-p.ch:
			t.Fatalf("pending resolved despite dispatch error: %+v", res)
		default:
		}
	})
	t.Run("null error is bad frame", func(t *testing.T) {
		c, p := newPendingClient()
		if err := c.dispatch([]byte(`{"jsonrpc":"2.0","id":"req-1","error":null}`)); err == nil {
			t.Fatal("want dispatch error for null error (source err.get() raises on None)")
		}
		select {
		case res := <-p.ch:
			t.Fatalf("pending resolved despite dispatch error: %+v", res)
		default:
		}
	})
	t.Run("large integer result preserved", func(t *testing.T) {
		c, p := newPendingClient()
		line := `{"jsonrpc":"2.0","id":"req-1","result":{"n":9007199254740993}}`
		if err := c.dispatch([]byte(line)); err != nil {
			t.Fatal(err)
		}
		res := <-p.ch
		if string(res.result) != `{"n":9007199254740993}` {
			t.Fatalf("result = %s", res.result)
		}
	})
	t.Run("falsy result folded", func(t *testing.T) {
		c, p := newPendingClient()
		if err := c.dispatch([]byte(`{"jsonrpc":"2.0","id":"req-1","result":0}`)); err != nil {
			t.Fatal(err)
		}
		res := <-p.ch
		if string(res.result) != "{}" {
			t.Fatalf("result = %s", res.result)
		}
	})
	t.Run("event routed to handler via DecodeRawEvent", func(t *testing.T) {
		c, _ := newPendingClient()
		var got protocol.Event
		c.OnEvent(func(ev protocol.Event) { got = ev })
		line := `{"kind":"event","event":{"type":"run.started","run_id":"run-1","goal":"g","ts":"t"}}`
		if err := c.dispatch([]byte(line)); err != nil {
			t.Fatal(err)
		}
		if got == nil || got.EventType() != "run.started" || got.RunID() != "run-1" {
			t.Fatalf("event = %#v", got)
		}
		// Known limitation: DecodeRawEvent decodes numbers via map[string]any
		// (float64), so unlike RPC result bytes, event numeric precision is not
		// preserved. This subtest only checks routing and string fields.
	})
}

func TestSocketClientRunEventLoopLifecycle(t *testing.T) {
	t.Run("requires connect", func(t *testing.T) {
		c := NewClient("127.0.0.1:0")
		err := c.RunEventLoop(context.Background())
		if err == nil || !strings.Contains(err.Error(), "not connected") {
			t.Fatalf("error = %v, want not-connected guard", err)
		}
	})
	t.Run("EOF resolves pending", func(t *testing.T) {
		clientConn, serverConn := net.Pipe()
		defer serverConn.Close()
		c := NewClient("unused")
		c.nc = clientConn
		_, p := newPendingClient()
		c.pending["req-1"] = p
		done := make(chan error, 1)
		go func() { done <- c.RunEventLoop(context.Background()) }()
		_ = serverConn.Close()
		select {
		case err := <-done:
			if err != nil {
				t.Fatalf("loop error = %v", err)
			}
		case <-time.After(time.Second):
			t.Fatal("event loop did not exit on EOF")
		}
		select {
		case res := <-p.ch:
			if !errors.Is(res.err, ErrConnectionClosed) {
				t.Fatalf("pending error = %v, want ErrConnectionClosed", res.err)
			}
		default:
			t.Fatal("pending was not resolved on EOF")
		}
	})
	t.Run("ctx cancel resolves pending", func(t *testing.T) {
		clientConn, serverConn := net.Pipe()
		defer serverConn.Close()
		c := NewClient("unused")
		c.nc = clientConn
		_, p := newPendingClient()
		c.pending["req-1"] = p
		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan error, 1)
		go func() { done <- c.RunEventLoop(ctx) }()
		cancel()
		select {
		case err := <-done:
			if !errors.Is(err, context.Canceled) {
				t.Fatalf("loop error = %v, want context.Canceled", err)
			}
		case <-time.After(time.Second):
			t.Fatal("event loop did not exit on ctx cancel")
		}
		select {
		case res := <-p.ch:
			if !errors.Is(res.err, context.Canceled) {
				t.Fatalf("pending error = %v, want context.Canceled", res.err)
			}
		default:
			t.Fatal("pending was not resolved on ctx cancel")
		}
	})
}

type fakeConn struct{ lines []string }

func newFakeConn() *fakeConn { return &fakeConn{} }
func (f *fakeConn) Enqueue(line []byte) bool {
	f.lines = append(f.lines, string(line))
	return true
}

func TestReplayDoubleLocation(t *testing.T) {
	root := t.TempDir()
	home := filepath.Join(root, "home")
	work := filepath.Join(root, "work")

	// home session location
	sessDir := filepath.Join(home, ".kama", "sessions", "sess-1", "runs", "run-1")
	if err := os.MkdirAll(sessDir, 0o755); err != nil {
		t.Fatal(err)
	}
	lines := []string{
		`{"type":"run.started","run_id":"run-1","goal":"g","ts":"t"}`,
		`bad json`,
		`{"type":"step.started","run_id":"run-1","step":1,"ts":"t"}`,
		`{"type":"llm.token","run_id":"run-1","token":"x","ts":"t"}`,
	}
	if err := os.WriteFile(filepath.Join(sessDir, "events.jsonl"), []byte(strings.Join(lines, "\n")+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	fc := newFakeConn()
	c := &Conn{sink: fc.Enqueue}
	n := ReplayEvents(c, "run-1", []string{"run.*", "step.*"}, home, work)
	if n != 2 || len(fc.lines) != 2 {
		t.Fatalf("replayed %d, lines %d: %v", n, len(fc.lines), fc.lines)
	}
	if !strings.Contains(fc.lines[0], "run.started") || !strings.Contains(fc.lines[1], "step.started") {
		t.Fatalf("wrong replay lines: %v", fc.lines)
	}

	// cwd location takes precedence
	runDir := filepath.Join(work, "runs", "run-2")
	if err := os.MkdirAll(runDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(runDir, "events.jsonl"), []byte(`{"type":"run.finished","run_id":"run-2","steps":1,"ts":"t"}`+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	fc2 := newFakeConn()
	c2 := &Conn{sink: fc2.Enqueue}
	if n := ReplayEvents(c2, "run-2", []string{"*"}, home, work); n != 1 {
		t.Fatalf("cwd replay = %d, want 1", n)
	}
}

func TestBroadcasterScopeAndUnsubscribe(t *testing.T) {
	b := NewBroadcaster(nil)
	c1, c2 := newFakeConn(), newFakeConn()
	// use Conn with injected Enqueue
	conn1 := &Conn{ID: "c1", sink: c1.Enqueue, Remote: "c1"}
	conn2 := &Conn{ID: "c2", sink: c2.Enqueue, Remote: "c2"}
	sub1 := b.Subscribe(conn1, []string{"run.*"}, "run:r1")
	_ = b.Subscribe(conn2, []string{"*"}, "global")
	if !strings.HasPrefix(sub1, "sub-") || len(sub1) != 12 {
		t.Fatalf("sub id = %q", sub1)
	}
	b.Handle(protocol.RunStartedEvent{Type: "run.started", Run: "r1", Goal: "g", Ts: "t"})
	if len(c1.lines) != 1 || len(c2.lines) != 1 {
		t.Fatalf("delivery c1=%d c2=%d", len(c1.lines), len(c2.lines))
	}
	b.Handle(protocol.RunStartedEvent{Type: "run.started", Run: "r2", Goal: "g", Ts: "t"})
	if len(c1.lines) != 1 || len(c2.lines) != 2 {
		t.Fatalf("scope filter c1=%d c2=%d", len(c1.lines), len(c2.lines))
	}
	b.Unsubscribe(conn1)
	b.Handle(protocol.RunStartedEvent{Type: "run.started", Run: "r1", Goal: "g", Ts: "t"})
	if len(c1.lines) != 1 {
		t.Fatalf("unsubscribe failed: %d", len(c1.lines))
	}
}

func TestDuplicateProbe(t *testing.T) {
	addr := freeAddr(t)
	host, port := splitHostPort(t, addr)
	s1 := NewServer(host, port, nil, nil)
	if err := s1.Start(); err != nil {
		t.Fatal(err)
	}
	defer s1.Stop()
	s2 := NewServer(host, port, nil, nil)
	err := s2.Start()
	if err == nil {
		t.Fatal("second server should fail")
	}
	if !strings.Contains(err.Error(), "core already running at") {
		t.Fatalf("error = %v", err)
	}
}
