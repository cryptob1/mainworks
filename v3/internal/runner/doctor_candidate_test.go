package runner

import (
	"context"
	"os/exec"
	"strings"
	"testing"

	"mainworks.local/v3/internal/doctor"
	"mainworks.local/v3/internal/ledger"
)

// Candidate-only failure attribution: a failure that only the candidate has
// is returned to its own Builder as a normal rework, never to a repair on
// main and never to a separate feedback item.

// doctorGitIn runs one Git command in the fixture repository with stdin.
func doctorGitIn(t *testing.T, repo, stdin string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", append([]string{"--git-dir=" + repo,
		"-c", "user.email=test@local", "-c", "user.name=Test"}, args...)...)
	cmd.Stdin = strings.NewReader(stdin)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatal("git", args, err, string(out))
	}
	return strings.TrimSpace(string(out))
}

// doctorGit runs one Git command in the fixture repository.
func doctorGit(t *testing.T, repo string, args ...string) string {
	t.Helper()
	cmd := append([]string{"--git-dir=" + repo, "-c", "user.email=test@local", "-c", "user.name=Test"}, args...)
	out, err := exec.Command("git", cmd...).CombinedOutput()
	if err != nil {
		t.Fatal("git", args, err, string(out))
	}
	return strings.TrimSpace(string(out))
}

// doctorCandidateCommits builds two real commits in the fixture repository:
// a base and a candidate that adds docs/audit.md, like the incident.
func doctorCandidateCommits(t *testing.T, repo string) (base, candidate string) {
	t.Helper()
	empty := doctorGit(t, repo, "mktree")
	base = doctorGit(t, repo, "commit-tree", empty, "-m", "base")
	blob := doctorGitIn(t, repo, "presidential audit checklist\n", "hash-object", "-w", "--stdin")
	docs := doctorGitIn(t, repo, "100644 blob "+blob+"\taudit.md\n", "mktree")
	root := doctorGitIn(t, repo, "040000 tree "+docs+"\tdocs\n", "mktree")
	candidate = doctorGit(t, repo, "commit-tree", root, "-p", base, "-m", "candidate")
	return base, candidate
}

// doctorBaseRun records a Test Runner result on an exact revision, as the
// runner itself does when it tests that revision: the pass scope comes from
// the same doctorFullRunMark heuristic runner.go applies to real gate
// output, so a pass is marked as a full run only when its recorded output
// shows no test selection and no skipped check.
func doctorBaseRun(t *testing.T, ctx context.Context, s *ledger.Store, outcome, revision, detail string) {
	t.Helper()
	w, err := s.Create(ctx, "base evidence "+revision[:8], "criteria", 1, 0)
	if err != nil {
		t.Fatal(err)
	}
	doctorStep(t, ctx, s, w.ID, ledger.Result{Outcome: "passed", Head: "prev", Base: "m0"})
	doctorStep(t, ctx, s, w.ID, ledger.Result{Outcome: outcome, Base: "m0", Head: "prev", Candidate: revision, Detail: detail,
		FullRun: outcome == "passed" && doctorFullRunMark(detail)})
}

// doctorBaseSelectionRun records a selection-scoped Test Runner pass on an
// exact revision: the pass event carries no full-run mark, so it proves
// nothing about a check its selection never ran.
func doctorBaseSelectionRun(t *testing.T, ctx context.Context, s *ledger.Store, revision string) {
	t.Helper()
	w, err := s.Create(ctx, "base selection "+revision[:8], "criteria", 1, 0)
	if err != nil {
		t.Fatal(err)
	}
	doctorStep(t, ctx, s, w.ID, ledger.Result{Outcome: "passed", Head: "prev", Base: "m0"})
	doctorStep(t, ctx, s, w.ID, ledger.Result{Outcome: "passed", Base: "m0", Head: "prev", Candidate: revision,
		Detail: "Test Runner · build-1 · 1.2s\nRUN test · sh run · selected=1 \"tests/other.test.ts\"\nPASS test\n"})
}

// doctorCandidateFailing records two real verifying failures of one
// candidate, like the recurring failures triage flags.
func doctorCandidateFailing(t *testing.T, ctx context.Context, s *ledger.Store, title, base, candidate, detail string) ledger.Work {
	t.Helper()
	w, err := s.Create(ctx, title, "criteria", 1, 0)
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 2; i++ {
		doctorStep(t, ctx, s, w.ID, ledger.Result{Outcome: "passed", Head: "h1", Base: base})
		doctorStep(t, ctx, s, w.ID, ledger.Result{Outcome: "failed", Base: base, Head: "h1", Candidate: candidate, Detail: detail})
	}
	return doctorPreviewW(t, ctx, s, w.ID)
}

func doctorBriefList(t *testing.T, ctx context.Context, s *ledger.Store, prefix string) []ledger.Work {
	t.Helper()
	st, err := s.State(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var out []ledger.Work
	for _, w := range st.Work {
		if strings.HasPrefix(w.Title, prefix) {
			out = append(out, w)
		}
	}
	return out
}

func doctorClearBackoff(t *testing.T, dir string) {
	t.Helper()
	h, err := doctor.Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	for i := range h.Incidents {
		h.Incidents[i].NextAt = nil
	}
	if err = h.Save(dir); err != nil {
		t.Fatal(err)
	}
}

const doctorInventoryDetail = "Test Runner · build-1 · 1.2s · base b1 · submission · candidate\n" +
	"--- FAIL: TestDocsInventory\nThe README inventory test passed on the base and failed on this candidate: docs/audit.md is not listed\n"

// doctorReworkEvents counts the Factory Doctor rework events of one item.
func doctorReworkEvents(t *testing.T, ctx context.Context, s *ledger.Store, id int64) int {
	t.Helper()
	st, err := s.State(ctx)
	if err != nil {
		t.Fatal(err)
	}
	n := 0
	for _, e := range st.Events {
		if e.WorkID == id && e.Actor == "Factory Doctor" && strings.HasPrefix(e.Action, "rework") {
			n++
		}
	}
	return n
}

// doctorEscalatedTrue reports the authorized Lead escalation recorded on
// one work item.
func doctorLeadEscalated(t *testing.T, ctx context.Context, s *ledger.Store, id int64) bool {
	t.Helper()
	w := doctorPreviewW(t, ctx, s, id)
	return w.LeadEscalated
}

// A candidate-only failure is returned to its own Builder as a normal
// rework: the failed item carries the failing check, the base-passes
// evidence and the candidate path in the reason its next rework assignment
// reads; no repair item opens against main and no separate feedback item
// is commissioned.
func TestDoctorCandidateOnlyFailureReturnsToBuilder(t *testing.T) {
	ctx, s, p, dir := doctorSetup(t)
	base, cand := doctorCandidateCommits(t, p.Repo)
	doctorBaseRun(t, ctx, s, "passed", base, "")
	w := doctorCandidateFailing(t, ctx, s, "docs inventory", base, cand, doctorInventoryDetail)
	doctorScript(t, dir, `{"code":"docs-inventory","diagnosis":"The docs inventory test failed","action":"repair","repair_title":"Restore the docs inventory","repair_criteria":"Make the inventory test pass on main."}`)
	doctorPasses(t, ctx, s, p, 1)
	if n := doctorBriefList(t, ctx, s, "Restore the docs inventory"); len(n) != 0 {
		t.Fatal("a candidate-only failure opened a repair on main:", n)
	}
	if n := doctorBriefList(t, ctx, s, "Builder feedback for work "); len(n) != 0 {
		t.Fatal("a candidate-only failure commissioned a separate feedback item:", n)
	}
	after := doctorPreviewW(t, ctx, s, w.ID)
	if after.Stage != "rework" || after.Epoch != w.Epoch {
		t.Fatal("the failed item did not stay in its own Builder rework:", after.Stage, after.Epoch)
	}
	for _, want := range []string{"TestDocsInventory", "passed on base " + base, "docs/audit.md", cand, "candidate-only"} {
		if !strings.Contains(after.Reason, want) {
			t.Fatal("the rework reason lost evidence:", want, after.Reason)
		}
	}
	// A repeat of the same candidate-only failure buys nothing: no second
	// incident item, no repair, no duplicated rework note.
	doctorClearBackoff(t, p.DoctorDir)
	doctorPasses(t, ctx, s, p, 1)
	if n := doctorBriefList(t, ctx, s, "Restore the docs inventory"); len(n) != 0 {
		t.Fatal("the repeat opened a repair on main:", n)
	}
	if n := doctorBriefList(t, ctx, s, "Builder feedback for work "); len(n) != 0 {
		t.Fatal("the repeat bought a feedback item:", n)
	}
	if n := doctorReworkEvents(t, ctx, s, w.ID); n != 1 {
		t.Fatal("the repeat recorded another rework:", n)
	}
	if after := doctorPreviewW(t, ctx, s, w.ID); strings.Count(after.Reason, "candidate-only") != 1 {
		t.Fatal("the repeat duplicated the rework note:", after.Reason)
	}
}

// An unrelated recorded failure on main neither blocks the attribution of a
// candidate-only failure nor claims the same-check base evidence: the
// recorded full pass on the base and the changed path decide.
func TestDoctorUnrelatedBaseFailureDoesNotBlockAttribution(t *testing.T) {
	ctx, s, p, dir := doctorSetup(t)
	base, cand := doctorCandidateCommits(t, p.Repo)
	doctorBaseRun(t, ctx, s, "passed", base, "")
	doctorBaseRun(t, ctx, s, "failed", base, "Test Runner · build-1 · 1.2s\n--- FAIL: TestOther\nexpected 1, got 2\n")
	w := doctorCandidateFailing(t, ctx, s, "docs inventory", base, cand, doctorInventoryDetail)
	doctorScript(t, dir, `{"code":"docs-inventory","diagnosis":"The docs inventory test failed","action":"repair","repair_title":"Restore the docs inventory","repair_criteria":"Make the inventory test pass on main."}`)
	doctorPasses(t, ctx, s, p, 1)
	if n := doctorBriefList(t, ctx, s, "Restore the docs inventory"); len(n) != 0 {
		t.Fatal("an unrelated base failure sent a candidate-only failure to a repair on main:", n)
	}
	after := doctorPreviewW(t, ctx, s, w.ID)
	if after.Stage != "rework" || !strings.Contains(after.Reason, "candidate-only") {
		t.Fatal("the candidate-only failure was not returned to its own Builder:", after.Stage, after.Reason)
	}
}

// A failure that also occurs on the base still opens the repair, and the
// repair states the recorded, same-check base evidence.
func TestDoctorBaseFailureKeepsRepairWithEvidence(t *testing.T) {
	ctx, s, p, dir := doctorSetup(t)
	base, cand := doctorCandidateCommits(t, p.Repo)
	doctorBaseRun(t, ctx, s, "failed", base, "Test Runner · build-1 · 1.2s\n--- FAIL: TestDocsInventory\nalso fails on the base: docs/audit.md is not listed\n")
	doctorCandidateFailing(t, ctx, s, "docs inventory", base, cand, doctorInventoryDetail)
	doctorScript(t, dir, `{"code":"docs-inventory","diagnosis":"The docs inventory test failed","action":"repair","repair_title":"Restore the docs inventory","repair_criteria":"Make the inventory test pass on main."}`)
	doctorPasses(t, ctx, s, p, 1)
	briefs := doctorBriefList(t, ctx, s, "Restore the docs inventory")
	if len(briefs) != 1 {
		t.Fatal("a failure that also occurs on the base did not open its one repair:", briefs)
	}
	if !strings.Contains(briefs[0].Criteria, "Base evidence: the same check (TestDocsInventory) also failed on base "+base) {
		t.Fatal("the repair does not state the same-check base evidence:", briefs[0].Criteria)
	}
}

// Without a recorded base result the previous behavior stands unchanged: a
// repair opens, without invented base evidence.
func TestDoctorUnknownBaseResultKeepsExistingBehavior(t *testing.T) {
	ctx, s, p, dir := doctorSetup(t)
	base, cand := doctorCandidateCommits(t, p.Repo)
	doctorCandidateFailing(t, ctx, s, "docs inventory", base, cand, doctorInventoryDetail)
	doctorScript(t, dir, `{"code":"docs-inventory","diagnosis":"The docs inventory test failed","action":"repair","repair_title":"Restore the docs inventory","repair_criteria":"Make the inventory test pass on main."}`)
	doctorPasses(t, ctx, s, p, 1)
	briefs := doctorBriefList(t, ctx, s, "Restore the docs inventory")
	if len(briefs) != 1 {
		t.Fatal("an unknown base result did not keep the existing behavior:", briefs)
	}
	if strings.Contains(briefs[0].Criteria, "Base evidence") {
		t.Fatal("an unknown base result invented base evidence:", briefs[0].Criteria)
	}
	if n := doctorBriefList(t, ctx, s, "Builder feedback for work "); len(n) != 0 {
		t.Fatal("an unknown base result was attributed to the candidate:", n)
	}
}

// A base pass that the recorded failure does not connect to the candidate's
// changed files is not attribution: the repair opens and states the base
// evidence honestly.
func TestDoctorUnattributableFailureOpensRepairWithEvidence(t *testing.T) {
	ctx, s, p, dir := doctorSetup(t)
	base, cand := doctorCandidateCommits(t, p.Repo)
	doctorBaseRun(t, ctx, s, "passed", base, "")
	doctorCandidateFailing(t, ctx, s, "docs inventory", base, cand,
		"Test Runner · build-1 · 1.2s\n--- FAIL: TestDocsInventory\nexpected 1, got 2\n")
	doctorScript(t, dir, `{"code":"docs-inventory","diagnosis":"The docs inventory test failed","action":"repair","repair_title":"Restore the docs inventory","repair_criteria":"Make the inventory test pass on main."}`)
	doctorPasses(t, ctx, s, p, 1)
	briefs := doctorBriefList(t, ctx, s, "Restore the docs inventory")
	if len(briefs) != 1 {
		t.Fatal("an unattributable failure did not open its repair:", briefs)
	}
	if !strings.Contains(briefs[0].Criteria, "passed on base "+base) || !strings.Contains(briefs[0].Criteria, "not attributable") {
		t.Fatal("the repair does not state the base evidence:", briefs[0].Criteria)
	}
	if n := doctorBriefList(t, ctx, s, "Builder feedback for work "); len(n) != 0 {
		t.Fatal("an unattributable failure was sent back as rework:", n)
	}
}

// doctorBaselineDetail is the recorded output the gate itself writes for a
// failed Node selection check, in the bounded Node runner's real order:
// the child's complete spec output — including the ✖ failure block that
// names the changed path — first, then `mainworks: test file ended:`,
// then `not ok - <file>`, `  test at` and `  test file failed`, and the
// gate's own per-case BASELINE label, like the incident whose output said
// "The README inventory test passed on the base and failed on this
// candidate".
func doctorBaselineDetail(base, caseFile, verdict, note string) string {
	return "Test Runner · build-1 · 1.2s · base " + base[:12] + " · submission · candidate\n" +
		"✖ failing tests:\n\n" +
		note + "\n" +
		"mainworks: test file ended: " + caseFile + "\n" +
		"not ok - " + caseFile + "\n" +
		"  test at " + caseFile + ":1:1\n" +
		"  test file failed\n" +
		"BASELINE base=" + base[:12] + " check=test case=" + caseFile + " verdict=" + verdict + "\n" +
		"Repair new failures in the candidate. Track pre-existing failures on main.\n"
}

// A recorded BASELINE verdict=new decides the base result by itself: the
// incident shape where the gate compared the failing Node case with the
// base and recorded it as new, but the base revision never ran as some
// item's own candidate. The Node marker ties the failure to its case, the
// recorded verdict supplies the base-passes evidence, and the item goes
// back to its own Builder with no repair on main and no second test run.
func TestDoctorRecordedBaselineNewReturnsToBuilder(t *testing.T) {
	ctx, s, p, dir := doctorSetup(t)
	base, cand := doctorCandidateCommits(t, p.Repo)
	detail := doctorBaselineDetail(base, "tests/docs-inventory.test.ts", "new",
		"The README inventory test passed on the base and failed on this candidate: docs/audit.md is not listed")
	w := doctorCandidateFailing(t, ctx, s, "docs inventory", base, cand, detail)
	doctorScript(t, dir, `{"code":"docs-inventory","diagnosis":"The docs inventory test failed","action":"repair","repair_title":"Restore the docs inventory","repair_criteria":"Make the inventory test pass on main."}`)
	doctorPasses(t, ctx, s, p, 1)
	if n := doctorBriefList(t, ctx, s, "Restore the docs inventory"); len(n) != 0 {
		t.Fatal("a recorded verdict=new opened a repair on main:", n)
	}
	if n := doctorBriefList(t, ctx, s, "Builder feedback for work "); len(n) != 0 {
		t.Fatal("a recorded verdict=new commissioned a feedback item:", n)
	}
	after := doctorPreviewW(t, ctx, s, w.ID)
	if after.Stage != "rework" || after.Epoch != w.Epoch {
		t.Fatal("the item did not stay in its own Builder rework:", after.Stage, after.Epoch)
	}
	for _, want := range []string{"tests/docs-inventory.test.ts", "passed on base " + base, "verdict=new", "docs/audit.md", cand, "candidate-only"} {
		if !strings.Contains(after.Reason, want) {
			t.Fatal("the rework reason lost evidence:", want, after.Reason)
		}
	}
}

// A recorded verdict=pre-existing for the same Node case is a same-check
// base failure recorded by the gate itself: the repair opens and states
// that recorded evidence, and the failure is never misattributed to the
// candidate even though its output names a changed path.
func TestDoctorRecordedBaselinePreExistingKeepsRepair(t *testing.T) {
	ctx, s, p, dir := doctorSetup(t)
	base, cand := doctorCandidateCommits(t, p.Repo)
	detail := doctorBaselineDetail(base, "tests/docs-inventory.test.ts", "pre-existing",
		"also fails on the base: docs/audit.md is not listed")
	doctorCandidateFailing(t, ctx, s, "docs inventory", base, cand, detail)
	doctorScript(t, dir, `{"code":"docs-inventory","diagnosis":"The docs inventory test failed","action":"repair","repair_title":"Restore the docs inventory","repair_criteria":"Make the inventory test pass on main."}`)
	doctorPasses(t, ctx, s, p, 1)
	briefs := doctorBriefList(t, ctx, s, "Restore the docs inventory")
	if len(briefs) != 1 {
		t.Fatal("a recorded pre-existing failure did not open its one repair:", briefs)
	}
	want := "Base evidence: the same check (tests/docs-inventory.test.ts) also failed on base " + base
	if !strings.Contains(briefs[0].Criteria, want) {
		t.Fatal("the repair does not state the recorded same-check base evidence:", briefs[0].Criteria)
	}
	if n := doctorBriefList(t, ctx, s, "Builder feedback for work "); len(n) != 0 {
		t.Fatal("a same-check base failure was sent back as rework:", n)
	}
}

// A BASELINE label recorded for another case is not evidence about the
// failing one: without a recorded result for the failing case itself the
// previous behavior stands and the repair opens without invented evidence.
func TestDoctorBaselineForAnotherCaseIsNotAttribution(t *testing.T) {
	ctx, s, p, dir := doctorSetup(t)
	base, cand := doctorCandidateCommits(t, p.Repo)
	detail := doctorBaselineDetail(base, "tests/docs-inventory.test.ts", "unknown",
		"The README inventory test failed: docs/audit.md is not listed")
	detail += "BASELINE base=" + base[:12] + " check=test case=tests/other.test.ts verdict=new\n"
	doctorCandidateFailing(t, ctx, s, "docs inventory", base, cand, detail)
	doctorScript(t, dir, `{"code":"docs-inventory","diagnosis":"The docs inventory test failed","action":"repair","repair_title":"Restore the docs inventory","repair_criteria":"Make the inventory test pass on main."}`)
	doctorPasses(t, ctx, s, p, 1)
	briefs := doctorBriefList(t, ctx, s, "Restore the docs inventory")
	if len(briefs) != 1 {
		t.Fatal("a verdict about another case did not keep the existing behavior:", briefs)
	}
	if strings.Contains(briefs[0].Criteria, "Base evidence") {
		t.Fatal("another case's verdict was claimed as evidence:", briefs[0].Criteria)
	}
	if n := doctorBriefList(t, ctx, s, "Builder feedback for work "); len(n) != 0 {
		t.Fatal("another case's verdict attributed this failure:", n)
	}
}

// A recurrence of the same candidate-only failure at a later epoch: still
// no repair on main, no second incident item, and the item stays in its
// own Builder rework.
func TestDoctorCandidateOnlyRecurrenceBuysNothing(t *testing.T) {
	ctx, s, p, dir := doctorSetup(t)
	base, cand := doctorCandidateCommits(t, p.Repo)
	detail := doctorBaselineDetail(base, "tests/docs-inventory.test.ts", "new",
		"The README inventory test passed on the base and failed on this candidate: docs/audit.md is not listed")
	w := doctorCandidateFailing(t, ctx, s, "docs inventory", base, cand, detail)
	doctorScript(t, dir, `{"code":"docs-inventory","diagnosis":"The docs inventory test failed","action":"repair","repair_title":"Restore the docs inventory","repair_criteria":"Make the inventory test pass on main."}`)
	doctorPasses(t, ctx, s, p, 1)
	if n := doctorBriefList(t, ctx, s, "Restore the docs inventory"); len(n) != 0 {
		t.Fatal("the first failure opened a repair on main:", n)
	}
	// The candidate fails verification again at a later epoch, as the
	// recurring failures of 6389/6390/6398 did.
	doctorStep(t, ctx, s, w.ID, ledger.Result{Outcome: "passed", Head: "h1", Base: base})
	doctorStep(t, ctx, s, w.ID, ledger.Result{Outcome: "failed", Base: base, Head: "h1", Candidate: cand, Detail: detail})
	w = doctorPreviewW(t, ctx, s, w.ID)
	doctorClearBackoff(t, p.DoctorDir)
	doctorPasses(t, ctx, s, p, 1)
	if n := doctorBriefList(t, ctx, s, "Restore the docs inventory"); len(n) != 0 {
		t.Fatal("the recurrence opened a repair on main:", n)
	}
	if n := doctorBriefList(t, ctx, s, "Builder feedback for work "); len(n) != 0 {
		t.Fatal("the recurrence bought a feedback item:", n)
	}
	after := doctorPreviewW(t, ctx, s, w.ID)
	if after.Stage != "rework" {
		t.Fatal("the recurrence left its own Builder rework:", after.Stage, after.Epoch)
	}
	if !strings.Contains(after.Reason, "candidate-only") {
		t.Fatal("the recurrence lost its rework note:", after.Reason)
	}
	// The item is parked by its third failure: it is not dispatchable
	// automatically, so the return must go through the authorized Lead
	// decision path. That path records one escalation and advances the
	// epoch once; the item keeps its rework stage and its note, and the
	// escalation never buys a repair on main.
	if after.Parked() {
		if after.Epoch != w.Epoch+1 {
			t.Fatal("the parked candidate-only failure did not go through the authorized Lead decision:", w.Epoch, after.Epoch)
		}
		if !doctorLeadEscalated(t, ctx, s, w.ID) {
			t.Fatal("the authorized Lead decision did not record the escalation on the item")
		}
	} else {
		t.Fatal("the recurrence did not park the item; the parked-return path is untested")
	}
}

// doctorMixedDetail is the recorded output of one failed run with two
// failing Node checks, each carrying its own gate BASELINE verdict, in the
// bounded Node runner's real order: each file's spec block, its end marker
// and its `not ok` failure marker, before the gate's BASELINE label.
func doctorMixedDetail(base, verdictA, noteA, verdictB, noteB string) string {
	fileA, fileB := "tests/check-a.test.ts", "tests/check-b.test.ts"
	section := func(file, note, verdict string) string {
		return "✖ failing tests:\n\n" + note + "\n" +
			"mainworks: test file ended: " + file + "\n" +
			"not ok - " + file + "\n" +
			"  test at " + file + ":1:1\n" +
			"  test file failed\n" +
			"BASELINE base=" + base[:12] + " check=test case=" + file + " verdict=" + verdict + "\n"
	}
	return "Test Runner · build-1 · 1.2s · base " + base[:12] + " · submission · candidate\n" +
		section(fileA, noteA, verdictA) +
		section(fileB, noteB, verdictB) +
		"Repair new failures in the candidate. Track pre-existing failures on main.\n"
}

// One failed run with two failing checks routes per check: the check whose
// recorded BASELINE verdict is new goes back to its own Builder as rework,
// while the check whose base result is unknown keeps the repair on main —
// and is never listed as candidate-only in any note.
func TestDoctorMixedVerdictsRoutePerCheck(t *testing.T) {
	ctx, s, p, dir := doctorSetup(t)
	base, cand := doctorCandidateCommits(t, p.Repo)
	detail := doctorMixedDetail(base, "new",
		"The audit check passed on the base and failed on this candidate: docs/audit.md is not listed",
		"unknown", "expected 1, got 2")
	w := doctorCandidateFailing(t, ctx, s, "mixed run", base, cand, detail)
	doctorScript(t, dir, `{"code":"mixed","diagnosis":"Two checks failed","action":"repair","repair_title":"Restore the mixed checks","repair_criteria":"Make both checks pass on main."}`)
	doctorPasses(t, ctx, s, p, 1)
	briefs := doctorBriefList(t, ctx, s, "Restore the mixed checks")
	if len(briefs) != 1 {
		t.Fatal("the unknown-base check did not keep its repair on main:", briefs)
	}
	if strings.Contains(briefs[0].Criteria, "Base evidence") || strings.Contains(briefs[0].Criteria, "tests/check-a.test.ts") {
		t.Fatal("the repair claimed unrecorded or reworked evidence:", briefs[0].Criteria)
	}
	if n := doctorBriefList(t, ctx, s, "Builder feedback for work "); len(n) != 0 {
		t.Fatal("a mixed run bought a feedback item:", n)
	}
	after := doctorPreviewW(t, ctx, s, w.ID)
	if after.Stage != "rework" || after.Epoch != w.Epoch {
		t.Fatal("the candidate-only check did not stay in its own Builder rework:", after.Stage, after.Epoch)
	}
	for _, want := range []string{"tests/check-a.test.ts", "candidate-only", "docs/audit.md", cand} {
		if !strings.Contains(after.Reason, want) {
			t.Fatal("the rework reason lost evidence:", want, after.Reason)
		}
	}
	note := doctorNoteLine(after.Reason)
	if strings.Contains(note, "tests/check-b.test.ts") {
		t.Fatal("the unknown-base check was listed as candidate-only:", note)
	}
}

// doctorNoteLine returns the Factory Doctor rework note line of a reason.
func doctorNoteLine(reason string) string {
	for _, line := range strings.Split(reason, "\n") {
		if strings.Contains(line, "candidate-only") {
			return line
		}
	}
	return ""
}

// The reverse mix: a same-check base failure keeps its repair with its own
// recorded evidence, while the candidate-only check is returned to the
// Builder instead of riding into the repair on main.
func TestDoctorMixedPreExistingAndNewRouteSeparately(t *testing.T) {
	ctx, s, p, dir := doctorSetup(t)
	base, cand := doctorCandidateCommits(t, p.Repo)
	detail := doctorMixedDetail(base, "pre-existing",
		"also fails on the base: docs/audit.md is not listed",
		"new",
		"The audit check passed on the base and failed on this candidate: docs/audit.md is not listed")
	w := doctorCandidateFailing(t, ctx, s, "mixed run", base, cand, detail)
	doctorScript(t, dir, `{"code":"mixed","diagnosis":"Two checks failed","action":"repair","repair_title":"Restore the mixed checks","repair_criteria":"Make both checks pass on main."}`)
	doctorPasses(t, ctx, s, p, 1)
	briefs := doctorBriefList(t, ctx, s, "Restore the mixed checks")
	if len(briefs) != 1 {
		t.Fatal("the pre-existing failure did not open its one repair:", briefs)
	}
	want := "Base evidence: the same check (tests/check-a.test.ts) also failed on base " + base
	if !strings.Contains(briefs[0].Criteria, want) {
		t.Fatal("the repair does not state the pre-existing check's evidence:", briefs[0].Criteria)
	}
	after := doctorPreviewW(t, ctx, s, w.ID)
	for _, got := range []string{"tests/check-b.test.ts", "candidate-only", "passed on base " + base} {
		if !strings.Contains(after.Reason, got) {
			t.Fatal("the candidate-only check was not returned to its Builder:", got, after.Reason)
		}
	}
	if strings.Contains(doctorNoteLine(after.Reason), "tests/check-a.test.ts") {
		t.Fatal("the pre-existing check was listed as candidate-only:", doctorNoteLine(after.Reason))
	}
	if after.Stage != "rework" {
		t.Fatal("the item did not stay in Builder rework:", after.Stage)
	}
}

// A selection-scoped pass on the base revision is not a full pass: it never
// ran the failing check, so it is not base-passes evidence and the failure
// keeps the unknown-base repair behaviour.
func TestDoctorSelectionPassIsNotFullBasePass(t *testing.T) {
	ctx, s, p, dir := doctorSetup(t)
	base, cand := doctorCandidateCommits(t, p.Repo)
	doctorBaseSelectionRun(t, ctx, s, base)
	w := doctorCandidateFailing(t, ctx, s, "docs inventory", base, cand, doctorInventoryDetail)
	doctorScript(t, dir, `{"code":"docs-inventory","diagnosis":"The docs inventory test failed","action":"repair","repair_title":"Restore the docs inventory","repair_criteria":"Make the inventory test pass on main."}`)
	doctorPasses(t, ctx, s, p, 1)
	briefs := doctorBriefList(t, ctx, s, "Restore the docs inventory")
	if len(briefs) != 1 {
		t.Fatal("a selection-scoped base pass did not keep the existing repair:", briefs)
	}
	if strings.Contains(briefs[0].Criteria, "Base evidence") {
		t.Fatal("a selection-scoped pass was claimed as full-pass evidence:", briefs[0].Criteria)
	}
	if n := doctorBriefList(t, ctx, s, "Builder feedback for work "); len(n) != 0 {
		t.Fatal("a selection-scoped pass attributed the failure:", n)
	}
	if after := doctorPreviewW(t, ctx, s, w.ID); strings.Contains(after.Reason, "candidate-only") {
		t.Fatal("a selection-scoped pass returned the item as rework:", after.Reason)
	}
}

// The bounded Node runner's real ordering attributes the spec block — the
// ✖ failure that names the changed path — to its own `not ok` check, even
// though the block precedes the marker. Without this, a candidate-only Node
// failure would look unattributable and open a repair on main.
func TestDoctorCheckSectionsRealNodeOrder(t *testing.T) {
	detail := "Test Runner · build-1 · 1.2s\n" +
		"✖ failing tests:\n\n" +
		"The README inventory test passed on the base and failed on this candidate: docs/audit.md is not listed\n" +
		"mainworks: test file ended: tests/docs-inventory.test.ts\n" +
		"not ok - tests/docs-inventory.test.ts\n" +
		"  test at tests/docs-inventory.test.ts:1:1\n" +
		"  test file failed\n" +
		"BASELINE base=abc123def456 check=test case=tests/docs-inventory.test.ts verdict=new\n" +
		"Repair new failures in the candidate.\n"
	checks := doctorCheckSections(detail)
	if len(checks) != 1 {
		t.Fatal("real Node output did not yield exactly one check:", checks)
	}
	if checks[0].Check != "tests/docs-inventory.test.ts" {
		t.Fatal("wrong check name:", checks[0].Check)
	}
	if !strings.Contains(checks[0].Detail, "docs/audit.md") {
		t.Fatal("the spec block naming the changed path was not attributed to the check:", checks[0].Detail)
	}
	// A Go failure keeps its own section, and the two checks never share
	// each other's lines.
	goDetail := "--- FAIL: TestGo\nnamed docs/other.md\nBASELINE base=x check=go case=TestGo verdict=new\n"
	gchecks := doctorCheckSections(goDetail)
	if len(gchecks) != 1 || gchecks[0].Check != "TestGo" || !strings.Contains(gchecks[0].Detail, "docs/other.md") {
		t.Fatal("Go section attribution broke:", gchecks)
	}
}

// Real `go test` output for a failing subtest nests an indented marker
// under its parent, and the assertion naming the changed path follows the
// subtest. The parent marker must not open a second, evidence-free check:
// that would route the parent to a repair on main while its subtest went to
// rework — exactly the 6389/6390/6398 outcome. Both markers fold into one
// check carrying the whole evidence.
func TestDoctorCheckSectionsNestedGoSubtest(t *testing.T) {
	detail := "Test Runner · build-1 · 1.2s\n" +
		"--- FAIL: TestDocsInventory (0.00s)\n" +
		"    --- FAIL: TestDocsInventory/readme (0.00s)\n" +
		"        inventory_test.go:12: docs/audit.md is not listed\n" +
		"FAIL\n"
	checks := doctorCheckSections(detail)
	if len(checks) != 1 {
		t.Fatal("nested Go subtests did not fold into one check:", checks)
	}
	if checks[0].Check != "TestDocsInventory" {
		t.Fatal("wrong check name:", checks[0].Check)
	}
	if !strings.Contains(checks[0].Detail, "TestDocsInventory/readme") {
		t.Fatal("the parent section lost the subtest marker:", checks[0].Detail)
	}
	if !strings.Contains(checks[0].Detail, "docs/audit.md") {
		t.Fatal("the parent section lost the subtest's evidence:", checks[0].Detail)
	}
}

// The full Doctor path with nested Go subtest output: the recorded base
// pass plus the subtest's changed path make the one check candidate-only,
// so the item returns to its own Builder and no repair opens on main. With
// the subtest folded out, the evidence-free parent used to open exactly the
// forbidden repair.
func TestDoctorNestedGoSubtestCandidateOnlyReturnsToBuilder(t *testing.T) {
	ctx, s, p, dir := doctorSetup(t)
	base, cand := doctorCandidateCommits(t, p.Repo)
	doctorBaseRun(t, ctx, s, "passed", base, "")
	detail := "Test Runner · build-1 · 1.2s\n" +
		"--- FAIL: TestDocsInventory (0.00s)\n" +
		"    --- FAIL: TestDocsInventory/readme (0.00s)\n" +
		"        inventory_test.go:12: docs/audit.md is not listed\n" +
		"FAIL\n"
	w := doctorCandidateFailing(t, ctx, s, "docs inventory", base, cand, detail)
	doctorScript(t, dir, `{"code":"docs-inventory","diagnosis":"The docs inventory test failed","action":"repair","repair_title":"Restore the docs inventory","repair_criteria":"Make the inventory test pass on main."}`)
	doctorPasses(t, ctx, s, p, 1)
	if n := doctorBriefList(t, ctx, s, "Restore the docs inventory"); len(n) != 0 {
		t.Fatal("a nested Go subtest failure opened a repair on main:", n)
	}
	if n := doctorBriefList(t, ctx, s, "Builder feedback for work "); len(n) != 0 {
		t.Fatal("a nested Go subtest failure commissioned a feedback item:", n)
	}
	after := doctorPreviewW(t, ctx, s, w.ID)
	if after.Stage != "rework" || after.Epoch != w.Epoch {
		t.Fatal("the item did not stay in its own Builder rework:", after.Stage, after.Epoch)
	}
	for _, want := range []string{"TestDocsInventory", "candidate-only", "passed on base " + base, "docs/audit.md"} {
		if !strings.Contains(after.Reason, want) {
			t.Fatal("the rework reason lost evidence:", want, after.Reason)
		}
	}
}

// Two consecutive failing Node files in one check, in the real gate order:
// each file's spec block, its `mainworks: test file ended:` line, its `not
// ok` marker and its runner lines, and only after the whole check the
// gate's two BASELINE labels together. Only file B's failure text names a
// candidate-changed path. Each file must be routed by its own evidence:
// B's section holds the path and A's holds none of it, which the current
// section builder got wrong by appending every later line to A.
func TestDoctorCheckSectionsRealNodeMultiFile(t *testing.T) {
	base := "abc123def456"
	fileA, fileB := "tests/check-a.test.ts", "tests/check-b.test.ts"
	section := func(file, note string) string {
		return "✖ failing tests:\n\n" + note + "\n" +
			"mainworks: test file ended: " + file + "\n" +
			"not ok - " + file + "\n" +
			"  test at " + file + ":1:1\n" +
			"  test file failed\n"
	}
	detail := "Test Runner · build-1 · 1.2s · base " + base + " · submission · candidate\n" +
		section(fileA, "The audit check passed on the base and failed on this candidate") +
		section(fileB, "The README inventory test passed on the base and failed on this candidate: docs/audit.md is not listed") +
		"BASELINE base=" + base + " check=test case=" + fileA + " verdict=new\n" +
		"BASELINE base=" + base + " check=test case=" + fileB + " verdict=new\n" +
		"Repair new failures in the candidate.\n"
	checks := doctorCheckSections(detail)
	if len(checks) != 2 {
		t.Fatal("two failing Node files did not yield two checks:", checks)
	}
	if checks[0].Check != fileA || checks[1].Check != fileB {
		t.Fatal("wrong check names:", checks[0].Check, checks[1].Check)
	}
	if strings.Contains(checks[0].Detail, "docs/audit.md") || strings.Contains(checks[0].Detail, fileB) || strings.Contains(checks[0].Detail, "inventory") {
		t.Fatal("file B's evidence leaked into file A's section:", checks[0].Detail)
	}
	if !strings.Contains(checks[1].Detail, "docs/audit.md") {
		t.Fatal("file B's section lost its own failure text:", checks[1].Detail)
	}
	if !strings.Contains(checks[1].Detail, "mainworks: test file ended: "+fileB) || !strings.Contains(checks[1].Detail, "test file failed") {
		t.Fatal("file B's section lost its runner lines:", checks[1].Detail)
	}
	// The BASELINE labels at the end are no check's detail.
	for _, c := range checks {
		if strings.Contains(c.Detail, "BASELINE ") {
			t.Fatal("a BASELINE label leaked into a check's detail:", c.Detail)
		}
	}
}

// doctorFullRunMark reads real gate output: a selection lane and a skipped
// path-gated check each deny the full-run mark, while a plain full-suite
// pass and unrelated detail keep it.
func TestDoctorFullRunMarkReadsRealGateOutput(t *testing.T) {
	full := "mw-gate · build-1 · 1.2s\nRUN premerge · 3 checks · ok\nPASS test\n"
	if !doctorFullRunMark(full) {
		t.Fatal("a plain full-suite pass was denied the full-run mark:", full)
	}
	selection := full + "RUN test · sh run · selected=1 \"tests/other.test.ts\"\n"
	if doctorFullRunMark(selection) {
		t.Fatal("a selection-scoped pass got the full-run mark:", selection)
	}
	skipped := "mw-gate · build-1 · 1.2s\nSKIP docs-inventory (no matching path)\nRUN premerge · ok\nPASS test\n"
	if doctorFullRunMark(skipped) {
		t.Fatal("a pass that skipped a path-gated check got the full-run mark:", skipped)
	}
	if doctorFullRunMark(full + "\nSKIP deploy-smoke (no matching path)\n") {
		t.Fatal("a later SKIP line after the pass got the full-run mark")
	}
}

// A base pass whose gate run skipped the failing check for path gating is
// not a full pass: it never ran the failing check, so it is not base-passes
// evidence and the failure keeps the unknown-base repair behaviour.
func TestDoctorPathSkippedPassIsNotFullBasePass(t *testing.T) {
	ctx, s, p, dir := doctorSetup(t)
	base, cand := doctorCandidateCommits(t, p.Repo)
	doctorBaseRun(t, ctx, s, "passed", base,
		"mw-gate · build-1 · 1.2s\nSKIP docs-inventory (no matching path)\nRUN premerge · ok\nPASS test\n")
	w := doctorCandidateFailing(t, ctx, s, "docs inventory", base, cand, doctorInventoryDetail)
	doctorScript(t, dir, `{"code":"docs-inventory","diagnosis":"The docs inventory test failed","action":"repair","repair_title":"Restore the docs inventory","repair_criteria":"Make the inventory test pass on main."}`)
	doctorPasses(t, ctx, s, p, 1)
	briefs := doctorBriefList(t, ctx, s, "Restore the docs inventory")
	if len(briefs) != 1 {
		t.Fatal("a path-skipped base pass did not keep the existing repair:", briefs)
	}
	if strings.Contains(briefs[0].Criteria, "Base evidence") {
		t.Fatal("a path-skipped pass was claimed as full-pass evidence:", briefs[0].Criteria)
	}
	if n := doctorBriefList(t, ctx, s, "Builder feedback for work "); len(n) != 0 {
		t.Fatal("a path-skipped pass attributed the failure:", n)
	}
	if after := doctorPreviewW(t, ctx, s, w.ID); strings.Contains(after.Reason, "candidate-only") {
		t.Fatal("a path-skipped pass returned the item as rework:", after.Reason)
	}
}

func TestIntermittentValidationFailuresAttribution(t *testing.T) {
	ctx := t.Context()
	_, _, p, _ := doctorSetup(t)
	empty := doctorGit(t, p.Repo, "mktree")
	base := doctorGit(t, p.Repo, "commit-tree", empty, "-m", "base")
	subBlob := doctorGitIn(t, p.Repo, "package sub\n", "hash-object", "-w", "--stdin")
	subTree := doctorGitIn(t, p.Repo, "100644 blob "+subBlob+"\tfoo_test.go\n", "mktree")
	internalTree := doctorGitIn(t, p.Repo, "040000 tree "+subTree+"\tsub\n", "mktree")
	v3Tree := doctorGitIn(t, p.Repo, "040000 tree "+internalTree+"\tinternal\n", "mktree")
	rootTree := doctorGitIn(t, p.Repo, "040000 tree "+v3Tree+"\tv3\n", "mktree")
	cand := doctorGit(t, p.Repo, "commit-tree", rootTree, "-p", base, "-m", "add nested test")

	// Case 1: Candidate modified v3/internal/sub/foo_test.go, and go test output
	// reports bare filename `foo_test.go:42:` under package v3/internal/sub.
	// Must be attributed as touched -> no intermittent failure returned.
	touchedDetail := "Test Runner · build-1 · 1.2s · base " + base[:12] + " · submission " + cand[:12] + " · candidate " + cand[:12] + "\n" +
		"--- FAIL: TestFoo (0.00s)\n" +
		"    foo_test.go:42: unexpected value\n" +
		"FAIL\n" +
		"FAIL\tmainworks.local/v3/internal/sub\t0.012s\n"
	if got := p.intermittentValidationFailures(ctx, base, cand, touchedDetail); len(got) != 0 {
		t.Fatalf("expected no intermittent failure for touched nested test, got: %+v", got)
	}

	// Case 2: Same bare filename foo_test.go, but failing in a DIFFERENT package
	// (v3/internal/other) that the candidate did not touch.
	// Must be attributed as untouched intermittent failure.
	otherPkgDetail := "--- FAIL: TestOtherFoo (0.00s)\n" +
		"    foo_test.go:42: transient network glitch\n" +
		"FAIL\n" +
		"FAIL\tmainworks.local/v3/internal/other\t0.015s\n"
	if got := p.intermittentValidationFailures(ctx, base, cand, otherPkgDetail); len(got) != 1 || got[0].Check != "TestOtherFoo" {
		t.Fatalf("expected 1 intermittent failure for TestOtherFoo in untouched package, got: %+v", got)
	}

	// Case 3: Standard go test output without package line, failing in an
	// untouched file bar_test.go -> still triggers attribution.
	untouchedDetail := "--- FAIL: TestBar (0.00s)\n" +
		"    bar_test.go:10: flake\n" +
		"FAIL\n"
	if got := p.intermittentValidationFailures(ctx, base, cand, untouchedDetail); len(got) != 1 || got[0].Check != "TestBar" {
		t.Fatalf("expected 1 intermittent failure for untouched TestBar, got: %+v", got)
	}

	// Case 4: Bare filename foo_test.go without package line -> matches changed
	// file's base name -> touched, no intermittent failure returned.
	bareDetail := "--- FAIL: TestFoo (0.00s)\n" +
		"    foo_test.go:42: unexpected value\n" +
		"FAIL\n"
	if got := p.intermittentValidationFailures(ctx, base, cand, bareDetail); len(got) != 0 {
		t.Fatalf("expected no intermittent failure for bare filename matching changed file, got: %+v", got)
	}
}
