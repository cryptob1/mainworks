package runner

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"mainworks.local/v3/internal/diagnose"
	"mainworks.local/v3/internal/gitops"
	"mainworks.local/v3/internal/ledger"
)

// TestSecretScanCandidateGate runs the real Mainworks candidate gate as the
// protected scenario producer on synthetic offline #6104 data: a stand-in for
// the pinned scanner reports one generic-api-key finding. A returning Builder,
// the Lead and the dashboard then read the stored reason. The gate's verdict
// stands, a host fault stays infrastructure and no fixture value leaks.
func TestSecretScanCandidateGate(t *testing.T) {
	root, err := filepath.Abs(filepath.Join("..", "..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	// Shared verification (v3/scripts/verify-v3) checks node and the repository's tsx first and then sets
	// MW_REQUIRE_NODE_TESTS=1, so a dependency missing there fails this builder-path check instead of skipping it.
	missing := func(why string) {
		t.Helper()
		if os.Getenv("MW_REQUIRE_NODE_TESTS") == "1" {
			t.Fatal(why + ", and MW_REQUIRE_NODE_TESTS=1 requires this check to run")
		}
		t.Skip(why)
	}
	node, err := exec.LookPath("node")
	if err != nil {
		missing("node is not installed")
	}
	value := "mwsyn" + strings.Repeat("Zq4", 8)
	// The checkout the engine runs from may be a copy without dependencies, while the repository's
	// node_modules is mounted elsewhere, so tsx is resolved from several roots before the test skips.
	// MW_NODE_MODULES and NODE_PATH entries name node_modules directories themselves, as Node reads NODE_PATH.
	nodeModules := ""
	var candidates []string
	if dir := os.Getenv("MW_NODE_MODULES"); dir != "" {
		candidates = append(candidates, dir)
	}
	candidates = append(candidates, filepath.Join(root, "node_modules"), filepath.Join("/work", "node_modules"))
	for _, dir := range filepath.SplitList(os.Getenv("NODE_PATH")) {
		if dir != "" {
			candidates = append(candidates, dir, filepath.Join(dir, "node_modules"))
		}
	}
	for _, dir := range candidates {
		if info, err := os.Stat(filepath.Join(dir, "tsx")); err == nil && info.IsDir() {
			nodeModules = dir
			break
		}
	}
	if nodeModules == "" {
		missing("the repository dependencies (node_modules/tsx) are not installed")
	}
	for i, c := range []struct {
		mode, outcome string
		want, absent  []string
	}{
		{"finding", "failed", []string{"Diagnosis: secret scan failure\n", "Category: product failure\n", "Finding: v3/tests/review-bridge.py:1844:generic-api-key\n"}, nil},
		{"unsafe", "failed", []string{"Diagnosis: secret scan failure\n", "Finding: location not reported, rule generic-api-key\n"}, []string{"alice"}},
		{"upgraded", "failed", []string{"Diagnosis: secret scan failure\n", "Finding: location not reported\n"}, []string{"review-bridge"}},
		{"unavailable", "retry", []string{"Diagnosis: secret scanner unavailable\n", "Category: infrastructure\n", "Secret scan: the scanner did not run"}, []string{"Finding:"}},
	} {
		t.Run(c.mode, func(t *testing.T) {
			p, _ := fixture(t)
			candidate, err := gitops.Base(t.Context(), p.Repo)
			if err != nil {
				t.Fatal(err)
			}
			p.ScenarioProducer = filepath.Join(t.TempDir(), "producer")
			// tsx is resolved from a directory that holds it, not the checkout, so a copy without
			// node_modules still runs the real gate. The helper needs no working directory.
			work := filepath.Join(t.TempDir(), "run")
			if err := os.Mkdir(work, 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(nodeModules, filepath.Join(work, "node_modules")); err != nil {
				t.Fatal(err)
			}
			script := fmt.Sprintf("#!/bin/sh\ncd %q || exit 75\nexec %q --import tsx %q %s\n", work, node, filepath.Join(root, "tests", "helpers", "v3-candidate-gate-scan.ts"), c.mode)
			if err := os.WriteFile(p.ScenarioProducer, []byte(script), 0700); err != nil {
				t.Fatal(err)
			}
			a := ledger.Assignment{Work: ledger.Work{ID: int64(6104 + i), Stage: "validation", Base: candidate, Candidate: candidate}}
			r := ledger.Result{Outcome: "retry"}
			if _, err := p.protectedEvidence(t.Context(), a, &r); err == nil || r.Outcome != c.outcome {
				t.Fatalf("the gate verdict changed: %v %q\n%s", err, r.Outcome, r.Detail)
			}
			if strings.Contains(r.Detail, value) || strings.Contains(r.Detail, "api_key") {
				t.Fatalf("the gate printed the fixture value:\n%s", r.Detail)
			}
			reason := fmt.Sprintf("Validator · host · 9s · base %s · submission  · candidate %s\n%s", candidate, candidate, strings.TrimSpace(r.Detail))
			saved := filepath.Join(t.TempDir(), "reason")
			p.Builder = fmt.Sprintf("printf '%%s' \"$MW_REASON\" > '%s'\nexit 1", saved)
			w := ledger.Work{ID: int64(6204 + i), Title: "Secret scan", Stage: "building", Reason: reason}
			var br ledger.Result
			if err := p.execute(t.Context(), ledger.Assignment{Work: w}, &br); err == nil || br.Outcome != "failed" {
				t.Fatal(err, br.Outcome)
			}
			got, err := os.ReadFile(saved)
			if err != nil {
				t.Fatal(err)
			}
			want := append([]string{"Check: Validator (Validation)\n", "Blocked at: build secret-scan, the earliest failing prerequisite\n", "Dependent scenarios: did not run"}, c.want...)
			absent := append([]string{value, "api_key", "[sensitive repair details omitted]"}, c.absent...)
			expectSummary(t, string(got), want, absent)
			expectSummary(t, investigationSummary(t, ledger.Work{ID: w.ID, Stage: "queued", Reason: reason}), want, absent)
			sentence := diagnose.Sentence("Validator", "failed", "rework", reason)
			expectSummary(t, sentence, []string{"dependent scenarios did not run"}, append(absent, "review-bridge", "generic-api-key", "1844"))
			// A host fault reported beside the blocked build stays infrastructure.
			expectSummary(t, diagnose.Summary(reason+"\nwrite /tmp/x: No space left on device\n", 2048),
				[]string{"Diagnosis: infrastructure failure\n", "Category: infrastructure\n", "Blocked at: build secret-scan"}, []string{value, "Diagnosis: secret scan failure"})
		})
	}
}
