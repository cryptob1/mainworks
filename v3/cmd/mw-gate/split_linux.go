//go:build linux

package main

import (
	"os/exec"
	"syscall"
)

// splitGroup starts a worker in its own process group so cancellation and
// the overall deadline stop the wrapper and everything it started. The
// worker also dies with this parent.
func splitGroup(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true, Pdeathsig: syscall.SIGKILL}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
}
