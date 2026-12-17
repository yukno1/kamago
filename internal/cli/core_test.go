package cli

import (
	"bytes"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"kama/internal/config"
)

func TestPidFilePathAndRunningPID(t *testing.T) {
	home := t.TempDir()
	path := pidFilePath(home)
	want := filepath.Join(home, ".kama", "kama-core.pid")
	if path != want {
		t.Fatalf("path = %q, want %q", path, want)
	}
	if _, ok := runningPID(home); ok {
		t.Fatal("empty pidfile reported running")
	}

	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("garbage"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, ok := runningPID(home); ok {
		t.Fatal("garbage pidfile reported running")
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatal("invalid pidfile was not removed")
	}

	pid := os.Getpid()
	if err := os.WriteFile(path, []byte(strconv.Itoa(pid)), 0o644); err != nil {
		t.Fatal(err)
	}
	got, ok := runningPID(home)
	if !ok || got != pid {
		t.Fatalf("runningPID = %d, %v; want %d, true", got, ok, pid)
	}
}

// spawnDeadPID starts a short-lived helper process, waits for it to exit, and
// returns its now-dead PID. Re-execing the test binary keeps this portable
// across Windows and Unix without depending on an external command.
func spawnDeadPID(t *testing.T) int {
	t.Helper()
	cmd := exec.Command(os.Args[0], "-test.run=^TestHelperProcessExit$")
	cmd.Env = append(os.Environ(), "KAMA_CLI_HELPER_EXIT=1")
	if err := cmd.Run(); err != nil {
		t.Fatal(err)
	}
	return cmd.ProcessState.Pid()
}

func TestHelperProcessExit(t *testing.T) {
	if os.Getenv("KAMA_CLI_HELPER_EXIT") != "1" {
		return
	}
	os.Exit(0)
}

// A stale pidfile pointing at a PID that no longer exists must be reported as
// not running and removed. This is the regression for the Windows
// processAlive(pid) = pid > 0 placeholder, which never self-healed.
func TestRunningPIDStalePidfile(t *testing.T) {
	deadPID := spawnDeadPID(t)
	home := t.TempDir()
	path := pidFilePath(home)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(strconv.Itoa(deadPID)), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, ok := runningPID(home); ok {
		t.Fatalf("stale pidfile (%d) reported running", deadPID)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatal("stale pidfile was not removed")
	}
}

func TestCoreStatus(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	host, portStr, _ := net.SplitHostPort(ln.Addr().String())
	var port int
	fmt.Sscanf(portStr, "%d", &port)
	cfg := &config.Config{Host: host, Port: port}

	var out bytes.Buffer
	if code := cmdCoreStatus(cfg, &out); code != 0 {
		t.Fatalf("exit = %d", code)
	}
	if got := out.String(); got != fmt.Sprintf("running  (%s:%d)\n", host, port) {
		t.Fatalf("stdout = %q", got)
	}

	_ = ln.Close()
	out.Reset()
	_ = cmdCoreStatus(cfg, &out)
	if strings.TrimSpace(out.String()) != "not running" {
		t.Fatalf("stdout = %q", out.String())
	}
}
