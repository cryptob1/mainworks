package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestLeadOutput(t *testing.T) {
	for _, v := range []string{"[]", "null", `[{"stage":"live"}]`, `[{"title":"x","criteria":"y"}]{}`} {
		if _, err := readBriefs(strings.NewReader(v)); err == nil {
			t.Fatal(v)
		}
	}
	if _, err := readBriefs(strings.NewReader(`[{"title":"x","criteria":"y"}]`)); err != nil {
		t.Fatal(err)
	}
}

// mw goal -h and --help print usage before any project file, database or
// planner is opened. The project file is missing, the database refuses and
// the planner would leave a marker, so only usage can succeed. Every other
// argument still reaches configuration as a goal.
func TestGoalHelpBeforeConfiguration(t *testing.T) {
	dir := t.TempDir()
	marker := filepath.Join(dir, "planner-ran")
	planner := filepath.Join(dir, "planner")
	if err := os.WriteFile(planner, []byte("#!/bin/sh\ntouch '"+marker+"'\necho '[{\"title\":\"x\",\"criteria\":\"y\"}]'\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("MW_PLANNER", planner)
	t.Setenv("MW_PROJECT", filepath.Join(dir, "missing.json"))
	t.Setenv("MW_DATABASE_URL", "postgres://mw@127.0.0.1:1/none?connect_timeout=1")
	for _, flag := range []string{"-h", "--help"} {
		if !goalHelp([]string{"goal", flag}) {
			t.Fatal("not help", flag)
		}
		if err := run([]string{"goal", flag}); err != nil {
			t.Fatalf("mw goal %s needed configuration: %v", flag, err)
		}
	}
	if !strings.Contains(goalUsage, "mw goal DESCRIPTION") {
		t.Fatal(goalUsage)
	}
	for _, args := range [][]string{
		{"goal", "Explain what -h does in the CLI"},
		{"goal", "-h", "extra"},
		{"goal", "-help"},
		{"goal", "--help=yes"},
		{"goal", " -h"},
		{"goal"},
	} {
		if goalHelp(args) {
			t.Fatal("treated as help", args)
		}
		if err := run(args); err == nil {
			t.Fatal("a goal reached no configuration", args)
		}
	}
	if _, err := os.Stat(marker); !os.IsNotExist(err) {
		t.Fatal("the planner ran", err)
	}
}
