package runner

import (
	"path/filepath"
	"strings"
	"testing"

	"mainworks.local/v3/internal/doctor"
)

const clippedFullPath = "tests/e2e-tailscale-tokenless-login-pinned.test.ts"

// clippedRunnerLog mirrors events 32921 (#6354) and 32950 (#6359): the
// complete failing file outcome and its location, then a later TAP line
// clipped before the extension.
func clippedRunnerLog(label string) string {
	return "Test Runner · runner-1 · 4m · base b1 · submission · candidate\n... output omitted ...\n" +
		"  test at " + clippedFullPath + ":1:1\n  AssertionError [ERR_ASSERTION]: saved setting\n  expected: 'tokenless'\n  actual: 'token'\n" +
		"mainworks: first failure: " + clippedFullPath + " failed.\nnot ok - " + label + "\n"
}

// #6363 and #6364: the two clipped labels of one failure drive the Doctor
// loop to exactly one investigation and one commissioned repair, also on a
// competing loop with a fresh history. A merely similar file is its own
// incident and gets its own repair.
func TestDoctorClippedTapLabelsCommissionOneRepair(t *testing.T) {
	ctx, s, p, dir := doctorSetup(t)
	doctorScript(t, dir, `{"code":"saved-setting","diagnosis":"d","action":"repair","repair_title":"Fix the tokenless saved setting","repair_criteria":"Keep the tokenless setting saved."}`)
	first := doctorFailing(t, ctx, s, "clipped login", clippedRunnerLog("tests/e2e-tailscale-tokenless-login"))
	second := doctorFailing(t, ctx, s, "clipped login hyphen", clippedRunnerLog("tests/e2e-tailscale-tokenless-login-"))
	doctorPasses(t, ctx, s, p, 3)
	other := p
	other.DoctorDir = filepath.Join(dir, "history2")
	doctorPasses(t, ctx, s, other, 2)
	if n := doctorBriefs(t, ctx, s, "Fix the tokenless saved setting"); n != 1 {
		t.Fatal("clipped labels of one failure commissioned", n, "repairs")
	}
	got := doctorRequests(t, dir)
	if len(got) != 1 {
		t.Fatal("expected one shared investigation, got", len(got))
	}
	r := got[0]
	if r.Cause != "assertion mismatch|test:"+clippedFullPath || len(r.Related) != 2 || r.Task != first.ID ||
		r.Related[0] != first.ID || r.Related[1] != second.ID {
		t.Fatalf("the request lost the shared full-path identity: %+v", r)
	}
	if !strings.Contains(r.Summary, "Failing test: "+clippedFullPath+"\n") {
		t.Fatalf("the diagnosis lost the complete path:\n%s", r.Summary)
	}
	h, err := doctor.Load(p.DoctorDir)
	if err != nil || len(h.Incidents) != 1 || h.Incidents[0].Repair == 0 {
		t.Fatal("the shared repair was not linked once:", h, err)
	}
	h2, err := doctor.Load(other.DoctorDir)
	if err != nil || len(h2.Incidents) != 1 || h2.Incidents[0].Repair != h.Incidents[0].Repair {
		t.Fatal("the competing loop did not adopt the one repair:", h2, err)
	}

	// Negative control: a merely similar clipped file without its own
	// complete outcome never merges by prefix and stays its own incident.
	similar := strings.Replace(clippedRunnerLog("tests/e2e-tailscale-tokenless-logout"), "mainworks: first failure: "+clippedFullPath+" failed.\n", "", 1)
	doctorFailing(t, ctx, s, "similar logout", similar)
	doctorPasses(t, ctx, s, p, 2)
	if n := doctorBriefs(t, ctx, s, "Fix the tokenless saved setting"); n != 2 {
		t.Fatal("a merely similar file did not get its own repair:", n)
	}
	got = doctorRequests(t, dir)
	if len(got) != 2 {
		t.Fatal("expected a second investigation for the similar file, got", len(got))
	}
	if got[1].Cause == got[0].Cause || len(got[1].Related) != 1 {
		t.Fatalf("the similar file merged into the clipped incident: %+v", got[1])
	}
}
