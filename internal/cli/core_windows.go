//go:build windows

package cli

import (
	"os/exec"
	"strconv"
)

// Windows has no start_new_session equivalent; the child simply inherits the
// console group. This is a documented platform difference (plan D/§8.1).
func setDetached(cmd *exec.Cmd) {}

// Windows has no kill(pid, 0) probe. A well-formed pidfile is treated as alive;
// terminateProcess reports whether the process actually existed.
func processAlive(pid int) bool { return pid > 0 }

func terminateProcess(pid int) error {
	return exec.Command("taskkill", "/PID", strconv.Itoa(pid), "/F").Run()
}
