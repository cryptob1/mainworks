//go:build unix

// Tests for the shared trusted TestRunner example in
// scripts/testrunner-overlap: valid forwarding, an undeclared check
// refusal, an invalid MW_BASE, and a workspace without Git metadata.
package main

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func runOverlapWrapper(t *testing.T, dir, name, mwBase, target string) (string, int) {
	t.Helper()
	wrapper, err := filepath.Abs("../../scripts/testrunner-overlap")
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(wrapper, name, target, "unused-arg")
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "MW_BASE="+mwBase, "MW_GATE_OVERLAP=")
	out, err := cmd.CombinedOutput()
	code := 0
	var exit *exec.ExitError
	if err != nil && errors.As(err, &exit) {
		code = exit.ExitCode()
	} else if err != nil {
		t.Fatalf("wrapper failed to run: %v: %s", err, out)
	}
	return string(out), code
}

// fixtureOverlapWrapper commits a base mainworks.json and returns its
// directory, MW_BASE and a target stub that prints what it received.
func fixtureOverlapWrapper(t *testing.T) (dir, base, target string) {
	t.Helper()
	dir = t.TempDir()
	run := func(args ...string) string {
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		cmd.Env = append(os.Environ(), "GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@t",
			"GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@t")
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v: %s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	run("init", "--quiet", "-b", "main", ".")
	policy := `{"delivery":{"mergeGate":{"preMerge":[{"check":"core","command":"true"},{"check":"ui-tests","command":"true"}]}}}`
	if err := os.WriteFile(filepath.Join(dir, "mainworks.json"), []byte(policy), 0600); err != nil {
		t.Fatal(err)
	}
	run("add", "mainworks.json")
	run("commit", "--quiet", "-m", "policy")
	base = run("rev-parse", "HEAD")
	target = filepath.Join(t.TempDir(), "gate-stub")
	if err := os.WriteFile(target, []byte("#!/bin/sh\necho \"OVERLAP=$MW_GATE_OVERLAP args=$*\"\n"), 0700); err != nil {
		t.Fatal(err)
	}
	return dir, base, target
}

func TestTestRunnerOverlapWrapper(t *testing.T) {
	dir, base, target := fixtureOverlapWrapper(t)

	t.Run("forwards a declared check", func(t *testing.T) {
		out, code := runOverlapWrapper(t, dir, "ui-tests", base, target)
		if code != 0 || !strings.Contains(out, "OVERLAP=ui-tests") {
			t.Fatalf("exit %d: %s", code, out)
		}
	})

	t.Run("refuses an undeclared check", func(t *testing.T) {
		out, code := runOverlapWrapper(t, dir, "browser-tests", base, target)
		if code != 75 || !strings.Contains(out, "not a declared preMerge check") {
			t.Fatalf("exit %d: %s", code, out)
		}
	})

	t.Run("refuses an invalid MW_BASE", func(t *testing.T) {
		out, code := runOverlapWrapper(t, dir, "ui-tests", "main", target)
		if code != 75 || !strings.Contains(out, "full commit ID") {
			t.Fatalf("exit %d: %s", code, out)
		}
	})

	t.Run("refuses a workspace without Git metadata", func(t *testing.T) {
		bare := t.TempDir()
		out, code := runOverlapWrapper(t, bare, "ui-tests", base, target)
		if code != 75 {
			t.Fatalf("exit %d: %s", code, out)
		}
	})

	t.Run("refuses an invalid name", func(t *testing.T) {
		out, code := runOverlapWrapper(t, dir, "ui tests; rm", base, target)
		if code != 75 || !strings.Contains(out, "invalid overlap check name") {
			t.Fatalf("exit %d: %s", code, out)
		}
	})

	t.Run("refuses a wrong argument count", func(t *testing.T) {
		wrapper, err := filepath.Abs("../../scripts/testrunner-overlap")
		if err != nil {
			t.Fatal(err)
		}
		cmd := exec.Command(wrapper, "ui-tests", target)
		cmd.Dir = dir
		cmd.Env = append(os.Environ(), "MW_BASE="+base)
		out, err := cmd.CombinedOutput()
		code := 0
		var exit *exec.ExitError
		if err != nil && errors.As(err, &exit) {
			code = exit.ExitCode()
		} else if err != nil {
			t.Fatalf("wrapper failed to run: %v: %s", err, out)
		}
		if code != 75 || !strings.Contains(string(out), "usage:") {
			t.Fatalf("exit %d: %s", code, out)
		}
	})
}
