package cli

import (
	"bytes"
	"fmt"
	"net"
	"os"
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
