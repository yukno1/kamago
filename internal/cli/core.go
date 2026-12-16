package cli

import (
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"

	"kama/internal/config"
)

func pidFilePath(home string) string {
	return filepath.Join(home, ".kama", "kama-core.pid")
}

func coreReachable(cfg *config.Config) bool {
	conn, err := net.DialTimeout("tcp", addrOf(cfg), time.Second)
	if err != nil {
		return false
	}
	_ = conn.Close()
	return true
}

func cmdCoreStatus(cfg *config.Config, out io.Writer) int {
	if coreReachable(cfg) {
		fmt.Fprintf(out, "running  (%s:%d)\n", cfg.Host, cfg.Port)
	} else {
		fmt.Fprintln(out, "not running")
	}
	return 0
}

func coreBinaryPath() (string, error) {
	exe, err := os.Executable()
	if err != nil {
		return "", err
	}
	name := "kama-core"
	if runtime.GOOS == "windows" {
		name += ".exe"
	}
	return filepath.Join(filepath.Dir(exe), name), nil
}

func cmdCoreStart(cfg *config.Config, out, errOut io.Writer) int {
	if coreReachable(cfg) {
		fmt.Fprintf(out, "already running  (%s:%d)\n", cfg.Host, cfg.Port)
		return 0
	}
	bin, err := coreBinaryPath()
	if err != nil {
		fmt.Fprintf(errOut, "error: %s\n", err)
		return 1
	}
	if _, err := os.Stat(bin); err != nil {
		fmt.Fprintf(errOut, "error: core binary not found: %s\n", bin)
		return 1
	}

	cmd := exec.Command(bin)
	cmd.Stdout = io.Discard
	cmd.Stderr = io.Discard
	setDetached(cmd)
	if err := cmd.Start(); err != nil {
		fmt.Fprintf(errOut, "error: %s\n", err)
		return 1
	}
	home, _ := os.UserHomeDir()
	path := pidFilePath(home)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err == nil {
		_ = os.WriteFile(path, []byte(strconv.Itoa(cmd.Process.Pid)), 0o644)
	}
	fmt.Fprintf(out, "started  pid=%d  (%s:%d)\n", cmd.Process.Pid, cfg.Host, cfg.Port)
	return 0
}

func runningPID(home string) (int, bool) {
	path := pidFilePath(home)
	b, err := os.ReadFile(path)
	if err != nil {
		return 0, false
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(b)))
	if err != nil || pid <= 0 {
		_ = os.Remove(path)
		return 0, false
	}
	if !processAlive(pid) {
		_ = os.Remove(path)
		return 0, false
	}
	return pid, true
}

func cmdCoreStop(cfg *config.Config, out, errOut io.Writer) int {
	home, _ := os.UserHomeDir()
	pid, ok := runningPID(home)
	if !ok {
		fmt.Fprintln(out, "not running")
		return 0
	}
	if err := terminateProcess(pid); err != nil {
		fmt.Fprintf(errOut, "error: %s\n", err)
		return 1
	}
	_ = os.Remove(pidFilePath(home))
	fmt.Fprintf(out, "stopped  pid=%d\n", pid)
	return 0
}
