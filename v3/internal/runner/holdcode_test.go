package runner

// The blocked hold records the trusted bounded reason code derived from the
// shipped wrapper's fixed stop wording, and nothing for raw model output.

import (
	"errors"
	"testing"

	"mainworks.local/v3/internal/ledger"
)

func TestHoldForPersonReasonCode(t *testing.T) {
	p := Project{Repo: "/srv/git/app.git", Seconds: 60}
	a := ledger.Assignment{Work: ledger.Work{ID: 7, Epoch: 3, Stage: "validation"},
		TestFlows: map[string]map[string]ledger.SuiteProof{
			"mobile-campaign": {"desktop-suite": {Status: "passed", Cases: 2}}}}
	for _, tc := range []struct {
		reason, want string
	}{
		{"Automated proof is missing for mapped fixture assertions: mobile-campaign desktop-suite full-flow-check", "the automated proof for the mapped fixture checks is missing: mobile-campaign desktop-suite"},
		{"Wrong version", "the preview did not report the assigned revision identifier"},
		// Prose and names the receipts do not hold get no code.
		{"the model saw the private campaign Acme", ""},
		{"Automated proof is missing for mapped fixture assertions: private campaign Acme password hunter2", ""},
		{"Automated proof is missing for mapped fixture assertions: unknown desktop-suite full-flow-check", ""},
	} {
		r := ledger.Result{}
		// The blocked hold itself is the expected error.
		_ = p.holdForPerson(a, &r, "was blocked", tc.reason, errors.New("x"))
		if r.Interactive.Code != tc.want {
			t.Fatal("reason code:", r.Interactive.Code, "want", tc.want)
		}
		if r.Outcome != "attention" || r.Interactive.Verdict != "blocked" {
			t.Fatal("the hold was not recorded as blocked:", r.Outcome, r.Interactive.Verdict)
		}
	}
}
