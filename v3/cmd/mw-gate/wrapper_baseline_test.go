package main

import (
	"os"
	"strings"
	"testing"
)

// The nested-worker wrapper runs the gate under `env -i bwrap`, which strips
// the whole environment: the operator's opt-in MW_CANDIDATE_BASELINE must be
// named in the wrapper's bwrap arguments, or the baseline comparison is
// silently dropped on nested-worker hosts. The isolated wrapper keeps the
// same contract.
func TestNestedWrapperKeepsBaselineFlag(t *testing.T) {
	for _, wrapper := range []string{"../../scripts/mw-gate-nested", "../../scripts/mw-gate-isolated"} {
		data, err := os.ReadFile(wrapper)
		if err != nil {
			t.Fatal(err)
		}
		script := string(data)
		if !strings.Contains(script, "--setenv MW_CANDIDATE_BASELINE") {
			t.Fatalf("%s drops MW_CANDIDATE_BASELINE: no --setenv MW_CANDIDATE_BASELINE in its bwrap arguments", wrapper)
		}
		if strings.Contains(script, "MW_BASELINE_CACHE") {
			t.Fatalf("%s must not bind a shared cache into candidate checks", wrapper)
		}
	}
}
