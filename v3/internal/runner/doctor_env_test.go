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

// The runner forwards the operator-configured MW_DOCTOR Factory Doctor probe
// (#6082) to the launchers it starts, so the reread-loop supervision
// (#6012) can notify the doctor. Unset keeps the launchers' documented
// fallback: the incident stays recorded privately and the session continues.
func TestRunnerForwardsDoctor(t *testing.T) {
	for _, tc := range []struct{ env, want string }{
		{"/opt/mainworks/bin/doctor", "/opt/mainworks/bin/doctor"},
		{"", "unset"},
	} {
		t.Run("env="+tc.env, func(t *testing.T) {
			p, _ := fixture(t)
			if tc.env == "" {
				os.Unsetenv("MW_DOCTOR")
			} else {
				t.Setenv("MW_DOCTOR", tc.env)
			}
			out := filepath.Join(t.TempDir(), "doctor")
			p.TestRunner = `printf '%s' "${MW_DOCTOR-unset}" > ` + shellQuote(out)
			a := ledger.Assignment{Work: ledger.Work{ID: 11, Title: "Download", Criteria: "Deny Bob", Stage: "verifying", Reason: "waiting"}}
			base, err := p.Base(context.Background())
			if err != nil {
				t.Fatal(err)
			}
			a.Head = base
			ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
			defer cancel()
			var r ledger.Result
			if err := p.execute(ctx, a, &r); err != nil {
				t.Log("execute:", err, "outcome:", r.Outcome)
			}
			b, err := os.ReadFile(out)
			if err != nil {
				t.Fatal(err)
			}
			if strings.TrimSpace(string(b)) != tc.want {
				t.Fatalf("launcher saw MW_DOCTOR=%q, want %q", b, tc.want)
			}
		})
	}
}
