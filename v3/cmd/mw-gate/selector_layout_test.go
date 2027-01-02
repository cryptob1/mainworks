package main

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// Verify the repository's actual mainworks.json test selector layout against
// plan and selectorChange so edits to the selector or its directory force a
// trusted full selection while ordinary source edits stay narrowed.
func TestRepositorySelectorLayout(t *testing.T) {
	repoRoot, err := filepath.Abs("../../..")
	if err != nil {
		t.Fatal(err)
	}
	policy, err := os.ReadFile(filepath.Join(repoRoot, "mainworks.json"))
	if err != nil {
		t.Fatal(err)
	}
	fixture(t, gates)
	write(t, "mainworks.json", string(policy))
	base := commit(t)
	// A candidate cannot alter or remove the base selector policy.
	write(t, "mainworks.json", `{}`)
	commit(t)

	var log bytes.Buffer
	checks, _, declared, err := plan(context.Background(), base, "", nil, []string{"src/api.ts"}, &log)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(declared, "test") {
		t.Fatalf("expected declared checks to include test, got %v", declared)
	}
	if len(checks) != 1 || checks[0].Check != "test" || checks[0].Selection == nil {
		t.Fatalf("expected the repository's test selector, got %+v", checks)
	}

	sel := *checks[0].Selection
	scriptFound := false
	for _, token := range strings.Fields(sel.Command) {
		trimmed := strings.TrimPrefix(token, "./")
		if strings.Contains(trimmed, "/") {
			if _, err := os.Stat(filepath.Join(repoRoot, trimmed)); err != nil {
				t.Fatalf("selector command references missing path %q: %v", trimmed, err)
			}
			scriptFound = true
		}
	}
	if !scriptFound {
		t.Fatalf("expected selector command %q to reference a repository script", sel.Command)
	}

	pattern, err := regexp.Compile(sel.Pattern)
	if err != nil {
		t.Fatalf("invalid selector pattern %q: %v", sel.Pattern, err)
	}
	if !pattern.MatchString("tests/example.test.ts") || pattern.MatchString("src/example.ts") {
		t.Fatalf("unexpected selector pattern match behavior for %q", sel.Pattern)
	}

	for _, path := range []string{
		"scripts/ci-tests.mjs",
		"scripts/helper.mjs",
		"package.json",
		"package-lock.json",
		"tsconfig.json",
	} {
		if reason := selectorChange(sel, []string{path}); reason == "" {
			t.Fatalf("expected selectorChange to force full selection for %q", path)
		}
	}
	for _, path := range []string{
		"src/api.ts",
		"tests/a.test.ts",
		"README.md",
	} {
		if reason := selectorChange(sel, []string{path}); reason != "" {
			t.Fatalf("unexpected selectorChange trigger for %q: %s", path, reason)
		}
	}
}
