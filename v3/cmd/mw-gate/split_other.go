//go:build !linux

package main

import (
	"os/exec"
	"time"
)

// runSplitWorker keeps the default cancellation outside Linux.
func runSplitWorker(cmd *exec.Cmd, grace time.Duration) error {
	cmd.WaitDelay = grace
	return cmd.Run()
}
