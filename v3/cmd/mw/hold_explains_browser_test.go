package main

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// TestHoldExplainsBrowser runs tests/hold-explains.cjs in Chromium at 1440
// and 375 pixels: every unresolved hold state on the Factory inspector, the
// Work tab and the overview "Needs attention" panel, in the current and the
// historical view, with operator commands and epoch guidance kept private.
// The script serves the dashboard files itself and mocks /api/state, so it
// needs only node, Playwright and a Chromium. Without them it is skipped, or
// fails with MW_REQUIRE_BROWSER_TESTS=1.
func TestHoldExplainsBrowser(t *testing.T) {
	unavailable := func(reason string) {
		t.Helper()
		if os.Getenv("MW_REQUIRE_BROWSER_TESTS") == "1" {
			t.Fatal(reason)
		}
		t.Skip(reason)
	}
	script, err := filepath.Abs(filepath.Join("..", "..", "tests", "hold-explains.cjs"))
	if err != nil {
		t.Fatal(err)
	}
	node, err := exec.LookPath("node")
	if err != nil {
		unavailable("install node and Playwright to run the hold explanation browser test")
	}
	// Use CHROMIUM like the other browser checks, else a system Chromium on
	// PATH, else the browser Playwright downloaded. A launch probe tells a
	// missing browser apart from a failing test.
	chromium := os.Getenv("CHROMIUM")
	if chromium == "" {
		for _, name := range []string{"chromium", "chromium-browser", "google-chrome", "google-chrome-stable"} {
			if path, err := exec.LookPath(name); err == nil {
				chromium = path
				break
			}
		}
	}
	probeCtx, stopProbe := context.WithTimeout(t.Context(), time.Minute)
	defer stopProbe()
	probe := exec.CommandContext(probeCtx, node, "-e", "require('playwright').chromium.launch({executablePath:process.env.CHROMIUM||undefined}).then(b=>b.close())")
	probe.Dir = filepath.Dir(script)
	probe.Env = append(os.Environ(), "CHROMIUM="+chromium)
	if out, err := probe.CombinedOutput(); err != nil {
		unavailable("Playwright cannot launch Chromium for tests/: " + strings.TrimSpace(string(out)))
	}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, node, script)
	cmd.Dir = filepath.Dir(script)
	cmd.Env = os.Environ()
	if chromium != "" {
		cmd.Env = append(cmd.Env, "CHROMIUM="+chromium)
	}
	out, err := cmd.CombinedOutput()
	t.Log(string(out))
	if err != nil {
		t.Fatal("tests/hold-explains.cjs failed:", err)
	}
	if !strings.Contains(string(out), "Hold ownership and missing-evidence views passed on") {
		t.Fatal("no pass line from tests/hold-explains.cjs")
	}
}
