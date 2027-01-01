package main

// Regression: run() with no arguments must print usage and return an error,
// never index an empty argument slice (a panic is exit 2, not usage, exit 1).
import (
	"strings"
	"testing"
)

func TestRunWithoutArgumentsPrintsUsage(t *testing.T) {
	err := run(nil)
	if err == nil {
		t.Fatal("run with no arguments succeeded")
	}
	if !strings.Contains(err.Error(), "mw archive import") || !strings.Contains(err.Error(), "lead-view") {
		t.Fatalf("usage text missing: %v", err)
	}
}
