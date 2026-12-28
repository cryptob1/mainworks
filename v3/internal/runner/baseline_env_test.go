package runner

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"mainworks.local/v3/internal/ledger"
)

// The Coordinator forwards the operator's opt-in MW_CANDIDATE_BASELINE to
// the TestRunner command (the mw-gate-isolated adapter), so the baseline
// comparison can be turned on per worker. Unset stays unset: without it
// mw-gate behaves exactly as before.
func TestRunnerForwardsBaseline(t *testing.T) {
	for _, tc := range []struct{ env, want string }{{"1", "1"}, {"", "unset"}} {
		t.Run("env="+tc.env, func(t *testing.T) {
			p, _ := fixture(t)
			t.Setenv("MW_CANDIDATE_BASELINE", tc.env)
			out := filepath.Join(t.TempDir(), "baseline")
			p.TestRunner = `printf '%s' "${MW_CANDIDATE_BASELINE-unset}" > ` + shellQuote(out)
			a := ledger.Assignment{Work: ledger.Work{ID: 11, Title: "Download", Criteria: "Deny Bob", Stage: "verifying", Reason: "waiting"}}
			rootCtx := context.Background()
			base, err := p.Base(rootCtx)
			if err != nil {
				t.Fatal(err)
			}
			a.Head = base
			ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
			defer cancel()
			var r ledger.Result
			if err := p.execute(ctx, a, &r); err != nil {
				t.Fatal("execute:", err, "outcome:", r.Outcome)
			}
			b, err := os.ReadFile(out)
			if err != nil {
				t.Fatal(err)
			}
			if strings.TrimSpace(string(b)) != tc.want {
				t.Fatalf("TestRunner saw MW_CANDIDATE_BASELINE=%q, want %q", b, tc.want)
			}
		})
	}
}
