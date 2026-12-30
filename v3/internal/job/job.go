// Package job runs a bounded process group for one trusted Linux command.
package job

import (
	"errors"
	"os"
	"os/exec"
	"syscall"
	"time"
)

// RunGrace is Run with a graceful stop: the Coordinator's cancellation
// first signals the adapter's whole process group with SIGTERM so its own
// cleanup — releasing a job cgroup, removing the container — runs to
// completion within the grace window. os/exec's WaitDelay kill reaches
// only the leader pid, so after Wait the whole group is escalated to
// SIGKILL: a leader that exits while a child ignores SIGTERM must not
// leave that child holding the checkout or the job cgroup, even after a
// normal leader exit. What a killed adapter could not release is reaped by
// the next attempt on the same parent.
func RunGrace(cmd *exec.Cmd, grace time.Duration) error {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true, Pdeathsig: syscall.SIGKILL}
	cmd.Cancel = func() error {
		err := syscall.Kill(-cmd.Process.Pid, syscall.SIGTERM)
		if errors.Is(err, syscall.ESRCH) {
			return os.ErrProcessDone
		}
		return err
	}
	cmd.WaitDelay = grace
	if err := cmd.Start(); err != nil {
		return err
	}
	err := cmd.Wait()
	// Escalate to the whole process group: the grace window is over, so no
	// member may survive the leader — not one that traps or ignores
	// SIGTERM, and not after a normal leader exit either.
	if cmd.Process != nil {
		if killErr := syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL); killErr != nil && !errors.Is(killErr, syscall.ESRCH) {
			err = errors.Join(err, killErr)
		}
	}
	return err
}

// Run takes an exec.CommandContext command. End background work even on a
// normal exit, before the caller captures edits or deletes the checkout.
func Run(cmd *exec.Cmd) error {
	return runGroup(cmd, nil)
}

// RunInLeaf places the process in a delegated cgroup atomically at fork.
func RunInLeaf(cmd *exec.Cmd, leaf *os.File) error {
	return runGroup(cmd, leaf)
}

func runGroup(cmd *exec.Cmd, leaf *os.File) error {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true, Pdeathsig: syscall.SIGKILL}
	if leaf != nil {
		cmd.SysProcAttr.UseCgroupFD, cmd.SysProcAttr.CgroupFD = true, int(leaf.Fd())
	}
	cmd.Cancel = func() error {
		err := syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		if errors.Is(err, syscall.ESRCH) {
			return os.ErrProcessDone
		}
		return err
	}
	// A child can inherit stdout and keep Wait blocked after the parent exits.
	cmd.WaitDelay = time.Second
	if err := cmd.Start(); err != nil {
		return err
	}
	err := cmd.Wait()
	if cleanup := cmd.Cancel(); cleanup != nil && !errors.Is(cleanup, os.ErrProcessDone) {
		return errors.Join(err, cleanup)
	}
	return err
}
