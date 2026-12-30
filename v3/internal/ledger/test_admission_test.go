package ledger

import (
	"errors"
	"fmt"
	"testing"
	"time"
)

// Test-capacity admission on disposable PostgreSQL. A candidate published by
// PrepareCandidates must not bind speculative followers while the test host
// still waits for capacity: the trusted adapter's admission gates them, and
// one admission releases a shared batch candidate. Adapters without a
// trusted signal never record a gate and keep binding as before.

// prepareUnadmitted emulates the Coordinator order in the runner: fence the
// candidate, publish it, and leave it unadmitted.
func prepareUnadmitted(t *testing.T, s *Store, a Assignment, base string) string {
	t.Helper()
	if err := s.TestAdmission(t.Context(), a, false); err != nil {
		t.Fatalf("fence %d: %v", a.ID, err)
	}
	cand := sha(t, fmt.Sprint("cand", a.ID, base))
	if err := s.PrepareCandidates(t.Context(), []Assignment{a}, base, cand); err != nil {
		t.Fatalf("prepare %d: %v", a.ID, err)
	}
	return cand
}

func claim(t *testing.T, s *Store, id int64) Assignment {
	t.Helper()
	a, err := s.ClaimAutomatic(t.Context(), id, time.Minute)
	if err != nil {
		t.Fatalf("claim %d: %v", id, err)
	}
	return a
}

func followerReason(t *testing.T, s *Store, id int64) QueueReason {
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
	t.Fatalf("no queue reason for %d", id)
	return QueueReason{}
}

func requeuedCount(t *testing.T, s *Store, ids []int64) int {
	t.Helper()
	var n int
	if err := s.db.QueryRow(t.Context(), `SELECT count(*) FROM mw3_events WHERE work_id=ANY($1) AND action='requeued'`, ids).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func TestUnadmittedCandidateHoldsFollowers(t *testing.T) {
	s, ids, must := laneStore(t, 2, 2)
	ctx := t.Context()
	lead := claim(t, s, ids[0])
	cand := prepareUnadmitted(t, s, lead, "m1")

	// The unadmitted candidate cannot take a follower yet.
	if _, err := s.ClaimAutomatic(ctx, ids[1], time.Minute); !errors.Is(err, ErrBusy) {
		t.Fatalf("unadmitted lead must hold the follower, got %v", err)
	}
	if q := followerReason(t, s, ids[1]); q.Reason != "unadmitted" || q.Blocker != lead.ID || q.BlockerStage != "verifying" {
		t.Fatal("queue must explain the unadmitted wait", q)
	}

	// Admission into a real test attempt releases the overlap on the same
	// candidate.
	must(s.TestAdmission(ctx, lead, true))
	b := claim(t, s, ids[1])
	if b.QueueBase != cand || b.QueueAfter != lead.ID {
		t.Fatal("admitted candidate must bind the follower again", b.QueueBase, b.QueueAfter)
	}
}

func TestNoSlotOutcomeLeavesNoFollowersToDiscard(t *testing.T) {
	s, ids, must := laneStore(t, 2, 2)
	ctx := t.Context()
	lead := claim(t, s, ids[0])
	cand := prepareUnadmitted(t, s, lead, "m1")
	_ = cand

	// The whole delay passes without admission; no follower ever bound.
	if _, err := s.ClaimAutomatic(ctx, ids[1], time.Minute); !errors.Is(err, ErrBusy) {
		t.Fatalf("follower must stay queued, got %v", err)
	}
	fa := lead
	fa.Base, fa.Candidate = "m1", cand
	must(s.Finish(ctx, fa, Result{Outcome: "slot", Base: "m1", Candidate: cand}))
	// Followers, not the lead: a discarded follower starts a canceled run.
	if n := requeuedCount(t, s, ids[1:]); n != 0 {
		t.Fatal("an unbound follower can never be discarded", n)
	}

	// The next entrant starts fresh on main instead of the dead candidate.
	b := claim(t, s, ids[1])
	if b.QueueBase != "" || b.QueueAfter != 0 {
		t.Fatal("follower must not bind the discarded candidate", b.QueueBase, b.QueueAfter)
	}
}

// expire ends the current lease so the lease watcher's recovery can
// replace the assignment with a fresh epoch.
func expire(t *testing.T, s *Store, id int64) {
	t.Helper()
	if _, err := s.db.Exec(t.Context(), `UPDATE mw3_work SET expires=clock_timestamp()-'1s'::interval WHERE id=$1`, id); err != nil {
		t.Fatal(err)
	}
}

func TestStaleAdmissionNeverReleasesAnotherEpoch(t *testing.T) {
	s, ids, must := laneStore(t, 2, 2)
	ctx := t.Context()
	lead := claim(t, s, ids[0])
	cand := prepareUnadmitted(t, s, lead, "m1")
	stale := lead

	// The lease is lost and recovered: a new epoch with a new principal.
	expire(t, s, lead.ID)
	lead = claim(t, s, ids[0])
	if lead.Epoch != stale.Epoch+1 {
		t.Fatal("expected a replacement epoch", lead.Epoch, stale.Epoch)
	}

	// The stale signal must be refused and must not touch the replacement.
	// The carried fence stays up across the replacement epoch, so the lost
	// signal can never release it and the candidate is never bindable in the
	// window before the replacement re-fences.
	if err := s.TestAdmission(ctx, stale, true); !errors.Is(err, ErrStale) {
		t.Fatalf("stale admission: %v", err)
	}
	w, err := s.Preview(ctx, lead.ID)
	if err != nil || w.TestAdmitted == nil || *w.TestAdmitted {
		t.Fatal("stale signal must leave the replacement fenced", w.TestAdmitted, err)
	}
	if _, err := s.ClaimAutomatic(ctx, ids[1], time.Minute); !errors.Is(err, ErrBusy) {
		t.Fatalf("carried fence must hold followers after recovery, got %v", err)
	}
	if _, err := s.ClaimAutomatic(ctx, ids[1], time.Minute); !errors.Is(err, ErrBusy) {
		t.Fatalf("replacement hold must gate followers, got %v", err)
	}
	must(s.TestAdmission(ctx, lead, true))
	b := claim(t, s, ids[1])
	if b.QueueBase != cand {
		t.Fatal("replacement admission must bind the follower", b.QueueBase)
	}
}

func TestUnsupportedAdapterKeepsBindingFollowers(t *testing.T) {
	s, ids, must := laneStore(t, 2, 2)
	ctx := t.Context()
	lead := claim(t, s, ids[0])
	cand := sha(t, fmt.Sprint("cand", lead.ID, "m1"))
	// No TestAdmission call: an adapter without a trusted progress report.
	must(s.PrepareCandidates(ctx, []Assignment{lead}, "m1", cand))
	b := claim(t, s, ids[1])
	if b.QueueBase != cand || b.QueueAfter != lead.ID {
		t.Fatal("adapters without a trusted signal keep the old binding", b.QueueBase, b.QueueAfter)
	}
}

func TestOneFencedAdmissionReleasesSharedBatchCandidate(t *testing.T) {
	s, ids, must := laneStore(t, 3, 3)
	ctx := t.Context()
	lead := claim(t, s, ids[0])
	// JoinBatch leases the members the way a shared run does.
	members, err := s.JoinBatch(ctx, lead, time.Minute, 2)
	if err != nil || len(members) != 1 {
		t.Fatalf("join batch: %v %d", err, len(members))
	}
	second := members[0]
	// joinBatch stores the shared group on the lead row; the assignment must
	// carry it for PrepareCandidates, exactly as the batch runner does.
	lead.Group = second.Group
	// The fixed verifyGroup fences every kept member before publishing; the
	// test replays exactly that call order. (Fencing only the lead is the
	// regression this guards against: the highest (lane, id) member sorts
	// last and would otherwise leave the shared candidate unheld.)
	for _, m := range []Assignment{lead, second} {
		must(s.TestAdmission(ctx, m, false))
	}
	cand := sha(t, "batch-cand")
	must(s.PrepareCandidates(ctx, []Assignment{lead, second}, "m1", cand))
	// The runner overwrites the lead's Group with a comma-separated work list
	// for the MW_GROUP environment before execution. Admission must release
	// through the trusted stored group identity, never this overwritten list.
	overwritten := lead
	overwritten.Group = fmt.Sprint(lead.ID) + "," + fmt.Sprint(second.ID)
	// The shared candidate holds the third item while nobody is admitted.
	if _, err := s.ClaimAutomatic(ctx, ids[2], time.Minute); !errors.Is(err, ErrBusy) {
		t.Fatalf("shared unadmitted candidate must hold the follower, got %v", err)
	}
	if q := followerReason(t, s, ids[2]); q.Reason != "unadmitted" {
		t.Fatal("queue must explain the shared wait", q)
	}
	// One fenced admission from the lead releases the whole shared candidate,
	// even though the assignment Group now carries the MW_GROUP work list.
	overwritten.Base, overwritten.Candidate = "m1", cand
	must(s.TestAdmission(ctx, overwritten, true))
	w2, err := s.Preview(ctx, second.ID)
	must(err)
	if w2.TestAdmitted == nil || !*w2.TestAdmitted {
		t.Fatal("stored group identity must release every batch member", w2.TestAdmitted)
	}
	b := claim(t, s, ids[2])
	if b.QueueBase != cand {
		t.Fatal("shared admission must bind the follower to the batch candidate", b.QueueBase)
	}
}

func TestAdmissionClearsOnRequeueAndFinish(t *testing.T) {
	s, ids, must := laneStore(t, 2, 2)
	ctx := t.Context()
	lead := claim(t, s, ids[0])
	cand := prepareUnadmitted(t, s, lead, "m1")

	// A failed verification discards the candidate and clears the gate with
	// it: the requeued lead binds nothing stale.
	fa := lead
	fa.Base, fa.Candidate = "m1", cand
	must(s.Finish(ctx, fa, Result{Outcome: "failed", Base: "m1", Candidate: cand}))
	w, err := s.Preview(ctx, lead.ID)
	must(err)
	if w.Stage != "rework" || w.Candidate != "" || w.TestAdmitted != nil || w.TestWaitMS != 0 {
		t.Fatal("requeue must clear the candidate and the admission gate", w.Stage, w.Candidate, w.TestAdmitted)
	}
}

// Replay each host outcome with and without admission on identical work.
// Count completed verifications separately from canceled follower starts.
func TestDelayAndOverlapCompareAgainstSameWorkload(t *testing.T) {
	run := func(gated, available bool) (canceled, passed int) {
		s, ids, must := laneStore(t, 2, 2)
		ctx := t.Context()
		lead := claim(t, s, ids[0])
		cand := sha(t, "lead")
		if gated {
			must(s.TestAdmission(ctx, lead, false))
		}
		must(s.PrepareCandidates(ctx, []Assignment{lead}, "m1", cand))
		lead.Base, lead.Candidate = "m1", cand
		if !available {
			must(s.TestWait(ctx, lead, time.Now().Add(-600259*time.Millisecond).UnixMilli()))
		} else if gated {
			must(s.TestAdmission(ctx, lead, true))
		}
		// Claim before the lead finishes so serial execution cannot pass.
		a, err := s.ClaimAutomatic(ctx, ids[1], time.Minute)
		if gated && !available {
			if !errors.Is(err, ErrBusy) {
				t.Fatalf("follower during slot wait: %v", err)
			}
		} else {
			must(err)
			if a.QueueBase != cand || a.QueueAfter != lead.ID {
				t.Fatalf("follower bound %d/%v want %s/%d", a.QueueAfter, a.QueueBase, cand, lead.ID)
			}
			must(s.PrepareCandidates(ctx, []Assignment{a}, cand, sha(t, "follower")))
			a.Base, a.Candidate = cand, sha(t, "follower")
		}
		if available {
			for _, item := range []Assignment{lead, a} {
				must(s.Finish(ctx, item, Result{Outcome: "passed", Base: item.Base, Candidate: item.Candidate}))
			}
		} else {
			must(s.Finish(ctx, lead, Result{Outcome: "slot", Base: "m1", Candidate: cand}))
		}
		for _, id := range ids {
			w, err := s.Preview(ctx, id)
			must(err)
			if w.Stage == "review" {
				passed++
			}
		}
		return requeuedCount(t, s, ids[1:]), passed
	}
	before, beforePassed := run(false, false)
	after, afterPassed := run(true, false)
	if before != 1 || after != 0 || beforePassed != 0 || afterPassed != 0 {
		t.Fatalf("no slot: canceled %d -> %d, passed %d -> %d", before, after, beforePassed, afterPassed)
	}
	before, beforePassed = run(false, true)
	after, afterPassed = run(true, true)
	if before != 0 || after != 0 || beforePassed != 2 || afterPassed != beforePassed {
		t.Fatalf("overlap: canceled %d -> %d, passed %d -> %d", before, after, beforePassed, afterPassed)
	}
}

// TestParkedLaterRowCannotBypassUnadmittedHold: a completed, parked or
// attention-held row ranked after the unadmitted member must not satisfy the
// "later in-flight row exists" check and release the hold.
func TestParkedLaterRowCannotBypassUnadmittedHold(t *testing.T) {
	s, ids, _ := laneStore(t, 3, 3)
	ctx := t.Context()
	lead := claim(t, s, ids[0])
	cand := prepareUnadmitted(t, s, lead, "m1")

	// A later row that is parked, not in flight, cannot outrank the hold even
	// with a candidate and a higher rank.
	if _, err := s.db.Exec(ctx, `UPDATE mw3_work SET body=body || jsonb_build_object('stage','parked','candidate','parked-c','lane',(coalesce((body->>'lane')::bigint,0)+5)) WHERE id=$1`, ids[2]); err != nil {
		t.Fatal(err)
	}
	if _, err := s.ClaimAutomatic(ctx, ids[1], time.Minute); !errors.Is(err, ErrBusy) {
		t.Fatalf("parked later row must not bypass the hold, got %v", err)
	}

	// Only a genuine in-flight, published, admitted row ranked later lifts it.
	if _, err := s.db.Exec(ctx, `UPDATE mw3_work SET body=jsonb_set(jsonb_set(body,'{stage}','"verifying"'),'{test_admitted}','true') WHERE id=$1`, ids[2]); err != nil {
		t.Fatal(err)
	}
	b := claim(t, s, ids[1])
	if b.QueueBase == "" || b.QueueBase == cand {
		t.Fatal("an admitted later candidate must release the hold", b.QueueBase)
	}
}

// TestBatchRearmRefencesEverySibling: a re-arm (admitted=false) on a shared
// batch candidate must propagate to all storedGroup siblings exactly like a
// release does, so the shared candidate stays fenced for bindQueue.
func TestBatchRearmRefencesEverySibling(t *testing.T) {
	s, ids, must := laneStore(t, 3, 3)
	ctx := t.Context()
	lead := claim(t, s, ids[0])
	members, err := s.JoinBatch(ctx, lead, time.Minute, 2)
	if err != nil || len(members) != 1 {
		t.Fatalf("join batch: %v %d", err, len(members))
	}
	second := members[0]
	lead.Group = second.Group
	for _, m := range []Assignment{lead, second} {
		must(s.TestAdmission(ctx, m, false))
	}
	cand := sha(t, "batch-rearm")
	must(s.PrepareCandidates(ctx, []Assignment{lead, second}, "m1", cand))

	// Release the shared candidate, then re-arm from one member.
	lead.Base, lead.Candidate = "m1", cand
	second.Base, second.Candidate = "m1", cand
	must(s.TestAdmission(ctx, lead, true))
	w, err := s.Preview(ctx, second.ID)
	must(err)
	if w.TestAdmitted == nil || !*w.TestAdmitted {
		t.Fatal("release must reach every batch sibling", w.TestAdmitted)
	}
	must(s.TestAdmission(ctx, lead, false))
	for _, id := range []int64{lead.ID, second.ID} {
		w, err := s.Preview(ctx, id)
		must(err)
		if w.TestAdmitted == nil || *w.TestAdmitted {
			t.Fatalf("re-arm must re-fence sibling %d", id)
		}
	}
	// The re-fenced shared candidate holds the queued follower again.
	if _, err := s.ClaimAutomatic(ctx, ids[2], time.Minute); !errors.Is(err, ErrBusy) {
		t.Fatalf("re-armed batch candidate must hold the follower, got %v", err)
	}
	if q := followerReason(t, s, ids[2]); q.Reason != "unadmitted" ||
		q.Blocker != lead.ID && q.Blocker != second.ID {
		t.Fatal("queue must explain the re-fenced wait", q)
	}
	// And a release from the other member lifts the whole fence again.
	second.Base, second.Candidate = "m1", cand
	must(s.TestAdmission(ctx, second, true))
	b := claim(t, s, ids[2])
	if b.QueueBase != cand {
		t.Fatal("sibling release must bind the follower to the batch candidate", b.QueueBase)
	}
}
