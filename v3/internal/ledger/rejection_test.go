package ledger

import (
	"crypto/rand"
	"strings"
	"testing"
	"time"

	"mainworks.local/v3/internal/pgtest"
)

// A review or test rejection stays available to the next Builder across
// repeated infrastructure retries on the same head, and never survives an
// accepted replacement, a conflict or reaches another item or shared views.
func TestRejectionSurvivesInfrastructureRetries(t *testing.T) {
	ctx := t.Context()
	s, err := Open(ctx, pgtest.URL(t), rand.Text())
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	claim := func(id int64, stage string) Assignment {
		t.Helper()
		a, err := s.Claim(ctx, id, time.Minute)
		must(err)
		if a.Stage != stage {
			t.Fatalf("claimed %s, want %s", a.Stage, stage)
		}
		return a
	}
	w, err := s.CreateBrief(ctx, Brief{Title: "scan fixture", Criteria: "no scan bypass, timing evidence"})
	must(err)
	other, err := s.CreateBrief(ctx, Brief{Title: "unrelated", Criteria: "independent"})
	must(err)

	must(s.Finish(ctx, claim(w.ID, "building"), Result{Outcome: "passed", Base: "base", Head: "h1"}))
	must(s.Finish(ctx, claim(w.ID, "verifying"), Result{Outcome: "passed", Base: "base", Head: "h1", Candidate: "c1"}))
	review := "Code Reviewer\nRejected: unnecessary scan bypass in a fixture; missing timing evidence"
	must(s.Finish(ctx, claim(w.ID, "review"), Result{Outcome: "failed", Detail: review}))

	// The first repair already carries the rejection as its reason.
	a := claim(w.ID, "building")
	if a.Reason != review || a.PriorRejection != "" {
		t.Fatalf("first repair: reason %q prior %q", a.Reason, a.PriorRejection)
	}
	launcher := "Builder\nlauncher error: exit status 75 (1)"
	must(s.Finish(ctx, a, Result{Outcome: "retry", Detail: launcher}))
	for i := 2; i <= 3; i++ {
		a = claim(w.ID, "building")
		if a.Reason != launcher || a.PriorRejection != review {
			t.Fatalf("retry %d: reason %q prior %q", i, a.Reason, a.PriorRejection)
		}
		launcher = "Builder\nlauncher error: exit status 75 (" + string(rune('0'+i)) + ")"
		must(s.Finish(ctx, a, Result{Outcome: "retry", Detail: launcher}))
	}
	stale := a
	a = claim(w.ID, "building")
	if a.PriorRejection != review || a.Head != "h1" {
		t.Fatal("rejection lost after repeated retries", a.PriorRejection)
	}
	// Fencing: the finished assignment cannot record another result.
	if err := s.Finish(ctx, stale, Result{Outcome: "passed", Base: "base", Head: "h9"}); err == nil {
		t.Fatal("stale assignment finished")
	}
	// Shared views never carry the private pointer.
	st, _, err := s.Dashboard(ctx, false, "")
	must(err)
	for _, x := range st.Work {
		if x.Rejection != nil || strings.Contains(x.Reason, "scan bypass") {
			t.Fatal("shared view exposed the rejection")
		}
	}
	// No cross-work bleed.
	o := claim(other.ID, "building")
	if o.PriorRejection != "" || o.Rejection != nil {
		t.Fatal("another item received the rejection")
	}
	must(s.Finish(ctx, o, Result{Outcome: "retry", Detail: "launcher"}))

	// An accepted replacement ends the old rejection.
	must(s.Finish(ctx, a, Result{Outcome: "passed", Base: "base", Head: "h2"}))
	if p, err := s.Preview(ctx, w.ID); err != nil || p.Rejection != nil {
		t.Fatal("rejection survived an accepted replacement", err)
	}
	// A test failure on the new head is the latest rejection.
	test := "Test Runner\n--- FAIL: TestTimingEvidence (0.01s)"
	must(s.Finish(ctx, claim(w.ID, "verifying"), Result{Outcome: "failed", Detail: test}))
	a = claim(w.ID, "building")
	if a.PriorRejection != "" || a.Reason != test {
		t.Fatal("test failure repair", a.PriorRejection)
	}
	must(s.Finish(ctx, a, Result{Outcome: "retry", Detail: "launcher error: exit status 75"}))
	a = claim(w.ID, "building")
	if a.PriorRejection != test || strings.Contains(a.PriorRejection, "scan bypass") {
		t.Fatalf("expected the test rejection only, got %q", a.PriorRejection)
	}
	// A returned conflict replaces the submission and ends the rejection.
	must(s.Finish(ctx, a, Result{Outcome: "conflict", Base: "base2", Head: "h3", Detail: "conflict"}))
	a = claim(w.ID, "building")
	if a.PriorRejection != "" || a.Rejection != nil {
		t.Fatal("rejection survived a conflict return")
	}
}

// An early conflict recorded outside Finish, for example after a retest that
// requeued the same head, stays the primary finding and ends the rejection.
func TestRejectionEndsAtEarlyConflict(t *testing.T) {
	ctx := t.Context()
	s, err := Open(ctx, pgtest.URL(t), rand.Text())
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	claim := func(id int64) Assignment {
		t.Helper()
		a, err := s.Claim(ctx, id, time.Minute)
		must(err)
		return a
	}
	w, err := s.CreateBrief(ctx, Brief{Title: "scan fixture", Criteria: "no scan bypass"})
	must(err)
	must(s.Finish(ctx, claim(w.ID), Result{Outcome: "passed", Base: "base", Head: "h1"}))
	must(s.Finish(ctx, claim(w.ID), Result{Outcome: "passed", Base: "base", Head: "h1", Candidate: "c1"}))
	must(s.Finish(ctx, claim(w.ID), Result{Outcome: "failed", Detail: "Code Reviewer\nRejected: scan bypass"}))
	// Simulate a retest that requeues the unchanged head.
	_, err = s.db.Exec(ctx, `UPDATE mw3_work SET body=jsonb_set(body,'{stage}','"queued"') WHERE id=$1`, w.ID)
	must(err)
	seen, err := s.Preview(ctx, w.ID)
	must(err)
	if seen.Rejection == nil || seen.Head != "h1" {
		t.Fatal("precondition: missing rejection on the requeued head")
	}
	must(s.ConflictObserved(ctx, seen, "base2", []string{"fixture.go"}))
	a := claim(w.ID)
	if a.Stage != "building" || a.Rejection != nil || a.PriorRejection != "" {
		t.Fatalf("rejection survived an early conflict: %+v %q", a.Rejection, a.PriorRejection)
	}
	if !strings.HasPrefix(a.Reason, "Merge conflict") || !strings.Contains(a.Reason, "fixture.go") {
		t.Fatalf("conflict is not the primary finding: %q", a.Reason)
	}
}
