//go:build windows

package cli

import (
	"os/exec"
	"strconv"
	"syscall"
)

const (
	processQueryLimitedInformation = 0x1000
	stillActive                    = 259
)

// Windows has no start_new_session equivalent; the child simply inherits the
// console group. This is a documented platform difference (plan §8.1).
func setDetached(cmd *exec.Cmd) {}

// processAlive probes the PID through the Win32 API. Unlike the previous
// "pid > 0" placeholder, a stale pidfile (process already exited) is now
// detected, so stop can clean it up and print "not running" like the Python CLI.
func processAlive(pid int) bool {
	if pid <= 0 {
		return false
	}
	h, err := syscall.OpenProcess(processQueryLimitedInformation, false, uint32(pid))
	if err != nil {
		return false
	}
	defer syscall.CloseHandle(h)
	var code uint32
	if err := syscall.GetExitCodeProcess(h, &code); err != nil {
		return false
	}
	return code == stillActive
}

func terminateProcess(pid int) error {
	return exec.Command("taskkill", "/PID", strconv.Itoa(pid), "/F").Run()
}
