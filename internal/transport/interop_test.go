package transport

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"kama/internal/protocol"
	"kama/internal/trace"
)

// sourceRepo returns the sibling Python source repo and its venv interpreter.
// Tests skip (with a visible message) when the source checkout is absent.
func sourceRepo(t *testing.T) (root, python string) {
	t.Helper()
	wd, err := os.Getwd() // .../kamago/internal/transport
	if err != nil {
		t.Fatal(err)
	}
	repo := filepath.Clean(filepath.Join(wd, "..", "..", "..")) // .../kama
	source := filepath.Join(repo, "KamaClaude")
	if _, err := os.Stat(filepath.Join(source, "src", "kama_claude")); err != nil {
		t.Skipf("Python source repo not present at %s", source)
	}
	py := filepath.Join(source, ".venv", "Scripts", "python.exe")
	if runtime.GOOS != "windows" {
		py = filepath.Join(source, ".venv", "bin", "python")
	}
	if _, err := os.Stat(py); err != nil {
		t.Skipf("source venv interpreter not present at %s", py)
	}
	return source, py
}

// TestInteropC1PythonClientGoCore drives a real Go SocketServer with the
// unmodified Python socket_client from the source repo.
func TestInteropC1PythonClientGoCore(t *testing.T) {
	if testing.Short() {
		t.Skip("interop")
	}
	source, python := sourceRepo(t)
	addr := freeAddr(t)
	host, port := splitHostPort(t, addr)
	tw := trace.NewWriter(filepath.Join(t.TempDir(), "trace.jsonl"))
	if err := tw.Start(); err != nil {
		t.Fatal(err)
	}
	s := NewServer(host, port, nil, tw)
	s.Register(protocol.MethodPing, func(ctx context.Context, params json.RawMessage) (json.RawMessage, error) {
		result := protocol.PongResult{ServerVersion: "0.0.1", UptimeMS: 1, ReceivedAt: protocol.NowISO()}
		return json.Marshal(result)
	})
	if err := s.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { s.Stop(); tw.Stop() }()

	script := `
import asyncio, sys
from kama_claude.core.transport.socket_client import SocketClient

async def main():
    c = SocketClient("127.0.0.1", int(sys.argv[1]))
    await c.connect()
    loop = asyncio.create_task(c.run_event_loop())
    try:
        r = await asyncio.wait_for(c.send_command("core.ping", {"client": "go-core-interop"}), 5)
        print(r["server_version"], r["uptime_ms"], r["received_at"])
    finally:
        await c.close()
        loop.cancel()

asyncio.run(main())
`
	cmd := exec.Command(python, "-c", script, strings.TrimSpace(portString(addr)))
	cmd.Dir = source
	cmd.Env = append(os.Environ(), "PYTHONPATH="+filepath.Join(source, "src"))
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("python client failed: %v\n%s", err, out)
	}
	fields := strings.Fields(string(out))
	if len(fields) < 3 || fields[0] != "0.0.1" {
		t.Fatalf("unexpected python output: %q", out)
	}
	if !strings.HasSuffix(fields[2], "+00:00") {
		t.Fatalf("received_at missing +00:00: %q", fields[2])
	}
}

func portString(addr string) string {
	_, port, err := splitPort(addr)
	if err != nil {
		return addr
	}
	return port
}

// TestInteropC2GoClientPythonCore drives the source Python daemon with the Go
// SocketClient, proving Go's frame handling (jsonrpc/id/result/event) matches.
func TestInteropC2GoClientPythonCore(t *testing.T) {
	if testing.Short() {
		t.Skip("interop")
	}
	// The source daemon calls asyncio.add_signal_handler unconditionally at
	// app.py:278, which raises NotImplementedError on Windows. This is a
	// source-side limitation; C2 is only runnable on POSIX.
	if runtime.GOOS == "windows" {
		t.Skip("Python core cannot start on Windows (asyncio.add_signal_handler NotImplementedError in source app.py:278)")
	}
	source, python := sourceRepo(t)
	addr := freeAddr(t)

	env := append(os.Environ(),
		"KAMA_PORT="+portString(addr),
		"KAMA_LOG_FILE=",
		"KAMA_LOG_LEVEL=WARNING",
		"KAMA_TRACE_ENABLED=false",
		"ANTHROPIC_API_KEY=interop-dummy",
		"PYTHONPATH="+filepath.Join(source, "src"),
	)
	cmd := exec.Command(python, "-m", "kama_claude.core")
	cmd.Dir = source
	cmd.Env = env
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() {
		_ = cmd.Process.Kill()
		_, _ = cmd.Process.Wait()
	}()

	client := NewClient(addr)
	ctx := context.Background()
	deadline := time.Now().Add(5 * time.Second)
	for {
		if err := client.Connect(ctx); err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("python core did not start within 5s")
		}
		time.Sleep(50 * time.Millisecond)
	}
	defer client.Close()

	loopDone := make(chan error, 1)
	go func() { loopDone <- client.RunEventLoop(ctx) }()

	resp, err := client.SendCommand(ctx, protocol.MethodPing, json.RawMessage(`{"client":"go-client-interop"}`))
	if err != nil {
		t.Fatalf("go client ping failed: %v", err)
	}
	var result map[string]any
	if err := json.Unmarshal(resp, &result); err != nil {
		t.Fatal(err)
	}
	if result["server_version"] != "0.0.1" {
		t.Fatalf("result = %v", result)
	}
	received, _ := result["received_at"].(string)
	if !strings.HasSuffix(received, "+00:00") {
		t.Fatalf("received_at = %q", received)
	}
}

func splitPort(addr string) (string, string, error) {
	parts := strings.Split(addr, ":")
	if len(parts) != 2 {
		return addr, addr, nil
	}
	return parts[0], parts[1], nil
}
