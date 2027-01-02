//go:build !linux

package main

import "os/exec"

// splitGroup keeps the default cancellation outside Linux.
func splitGroup(cmd *exec.Cmd) {}

// splitReap is a no-op outside Linux.
func splitReap(cmd *exec.Cmd) {}
