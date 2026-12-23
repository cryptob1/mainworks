package main

import (
	"fmt"
	"io"

	"mainworks.local/v3/internal/runner"
)

// npmIntegrityCommand runs the trusted npm integrity check. The exit code is
// the verdict: 0 clean, 1 test failure, 75 infrastructure. See
// docs/migration-checks.md.
func npmIntegrityCommand(out io.Writer, args []string) int {
	if len(args) != 3 {
		fmt.Fprintln(out, "usage: mw npm-integrity-check BUNDLE_SHA256 CANDIDATE_LOCK BUNDLE")
		fmt.Fprintln(out, "exit 0 clean, 1 test failure: a verified integrity checksum was removed or changed, 75 infrastructure: missing, corrupt or stale bundle")
		return runner.NpmIntegrityInfra
	}
	return runner.NpmIntegrityCheck(out, args[0], args[1], args[2])
}
