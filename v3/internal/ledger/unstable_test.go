package ledger

import (
	"errors"
	"fmt"
	"testing"
	"time"
)

// An individual predecessor that passes verification and then fails review
// or validation is unstable. Queued work waits instead of building on it
// from verification (including after PrepareCandidates) through its furthest
// failed gate, so a repeat failure requeues nothing. Each test logs requeue
// events before and after, the invalidations the bound saves, on disposable
// PostgreSQL.

func unstableFail(t *testing.T, s *Store, id int64, stage string) {
	t.Helper()
	a, err := s.ClaimAutomatic(t.Context(), id, time.Minute)
	if err != nil {
		t.Fatalf("claim %d at %s: %v", id, stage, err)
	}
	if a.Stage != stage {
		t.Fatalf("claim %d: stage %s, want %s", id, a.Stage, stage)
	}
	if err = s.Finish(t.Context(), a, Result{Outcome: "failed", Detail: stage + " rejected"}); err != nil {
		t.Fatalf("fail %d at %s: %v", id, stage, err)
	}
}

// unstableRebuild runs the Builder on a reworked item with a fresh head.
func unstableRebuild(t *testing.T, s *Store, id int64, tag string) {
	t.Helper()
	a, err := s.ClaimAutomatic(t.Context(), id, time.Minute)
	if err != nil || a.Stage != "building" {
		t.Fatalf("rebuild %d: %s %v", id, a.Stage, err)
	}
	if err = s.Finish(t.Context(), a, Result{Outcome: "passed", Base: "m1", Head: sha(t, tag)}); err != nil {
		t.Fatalf("rebuild %d: %v", id, err)
	}
}

func unstableReason(t *testing.T, s *Store, id int64) QueueReason {
	t.Helper()
	st, err := s.State(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	for _, q := range st.Queue {
		if q.WorkID == id {
			return q
		}
	}
	t.Fatalf("work %d missing from the queue reasons", id)
	return QueueReason{}
}

// unstableHeld checks that queued items cannot enter and that the queue
// explanation names the unstable predecessor and its stage.
func unstableHeld(t *testing.T, s *Store, ids []int64, pred int64, stage string) {
	t.Helper()
	for _, id := range ids {
		if _, err := s.ClaimAutomatic(t.Context(), id, time.Minute); !errors.Is(err, ErrBusy) {
			t.Fatalf("work %d built on unstable predecessor %d at %s: %v", id, pred, stage, err)
		}
		if q := unstableReason(t, s, id); q.Reason != "unstable" || q.Blocker != pred || q.BlockerStage != stage {
			t.Fatalf("work %d must wait on unstable %d at %s, got %+v", id, pred, stage, q)
		}
	}
}

// unstableVerify exercises the real PrepareCandidates-to-Finish interval for
// an unstable predecessor and checks that followers are held throughout.
func unstableVerify(t *testing.T, s *Store, id int64, base, tag string, held []int64) string {
	t.Helper()
	ctx := t.Context()
	va, err := s.ClaimAutomatic(ctx, id, time.Minute)
	if err != nil || va.Stage != "verifying" {
		t.Fatalf("claim verify %d: %s %v", id, va.Stage, err)
	}
	unstableHeld(t, s, held, id, "verifying")
	cand := sha(t, tag)
	if err := s.PrepareCandidates(ctx, []Assignment{va}, base, cand); err != nil {
		t.Fatalf("prepare %d: %v", id, err)
	}
	va.Base, va.Candidate = base, cand
	unstableHeld(t, s, held, id, "verifying")
	if err := s.Finish(ctx, va, Result{Outcome: "passed", Base: base, Candidate: cand}); err != nil {
		t.Fatalf("finish verify %d: %v", id, err)
	}
	return cand
}

func unstableRequeues(t *testing.T, s *Store, ids []int64) int {
	t.Helper()
	_, n := reviewWaitChecks(t, s, ids)
	return n
}

// unstableStore is laneStore with the unstable lead at operator priority 0
// and its followers at priority 1. Each scenario rebuilds the lead after a
// failure, and a fresh Builder submission joins the back of its priority
// (docs/queue-fairness.md), so equal priority would let the older followers
// enter first and never exercise the unstable lead. Every transition, claim
// and assertion is unchanged; queue_fairness_test.go covers equal priority.
func unstableStore(t *testing.T, lanes int, n int) (*Store, []int64, func(error)) {
	t.Helper()
	s, _, must := laneStore(t, lanes, 0)
	var ids []int64
	for i := 0; i < n; i++ {
		priority := 1
		if i == 0 {
			priority = 0
		}
		w, err := s.CreateBrief(t.Context(), Brief{Title: fmt.Sprint("lane item ", i), Criteria: "independent", Priority: priority})
		must(err)
		a, err := s.Claim(t.Context(), w.ID, time.Minute)
		must(err)
		must(s.Finish(t.Context(), a, Result{Outcome: "passed", Base: "m1", Head: sha(t, fmt.Sprint("h", i))}))
		ids = append(ids, w.ID)
	}
	return s, ids, must
}

func TestDivergedVerificationRequiresCurrentBlocker(t *testing.T) {
	for _, mode := range []string{"clean", "alone", "delayed", "rehearsal", "replacement"} {
		t.Run(mode, func(t *testing.T) {
			n := 2
			if mode == "alone" {
				n = 1
			}
			s, ids, must := unstableStore(t, 3, n)
			ctx := t.Context()
			id := ids[0]
			if mode != "clean" {
				passVerify(t, s, id, "m1")
				unstableFail(t, s, id, "review")
				unstableRebuild(t, s, id, "repair")
			}
			a, err := s.ClaimAutomatic(ctx, id, time.Minute)
			must(err)
			candidate := sha(t, "prepared")
			must(s.PrepareCandidates(ctx, []Assignment{a}, "m1", candidate))
			seen, err := s.FirstCandidate(ctx)
			must(err)
			switch mode {
			case "delayed":
				_, err = s.db.Exec(ctx, `UPDATE mw3_work SET body=jsonb_set(body,'{retry_at}',to_jsonb(clock_timestamp()+interval '1 hour')) WHERE id=$1`, ids[1])
				must(err)
			case "rehearsal":
				_, err = s.db.Exec(ctx, `UPDATE mw3_work SET body=jsonb_set(body,'{rehearsal_base}','"m1"') WHERE id=$1`, id)
				must(err)
				seen, err = s.FirstCandidate(ctx)
				must(err)
			case "replacement":
				stale := seen
				stale.scanPrincipal = "different lease"
				must(s.RequeueDiverged(ctx, stale, "outside"))
				stale = seen
				stale.Base = "different base"
				must(s.RequeueDiverged(ctx, stale, "outside"))
				_, err = s.db.Exec(ctx, `UPDATE mw3_work SET expires=clock_timestamp()-interval '1 second' WHERE id=$1`, id)
				must(err)
				a, err = s.ClaimAutomatic(ctx, id, time.Minute)
				must(err)
				must(s.RequeueDiverged(ctx, seen, "outside"))
				// The replacement has not yet prepared a candidate of its own.
				seen, err = s.FirstCandidate(ctx)
				must(err)
			}
			must(s.RequeueDiverged(ctx, seen, "outside"))
			held, err := s.Holds(ctx, a)
			must(err)
			w, err := s.Preview(ctx, id)
			must(err)
			if !held || w.Stage != "verifying" || w.Candidate != candidate || unstableRequeues(t, s, ids) != 0 {
				t.Fatal("discarded a nonblocking or replacement assignment", w)
			}
		})
	}
}

func TestUnstablePredecessorRepeatedReviewFailure(t *testing.T) {
	s, ids, must := unstableStore(t, 3, 3)
	ctx := t.Context()
	a, b, c := ids[0], ids[1], ids[2]
	candA := passVerify(t, s, a, "m1")
	candB := passVerify(t, s, b, candA)
	passVerify(t, s, c, candB)
	before := unstableRequeues(t, s, ids)
	unstableFail(t, s, a, "review")
	first := unstableRequeues(t, s, ids)
	if first-before != 2 {
		t.Fatalf("first review failure requeued %d, want the whole chain of 2", first-before)
	}
	w, err := s.Preview(ctx, a)
	must(err)
	if w.Stage != "rework" || w.FailedGate != "review" || w.Failures != 1 {
		t.Fatalf("failed gate not recorded: %s %q %d", w.Stage, w.FailedGate, w.Failures)
	}
	// The resubmission verifies fresh with a real PrepareCandidates-to-Finish
	// interval, then fails the same review again.
	unstableRebuild(t, s, a, "fix1")
	unstableVerify(t, s, a, "m2", "a-fix1", []int64{b, c})
	unstableHeld(t, s, []int64{b, c}, a, "review")
	unstableFail(t, s, a, "review")
	second := unstableRequeues(t, s, ids)
	if second != first {
		t.Fatalf("repeated review failure requeued %d more", second-first)
	}
	for _, id := range []int64{b, c} {
		p, err := s.Preview(ctx, id)
		must(err)
		if p.Stage != "queued" || p.Candidate != "" || p.QueueBase != "" || p.Failures != 0 {
			t.Fatalf("waiting work %d changed: %s failures %d", id, p.Stage, p.Failures)
		}
	}
	// Recovery: once review passes, speculation resumes at full width on
	// the exact new candidate, each follower with its own fresh test.
	unstableRebuild(t, s, a, "fix2")
	candA3 := unstableVerify(t, s, a, "m3", "a-fix2", []int64{b, c})
	unstableHeld(t, s, []int64{b, c}, a, "review")
	reviewWaitPass(t, s, a, "review")
	w, err = s.Preview(ctx, a)
	must(err)
	if w.Stage != "validation" || w.FailedGate != "" {
		t.Fatalf("passed review must clear the hold: %s %q", w.Stage, w.FailedGate)
	}
	nb, err := s.ClaimAutomatic(ctx, b, time.Minute)
	must(err)
	if nb.Stage != "verifying" || nb.QueueBase != candA3 || nb.QueueAfter != a {
		t.Fatalf("follower must verify on the recovered candidate: %s %s", nb.Stage, nb.QueueBase)
	}
	candB3 := sha(t, "b-on-a3")
	must(s.Finish(ctx, nb, Result{Outcome: "passed", Base: candA3, Candidate: candB3}))
	nc, err := s.ClaimAutomatic(ctx, c, time.Minute)
	must(err)
	if nc.QueueBase != candB3 {
		t.Fatalf("parallel train did not resume: %s", nc.QueueBase)
	}
	final := unstableRequeues(t, s, ids)
	if final != second {
		t.Fatalf("recovery requeued %d", final-second)
	}
	t.Logf("review: first failure requeued %d, repeat requeued %d (unbounded: 2), recovery requeued %d", first-before, second-first, final-second)
}

func TestUnstablePredecessorRepeatedValidationFailure(t *testing.T) {
	s, ids, must := unstableStore(t, 2, 2)
	ctx := t.Context()
	a, b := ids[0], ids[1]
	candA := passVerify(t, s, a, "m1")
	passVerify(t, s, b, candA)
	reviewWaitPass(t, s, a, "review")
	before := unstableRequeues(t, s, ids)
	unstableFail(t, s, a, "validation")
	first := unstableRequeues(t, s, ids)
	if first-before != 1 {
		t.Fatalf("first validation failure requeued %d, want 1", first-before)
	}
	unstableRebuild(t, s, a, "fix1")
	unstableVerify(t, s, a, "m2", "a-val-fix1", []int64{b})
	// It failed validation, so a passed review keeps the hold.
	unstableHeld(t, s, []int64{b}, a, "review")
	reviewWaitPass(t, s, a, "review")
	unstableHeld(t, s, []int64{b}, a, "validation")
	unstableFail(t, s, a, "validation")
	second := unstableRequeues(t, s, ids)
	if second != first {
		t.Fatalf("repeated validation failure requeued %d more", second-first)
	}
	unstableRebuild(t, s, a, "fix2")
	candA3 := unstableVerify(t, s, a, "m3", "a-val-fix2", []int64{b})
	reviewWaitPass(t, s, a, "review")
	unstableHeld(t, s, []int64{b}, a, "validation")
	reviewWaitPass(t, s, a, "validation")
	w, err := s.Preview(ctx, a)
	must(err)
	if w.Stage != "approved" || w.FailedGate != "" {
		t.Fatalf("passed validation must clear the hold: %s %q", w.Stage, w.FailedGate)
	}
	nb, err := s.ClaimAutomatic(ctx, b, time.Minute)
	must(err)
	if nb.Stage != "verifying" || nb.QueueBase != candA3 || nb.QueueAfter != a {
		t.Fatalf("follower must verify on the approved candidate: %s %s", nb.Stage, nb.QueueBase)
	}
	final := unstableRequeues(t, s, ids)
	t.Logf("validation: first failure requeued %d, repeat requeued %d (unbounded: 1), recovery requeued %d", first-before, second-first, final-second)
}

func TestUnstablePredecessorValidationThenReviewPreservesGate(t *testing.T) {
	s, ids, must := unstableStore(t, 2, 2)
	ctx := t.Context()
	a, b := ids[0], ids[1]
	candA := passVerify(t, s, a, "m1")
	passVerify(t, s, b, candA)
	reviewWaitPass(t, s, a, "review")
	unstableFail(t, s, a, "validation")
	w, err := s.Preview(ctx, a)
	must(err)
	if w.FailedGate != "validation" {
		t.Fatalf("validation failure gate = %q, want validation", w.FailedGate)
	}
	// Rebuild, verify, then fail review: the furthest failed gate must stay
	// validation rather than downgrading to review.
	unstableRebuild(t, s, a, "fix1")
	unstableVerify(t, s, a, "m2", "a-vr-fix1", []int64{b})
	unstableFail(t, s, a, "review")
	w, err = s.Preview(ctx, a)
	must(err)
	if w.Stage != "rework" || w.FailedGate != "validation" {
		t.Fatalf("review failure downgraded failed_gate: %s %q", w.Stage, w.FailedGate)
	}
	// Next attempt: passing review must not clear failed_gate while
	// validation has not yet passed.
	unstableRebuild(t, s, a, "fix2")
	candA3 := unstableVerify(t, s, a, "m3", "a-vr-fix2", []int64{b})
	reviewWaitPass(t, s, a, "review")
	w, err = s.Preview(ctx, a)
	must(err)
	if w.Stage != "validation" || w.FailedGate != "validation" {
		t.Fatalf("passing review cleared validation gate: %s %q", w.Stage, w.FailedGate)
	}
	unstableHeld(t, s, []int64{b}, a, "validation")
	reviewWaitPass(t, s, a, "validation")
	w, err = s.Preview(ctx, a)
	must(err)
	if w.Stage != "approved" || w.FailedGate != "" {
		t.Fatalf("passing validation must clear failed_gate: %s %q", w.Stage, w.FailedGate)
	}
	nb, err := s.ClaimAutomatic(ctx, b, time.Minute)
	must(err)
	if nb.Stage != "verifying" || nb.QueueBase != candA3 || nb.QueueAfter != a {
		t.Fatalf("follower must verify on cleared candidate: %s %s", nb.Stage, nb.QueueBase)
	}
}

func TestUnstablePredecessorBatchAdmission(t *testing.T) {
	s, ids, must := unstableStore(t, 3, 3)
	ctx := t.Context()
	a, b, c := ids[0], ids[1], ids[2]
	candA := passVerify(t, s, a, "m1")
	passVerify(t, s, b, candA)
	unstableFail(t, s, a, "review")
	unstableRebuild(t, s, a, "fix1")
	// 1. An unstable verifying lead cannot pull queued items into a shared
	// batch, either before or after PrepareCandidates.
	va, err := s.ClaimAutomatic(ctx, a, time.Minute)
	must(err)
	if va.Stage != "verifying" || va.FailedGate != "review" {
		t.Fatalf("expected unstable verifying lead, got %s %q", va.Stage, va.FailedGate)
	}
	members, err := s.JoinBatch(ctx, va, time.Minute, 3)
	must(err)
	if len(members) != 0 {
		t.Fatalf("unstable lead pulled %d members before prepare", len(members))
	}
	cands, err := s.BatchCandidates(ctx, a, va.Builders, nil, 0, 10)
	must(err)
	if len(cands) != 0 {
		t.Fatalf("BatchCandidates returned %d items for unstable lead", len(cands))
	}
	candA2 := sha(t, "a-batch-fix1")
	must(s.PrepareCandidates(ctx, []Assignment{va}, "m2", candA2))
	va.Base, va.Candidate = "m2", candA2
	members, err = s.JoinBatch(ctx, va, time.Minute, 3)
	must(err)
	if len(members) != 0 {
		t.Fatalf("unstable lead pulled %d members after prepare", len(members))
	}
	must(s.Finish(ctx, va, Result{Outcome: "passed", Base: "m2", Candidate: candA2}))
	// 2. While an unstable predecessor is in flight (review), even a clean
	// verifying lead (claimed explicitly via Claim) cannot pull queued items
	// into a shared batch.
	vb, err := s.Claim(ctx, b, time.Minute)
	must(err)
	members, err = s.JoinBatch(ctx, vb, time.Minute, 3)
	must(err)
	if len(members) != 0 {
		t.Fatalf("clean lead pulled %d members while unstable predecessor in flight", len(members))
	}
	cands, err = s.BatchCandidates(ctx, b, vb.Builders, nil, 0, 10)
	must(err)
	if len(cands) != 0 {
		t.Fatalf("BatchCandidates returned %d items while unstable predecessor in flight", len(cands))
	}
	// 3. Once the unstable predecessor leaves the pipeline (rework) and
	// rebuilds back to queued, clean verifying work can still batch with
	// other clean queued items while excluding the unstable queued item.
	unstableFail(t, s, a, "review")
	// b was requeued when a failed review; claim b cleanly while a is in rework.
	vb2, err := s.ClaimAutomatic(ctx, b, time.Minute)
	must(err)
	unstableRebuild(t, s, a, "fix2")
	cands, err = s.BatchCandidates(ctx, b, vb2.Builders, nil, 0, 10)
	must(err)
	if len(cands) != 1 || cands[0].ID != c {
		t.Fatalf("BatchCandidates must offer only clean item %d, got %+v", c, cands)
	}
	members, err = s.JoinBatch(ctx, vb2, time.Minute, 3)
	must(err)
	if len(members) != 1 || members[0].ID != c {
		t.Fatalf("clean lead must batch only clean item %d, got %+v", c, members)
	}
}

func TestCleanParallelTrainUnbounded(t *testing.T) {
	s, ids, must := unstableStore(t, 3, 3)
	ctx := t.Context()
	a, b, c := ids[0], ids[1], ids[2]
	// A test failure on main is not an unstable gate: it never reached review.
	first, err := s.ClaimAutomatic(ctx, a, time.Minute)
	must(err)
	must(s.Finish(ctx, first, Result{Outcome: "failed", Detail: "test failed"}))
	w, err := s.Preview(ctx, a)
	must(err)
	if w.Stage != "rework" || w.FailedGate != "" {
		t.Fatalf("verification failure marked a gate: %s %q", w.Stage, w.FailedGate)
	}
	unstableRebuild(t, s, a, "fixed")
	// Healthy speculation during the PrepareCandidates-to-Finish interval is
	// preserved for clean work.
	va, err := s.ClaimAutomatic(ctx, a, time.Minute)
	must(err)
	candA := sha(t, "a-clean")
	must(s.PrepareCandidates(ctx, []Assignment{va}, "m1", candA))
	va.Base, va.Candidate = "m1", candA
	vb, err := s.ClaimAutomatic(ctx, b, time.Minute)
	must(err)
	if vb.Stage != "verifying" || vb.QueueBase != candA || vb.QueueAfter != a {
		t.Fatalf("clean prepared candidate blocked follower: %s %s", vb.Stage, vb.QueueBase)
	}
	must(s.Finish(ctx, va, Result{Outcome: "passed", Base: "m1", Candidate: candA}))
	candB := sha(t, "b-clean")
	must(s.Finish(ctx, vb, Result{Outcome: "passed", Base: candA, Candidate: candB}))
	reviewWaitPass(t, s, a, "review")
	cc, err := s.ClaimAutomatic(ctx, c, time.Minute)
	must(err)
	if cc.QueueBase != candB {
		t.Fatalf("clean train lost width: %s", cc.QueueBase)
	}
	st, err := s.State(ctx)
	must(err)
	for _, q := range st.Queue {
		if q.Reason == "unstable" {
			t.Fatalf("clean work reported unstable: %+v", q)
		}
	}
	if n := unstableRequeues(t, s, ids); n != 0 {
		t.Fatalf("clean train requeued %d", n)
	}
	t.Logf("clean parallel train: 3 candidates in flight, 0 requeues")
}

func TestUnstableVerificationWithDiscardedFollowers(t *testing.T) {
	s, ids, must := unstableStore(t, 3, 3)
	ctx := t.Context()
	a, b, c := ids[0], ids[1], ids[2]
	va, err := s.ClaimAutomatic(ctx, a, time.Minute)
	must(err)
	va.Base, va.Candidate = "m1", sha(t, "first")
	must(s.PrepareCandidates(ctx, []Assignment{va}, va.Base, va.Candidate))
	candB := passVerify(t, s, b, va.Candidate)
	passVerify(t, s, c, candB)
	must(s.Finish(ctx, va, Result{Outcome: "failed", Detail: "offline test failed"}))
	if n := unstableRequeues(t, s, ids); n != 2 {
		t.Fatalf("want both speculative followers requeued, got %d", n)
	}
	unstableRebuild(t, s, a, "repair")
	fixed := unstableVerify(t, s, a, "m2", "repaired", []int64{b, c})
	vb, err := s.ClaimAutomatic(ctx, b, time.Minute)
	must(err)
	if vb.QueueAfter != a || vb.QueueBase != fixed || vb.Failures != 0 {
		t.Fatalf("expected fresh verification against repair, got %d %s failures=%d", vb.QueueAfter, vb.QueueBase, vb.Failures)
	}
}
