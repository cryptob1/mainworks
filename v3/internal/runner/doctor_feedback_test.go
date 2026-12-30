package runner

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"mainworks.local/v3/internal/doctor"
	"mainworks.local/v3/internal/ledger"
)

// Feedback for one unchanged failure is commissioned once: #6183, #6186 and
// #6189 were three feedback briefs for the same conflict on #6100, and #6045
// bought #6200, #6201 and #6204 even after #6201 went live.
const doctorFeedbackReply = `{"code":"submission-conflict","diagnosis":"the submission conflicts with main in the wrapper","suggested_fix":"rebase the wrapper change","regression_check":"merge onto main twice","action":"feedback"}`

// The same failure diagnosed under another label on a later call.
const doctorFeedbackRelabeled = `{"code":"wrapper-merge-drift","diagnosis":"the wrapper change drifted from main","suggested_fix":"rebuild the wrapper on main","regression_check":"merge onto main twice","action":"feedback"}`

// A feedback brief failing its own checks, apart from the source failure.
const doctorFeedbackOwnFailure = "Test Runner · build-1 · 1.2s · base b1 · submission · candidate\n--- FAIL: TestFeedbackBrief\nexpected 3, got 4\n"

const doctorFeedbackTitle = "Builder feedback for work"

// doctorFeedbackBrief checks how many feedback briefs exist and returns the newest.
func doctorFeedbackBrief(t *testing.T, ctx context.Context, s *ledger.Store, want int) int64 {
	t.Helper()
	st, err := s.State(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var newest int64
	n := 0
	for _, w := range st.Work {
		if strings.HasPrefix(w.Title, doctorFeedbackTitle) {
			n++
			newest = max(newest, w.ID)
		}
	}
	if n != want {
		t.Fatalf("expected %d feedback briefs, got %d", want, n)
	}
	return newest
}

func doctorFeedbackRecord(t *testing.T, h *doctor.History, key string) *doctor.IncidentRecord {
	t.Helper()
	for i := range h.Incidents {
		if h.Incidents[i].Key == key {
			return &h.Incidents[i]
		}
	}
	t.Fatal("no incident record for the key")
	return nil
}

// doctorFeedbackFirst commissions the first feedback brief for a failing item.
func doctorFeedbackFirst(t *testing.T, ctx context.Context, s *ledger.Store, p Project, w ledger.Work, at time.Time) int64 {
	t.Helper()
	st, inc := doctorIncidentFor(t, ctx, s, w.ID)
	h := &doctor.History{}
	if err := p.doctorIncident(ctx, s, h, st, inc, at); err != nil {
		t.Fatal(err)
	}
	if rec := doctorFeedbackRecord(t, h, inc.Key); rec.Outcome != doctor.OutcomeRepairing || rec.Repair == 0 {
		t.Fatalf("the first feedback was not commissioned: %+v", rec)
	}
	return doctorFeedbackBrief(t, ctx, s, 1)
}

// doctorConflictPark returns the unchanged submission h1 to its Builder with
// a real early conflict against each main in turn. Three conflicts park it.
func doctorConflictPark(t *testing.T, ctx context.Context, s *ledger.Store, id int64, bases ...string) ledger.Work {
	t.Helper()
	for _, base := range bases {
		doctorStep(t, ctx, s, id, ledger.Result{Outcome: "passed", Head: "h1", Base: "b1"})
		if err := s.ConflictObserved(ctx, doctorPreviewW(t, ctx, s, id), base, []string{"wrapper.go"}); err != nil {
			t.Fatal("test precondition: the conflict must be recorded:", err)
		}
	}
	w := doctorPreviewW(t, ctx, s, id)
	if !w.NeedsLead() || w.Conflicts < 3 {
		t.Fatal("test precondition: repeated conflicts must park the work", w.Stage, w.Conflicts)
	}
	return w
}

// doctorConflictParked creates work parked by repeated conflicts alone.
func doctorConflictParked(t *testing.T, ctx context.Context, s *ledger.Store, title string) ledger.Work {
	t.Helper()
	w, err := s.Create(ctx, title, "criteria", 1, 0)
	if err != nil {
		t.Fatal(err)
	}
	return doctorConflictPark(t, ctx, s, w.ID, "b1", "b2", "b3")
}

// The name binds source work, submission and failure, never main or the label.
func TestDoctorFeedbackGoalBindsSubmissionAndFailure(t *testing.T) {
	w := ledger.Work{ID: 6100, Head: "h1", Base: "b1", Epoch: 4, Reason: ledger.ConflictReason("1234567abc", "h1", []string{"wrapper.go"})}
	moved := w
	moved.Base, moved.Epoch = "b2", 9
	moved.Reason = ledger.ConflictReason("89abcdef01", "h1", []string{"wrapper.go"})
	if doctorFeedbackGoal(moved) != doctorFeedbackGoal(w) {
		t.Fatal("main movement under an unchanged submission and conflict changed the feedback name")
	}
	changed, distinct, other := w, w, w
	changed.Head = "h2"
	distinct.Reason = ledger.ConflictReason("1234567abc", "h1", []string{"gate.go"})
	other.ID = 6101
	for _, c := range []ledger.Work{changed, distinct, other} {
		if doctorFeedbackGoal(c) == doctorFeedbackGoal(w) {
			t.Fatalf("a new submission, failure or work kept the feedback name: %+v", c)
		}
	}
}

// Held and header-only failures can carry no stable signature. Distinct
// blocks never collapse onto one name, and empty evidence binds the epoch.
func TestDoctorFeedbackGoalKeepsDistinctEmptySignatures(t *testing.T) {
	held := ledger.Work{ID: 7, Head: "h1", Epoch: 3, Attention: doctorFixtureBoiler, Reason: "Interactive QA · blocked · Missing inbound fixture"}
	if ledger.FailureSignature(held.Reason) != "" {
		t.Fatal("test precondition: the hold reason must carry no failure signature")
	}
	pairs := [][2]ledger.Work{
		{held, {ID: 7, Head: "h1", Epoch: 3, Attention: doctorFixtureBoiler, Reason: "Interactive QA · blocked · Login page never rendered"}},
		{{ID: 7, Head: "h1", Epoch: 3, Attention: "Preview server never started"}, {ID: 7, Head: "h1", Epoch: 3, Attention: "Fixture upload was rejected"}},
		{{ID: 7, Head: "h1", Epoch: 3, Reason: "Test Runner · build-1 · 1.2s · base b1 · submission · candidate"}, {ID: 7, Head: "h1", Epoch: 3, Reason: "Code Reviewer · build-2 · 3s · base b1 · submission · candidate"}},
		{{ID: 7, Head: "h1", Epoch: 3}, {ID: 7, Head: "h1", Epoch: 4}},
	}
	for i, pair := range pairs {
		if doctorFeedbackGoal(pair[0]) == doctorFeedbackGoal(pair[1]) {
			t.Fatalf("distinct failures %d collapsed onto one feedback name", i)
		}
	}
}

// A conflict ends its occurrence like a failure: a repair live before the
// latest conflict is stale and never remediates, one live after it does.
func TestDoctorConflictBindsRemediation(t *testing.T) {
	t0 := time.Now()
	ev := func(id int64, action, stage string, at time.Time) ledger.Event {
		return ledger.Event{WorkID: id, Action: action, Stage: stage, At: at}
	}
	w := ledger.Work{ID: 1, Stage: "rework", Conflicts: 3}
	st := ledger.State{Events: []ledger.Event{ev(1, "conflict", "rework", t0)}}
	if parkedRemediationVerified(st, w, 9, "live") {
		t.Fatal("a repair that never went live remediated a conflict")
	}
	st.Events = append(st.Events, ev(9, "passed", "live", t0.Add(time.Minute)))
	if !parkedRemediationVerified(st, w, 9, "live") || doctorRepairStale(st, 1, 9) {
		t.Fatal("a repair live after the only conflict did not remediate it")
	}
	// An older failure, the repair, then a newer conflict.
	st = ledger.State{Events: []ledger.Event{ev(1, "failed", "rework", t0), ev(9, "passed", "live", t0.Add(time.Minute)), ev(1, "conflict", "rework", t0.Add(2*time.Minute))}}
	if parkedRemediationVerified(st, w, 9, "live") {
		t.Fatal("a repair live before the newer conflict was treated as remediation")
	}
	if !doctorRepairStale(st, 1, 9) {
		t.Fatal("a repair live before the newer conflict kept its link")
	}
}

// A host namespace fault stays an operator escalation: a feedback answer
// never commissions a Builder brief for it.
func TestDoctorFeedbackHostFaultStillEscalates(t *testing.T) {
	ctx, s, p, dir := doctorSetup(t)
	doctorScript(t, dir, doctorFeedbackReply)
	w := doctorFailing(t, ctx, s, "host fault source", doctorBwrap)
	st, inc := doctorIncidentFor(t, ctx, s, w.ID)
	h := &doctor.History{}
	if err := p.doctorIncident(ctx, s, h, st, inc, time.Now()); err != nil {
		t.Fatal(err)
	}
	doctorFeedbackBrief(t, ctx, s, 0)
	if rec := doctorFeedbackRecord(t, h, inc.Key); rec.Outcome != doctor.OutcomeEscalated {
		t.Fatalf("the host fault was not escalated: %+v", rec)
	}
}

// An unchanged failure across main movement, a restart and a changed
// diagnosis label reuses the live feedback brief and records the blocker
// instead of buying a second brief.
func TestDoctorFeedbackUnchangedFailureAcrossMainMovement(t *testing.T) {
	ctx, s, p, dir := doctorSetup(t)
	doctorScript(t, dir, doctorFeedbackReply)
	w := doctorFailing(t, ctx, s, "failure source", doctorHelper)
	start := time.Now()
	brief := doctorFeedbackFirst(t, ctx, s, p, w, start)
	doctorLive(t, ctx, s, brief)
	// Main moves under the same submission and the same failure recurs.
	doctorStep(t, ctx, s, w.ID, ledger.Result{Outcome: "passed", Head: "h1", Base: "b2"})
	doctorStep(t, ctx, s, w.ID, ledger.Result{Outcome: "failed", Detail: doctorHelper})
	parked := doctorPreviewW(t, ctx, s, w.ID)
	// A restarted Coordinator starts with a fresh history, and the doctor
	// names the same failure with another label.
	doctorScript(t, dir, doctorFeedbackRelabeled)
	h := &doctor.History{}
	st, inc := doctorIncidentFor(t, ctx, s, w.ID)
	if err := p.doctorIncident(ctx, s, h, st, inc, start.Add(3*time.Hour)); err != nil {
		t.Fatal(err)
	}
	if got := doctorRequests(t, dir); len(got) != 2 {
		t.Fatal("the recurrence was not asked once:", len(got))
	}
	doctorFeedbackBrief(t, ctx, s, 1)
	rec := doctorFeedbackRecord(t, h, inc.Key)
	if rec.Outcome != doctor.OutcomeObserved || rec.Repair != brief || !strings.Contains(rec.Note, "went live") {
		t.Fatalf("the blocker was not recorded on the reused link: %+v", rec)
	}
	if after := doctorPreviewW(t, ctx, s, w.ID); after.Epoch != parked.Epoch || after.Stage != parked.Stage {
		t.Fatal("an unverified feedback brief changed the source work")
	}
	if again := doctorPreviewW(t, ctx, s, brief); again.Stage != "live" {
		t.Fatal("the live brief was reissued or changed:", again.Stage)
	}
	// A further pass on the same occurrence buys no new brief either.
	if err := p.doctorIncident(ctx, s, h, st, inc, start.Add(4*time.Hour)); err != nil && !errors.Is(err, ErrDoctorSkip) {
		t.Fatal(err)
	}
	doctorFeedbackBrief(t, ctx, s, 1)
}

// #6100: an unchanged conflict parked by real early conflict checks, never
// by a failed check, keeps its one feedback brief after main moves and the
// submission conflicts on the same path again, even with a fresh history
// and a relabeled diagnosis. The brief that went live before the newer
// conflict is no remediation: the blocker is recorded and nothing resumes.
func TestDoctorFeedbackUnchangedConflictAcrossMainMovement(t *testing.T) {
	ctx, s, p, dir := doctorSetup(t)
	doctorScript(t, dir, doctorFeedbackReply)
	w := doctorConflictParked(t, ctx, s, "conflict source")
	start := time.Now()
	brief := doctorFeedbackFirst(t, ctx, s, p, w, start)
	doctorLive(t, ctx, s, brief)
	// Main moves on; an operator retry rebuilds the same submission, which
	// conflicts on the same path against every newer main and parks again.
	parked := doctorConflictPark(t, ctx, s, w.ID, "b4", "b5", "b6")
	doctorScript(t, dir, doctorFeedbackRelabeled)
	h := &doctor.History{}
	st, inc := doctorIncidentFor(t, ctx, s, w.ID)
	if err := p.doctorIncident(ctx, s, h, st, inc, start.Add(3*time.Hour)); err != nil {
		t.Fatal(err)
	}
	if got := doctorRequests(t, dir); len(got) != 2 {
		t.Fatal("the recurring conflict was not asked once:", len(got))
	}
	doctorFeedbackBrief(t, ctx, s, 1)
	rec := doctorFeedbackRecord(t, h, inc.Key)
	if rec.Outcome != doctor.OutcomeObserved || rec.Repair != brief || !strings.Contains(rec.Note, "went live") {
		t.Fatalf("the conflict blocker was not recorded on the reused link: %+v", rec)
	}
	if after := doctorPreviewW(t, ctx, s, w.ID); after.Epoch != parked.Epoch || after.Stage != parked.Stage {
		t.Fatal("an unremediated conflict resumed the source work")
	}
	if again := doctorPreviewW(t, ctx, s, brief); again.Stage != "live" {
		t.Fatal("the live brief was reissued or changed:", again.Stage)
	}
}

// A new submission is new work for the Builder: its feedback is commissioned.
func TestDoctorFeedbackChangedSubmissionCommissionsAgain(t *testing.T) {
	ctx, s, p, dir := doctorSetup(t)
	doctorScript(t, dir, doctorFeedbackReply)
	w := doctorFailing(t, ctx, s, "resubmitted source", doctorHelper)
	start := time.Now()
	first := doctorFeedbackFirst(t, ctx, s, p, w, start)
	doctorLive(t, ctx, s, first)
	doctorStep(t, ctx, s, w.ID, ledger.Result{Outcome: "passed", Head: "h2", Base: "b1"})
	doctorStep(t, ctx, s, w.ID, ledger.Result{Outcome: "failed", Detail: doctorHelper})
	h := &doctor.History{}
	st, inc := doctorIncidentFor(t, ctx, s, w.ID)
	if err := p.doctorIncident(ctx, s, h, st, inc, start.Add(3*time.Hour)); err != nil {
		t.Fatal(err)
	}
	second := doctorFeedbackBrief(t, ctx, s, 2)
	if rec := doctorFeedbackRecord(t, h, inc.Key); rec.Outcome != doctor.OutcomeRepairing || rec.Repair != second || second == first {
		t.Fatalf("the new submission did not get its own feedback: %+v", rec)
	}
}

// Concurrent calls from loops with fresh histories commission one brief.
func TestDoctorFeedbackConcurrentCallsCommissionOnce(t *testing.T) {
	ctx, s, p, dir := doctorSetup(t)
	doctorScript(t, dir, doctorFeedbackReply)
	w := doctorFailing(t, ctx, s, "concurrent source", doctorHelper)
	st, inc := doctorIncidentFor(t, ctx, s, w.ID)
	start := time.Now()
	errs := make([]error, 3)
	var wg sync.WaitGroup
	for i := range errs {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			// Distinct times give distinct incident IDs and brief wording.
			errs[i] = p.doctorIncident(ctx, s, &doctor.History{}, st, inc, start.Add(time.Duration(i)*time.Second))
		}(i)
	}
	wg.Wait()
	for _, err := range errs {
		if err != nil && !errors.Is(err, ErrDoctorSkip) {
			t.Fatal(err)
		}
	}
	doctorFeedbackBrief(t, ctx, s, 1)
}

// A feedback brief that failed its own checks is never reissued.
func TestDoctorFeedbackFailedRepairNotReissued(t *testing.T) {
	ctx, s, p, dir := doctorSetup(t)
	doctorScript(t, dir, doctorFeedbackReply)
	w := doctorFailing(t, ctx, s, "failed repair source", doctorHelper)
	start := time.Now()
	brief := doctorFeedbackFirst(t, ctx, s, p, w, start)
	for i := 0; i < 3; i++ {
		doctorStep(t, ctx, s, brief, ledger.Result{Outcome: "passed", Head: "fh", Base: "b"})
		doctorStep(t, ctx, s, brief, ledger.Result{Outcome: "failed", Detail: doctorFeedbackOwnFailure})
	}
	failed := doctorPreviewW(t, ctx, s, brief)
	if !failed.Parked() {
		t.Fatal("test precondition: the feedback brief must be parked", failed.Stage, failed.Failures)
	}
	h := &doctor.History{}
	st, inc := doctorIncidentFor(t, ctx, s, w.ID)
	if err := p.doctorIncident(ctx, s, h, st, inc, start.Add(3*time.Hour)); err != nil {
		t.Fatal(err)
	}
	doctorFeedbackBrief(t, ctx, s, 1)
	if rec := doctorFeedbackRecord(t, h, inc.Key); rec.Outcome != doctor.OutcomeObserved || !strings.Contains(rec.Note, "parked") {
		t.Fatalf("the failed repair blocker was not recorded: %+v", rec)
	}
	if after := doctorPreviewW(t, ctx, s, brief); after.Epoch != failed.Epoch || after.Stage != failed.Stage {
		t.Fatal("the failed feedback brief was changed")
	}
}

// A held feedback brief stays with its hold: no call, no new brief, no change.
func TestDoctorFeedbackHeldRepairNotReissued(t *testing.T) {
	ctx, s, p, dir := doctorSetup(t)
	doctorScript(t, dir, doctorFeedbackReply)
	w := doctorFailing(t, ctx, s, "held repair source", doctorHelper)
	start := time.Now()
	brief := doctorFeedbackFirst(t, ctx, s, p, w, start)
	doctorStep(t, ctx, s, brief, ledger.Result{Outcome: "passed", Base: "base", Head: "head"})
	doctorStep(t, ctx, s, brief, ledger.Result{Outcome: "passed", Base: "base", Candidate: "tested"})
	doctorStep(t, ctx, s, brief, ledger.Result{Outcome: "passed", Base: "base", Head: "head"})
	doctorStep(t, ctx, s, brief, ledger.Result{Outcome: "attention", Candidate: "tested", Attention: doctorFixtureBoiler, Detail: doctorFixtureBlock})
	held := doctorPreviewW(t, ctx, s, brief)
	if !held.Held() {
		t.Fatal("test precondition: the feedback brief must be held", held.Stage)
	}
	st, inc := doctorIncidentFor(t, ctx, s, w.ID)
	if err := p.doctorIncident(ctx, s, &doctor.History{}, st, inc, start.Add(3*time.Hour)); !errors.Is(err, ErrDoctorSkip) {
		t.Fatal("a held feedback brief did not keep the incident waiting:", err)
	}
	doctorFeedbackBrief(t, ctx, s, 1)
	if got := doctorRequests(t, dir); len(got) != 1 {
		t.Fatal("the held repair bought another call:", len(got))
	}
	if after := doctorPreviewW(t, ctx, s, brief); !after.Held() || after.Epoch != held.Epoch {
		t.Fatal("the held feedback brief was mutated")
	}
}

// A live feedback brief that remediated failure-parked work resumes it once
// through the Lead decision, on ledger evidence, without a second brief.
func TestDoctorFeedbackLiveRepairRecoversOnce(t *testing.T) {
	ctx, s, p, dir := doctorSetup(t)
	doctorScript(t, dir, doctorFeedbackReply)
	w := doctorFailing(t, ctx, s, "recovered source", doctorHelper)
	h := &doctor.History{}
	start := time.Now()
	st, inc := doctorIncidentFor(t, ctx, s, w.ID)
	if err := p.doctorIncident(ctx, s, h, st, inc, start); err != nil {
		t.Fatal(err)
	}
	if got := doctorRequests(t, dir); len(got) != 1 {
		t.Fatal("the first failure was not asked once:", len(got))
	}
	if rec := doctorFeedbackRecord(t, h, inc.Key); rec.Outcome != doctor.OutcomeRepairing || rec.Repair == 0 {
		t.Fatalf("the first feedback was not commissioned: %+v", rec)
	}
	brief := doctorFeedbackBrief(t, ctx, s, 1)
	// The same submission fails the same way again and parks.
	doctorStep(t, ctx, s, w.ID, ledger.Result{Outcome: "passed", Head: "h1", Base: "b1"})
	doctorStep(t, ctx, s, w.ID, ledger.Result{Outcome: "failed", Detail: doctorHelper})
	parked := doctorPreviewW(t, ctx, s, w.ID)
	if !parked.Parked() {
		t.Fatal("test precondition: the recurrence must park the work", parked.Stage, parked.Failures)
	}
	// The feedback brief goes live after the latest failure.
	doctorLive(t, ctx, s, brief)
	st, inc = doctorIncidentFor(t, ctx, s, w.ID)
	if err := p.doctorIncident(ctx, s, h, st, inc, start.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	if after := doctorPreviewW(t, ctx, s, w.ID); after.Epoch == parked.Epoch {
		t.Fatal("the verified feedback repair did not resume the parked work")
	}
	doctorFeedbackBrief(t, ctx, s, 1)
	if rec := doctorFeedbackRecord(t, h, inc.Key); rec.Outcome != doctor.OutcomeResumed || rec.Repair != brief {
		t.Fatalf("the recovery was not recorded on the reused link: %+v", rec)
	}
	if n, err := s.DoctorResumes(ctx, doctor.IncidentCode(inc.Key)); err != nil || n != 1 {
		t.Fatal("the recovery was not counted once:", n, err)
	}
}

// Work parked by repeated conflicts alone, with no failed check, recovers
// once its feedback brief goes live after the latest conflict: one Lead
// retry on ledger evidence, one brief and one counted resume.
func TestDoctorFeedbackConflictRecoversOnce(t *testing.T) {
	ctx, s, p, dir := doctorSetup(t)
	doctorScript(t, dir, doctorFeedbackReply)
	w := doctorConflictParked(t, ctx, s, "recovered conflict")
	start := time.Now()
	h := &doctor.History{}
	st, inc := doctorIncidentFor(t, ctx, s, w.ID)
	if err := p.doctorIncident(ctx, s, h, st, inc, start); err != nil {
		t.Fatal(err)
	}
	brief := doctorFeedbackBrief(t, ctx, s, 1)
	if after := doctorPreviewW(t, ctx, s, w.ID); after.Epoch != w.Epoch {
		t.Fatal("commissioning feedback changed the source work")
	}
	doctorLive(t, ctx, s, brief)
	st, inc = doctorIncidentFor(t, ctx, s, w.ID)
	if err := p.doctorIncident(ctx, s, h, st, inc, start.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	if after := doctorPreviewW(t, ctx, s, w.ID); after.Epoch == w.Epoch {
		t.Fatal("the verified feedback repair did not resume the conflict-parked work")
	}
	doctorFeedbackBrief(t, ctx, s, 1)
	if rec := doctorFeedbackRecord(t, h, inc.Key); rec.Outcome != doctor.OutcomeResumed || rec.Repair != brief {
		t.Fatalf("the recovery was not recorded on the reused link: %+v", rec)
	}
	if n, err := s.DoctorResumes(ctx, doctor.IncidentCode(inc.Key)); err != nil || n != 1 {
		t.Fatal("the recovery was not counted once:", n, err)
	}
}

func TestDoctorFeedbackRejectedSubmission(t *testing.T) {
	ctx, s, _, _ := doctorSetup(t)
	w, err := s.Create(ctx, "Check SSH permissions", "Reject insecure includes\nKeep  two spaces", 1, 0)
	if err != nil {
		t.Fatal(err)
	}
	doctorStep(t, ctx, s, w.ID, ledger.Result{Outcome: "passed", Base: "b1", Head: "rejected-head"})
	doctorStep(t, ctx, s, w.ID, ledger.Result{Outcome: "passed", Base: "b1", Candidate: "tested-cand"})
	doctorStep(t, ctx, s, w.ID, ledger.Result{Outcome: "failed", Detail: "private-review-output"})
	w = doctorPreviewW(t, ctx, s, w.ID)
	if w.FailedGate != "review" {
		t.Fatalf("test precondition: review rejection must set FailedGate=review, got %q", w.FailedGate)
	}
	fp, ok := w.SubmissionFailure()
	if !ok || fp.Stage != "review" || fp.Actor != "Code Reviewer" || fp.Head != "rejected-head" {
		t.Fatalf("expected review failure provenance bound to submission, got %+v ok=%v", fp, ok)
	}
	st, err := s.State(ctx)
	if err != nil {
		t.Fatal(err)
	}
	v := doctor.Verdict{Code: "review", Diagnosis: "Missed criterion", RegressionCheck: "Run SSH test"}
	_, id, err := doctorFeedbackApply(ctx, s, st, w, v, "incident", "review")
	if err != nil {
		t.Fatal(err)
	}
	got := doctorPreviewW(t, ctx, s, id).Criteria
	for _, want := range []string{"Review rejected submission rejected-head for Check SSH permissions.", w.Title, w.Head, w.Criteria, v.RegressionCheck} {
		if !strings.Contains(got, want) {
			t.Fatalf("missing %q in %q", want, got)
		}
	}
	if strings.Contains(got, "private-review-output") {
		t.Fatal("copied private report")
	}
	after := doctorPreviewW(t, ctx, s, w.ID)
	if after.Epoch != w.Epoch || after.Criteria != w.Criteria || after.FailedGate != "review" {
		t.Fatalf("source work mutated by feedback brief: %+v", after)
	}
}

// #6066 / #6281: after two Test Runner failures, ledger.go intentionally sets
// FailedGate to "review" to hold followers. Feedback briefs must attribute the
// actual Test Runner failure bound to the submission rather than fabricating a
// review rejection or copying the source item's implementation criteria.
func TestDoctorFeedbackSecondVerificationFailureNotReviewRejection(t *testing.T) {
	ctx, s, _, _ := doctorSetup(t)
	sourceCriteria := "Implement pnpm workspace lockfile check\nPreserve existing scripts"
	w, err := s.Create(ctx, "Add workspace lockfile check", sourceCriteria, 1, 0)
	if err != nil {
		t.Fatal(err)
	}
	doctorStep(t, ctx, s, w.ID, ledger.Result{Outcome: "passed", Base: "b1", Head: "h1"})
	doctorStep(t, ctx, s, w.ID, ledger.Result{Outcome: "failed", Detail: "Test Runner · build-1 · 1.2s\n--- FAIL: TestBrowserAssertion\nexpected modal visible"})
	doctorStep(t, ctx, s, w.ID, ledger.Result{Outcome: "passed", Base: "b1", Head: "h2"})
	doctorStep(t, ctx, s, w.ID, ledger.Result{Outcome: "failed", Detail: "Test Runner · build-1 · 1.3s\n--- FAIL: TestBrowserAssertion\nCode Reviewer mention in private log"})
	w = doctorPreviewW(t, ctx, s, w.ID)
	if w.Failures != 2 || w.FailedGate != "review" {
		t.Fatalf("test precondition: second verification failure must keep FailedGate=review barrier, got failures=%d gate=%q", w.Failures, w.FailedGate)
	}
	fp, ok := w.SubmissionFailure()
	if !ok || fp.Stage != "verifying" || fp.Actor != "Test Runner" || fp.Head != "h2" {
		t.Fatalf("expected verifying failure provenance bound to h2, got %+v ok=%v", fp, ok)
	}
	st, err := s.State(ctx)
	if err != nil {
		t.Fatal(err)
	}
	// Even if model text labels the verdict "review", trusted provenance rules.
	v := doctor.Verdict{Code: "review", Diagnosis: "Browser assertion failed in test", SuggestedFix: "Wait for modal before clicking", RegressionCheck: "Run browser assertion test"}
	_, id, err := doctorFeedbackApply(ctx, s, st, w, v, "incident-6066", "verifying")
	if err != nil {
		t.Fatal(err)
	}
	got := doctorPreviewW(t, ctx, s, id).Criteria
	for _, want := range []string{"Failed check: Test Runner (verifying) on submission h2.", v.Diagnosis, v.SuggestedFix, v.RegressionCheck} {
		if !strings.Contains(got, want) {
			t.Fatalf("missing %q in %q", want, got)
		}
	}
	for _, forbid := range []string{"Review rejected submission", "Original acceptance criteria", sourceCriteria, "Code Reviewer mention in private log"} {
		if strings.Contains(got, forbid) {
			t.Fatalf("unexpected %q in %q", forbid, got)
		}
	}
	after := doctorPreviewW(t, ctx, s, w.ID)
	if after.Epoch != w.Epoch || after.FailedGate != "review" || after.Criteria != sourceCriteria || after.Failures != 2 {
		t.Fatalf("source work or barrier changed: %+v", after)
	}
	dash, _, err := s.Dashboard(ctx, false, "")
	if err != nil {
		t.Fatal(err)
	}
	for _, dw := range dash.Work {
		if dw.ID == w.ID && dw.LastFailure != nil {
			t.Fatalf("shared dashboard leaked private failure provenance: %+v", dw.LastFailure)
		}
	}
}

// Absent or stale provenance never invents a review rejection or an extra
// implementation mandate, even when FailedGate is "review", private prose
// mentions review, or an earlier submission was genuinely rejected.
func TestDoctorFeedbackStaleAndAbsentProvenance(t *testing.T) {
	ctx, s, _, _ := doctorSetup(t)
	assertPlainFeedback := func(t *testing.T, w ledger.Work, sourceCriteria string) {
		t.Helper()
		v := doctor.Verdict{Code: "review", Diagnosis: "Diagnostic finding", SuggestedFix: "Adjust failing check", RegressionCheck: "Rerun check"}
		_, id, err := doctorFeedbackApply(ctx, s, ledger.State{}, w, v, "incident-stale", "review")
		if err != nil {
			t.Fatal(err)
		}
		got := doctorPreviewW(t, ctx, s, id).Criteria
		for _, want := range []string{v.Diagnosis, v.SuggestedFix, v.RegressionCheck} {
			if !strings.Contains(got, want) {
				t.Fatalf("missing %q in %q", want, got)
			}
		}
		for _, forbid := range []string{"Review rejected submission", "Original acceptance criteria", sourceCriteria, "Failed check:"} {
			if strings.Contains(got, forbid) {
				t.Fatalf("unexpected %q in %q", forbid, got)
			}
		}
	}
	wAbsent, err := s.Create(ctx, "Absent provenance item", "Requirement absent", 1, 0)
	if err != nil {
		t.Fatal(err)
	}
	wAbsent.Head, wAbsent.FailedGate, wAbsent.Reason = "h1", "review", "Code Reviewer rejected"
	assertPlainFeedback(t, wAbsent, "Requirement absent")

	wStale, err := s.Create(ctx, "Stale provenance item", "Requirement stale", 1, 0)
	if err != nil {
		t.Fatal(err)
	}
	wStale.Head, wStale.FailedGate = "h2", "review"
	wStale.LastFailure = &ledger.FailureProvenance{Stage: "review", Actor: "Code Reviewer", Head: "h1"}
	assertPlainFeedback(t, wStale, "Requirement stale")

	// Real DB lifecycle: review rejection on h1 followed by new submission h2
	// that conflicts clears provenance while preserving the FailedGate barrier.
	wSuperseded, err := s.Create(ctx, "Superseded review item", "Requirement superseded", 1, 0)
	if err != nil {
		t.Fatal(err)
	}
	doctorStep(t, ctx, s, wSuperseded.ID, ledger.Result{Outcome: "passed", Base: "b1", Head: "h1"})
	doctorStep(t, ctx, s, wSuperseded.ID, ledger.Result{Outcome: "passed", Base: "b1", Candidate: "c1"})
	doctorStep(t, ctx, s, wSuperseded.ID, ledger.Result{Outcome: "failed", Detail: "private review rejection"})
	doctorStep(t, ctx, s, wSuperseded.ID, ledger.Result{Outcome: "passed", Base: "b1", Head: "h2"})
	if err := s.ConflictObserved(ctx, doctorPreviewW(t, ctx, s, wSuperseded.ID), "b2", []string{"a.go"}); err != nil {
		t.Fatal(err)
	}
	wSuperseded = doctorPreviewW(t, ctx, s, wSuperseded.ID)
	if wSuperseded.FailedGate != "review" {
		t.Fatalf("expected FailedGate=review barrier to stay intact, got %q", wSuperseded.FailedGate)
	}
	if fp, ok := wSuperseded.SubmissionFailure(); ok {
		t.Fatalf("expected cleared provenance after new submission conflict, got %+v", fp)
	}
	assertPlainFeedback(t, wSuperseded, "Requirement superseded")
}
