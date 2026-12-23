package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"mainworks.local/v3/internal/dashboard"
	"mainworks.local/v3/internal/guide"
)

// TestDaily10Browser serves the dashboard and guide pages of this build and
// runs tests/daily10.cjs in Chromium at 1440 and 390 pixels: answer,
// feedback, the locked first answer, skip, revisit, close, resume after
// navigation, score with misses and blocked storage. Without node and
// Playwright it is skipped, or fails with MW_REQUIRE_BROWSER_TESTS=1.
func TestDaily10Browser(t *testing.T) {
	unavailable := func(reason string) {
		t.Helper()
		if os.Getenv("MW_REQUIRE_BROWSER_TESTS") == "1" {
			t.Fatal(reason)
		}
		t.Skip(reason)
	}
	script, err := filepath.Abs(filepath.Join("..", "..", "tests", "daily10.cjs"))
	if err != nil {
		t.Fatal(err)
	}
	node, err := exec.LookPath("node")
	if err != nil {
		unavailable("install node and Playwright to run the Daily 10 browser test")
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
	m := http.NewServeMux()
	if err := dashboard.RegisterProject(m, "", "", "", ""); err != nil {
		t.Fatal(err)
	}
	// The script mocks /api/daily10. Everything else answers like an empty project.
	dashboard.RegisterDaily10(m, "", time.Now)
	dashboard.RegisterAgents(m, dashboard.Agents{Name: "Daily 10 test"})
	dashboard.RegisterAgentList(m, func(context.Context) (dashboard.AgentSnapshot, error) { return dashboard.AgentSnapshot{}, nil })
	stub := func(body string) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			w.Write([]byte(body))
		}
	}
	m.HandleFunc("GET /api/state", stub(`{"work":[],"events":[],"paused":false,"queue":[]}`))
	m.HandleFunc("GET /api/version", stub(`{}`))
	m.HandleFunc("GET /factory", dashboard.Factory)
	m.HandleFunc("GET /", dashboard.Page)
	for _, path := range []string{"/help", "/map", "/architecture"} {
		m.HandleFunc("GET "+path, guide.Page)
	}
	server := httptest.NewServer(m)
	defer server.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, node, script)
	cmd.Dir = filepath.Dir(script)
	// Run against this server only: drop the listener settings of the caller.
	for _, kv := range os.Environ() {
		if !strings.HasPrefix(kv, "MW_") {
			cmd.Env = append(cmd.Env, kv)
		}
	}
	if chromium != "" {
		cmd.Env = append(cmd.Env, "CHROMIUM="+chromium)
	}
	cmd.Env = append(cmd.Env, "MW_URL="+server.URL)
	out, err := cmd.CombinedOutput()
	t.Log(string(out))
	if err != nil {
		t.Fatal("tests/daily10.cjs failed:", err)
	}
	for _, width := range []string{"1440", "390"} {
		if !strings.Contains(string(out), "Daily 10 passed answer, feedback, resume, score and storage states at "+width) {
			t.Fatal("no pass line at", width)
		}
	}
}
