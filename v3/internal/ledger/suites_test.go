package ledger

import (
	"crypto/rand"
	"testing"
	"time"

	"mainworks.local/v3/internal/pgtest"
)

// Validation reads suite proof only from the work item's own passed Test
// Runner result on the same candidate and base. Builder output never counts,
// and a later failed Test Runner run invalidates an earlier pass.
func TestSuiteProof(t *testing.T) {
	ctx := t.Context()
	s, err := Open(ctx, pgtest.URL(t), rand.Text())
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	w, err := s.Create(ctx, "reuse", "validation reuses trusted suites", 0, 1)
	if err != nil {
		t.Fatal(err)
	}
	claim := func(stage string) Assignment {
		t.Helper()
		a, err := s.Claim(ctx, w.ID, time.Minute)
		if err != nil || a.Stage != stage {
			t.Fatalf("claim %s: %v %s", stage, err, a.Stage)
		}
		return a
	}
	finish := func(a Assignment, r Result) {
		t.Helper()
		if err := s.Finish(ctx, a, r); err != nil {
			t.Fatal(err)
		}
	}
	forged := &SuiteRecord{Stage: "Test Runner", Candidate: "cand", Base: "base", Executed: []SuiteRun{{ID: "journey", Cases: 3, Digest: "forged", Runner: "r"}}}
	finish(claim("building"), Result{Outcome: "passed", Base: "base", Head: "head", Candidate: "cand", Suites: forged})
	finish(claim("verifying"), Result{Outcome: "passed", Base: "base", Candidate: "cand"})
	finish(claim("review"), Result{Outcome: "passed"})
	a := claim("validation")
	if a.SuiteProof != nil || a.SuiteProofEvent != 0 {
		t.Fatalf("Builder output became suite proof: %d %+v", a.SuiteProofEvent, a.SuiteProof)
	}
	finish(a, Result{Outcome: "failed"})
	proof := &SuiteRecord{Stage: "Test Runner", Candidate: "cand2", Base: "base2", Executed: []SuiteRun{{ID: "journey", Cases: 3, Digest: "d2", Runner: "r"}}}
	finish(claim("building"), Result{Outcome: "passed", Base: "base2", Head: "head2"})
	finish(claim("verifying"), Result{Outcome: "passed", Base: "base2", Candidate: "cand2", Suites: proof})
	finish(claim("review"), Result{Outcome: "passed"})
	a = claim("validation")
	var event int64
	if err := s.db.QueryRow(ctx, `SELECT id FROM mw3_events WHERE work_id=$1 AND actor='Test Runner' AND action='passed' ORDER BY id DESC LIMIT 1`, w.ID).Scan(&event); err != nil {
		t.Fatal(err)
	}
	if a.Candidate != "cand2" || a.SuiteProof == nil || a.SuiteProofEvent != event || len(a.SuiteProof.Executed) != 1 || a.SuiteProof.Executed[0].Digest != "d2" {
		t.Fatalf("trusted Test Runner proof not loaded: %d %+v", a.SuiteProofEvent, a.SuiteProof)
	}
	// A later failed Test Runner run on the same candidate and base must
	// invalidate the earlier passed result.
	finish(a, Result{Outcome: "failed"})
	finish(claim("building"), Result{Outcome: "passed", Base: "base2", Head: "head2", Candidate: "cand2"})
	finish(claim("verifying"), Result{Outcome: "failed", Base: "base2", Candidate: "cand2"})
	finish(claim("building"), Result{Outcome: "passed", Base: "base2", Head: "head2", Candidate: "cand2"})
	finish(claim("verifying"), Result{Outcome: "passed", Base: "base2", Candidate: "cand2"})
	finish(claim("review"), Result{Outcome: "passed"})
	a = claim("validation")
	if a.SuiteProof != nil || a.SuiteProofEvent != 0 {
		t.Fatalf("proof survived a later failed Test Runner run: %d %+v", a.SuiteProofEvent, a.SuiteProof)
	}
}

func TestSuiteExtensionFencesEarlierProof(t *testing.T) {
	ctx, url := t.Context(), pgtest.URL(t)
	old, next, repo := rand.Text(), rand.Text(), t.TempDir()
	s, err := Open(ctx, url, old)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if err = s.Bind(ctx, repo); err != nil {
		t.Fatal(err)
	}
	w, err := s.Create(ctx, "same tree", "fresh receipts", 0, 1)
	if err != nil {
		t.Fatal(err)
	}
	claim := func(stage string) Assignment {
		t.Helper()
		a, err := s.Claim(ctx, w.ID, time.Minute)
		if err != nil || a.Stage != stage {
			t.Fatal(stage, a.Stage, err)
		}
		return a
	}
	finish := func(a Assignment, r Result) {
		t.Helper()
		if err := s.Finish(ctx, a, r); err != nil {
			t.Fatal(err)
		}
	}
	proof := Result{Outcome: "passed", Candidate: "same", Base: "base",
		Suites: &SuiteRecord{Stage: "Test Runner", Candidate: "same", Base: "base", Executed: []SuiteRun{{ID: "go", Cases: 1, Runner: "pin", Digest: "digest"}}},
		Flows:  map[string]map[string]SuiteProof{"go": {"go": {Status: "passed", Cases: 1}}}}
	build := Result{Outcome: "passed", Head: "head", Base: "base"}
	finish(claim("building"), build)
	finish(claim("verifying"), proof)
	finish(claim("review"), Result{Outcome: "passed"})
	a := claim("validation")
	if a.SuiteProof == nil || a.TestMatch != "matched" {
		t.Fatal("fixture did not establish prior proof")
	}
	oldEvent := a.SuiteProofEvent
	finish(a, Result{Outcome: "failed"})
	if err = s.Pause(ctx, true); err != nil {
		t.Fatal(err)
	}
	if err = s.ExtendSuites(ctx, repo, old, next); err != nil {
		t.Fatal(err)
	}
	if err = s.Pause(ctx, false); err != nil {
		t.Fatal(err)
	}
	// Simulate a recovered validation for the identical objects without a
	// new Test Runner event. Neither QA nor reuse may adopt the old result.
	if _, err = s.db.Exec(ctx, `UPDATE mw3_work SET body=body || '{"stage":"validation","candidate":"same","base":"base"}'::jsonb WHERE id=$1`, w.ID); err != nil {
		t.Fatal(err)
	}
	a = claim("validation")
	if a.SuiteProof != nil || a.SuiteProofEvent != 0 || len(a.TestFlows) != 0 || a.TestMatch != "missing" {
		t.Fatal("adopted pre-extension proof", a)
	}
	finish(a, Result{Outcome: "failed"})
	finish(claim("building"), build)
	finish(claim("verifying"), proof)
	finish(claim("review"), Result{Outcome: "passed"})
	a = claim("validation")
	if a.SuiteProof == nil || a.SuiteProofEvent <= oldEvent || a.TestMatch != "matched" || a.TestFlows["go"]["go"].Cases != 1 {
		t.Fatal("fresh evidence unavailable", a)
	}
}
