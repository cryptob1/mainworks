//go:build unix

package main

import (
	"os/exec"
	"syscall"
)

// The baseline check runs shell wrappers whose children inherit the output
// pipes, so killing only the direct child would leave `cmd.Run` waiting on
// the grandchildren. Start every baseline command as its own process group
// leader so the ceiling can kill the whole tree.
func startProcessGroup(cmd *exec.Cmd) {
	if cmd.SysProcAttr == nil {
		cmd.SysProcAttr = &syscall.SysProcAttr{}
	}
	cmd.SysProcAttr.Setpgid = true
}

// killProcessGroup kills one started process group.
func killProcessGroup(cmd *exec.Cmd) {
	if cmd.Process != nil {
		_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
	}
}
