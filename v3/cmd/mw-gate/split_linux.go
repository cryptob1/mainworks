//go:build linux

package main

import (
	"errors"
	"os"
	"os/exec"
	"syscall"
)

// splitGroup starts a worker in its own process group so cancellation and
// the overall deadline stop the wrapper and everything it started. Sending
// SIGTERM first lets a gate worker cancel and reap its own child process
// groups before WaitDelay escalates; splitReap then kills any survivors.
// The worker also dies with this parent.
func splitGroup(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true, Pdeathsig: syscall.SIGKILL}
	cmd.Cancel = func() error {
		err := syscall.Kill(-cmd.Process.Pid, syscall.SIGTERM)
		if errors.Is(err, syscall.ESRCH) {
			return os.ErrProcessDone
		}
		return err
	}
}

// splitReap escalates to SIGKILL on the worker's process group after cmd.Run
// returns, so no child that ignored SIGTERM or outlived the leader remains.
func splitReap(cmd *exec.Cmd) {
	if cmd.Process != nil {
		_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
	}
}
