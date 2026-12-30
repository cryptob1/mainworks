package ledger

import (
	"testing"
	"time"
)

// A repair after repeated individual test failures keeps queued work
// waiting through its next passed independent review, even when its test
// passes, so a rejected review discards no follower. Every test runs on
// disposable PostgreSQL and logs the requeues it saw.

func repeatWork(t *testing.T, s *Store, id int64) Work {
	t.Helper()
	w, err := s.Preview(t.Context(), id)
	if err != nil {
		t.Fatal(err)
	}
	return w
}

// repeatFailVerify fails one individual Test Runner run of id on main.
func repeatFailVerify(t *testing.T, s *Store, id int64, tag string) {
	t.Helper()
	ctx := t.Context()
	a, err := s.ClaimAutomatic(ctx, id, time.Minute)
	if err != nil || a.Stage != "verifying" {
		t.Fatalf("claim verify %d: %s %v", id, a.Stage, err)
	}
	cand := sha(t, tag)
	if err = s.PrepareCandidates(ctx, []Assignment{a}, "m1", cand); err != nil {
		t.Fatal(err)
	}
	a.Base, a.Candidate = "m1", cand
	if err = s.Finish(ctx, a, Result{Outcome: "failed", Detail: "test failed"}); err != nil {
		t.Fatal(err)
	}
}

// repeatRepair fails the item's own test twice, verifies the repair while
// held stays queued and leaves the repair waiting for review.
func repeatRepair(t *testing.T, s *Store, id int64, held []int64) string {
	t.Helper()
	repeatFailVerify(t, s, id, "repeat-first")
	if w := repeatWork(t, s, id); w.Stage != "rework" || w.Failures != 1 || w.FailedGate != "" {
		t.Fatalf("one failure without followers must add no hold: %s failures %d gate %q", w.Stage, w.Failures, w.FailedGate)
	}
	unstableRebuild(t, s, id, "repeat-fix1")
	repeatFailVerify(t, s, id, "repeat-second")
	if w := repeatWork(t, s, id); w.Stage != "rework" || w.Failures != 2 || w.FailedGate != "review" {
		t.Fatalf("second charged failure must hold through review: %s failures %d gate %q", w.Stage, w.Failures, w.FailedGate)
	}
	unstableRebuild(t, s, id, "repeat-fix2")
	cand := unstableVerify(t, s, id, "m2", "repeat-repaired", held)
	if w := repeatWork(t, s, id); w.Stage != "review" || w.FailedGate != "review" {
		t.Fatalf("a passed test must keep the review hold: %s %q", w.Stage, w.FailedGate)
	}
	unstableHeld(t, s, held, id, "review")
	return cand
}

func TestRepeatVerificationFailureThenReviewRejectionLosesNoFollower(t *testing.T) {
	s, ids, must := unstableStore(t, 3, 3)
	ctx := t.Context()
	a, b, c := ids[0], ids[1], ids[2]
	repeatRepair(t, s, a, []int64{b, c})
	unstableFail(t, s, a, "review")
	if n := unstableRequeues(t, s, ids); n != 0 {
		t.Fatalf("rejected repair requeued %d followers, want 0", n)
	}
	for _, id := range []int64{b, c} {
		if p := repeatWork(t, s, id); p.Stage != "queued" || p.Candidate != "" || p.Failures != 0 {
			t.Fatalf("follower %d changed: %s failures %d", id, p.Stage, p.Failures)
		}
	}
	if w := repeatWork(t, s, a); w.Stage != "rework" || w.Failures != 3 {
		t.Fatalf("rejected repair: %s failures %d", w.Stage, w.Failures)
	}
	// The rejected repair left the pipeline, so followers enter at once.
	nb, err := s.ClaimAutomatic(ctx, b, time.Minute)
	must(err)
	if nb.Stage != "verifying" || nb.QueueBase != "" {
		t.Fatalf("follower must verify on main: %s %s", nb.Stage, nb.QueueBase)
	}
	t.Logf("repeated test failure, pass, review rejection: 0 followers lost (before: every candidate built on it)")
}

func TestRepeatVerificationFailureReleasesOnReviewPass(t *testing.T) {
	s, ids, must := unstableStore(t, 3, 3)
	ctx := t.Context()
	a, b, c := ids[0], ids[1], ids[2]
	cand := repeatRepair(t, s, a, []int64{b, c})
	reviewWaitPass(t, s, a, "review")
	if w := repeatWork(t, s, a); w.Stage != "validation" || w.FailedGate != "" {
		t.Fatalf("passed review must lift the hold: %s %q", w.Stage, w.FailedGate)
	}
	nb, err := s.ClaimAutomatic(ctx, b, time.Minute)
	must(err)
	if nb.Stage != "verifying" || nb.QueueBase != cand || nb.QueueAfter != a {
		t.Fatalf("follower must build on the reviewed repair: %s %s", nb.Stage, nb.QueueBase)
	}
	candB := sha(t, "repeat-b")
	must(s.Finish(ctx, nb, Result{Outcome: "passed", Base: cand, Candidate: candB}))
	nc, err := s.ClaimAutomatic(ctx, c, time.Minute)
	must(err)
	if nc.QueueBase != candB {
		t.Fatalf("parallel train did not resume: %s", nc.QueueBase)
	}
	if n := unstableRequeues(t, s, ids); n != 0 {
		t.Fatalf("release requeued %d", n)
	}
}

func TestRepeatVerificationFailureHoldSurvivesSavedHeadRetest(t *testing.T) {
	s, ids, must := unstableStore(t, 3, 3)
	ctx := t.Context()
	a, b, c := ids[0], ids[1], ids[2]
	repeatRepair(t, s, a, []int64{b, c})
	r, err := s.ClaimAutomatic(ctx, a, time.Minute)
	must(err)
	if r.Stage != "review" {
		t.Fatalf("claim review: %s", r.Stage)
	}
	must(s.Finish(ctx, r, Result{Outcome: "base-moved", Detail: "main moved"}))
	if w := repeatWork(t, s, a); w.Stage != "queued" || w.FailedGate != "review" || w.Failures != 2 {
		t.Fatalf("stale base must keep the hold and charge nothing: %s %q failures %d", w.Stage, w.FailedGate, w.Failures)
	}
	cand := unstableVerify(t, s, a, "m3", "repeat-retest", []int64{b, c})
	unstableHeld(t, s, []int64{b, c}, a, "review")
	reviewWaitPass(t, s, a, "review")
	nb, err := s.ClaimAutomatic(ctx, b, time.Minute)
	must(err)
	if nb.QueueBase != cand {
		t.Fatalf("follower must build on the reviewed retest: %s", nb.QueueBase)
	}
}

func TestRepeatVerificationFailureKeepsValidationHold(t *testing.T) {
	s, ids, _ := unstableStore(t, 2, 2)
	a, b := ids[0], ids[1]
	passVerify(t, s, a, "m1")
	reviewWaitPass(t, s, a, "review")
	unstableFail(t, s, a, "validation")
	unstableRebuild(t, s, a, "val-fix1")
	repeatFailVerify(t, s, a, "val-verify")
	if w := repeatWork(t, s, a); w.Failures != 2 || w.FailedGate != "validation" {
		t.Fatalf("repeat test failure lowered the validation hold: failures %d gate %q", w.Failures, w.FailedGate)
	}
	unstableRebuild(t, s, a, "val-fix2")
	unstableVerify(t, s, a, "m2", "val-repaired", []int64{b})
	reviewWaitPass(t, s, a, "review")
	unstableHeld(t, s, []int64{b}, a, "validation")
}

func TestSingleVerificationFailureKeepsCleanThroughput(t *testing.T) {
	s, ids, must := unstableStore(t, 3, 3)
	ctx := t.Context()
	a, b := ids[0], ids[1]
	repeatFailVerify(t, s, a, "single")
	unstableRebuild(t, s, a, "single-fix")
	va, err := s.ClaimAutomatic(ctx, a, time.Minute)
	must(err)
	candA := sha(t, "single-a")
	must(s.PrepareCandidates(ctx, []Assignment{va}, "m1", candA))
	va.Base, va.Candidate = "m1", candA
	vb, err := s.ClaimAutomatic(ctx, b, time.Minute)
	must(err)
	if vb.QueueBase != candA || vb.QueueAfter != a {
		t.Fatalf("single failure blocked speculation: %s", vb.QueueBase)
	}
	must(s.Finish(ctx, va, Result{Outcome: "passed", Base: "m1", Candidate: candA}))
	if w := repeatWork(t, s, a); w.FailedGate != "" {
		t.Fatalf("single failure recorded a hold: gate %q", w.FailedGate)
	}
	if n := unstableRequeues(t, s, ids); n != 0 {
		t.Fatalf("clean throughput requeued %d", n)
	}
}
