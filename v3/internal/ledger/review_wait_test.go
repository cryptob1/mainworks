package ledger

import (
	"errors"
	"strings"
	"testing"
	"time"
)

// Reviewer waits on disposable PostgreSQL. A review waiting for a reviewer
// keeps its exact candidate and the work bound to it until stalledReview.
// Each test logs repeated Test Runner checks, requeues and elapsed time, the
// measurements described in docs/batching.md.

func waitForReviewer(t *testing.T, s *Store, id int64, reason string) {
	t.Helper()
	w, err := s.Preview(t.Context(), id)
	if err != nil {
		t.Fatal(err)
	}
	w.Waiting = reason
	if _, err = s.ClaimReserved(t.Context(), w, time.Minute, true); !errors.Is(err, ErrBusy) {
		t.Fatalf("reviewer wait on %d: %v", id, err)
	}
}

// stallReviewWait backdates the current reviewer wait past stalledReview.
func stallReviewWait(t *testing.T, s *Store, id int64) {
	t.Helper()
	_, err := s.db.Exec(t.Context(), `UPDATE mw3_work SET body=jsonb_set(body,'{waiting_since}',to_jsonb(clock_timestamp()-$2::interval)) WHERE id=$1`, id, stalledReview+time.Minute)
	if err != nil {
		t.Fatal(err)
	}
}

// reviewWaitChecks counts Test Runner starts and requeue events.
func reviewWaitChecks(t *testing.T, s *Store, ids []int64) (runs, requeues int) {
	t.Helper()
	err := s.db.QueryRow(t.Context(), `SELECT count(*) FILTER (WHERE actor='Test Runner' AND action IN ('assigned','recovered')),
 count(*) FILTER (WHERE action='requeued') FROM mw3_events WHERE work_id=ANY($1)`, ids).Scan(&runs, &requeues)
	if err != nil {
		t.Fatal(err)
	}
	return runs, requeues
}

func reviewWaitPass(t *testing.T, s *Store, id int64, stage string) {
	t.Helper()
	a, err := s.ClaimAutomatic(t.Context(), id, time.Minute)
	if err != nil {
		t.Fatalf("claim %d at %s: %v", id, stage, err)
	}
	if a.Stage != stage {
		t.Fatalf("claim %d: stage %s, want %s", id, a.Stage, stage)
	}
	if err = s.Finish(t.Context(), a, Result{Outcome: "passed"}); err != nil {
		t.Fatalf("finish %d at %s: %v", id, stage, err)
	}
}

func TestReviewWaitKeepsChainOnIdenticalRevision(t *testing.T) {
	start := time.Now()
	s, ids, must := laneStore(t, 2, 2)
	ctx := t.Context()
	parent := passVerify(t, s, ids[0], "m1")
	child := passVerify(t, s, ids[1], parent)
	before, _ := reviewWaitChecks(t, s, ids)
	waitForReviewer(t, s, ids[0], SessionsBusy)
	waitForReviewer(t, s, ids[0], SessionsBusy)
	waitForReviewer(t, s, ids[0], "No eligible account with current credit and health information")
	// One reviewer launch is released before it starts.
	w, err := s.Preview(ctx, ids[0])
	must(err)
	w.Account, w.Waiting = "independent", ""
	a, err := s.ClaimReserved(ctx, w, time.Minute, true)
	must(err)
	must(s.Finish(ctx, a, Result{Outcome: "waiting"}))
	held, err := s.Preview(ctx, ids[0])
	must(err)
	if !held.HoldReviewLane || held.Candidate != parent || held.WaitingSince == nil {
		t.Fatal("temporary wait lost the retained candidate", held.HoldReviewLane, held.Candidate)
	}
	// The descendant progresses on the exact candidate but cannot publish
	// past the unconfirmed predecessor.
	reviewWaitPass(t, s, ids[1], "review")
	reviewWaitPass(t, s, ids[1], "validation")
	if _, err = s.ClaimAutomatic(ctx, ids[1], time.Minute); !errors.Is(err, ErrBusy) {
		t.Fatal("published past an unconfirmed predecessor", err)
	}
	for _, stage := range []string{"review", "validation", "approved"} {
		reviewWaitPass(t, s, ids[0], stage)
	}
	reviewWaitPass(t, s, ids[1], "approved")
	d, err := s.Preview(ctx, ids[1])
	must(err)
	if d.Stage != "merged" || d.Candidate != child {
		t.Fatal("descendant lost its checked candidate", d.Stage, d.Candidate)
	}
	after, requeues := reviewWaitChecks(t, s, ids)
	if after != before || requeues != 0 {
		t.Fatalf("identical revision repeated %d checks with %d requeues", after-before, requeues)
	}
	t.Logf("reviewer wait, no failure: %d test runs, %d repeated, %d requeues, %s", after, after-before, requeues, time.Since(start))
}

func TestReviewWaitRealFailureInvalidatesDescendants(t *testing.T) {
	start := time.Now()
	s, ids, must := laneStore(t, 2, 2)
	ctx := t.Context()
	parent := passVerify(t, s, ids[0], "m1")
	passVerify(t, s, ids[1], parent)
	before, _ := reviewWaitChecks(t, s, ids)
	waitForReviewer(t, s, ids[0], SessionsBusy)
	a, err := s.ClaimAutomatic(ctx, ids[0], time.Minute)
	must(err)
	must(s.Finish(ctx, a, Result{Outcome: "failed", Detail: "review rejected"}))
	d, err := s.Preview(ctx, ids[1])
	must(err)
	if d.Stage != "queued" || d.Candidate != "" || d.QueueBase != "" || d.Failures != 0 || !strings.Contains(d.Reason, "did not land") {
		t.Fatal("real failure kept or billed the descendant", d.Stage, d.Failures, d.Reason)
	}
	b, err := s.ClaimAutomatic(ctx, ids[1], time.Minute)
	must(err)
	if b.Stage != "verifying" || b.QueueBase != "" {
		t.Fatal("rebuilt descendant must recheck on main", b.Stage, b.QueueBase)
	}
	must(s.Finish(ctx, b, Result{Outcome: "passed", Base: "m1", Candidate: sha(t, "rebuilt")}))
	after, requeues := reviewWaitChecks(t, s, ids)
	if after-before != 1 || requeues != 1 {
		t.Fatalf("failure cost %d repeated checks and %d requeues, want 1 and 1", after-before, requeues)
	}
	t.Logf("reviewer wait, then failure: %d test runs, %d repeated, %d requeues, %s", after, after-before, requeues, time.Since(start))
}

func TestStalledReviewWaitFreesLane(t *testing.T) {
	start := time.Now()
	s, ids, must := laneStore(t, 2, 3)
	ctx := t.Context()
	parent := passVerify(t, s, ids[0], "m1")
	passVerify(t, s, ids[1], parent)
	waitForReviewer(t, s, ids[0], SessionsBusy)
	if _, err := s.ClaimAutomatic(ctx, ids[2], time.Minute); !errors.Is(err, ErrBusy) {
		t.Fatal("speculation grew past the lane count", err)
	}
	stallReviewWait(t, s, ids[0])
	waitForReviewer(t, s, ids[0], SessionsBusy)
	p, err := s.Preview(ctx, ids[0])
	must(err)
	if p.HoldReviewLane || p.Stage != "review" || p.Candidate != parent {
		t.Fatal("stalled review kept its lane or lost its own candidate", p.HoldReviewLane, p.Stage)
	}
	d, err := s.Preview(ctx, ids[1])
	must(err)
	if d.Stage != "queued" || d.QueueBase != "" || d.Failures != 0 || !strings.Contains(d.Reason, "waiting for a reviewer") {
		t.Fatal("stalled wait did not release the descendant", d.Stage, d.Reason)
	}
	// Repeated polls record nothing more.
	_, requeues := reviewWaitChecks(t, s, ids)
	waitForReviewer(t, s, ids[0], SessionsBusy)
	if _, again := reviewWaitChecks(t, s, ids); again != requeues {
		t.Fatal("repeated stalled poll requeued again")
	}
	// Unrelated work enters the freed lanes.
	next := passVerify(t, s, ids[1], "m1")
	c, err := s.ClaimAutomatic(ctx, ids[2], time.Minute)
	must(err)
	if c.QueueBase != next {
		t.Fatal("entrant built on the stalled candidate", c.QueueBase)
	}
	must(s.Finish(ctx, c, Result{Outcome: "passed", Base: next, Candidate: sha(t, "third")}))
	// No deadlock: the stalled review still runs and publishes first.
	for _, stage := range []string{"review", "validation", "approved"} {
		reviewWaitPass(t, s, ids[0], stage)
	}
	p, err = s.Preview(ctx, ids[0])
	must(err)
	if p.Stage != "merged" || p.Waiting != "" || p.WaitingSince != nil {
		t.Fatal("stalled predecessor did not publish", p.Stage)
	}
	runs, requeues := reviewWaitChecks(t, s, ids)
	t.Logf("stalled reviewer: %d test runs, %d requeues, %s", runs, requeues, time.Since(start))
}
