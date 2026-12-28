//go:build !unix

package main

import "os/exec"

// Platforms without process groups fall back to the direct child.
func startProcessGroup(cmd *exec.Cmd) {}

func killProcessGroup(cmd *exec.Cmd) {
	if cmd.Process != nil {
		_ = cmd.Process.Kill()
	}
}
