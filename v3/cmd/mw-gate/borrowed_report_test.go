package main

import (
	"errors"
	"fmt"
	"regexp"
	"strings"
	"testing"
)

func checkBorrowedReport(report, suite string) error {
	start := "mainworks: test file started: " + suite + "\n"
	end := "mainworks: test file ended: " + suite + "\n"
	prefix, rest, started := strings.Cut(report, start)
	body, _, ended := strings.Cut(rest, end)
	if !started || !ended || strings.Count(report, start) != 1 || strings.Count(report, end) != 1 {
		return errors.New("expected one complete borrowed-session file run")
	}
	worker := regexp.MustCompile(`(?m)^nested worker namespace user:\[([0-9]+)\]$`).FindStringSubmatch(prefix)
	gate := regexp.MustCompile(`(?m)^nested gate namespace user:\[([0-9]+)\]$`).FindStringSubmatch(prefix)
	if worker == nil || gate == nil || worker[1] == gate[1] {
		return errors.New("expected distinct gate and worker user namespaces before execution")
	}
	for _, marker := range []string{"# tests 3\n", "# pass 3\n", "# fail 0\n", "# skipped 0\n", "# cancelled 0\n"} {
		if strings.Count("\n"+body, "\n"+marker) != 1 {
			return fmt.Errorf("missing or repeated execution evidence %q", marker)
		}
	}
	for i, title := range []string{"a Builder session whose borrowed share is taken back", "the helper's yield line and exit 143", "a session that ends 0 after the yield line"} {
		line := fmt.Sprintf("\nok %d - integration:borrowed-session-yield-keeps-attempt — %s", i+1, title)
		if strings.Count("\n"+body, line) != 1 {
			return fmt.Errorf("missing or repeated passing case %q", title)
		}
	}
	lower := strings.ToLower("\n" + report)
	for _, fault := range []string{"creating new namespace failed", "nesting depth exceeded", "user namespace refused", "user namespace limit", "timed out", "timeoutfailure", "enospc", "max_user_namespaces", "\nnot ok ", "# skip ", " # todo "} {
		if strings.Contains(lower, fault) {
			return fmt.Errorf("Test Runner reported %q", fault)
		}
	}
	return nil
}

func TestBorrowedReportRejectsIncompleteExecution(t *testing.T) {
	const suite = "tests/borrowed-session-yield-keeps-attempt.test.ts"
	good := "nested worker namespace user:[2]\nnested gate namespace user:[1]\n" +
		"mainworks: test file started: " + suite + "\n" +
		"ok 1 - integration:borrowed-session-yield-keeps-attempt — a Builder session whose borrowed share is taken back\n" +
		"ok 2 - integration:borrowed-session-yield-keeps-attempt — the helper's yield line and exit 143\n" +
		"ok 3 - integration:borrowed-session-yield-keeps-attempt — a session that ends 0 after the yield line\n" +
		"# tests 3\n# pass 3\n# fail 0\n# skipped 0\n# cancelled 0\n" +
		"mainworks: test file ended: " + suite + "\n"
	if err := checkBorrowedReport(good, suite); err != nil {
		t.Fatal(err)
	}
	for _, report := range []string{
		good + "bwrap: Creating new namespace failed (ENOSPC)\n",
		good + "test file timed out after 300000ms\n",
		strings.Replace(good, "# skipped 0", "# skipped 1", 1),
		strings.Replace(good, "ok 1 -", "not ok 1 -", 1),
		strings.Replace(good, "mainworks: test file ended:", "missing:", 1),
		strings.Replace(good, "user:[2]", "user:[1]", 1),
		strings.Replace(good, "# pass 3\n", "", 1) + "# pass 3\n",
		good + good,
	} {
		if err := checkBorrowedReport(report, suite); err == nil {
			t.Errorf("accepted incomplete execution: %s", report)
		}
	}
}
