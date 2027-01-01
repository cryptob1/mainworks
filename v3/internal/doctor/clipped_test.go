package doctor

import (
	"slices"
	"strings"
	"testing"
	"time"

	"mainworks.local/v3/internal/ledger"
)

// Events 32921 (#6354) and 32950 (#6359) clip the same failing file name
// differently. They share one incident, so one repair is commissioned, and
// a merely similar file stays its own incident.
func TestClippedTapLabelsShareOneIncident(t *testing.T) {
	const full = "tests/e2e-tailscale-tokenless-login-pinned.test.ts"
	event := func(label string) string {
		return "Test Runner · runner-1 · 4m · base b1 · submission · candidate\n... output omitted ...\n" +
			"  test at " + full + ":1:1\n  AssertionError [ERR_ASSERTION]: saved setting\n  expected: 'tokenless'\n  actual: 'token'\n" +
			"mainworks: first failure: " + full + " failed.\nnot ok - " + label + "\n"
	}
	now := time.Now()
	var st ledger.State
	add := func(id int64, detail string) {
		st.Work = append(st.Work, ledger.Work{ID: id, Stage: "rework", Epoch: 1, Failures: 2, Updated: now})
		st.Events = append(st.Events,
			ledger.Event{WorkID: id, Actor: "Builder", Action: "assigned", Stage: "verifying", Detail: "Assignment 1 · runner-1 · Reserved alias x"},
			ledger.Event{WorkID: id, Actor: "Test Runner", Action: "failed", Stage: "verifying", Detail: detail})
	}
	add(6354, event("tests/e2e-tailscale-tokenless-login"))
	add(6359, event("tests/e2e-tailscale-tokenless-login-"))
	incs := Triage(st, now, 2)
	if len(incs) != 1 || incs[0].Cause != "assertion mismatch|test:"+full || !slices.Equal(incs[0].Affected, []int64{6354, 6359}) {
		t.Fatalf("clipped labels split the incident: %+v", incs)
	}
	add(6400, strings.Replace(event("tests/e2e-tailscale-tokenless-logout"), "mainworks: first failure: "+full+" failed.\n", "", 1))
	if incs = Triage(st, now, 2); len(incs) != 2 {
		t.Fatalf("a merely similar file merged: %+v", incs)
	}
}
