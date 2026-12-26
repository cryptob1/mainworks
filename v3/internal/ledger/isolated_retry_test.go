package ledger

import (
	"errors"
	"fmt"
	"slices"
	"testing"
	"time"

	"mainworks.local/v3/internal/pgtest"
)

// Isolated NeedsTestedBase retests keep a fair turn in the ordered queue.
// These tests reproduce the 05:27 cascade: an older verifier still testing
// the base, a check that failed on that speculative base, its descendants
// and continuous arrivals.

// isolatedRetryFixture builds the scene: an older verifier still testing the
// base, a submission requeued once as an isolated retest after failing on
// that speculative base, and two descendants of the discarded chain. With
// more than four ids an unrelated verifier enters a later lane first.
func isolatedRetryFixture(t *testing.T, s *Store, ids []int64, must func(error)) (Assignment, Assignment, Assignment, Assignment, Assignment) {
	t.Helper()
	ctx := t.Context()
	prepare := func(i int, base string) Assignment {
		a, err := s.ClaimAutomatic(ctx, ids[i], time.Minute)
		must(err)
		if a.QueueBase != "" {
			base = a.QueueBase
		}
		candidate := sha(t, fmt.Sprint("iso", i, base))
		must(s.PrepareCandidates(ctx, []Assignment{a}, base, candidate))
		a.Base, a.Candidate = base, candidate
		return a
	}
	older := prepare(0, "m1")
	var tail Assignment
	sixIdx, d1Idx, d2Idx := 1, 2, 3
	if len(ids) > 4 {
		tail = prepare(1, older.Candidate)
		sixIdx, d1Idx, d2Idx = 2, 3, 4
	}
	six124 := prepare(sixIdx, older.Candidate)
	d1 := prepare(d1Idx, six124.Candidate)
	d2 := prepare(d2Idx, d1.Candidate)
	must(s.Finish(ctx, six124, Result{Outcome: "failed", Detail: "inventory mismatch"}))
	w, err := s.Preview(ctx, six124.ID)
	must(err)
	if w.Stage != "queued" || !w.NeedsTestedBase || !w.Isolated || w.Failures != 0 {
		t.Fatalf("expected isolated retest: stage %s isolated %v ntbase %v failures %d", w.Stage, w.Isolated, w.NeedsTestedBase, w.Failures)
	}
	return older, six124, d1, d2, tail
}

// queueFresh moves a fresh ready submission through its Builder claim into
// the queue. A Builder claim starts no speculative chain, so it must stay
// possible while an isolated retest waits or verifies.
func queueFresh(t *testing.T, s *Store, id int64, tag string, must func(error)) {
	t.Helper()
	a, err := s.ClaimAutomatic(t.Context(), id, time.Minute)
	if err != nil {
		t.Fatalf("ready submission %d held without a reason: %v", id, err)
	}
	must(s.Finish(t.Context(), a, Result{Outcome: "passed", Base: "m1", Head: sha(t, tag)}))
}

func TestIsolatedRetryStopsCascadeAndStarvation(t *testing.T) {
	s, _, must := laneStore(t, 7, 0)
	ctx := t.Context()
	// Priority 1 lets a priority-0 arrival outrank the verifying retest.
	var ids []int64
	for i := 0; i < 7; i++ {
		w, err := s.CreateBrief(ctx, Brief{Title: fmt.Sprint("lane item ", i), Criteria: "independent", Priority: 1})
		must(err)
		a, err := s.Claim(ctx, w.ID, time.Minute)
		must(err)
		must(s.Finish(ctx, a, Result{Outcome: "passed", Base: "m1", Head: sha(t, fmt.Sprint("h", i))}))
		ids = append(ids, w.ID)
	}
	older, six124, d1, d2, tail := isolatedRetryFixture(t, s, ids, must)
	for _, id := range []int64{d1.ID, d2.ID} {
		p, err := s.Preview(ctx, id)
		must(err)
		if p.Stage != "queued" || p.Failures != 0 {
			t.Fatalf("descendant %d: %s failures %d", id, p.Stage, p.Failures)
		}
	}
	// Two queued lane items and a late arrival claimed by its Builder wait
	// behind the eligible isolated retest.
	waiting := []int64{ids[5], ids[6]}
	fresh, err := s.CreateBrief(ctx, Brief{Title: "late arrival", Criteria: "independent", Priority: 1})
	must(err)
	queueFresh(t, s, fresh.ID, "late", must)
	waiting = append(waiting, fresh.ID)
	if next, err := s.Next(ctx); err != nil || next != 0 {
		t.Fatalf("dispatch admitted %d while the eligible isolated retry waits", next)
	}
	for _, id := range append(slices.Clone(waiting), d1.ID, d2.ID) {
		if _, err := s.ClaimAutomatic(ctx, id, time.Minute); !errors.Is(err, ErrBusy) {
			t.Fatalf("work %d jumped the eligible isolated retry: %v", id, err)
		}
	}
	// The retest waits on the verifier testing its base. Every queued
	// waiter, including the late arrival, names the retest itself.
	state, err := s.State(ctx)
	must(err)
	seen := map[int64]QueueReason{}
	for _, q := range state.Queue {
		seen[q.WorkID] = q
	}
	if q := seen[six124.ID]; q.Reason != "lane" || q.BlockerStage != "verifying" || q.Blocker != tail.ID {
		t.Fatalf("wrong wait reason for the isolated retry: %+v", q)
	}
	for _, id := range append(slices.Clone(waiting), d1.ID, d2.ID) {
		if q, ok := seen[id]; !ok || q.Reason != "retest" || q.BlockerStage != "queued" || q.Blocker != six124.ID {
			t.Fatalf("queued waiter %d must name the isolated retest %d, got %+v (present %v)", id, six124.ID, q, ok)
		}
	}
	must(s.Finish(ctx, tail, Result{Outcome: "passed", Base: tail.Base, Candidate: tail.Candidate}))
	must(s.Finish(ctx, older, Result{Outcome: "passed", Base: older.Base, Candidate: older.Candidate}))
	if next, err := s.Next(ctx); err != nil || next != six124.ID {
		t.Fatalf("dispatch must give the isolated retry its fair turn first, got %d", next)
	}
	retry, err := s.ClaimAutomatic(ctx, six124.ID, time.Minute)
	must(err)
	if !retry.Isolated || (retry.QueueBase != older.Candidate && retry.QueueBase != tail.Candidate) {
		t.Fatal("retry must verify on the tested base", retry.QueueBase)
	}
	candidate := sha(t, "isoretry")
	must(s.PrepareCandidates(ctx, []Assignment{retry}, retry.QueueBase, candidate))
	retry.Base, retry.Candidate = retry.QueueBase, candidate
	// A Builder can still claim a fresh submission while the retest verifies.
	during, err := s.CreateBrief(ctx, Brief{Title: "during verify", Criteria: "independent", Priority: 1})
	must(err)
	queueFresh(t, s, during.ID, "during", must)
	waiting = append(waiting, during.ID)
	// Even a queued item that outranks the retest may not build on it.
	urgent, err := s.CreateBrief(ctx, Brief{Title: "urgent waiter", Criteria: "independent", Priority: 0})
	must(err)
	queueFresh(t, s, urgent.ID, "urgent", must)
	waiting = append(waiting, urgent.ID)
	for _, id := range append(slices.Clone(waiting), d1.ID, d2.ID) {
		if _, err := s.ClaimAutomatic(ctx, id, time.Minute); !errors.Is(err, ErrBusy) {
			t.Fatalf("work %d built on the unproven isolated retry: %v", id, err)
		}
	}
	state, err = s.State(ctx)
	must(err)
	seen = map[int64]QueueReason{}
	for _, q := range state.Queue {
		seen[q.WorkID] = q
	}
	if _, ok := seen[six124.ID]; ok {
		t.Fatal("verifying retry must not be queued")
	}
	for _, id := range append(slices.Clone(waiting), d1.ID, d2.ID) {
		if q, ok := seen[id]; !ok || q.Reason != "retest" || q.BlockerStage != "verifying" || q.Blocker != six124.ID {
			t.Fatalf("queued waiter %d must name the verifying retry %d, got %+v (present %v)", id, six124.ID, q, ok)
		}
	}
	// The retry fails for real on the tested base. Nothing behind it is
	// requeued or charged again, and full parallelism resumes at once.
	must(s.Finish(ctx, retry, Result{Outcome: "failed", Detail: "inventory mismatch on tested base"}))
	w, err := s.Preview(ctx, six124.ID)
	must(err)
	if w.Stage != "rework" || w.Failures != 1 {
		t.Fatalf("confirmed retry failure: %s failures %d", w.Stage, w.Failures)
	}
	for _, id := range []int64{d1.ID, d2.ID} {
		p, err := s.Preview(ctx, id)
		must(err)
		if p.Stage != "queued" || p.Failures != 0 {
			t.Fatalf("cascade behind the isolated retry: %d %s failures %d", id, p.Stage, p.Failures)
		}
	}
	for _, id := range []int64{urgent.ID, d1.ID, d2.ID, ids[5], ids[6]} {
		a, err := s.ClaimAutomatic(ctx, id, time.Minute)
		if err != nil {
			t.Fatalf("claim %d in recovery: %v", id, err)
		}
		cand := sha(t, fmt.Sprint("re", id))
		base := a.QueueBase
		if base == "" {
			base = "m1"
		}
		must(s.PrepareCandidates(ctx, []Assignment{a}, base, cand))
		a.Base, a.Candidate = base, cand
		must(s.Finish(ctx, a, Result{Outcome: "passed", Base: a.Base, Candidate: a.Candidate}))
	}
	// All seven configured lanes are busy: the limit is the configured one.
	if _, err := s.ClaimAutomatic(ctx, fresh.ID, time.Minute); !errors.Is(err, ErrBusy) {
		t.Fatalf("capacity limit vanished after the retry failure: %v", err)
	}
	after, err := s.CreateBrief(ctx, Brief{Title: "after failure", Criteria: "independent"})
	must(err)
	queueFresh(t, s, after.ID, "afterfailure", must)
	state, err = s.State(ctx)
	must(err)
	checked := 0
	for _, q := range state.Queue {
		if q.WorkID != fresh.ID && q.WorkID != during.ID && q.WorkID != after.ID {
			continue
		}
		checked++
		if q.Reason == "retest" || q.Blocker == six124.ID || q.Reason == "unknown" {
			t.Fatalf("stale blocker after the retry failure: %+v", q)
		}
	}
	if checked != 3 {
		t.Fatalf("recovery queue reasons incomplete, checked %d", checked)
	}
}

// Stalled work ranked ahead of the retest never starves it: delayed,
// parked, held, dependency-blocked and conflicting items all rank before
// the isolated retest here, and none of them blocks it or deadlocks.
func TestIsolatedRetryNotBlockedByStalledWork(t *testing.T) {
	s, err := Open(t.Context(), pgtest.URL(t), "lane:"+t.TempDir())
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	must(err)
	t.Cleanup(s.Close)
	s.SetLanes(7)
	ctx := t.Context()
	mkQueued := func(title string, priority int) int64 {
		w, err := s.CreateBrief(ctx, Brief{Title: title, Criteria: "independent", Priority: priority})
		must(err)
		a, err := s.Claim(ctx, w.ID, time.Minute)
		must(err)
		must(s.Finish(ctx, a, Result{Outcome: "passed", Base: "m1", Head: sha(t, title)}))
		return w.ID
	}
	lateID := mkQueued("delayed", 0)
	a, err := s.ClaimAutomatic(ctx, lateID, time.Minute)
	must(err)
	must(s.Finish(ctx, a, Result{Outcome: "retry"}))
	parkedID := mkQueued("parked", 0)
	for i := 0; i < 3; i++ {
		var a Assignment
		var err error
		if i == 0 {
			a, err = s.ClaimAutomatic(ctx, parkedID, time.Minute)
		} else {
			// Later rounds wait in a recorded backoff, as mw step would claim.
			a, err = s.Claim(ctx, parkedID, time.Minute)
		}
		must(err)
		must(s.Finish(ctx, a, Result{Outcome: "retry", Detail: "still broken"}))
	}
	depIDs, err := s.Plan(ctx, "dep chain", []Brief{
		{Title: "dep head", Criteria: "independent"},
		{Title: "dep follower", Criteria: "independent", Needs: &[]int{1}},
	})
	must(err)
	deferID := depIDs[1]
	if _, err := s.Claim(ctx, deferID, time.Minute); !errors.Is(err, ErrBusy) {
		t.Fatalf("dependency-blocked item must wait: %v", err)
	}
	a, err = s.Claim(ctx, depIDs[0], time.Minute)
	must(err)
	must(s.Finish(ctx, a, Result{Outcome: "passed", Base: "m1", Head: sha(t, "dephead")}))
	// The dependency head holds a review lane, so its follower stays blocked.
	passVerify(t, s, depIDs[0], "m1")
	qp, err := s.Preview(ctx, depIDs[0])
	must(err)
	qp.Account, qp.Waiting = "independent", ""
	a, err = s.ClaimReserved(ctx, qp, time.Minute, true)
	must(err)
	must(s.Finish(ctx, a, Result{Outcome: "waiting"}))
	heldID := mkQueued("held", 0)
	if held := passVerify(t, s, heldID, "m1"); held == "" {
		t.Fatal("expected a reviewed candidate")
	}
	p, err := s.Preview(ctx, heldID)
	must(err)
	p.Account, p.Waiting = "independent", ""
	a, err = s.ClaimReserved(ctx, p, time.Minute, true)
	must(err)
	must(s.Finish(ctx, a, Result{Outcome: "waiting"}))
	conflictW, err := s.CreateBrief(ctx, Brief{Title: "conflicting", Criteria: "independent"})
	must(err)
	conflictID := conflictW.ID
	// The isolated fixture ranks behind every item above.
	var ids []int64
	for i := 0; i < 4; i++ {
		w, err := s.CreateBrief(ctx, Brief{Title: fmt.Sprint("iso item ", i), Criteria: "independent", Priority: 2})
		must(err)
		a, err := s.Claim(ctx, w.ID, time.Minute)
		must(err)
		must(s.Finish(ctx, a, Result{Outcome: "passed", Base: "m1", Head: sha(t, fmt.Sprint("iso", i))}))
		ids = append(ids, w.ID)
	}
	older, six124, _, _, _ := isolatedRetryFixture(t, s, ids, must)
	// Defer the conflicting row onto the older verifier's unproven candidate.
	a, err = s.ClaimAutomatic(ctx, conflictID, time.Minute)
	must(err)
	must(s.Finish(ctx, a, Result{Outcome: "passed", Base: "m1", Head: sha(t, "conflicting")}))
	a, err = s.ClaimAutomatic(ctx, conflictID, time.Minute)
	must(err)
	if a.QueueBase != older.Candidate {
		t.Fatalf("conflicting row must bind to the in-flight candidate: %s", a.QueueBase)
	}
	must(s.Finish(ctx, a, Result{Outcome: "deferred", Detail: "merge conflict against the speculative predecessor"}))
	p, err = s.Preview(ctx, conflictID)
	must(err)
	if p.Stage != "queued" || p.QueueBase != older.Candidate || p.Conflicts != 0 {
		t.Fatalf("expected a queued conflict-blocked row: %+v", p)
	}
	must(s.Finish(ctx, older, Result{Outcome: "passed", Base: older.Base, Candidate: older.Candidate}))
	state, err := s.State(ctx)
	must(err)
	reasons := map[int64]QueueReason{}
	for _, q := range state.Queue {
		reasons[q.WorkID] = q
	}
	if q, ok := reasons[lateID]; ok && q.Reason != "retry" {
		t.Fatalf("delayed item must report backoff, got %+v", q)
	}
	if q, ok := reasons[parkedID]; ok && q.Reason != "parked" {
		t.Fatalf("parked item must report parked, got %+v", q)
	}
	if q := reasons[conflictID]; q.Reason != "lane" || q.Blocker != older.ID || q.BlockerStage == "" {
		t.Fatalf("conflicting row must name its in-flight base: %+v", q)
	}
	if q := reasons[six124.ID]; q.Reason != "next" {
		t.Fatalf("isolated retest must be next, got %+v", q)
	}
	// The retest is admissible now, while conflicting, dependency-blocked
	// and held rows rank ahead of it.
	retry, err := s.ClaimAutomatic(ctx, six124.ID, time.Minute)
	must(err)
	if !retry.Isolated || retry.Failures != 0 {
		t.Fatal("retry must keep its isolated retest rights")
	}
	cand := sha(t, "stalledretry")
	must(s.PrepareCandidates(ctx, []Assignment{retry}, retry.QueueBase, cand))
	retry.Base, retry.Candidate = retry.QueueBase, cand
	must(s.Finish(ctx, retry, Result{Outcome: "passed", Base: retry.QueueBase, Candidate: cand}))
	drainLive := func(id int64) {
		t.Helper()
		for i := 0; ; i++ {
			p, err := s.Preview(ctx, id)
			must(err)
			if p.Stage == "live" {
				return
			}
			var a Assignment
			if p.Waiting != "" {
				p.Account, p.Waiting = "independent", ""
				a, err = s.ClaimReserved(ctx, p, time.Minute, true)
			} else {
				a, err = s.ClaimAutomatic(ctx, id, time.Minute)
			}
			if err != nil {
				t.Fatalf("claim %s for work %d: %v", p.Stage, id, err)
			}
			r := Result{Outcome: "passed"}
			if a.Stage == "verifying" {
				if a.Candidate == "" {
					base := a.QueueBase
					if base == "" {
						base = "main"
					}
					cand := sha(t, fmt.Sprint("drain", id))
					must(s.PrepareCandidates(ctx, []Assignment{a}, base, cand))
					a.Base, a.Candidate = base, cand
				}
				r.Base, r.Candidate = a.Base, a.Candidate
			}
			must(s.Finish(ctx, a, r))
			if i > 20 {
				t.Fatalf("work %d did not drain", id)
			}
		}
	}
	drainLive(depIDs[0])
	drainLive(heldID)
	drainLive(older.ID)
	drainLive(six124.ID)
	drainLive(conflictID)
	a, err = s.Claim(ctx, deferID, time.Minute)
	must(err)
	must(s.Finish(ctx, a, Result{Outcome: "passed", Base: "m1", Head: sha(t, "depfollower")}))
	drainLive(deferID)
	state, err = s.State(ctx)
	must(err)
	for _, w := range state.Work {
		if w.ID == lateID || w.ID == parkedID {
			continue
		}
		if w.Failures != 0 || w.Retries != 0 || w.Recoveries != 0 || w.Conflicts != 0 {
			t.Fatalf("work %d (%s) charged through the stalled-work drain: failures %d retries %d recoveries %d conflicts %d", w.ID, w.Title, w.Failures, w.Retries, w.Recoveries, w.Conflicts)
		}
	}
}

// With one lane there is no queue turn: the serial lane holder is reported.
func TestIsolatedRetrySingleLaneReportsLaneHolder(t *testing.T) {
	s, ids, must := laneStore(t, 3, 3)
	ctx := t.Context()
	older, err := s.ClaimAutomatic(ctx, ids[0], time.Minute)
	must(err)
	cand := sha(t, "singlelane")
	must(s.PrepareCandidates(ctx, []Assignment{older}, "m1", cand))
	second, err := s.ClaimAutomatic(ctx, ids[1], time.Minute)
	must(err)
	if second.QueueBase != cand {
		t.Fatalf("work %d must bind to the speculative base: %s", ids[1], second.QueueBase)
	}
	must(s.PrepareCandidates(ctx, []Assignment{second}, second.QueueBase, sha(t, "singlelanesecond")))
	second.Base, second.Candidate = second.QueueBase, sha(t, "singlelanesecond")
	must(s.Finish(ctx, second, Result{Outcome: "failed", Detail: "inventory mismatch"}))
	w, err := s.Preview(ctx, second.ID)
	must(err)
	if w.Stage != "queued" || !w.NeedsTestedBase || !w.Isolated {
		t.Fatalf("expected isolated retest: %+v", w)
	}
	s.SetLanes(1)
	state, err := s.State(ctx)
	must(err)
	found := false
	for _, q := range state.Queue {
		if q.Reason == "retest" {
			t.Fatalf("serial mode must not report a retest turn: %+v", q)
		}
		if q.WorkID == second.ID {
			found = true
			if q.Reason != "lane" || q.Blocker != older.ID || q.BlockerStage != "verifying" || q.TestLanes != 1 {
				t.Fatalf("serial retest must name the lane holder: %+v", q)
			}
		}
	}
	if !found {
		t.Fatal("serial retest missing from the queue reasons")
	}
}

// An earlier queued retest ranks ahead of the retry. It takes its own turn
// first and the retry follows: earlier waiting work cannot deadlock it.
func TestIsolatedRetryEarlierWaiterNoDeadlock(t *testing.T) {
	s, ids, must := laneStore(t, 5, 6)
	ctx := t.Context()
	older, err := s.ClaimAutomatic(ctx, ids[0], time.Minute)
	must(err)
	candOlder := sha(t, "olderbase")
	must(s.PrepareCandidates(ctx, []Assignment{older}, "m1", candOlder))
	older.Base, older.Candidate = "m1", candOlder
	early, err := s.ClaimAutomatic(ctx, ids[1], time.Minute)
	must(err)
	if early.QueueBase != candOlder {
		t.Fatalf("work %d must bind to the speculative base: %s", ids[1], early.QueueBase)
	}
	candEarly := sha(t, "earlycand")
	must(s.PrepareCandidates(ctx, []Assignment{early}, early.QueueBase, candEarly))
	early.Base, early.Candidate = early.QueueBase, candEarly
	second, err := s.ClaimAutomatic(ctx, ids[2], time.Minute)
	must(err)
	if second.QueueBase != candEarly {
		t.Fatalf("work %d must bind to the speculative chain: %s", ids[2], second.QueueBase)
	}
	failOnBase := func(a Assignment, id int64, tag string) {
		t.Helper()
		if a.Candidate == "" {
			cand := sha(t, tag)
			must(s.PrepareCandidates(ctx, []Assignment{a}, a.QueueBase, cand))
			a.Base, a.Candidate = a.QueueBase, cand
		}
		must(s.Finish(ctx, a, Result{Outcome: "failed", Detail: "inventory mismatch"}))
		p, err := s.Preview(ctx, id)
		must(err)
		if p.Stage != "queued" || !p.NeedsTestedBase || !p.Isolated || p.Failures != 0 {
			t.Fatalf("work %d must be an isolated retest: %+v", id, p)
		}
	}
	failOnBase(second, ids[2], "six124")
	failOnBase(early, ids[1], "earlyretest")
	if next, err := s.Next(ctx); err != nil || next != 0 {
		t.Fatalf("dispatch admitted %d while a tested base is pending", next)
	}
	state, err := s.State(ctx)
	must(err)
	reasons := map[int64]QueueReason{}
	for _, q := range state.Queue {
		reasons[q.WorkID] = q
	}
	if q := reasons[ids[1]]; q.Reason != "lane" || q.Blocker != older.ID || q.BlockerStage != "verifying" {
		t.Fatalf("earlier retest must name the verifying older test: %+v", q)
	}
	for _, id := range []int64{ids[2], ids[3], ids[4], ids[5]} {
		if q := reasons[id]; q.Reason != "retest" || q.Blocker != ids[1] || q.BlockerStage != "queued" {
			t.Fatalf("work %d must name the earlier isolated retest: %+v", id, q)
		}
	}
	must(s.Finish(ctx, older, Result{Outcome: "passed", Base: older.Base, Candidate: older.Candidate}))
	if next, err := s.Next(ctx); err != nil || next != ids[1] {
		t.Fatalf("earlier retest must take its fair turn first, got %d", next)
	}
	early, err = s.ClaimAutomatic(ctx, ids[1], time.Minute)
	must(err)
	if early.QueueBase != candOlder || !early.Isolated {
		t.Fatal("earlier retest must verify on the tested base", early.QueueBase)
	}
	candEarlyDone := sha(t, "earlydone")
	must(s.PrepareCandidates(ctx, []Assignment{early}, early.QueueBase, candEarlyDone))
	early.Base, early.Candidate = early.QueueBase, candEarlyDone
	if _, err := s.ClaimAutomatic(ctx, ids[2], time.Minute); !errors.Is(err, ErrBusy) {
		t.Fatalf("retry entered while the earlier retest verifies: %v", err)
	}
	must(s.Finish(ctx, early, Result{Outcome: "passed", Base: early.Base, Candidate: candEarlyDone}))
	if next, err := s.Next(ctx); err != nil || next != ids[2] {
		t.Fatalf("retry must follow the drained earlier retest, got %d", next)
	}
	retry, err := s.ClaimAutomatic(ctx, ids[2], time.Minute)
	must(err)
	if !retry.Isolated || retry.Failures != 0 {
		t.Fatal("retry must keep its isolated retest rights")
	}
}

// Normal configured parallelism resumes immediately after the isolated
// retry passes, fails, backs off or is held.
func TestIsolatedRetryResumesAfterPassBackoffAndHold(t *testing.T) {
	for _, tc := range []struct {
		name    string
		outcome Result
	}{
		{"pass", Result{Outcome: "passed"}},
		{"fail", Result{Outcome: "failed", Detail: "inventory mismatch on tested base"}},
		{"backoff", Result{Outcome: "retry"}},
		{"hold", Result{Outcome: "passed"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, ids, must := laneStore(t, 6, 4)
			ctx := t.Context()
			older, six124, d1, _, _ := isolatedRetryFixture(t, s, ids, must)
			must(s.Finish(ctx, older, Result{Outcome: "passed", Base: older.Base, Candidate: older.Candidate}))
			retry, err := s.ClaimAutomatic(ctx, six124.ID, time.Minute)
			must(err)
			cand := sha(t, "resume"+tc.name)
			must(s.PrepareCandidates(ctx, []Assignment{retry}, retry.QueueBase, cand))
			retry.Base, retry.Candidate = retry.QueueBase, cand
			if tc.outcome.Outcome == "passed" {
				tc.outcome.Base, tc.outcome.Candidate = retry.QueueBase, cand
			}
			must(s.Finish(ctx, retry, tc.outcome))
			if next, err := s.Next(ctx); err != nil || next != d1.ID {
				t.Fatalf("queued work did not resume after %s: next %d", tc.name, next)
			}
			a, err := s.ClaimAutomatic(ctx, d1.ID, time.Minute)
			must(err)
			if tc.outcome.Outcome == "passed" && a.QueueBase != cand {
				t.Fatalf("descendant must resume the proven chain on %s, got %s", cand, a.QueueBase)
			}
			cand1 := sha(t, "d1resume"+tc.name)
			must(s.PrepareCandidates(ctx, []Assignment{a}, a.QueueBase, cand1))
			a.Base, a.Candidate = a.QueueBase, cand1
			must(s.Finish(ctx, a, Result{Outcome: "passed", Base: a.QueueBase, Candidate: cand1}))
			d2 := ids[3]
			if next, err := s.Next(ctx); err != nil || next != d2 {
				t.Fatalf("second descendant did not resume after %s: next %d", tc.name, next)
			}
			a, err = s.ClaimAutomatic(ctx, d2, time.Minute)
			must(err)
			cand2 := sha(t, "d2resume"+tc.name)
			must(s.PrepareCandidates(ctx, []Assignment{a}, a.QueueBase, cand2))
			a.Base, a.Candidate = a.QueueBase, cand2
			must(s.Finish(ctx, a, Result{Outcome: "passed", Base: a.QueueBase, Candidate: cand2}))
			fresh, err := s.CreateBrief(ctx, Brief{Title: "after " + tc.name, Criteria: "independent"})
			must(err)
			queueFresh(t, s, fresh.ID, "after"+tc.name, must)
			if next, err := s.Next(ctx); err != nil || next != fresh.ID {
				t.Fatalf("fresh queued test did not enter after %s: next %d", tc.name, next)
			}
			a, err = s.ClaimAutomatic(ctx, fresh.ID, time.Minute)
			must(err)
			candFresh := sha(t, "fresh"+tc.name)
			must(s.PrepareCandidates(ctx, []Assignment{a}, a.QueueBase, candFresh))
			a.Base, a.Candidate = a.QueueBase, candFresh
			must(s.Finish(ctx, a, Result{Outcome: "passed", Base: a.QueueBase, Candidate: candFresh}))
			if tc.outcome.Outcome == "passed" {
				p, err := s.Preview(ctx, six124.ID)
				must(err)
				if p.Stage != "review" {
					t.Fatalf("expected review after pass, got %s", p.Stage)
				}
				p.Account, p.Waiting = "independent", ""
				a, err := s.ClaimReserved(ctx, p, time.Minute, true)
				must(err)
				must(s.Finish(ctx, a, Result{Outcome: "waiting"}))
				held, err := s.Preview(ctx, six124.ID)
				must(err)
				if held.Waiting == "" || !held.HoldReviewLane {
					t.Fatalf("expected a held retry: %+v", held)
				}
				third, err := s.CreateBrief(ctx, Brief{Title: "during hold", Criteria: "independent"})
				must(err)
				queueFresh(t, s, third.ID, "duringhold", must)
				if _, err := s.ClaimAutomatic(ctx, third.ID, time.Minute); err != nil {
					t.Fatalf("hold must not block a queued test claim: %v", err)
				}
				if tc.name == "hold" {
					p2, err := s.Preview(ctx, six124.ID)
					must(err)
					p2.Account, p2.Waiting = "independent", ""
					a, err := s.ClaimReserved(ctx, p2, time.Minute, true)
					must(err)
					must(s.Finish(ctx, a, Result{Outcome: "passed"}))
				}
			}
			if tc.name == "fail" {
				p, err := s.Preview(ctx, six124.ID)
				must(err)
				if p.Stage != "rework" || p.Failures != 1 {
					t.Fatalf("confirmed retry failure: %s failures %d", p.Stage, p.Failures)
				}
			}
			if tc.name == "backoff" {
				state, err := s.State(ctx)
				must(err)
				found := false
				for _, q := range state.Queue {
					if q.WorkID == six124.ID {
						found = true
						if q.Reason != "retry" {
							t.Fatalf("backed-off retry must report its backoff, got %+v", q)
						}
					}
				}
				if !found {
					t.Fatal("backed-off retry missing from the queue reasons")
				}
			}
		})
	}
}

// A project-wide pause halts admissions and reports paused; resuming
// restores the retest's fair turn without charging or re-ranking it.
func TestIsolatedRetryProjectPauseAndResume(t *testing.T) {
	s, ids, must := laneStore(t, 5, 6)
	ctx := t.Context()
	older, six124, d1, _, tail := isolatedRetryFixture(t, s, ids, must)
	must(s.Pause(ctx, true))
	state, err := s.State(ctx)
	must(err)
	if !state.Paused {
		t.Fatal("expected the project to be paused")
	}
	seen := map[int64]string{}
	for _, q := range state.Queue {
		seen[q.WorkID] = q.Reason
		if q.Reason != "paused" {
			t.Fatalf("queued work %d must report paused while the project is paused: %+v", q.WorkID, q)
		}
	}
	for _, id := range []int64{six124.ID, d1.ID, ids[5]} {
		if seen[id] != "paused" {
			t.Fatalf("work %d missing from the paused queue reasons", id)
		}
	}
	if next, err := s.Next(ctx); err != nil || next != 0 {
		t.Fatalf("paused project admitted %d", next)
	}
	must(s.Pause(ctx, false))
	if next, err := s.Next(ctx); err != nil || next != 0 {
		t.Fatalf("resume admitted %d while the retry still waits for a tested base", next)
	}
	state, err = s.State(ctx)
	must(err)
	for _, q := range state.Queue {
		if q.WorkID == ids[5] && (q.Reason != "retest" || q.Blocker != six124.ID) {
			t.Fatalf("resumed waiter must name the isolated retest: %+v", q)
		}
	}
	must(s.Finish(ctx, tail, Result{Outcome: "passed", Base: tail.Base, Candidate: tail.Candidate}))
	must(s.Finish(ctx, older, Result{Outcome: "passed", Base: older.Base, Candidate: older.Candidate}))
	if next, err := s.Next(ctx); err != nil || next != six124.ID {
		t.Fatalf("resume must restore the retry's fair turn, got %d", next)
	}
	retry, err := s.ClaimAutomatic(ctx, six124.ID, time.Minute)
	must(err)
	if !retry.Isolated || retry.Failures != 0 {
		t.Fatal("resumed retry must keep its isolated retest rights")
	}
}

// Idle dispatch with 150 ready submissions and no isolated retest stays
// cheap: the fair-turn gate adds no per-row scans for ready work.
func TestIsolatedRetryIdleNextCost(t *testing.T) {
	s, _, must := laneStore(t, 2, 0)
	ctx := t.Context()
	for i := 0; i < 150; i++ {
		_, err := s.CreateBrief(ctx, Brief{Title: fmt.Sprint("bulk ", i), Criteria: "independent"})
		must(err)
	}
	first, err := s.Next(ctx)
	must(err)
	if first == 0 {
		t.Fatal("idle queue offered no ready submission to a Builder")
	}
	start := time.Now()
	for i := 0; i < 5; i++ {
		if next, err := s.Next(ctx); err != nil || next != first {
			t.Fatalf("idle Next picked %d (%v), want %d", next, err, first)
		}
	}
	if elapsed := time.Since(start); elapsed > 600*time.Millisecond {
		t.Fatalf("idle Next over 150 ready rows too slow: %s for five calls", elapsed)
	}
}

// A deferred merge conflict keeps its lane blocker while its predecessor's
// candidate is still in flight, but once that predecessor has landed it is
// no longer bound to anything in flight and reports retest when held by an
// isolated retest's fair turn.
func TestIsolatedRetryDeferredConflictAfterPredecessorLands(t *testing.T) {
	s, _, must := laneStore(t, 6, 0)
	ctx := t.Context()
	mkQueued := func(title string, priority int) int64 {
		w, err := s.CreateBrief(ctx, Brief{Title: title, Criteria: "independent", Priority: priority})
		must(err)
		a, err := s.Claim(ctx, w.ID, time.Minute)
		must(err)
		must(s.Finish(ctx, a, Result{Outcome: "passed", Base: "m1", Head: sha(t, title)}))
		return w.ID
	}
	aID := mkQueued("A", 1)
	bID := mkQueued("B", 1)
	dID := mkQueued("D", 2)
	prepare := func(id int64, base string) Assignment {
		a, err := s.ClaimAutomatic(ctx, id, time.Minute)
		must(err)
		if a.QueueBase != "" {
			base = a.QueueBase
		}
		cand := sha(t, fmt.Sprint("def", id, base))
		must(s.PrepareCandidates(ctx, []Assignment{a}, base, cand))
		a.Base, a.Candidate = base, cand
		return a
	}
	a := prepare(aID, "m1")
	b := prepare(bID, a.Candidate)
	dClaim, err := s.ClaimAutomatic(ctx, dID, time.Minute)
	must(err)
	if dClaim.QueueBase != b.Candidate {
		t.Fatalf("D must bind to B's candidate %s, got %s", b.Candidate, dClaim.QueueBase)
	}
	must(s.Finish(ctx, dClaim, Result{Outcome: "deferred", Detail: "merge conflict"}))
	eID := mkQueued("E", 1) // arrives after D deferred and outranks it by priority
	e := prepare(eID, b.Candidate)
	must(s.Finish(ctx, e, Result{Outcome: "failed", Detail: "inventory mismatch"}))
	// While B is still in flight, D is bound to B's candidate and keeps its lane blocker.
	state, err := s.State(ctx)
	must(err)
	reasons := map[int64]QueueReason{}
	for _, q := range state.Queue {
		reasons[q.WorkID] = q
	}
	if q := reasons[dID]; q.Reason != "lane" || q.Blocker != bID || q.BlockerStage != "verifying" {
		t.Fatalf("bound deferred conflict must report lane naming B, got %+v", q)
	}
	// Land A and B so B's candidate is no longer in flight.
	must(s.Finish(ctx, a, Result{Outcome: "passed", Base: a.Base, Candidate: a.Candidate}))
	must(s.Finish(ctx, b, Result{Outcome: "passed", Base: b.Base, Candidate: b.Candidate}))
	drainToLive := func(id int64) {
		t.Helper()
		for i := 0; ; i++ {
			p, err := s.Preview(ctx, id)
			must(err)
			if p.Stage == "live" {
				return
			}
			cl, err := s.ClaimAutomatic(ctx, id, time.Minute)
			must(err)
			must(s.Finish(ctx, cl, Result{Outcome: "passed"}))
			if i > 10 {
				t.Fatalf("work %d did not land", id)
			}
		}
	}
	drainToLive(aID)
	drainToLive(bID)
	// Priority-0 P verifies on main: E waits for zero verifying jobs, and D
	// (whose queue_base already landed) is held only by E's fair turn.
	pID := mkQueued("P", 0)
	_ = prepare(pID, "m1")
	if next, err := s.Next(ctx); err != nil || next != 0 {
		t.Fatalf("dispatch admitted %d while E waits for P", next)
	}
	if _, err := s.ClaimAutomatic(ctx, dID, time.Minute); !errors.Is(err, ErrBusy) {
		t.Fatalf("D jumped E's fair turn: %v", err)
	}
	state, err = s.State(ctx)
	must(err)
	reasons = map[int64]QueueReason{}
	for _, q := range state.Queue {
		reasons[q.WorkID] = q
	}
	if q := reasons[eID]; q.Reason != "lane" || q.Blocker != pID || q.BlockerStage != "verifying" {
		t.Fatalf("E must wait on verifying P, got %+v", q)
	}
	if q := reasons[dID]; q.Reason != "retest" || q.Blocker != eID || q.BlockerStage != "queued" {
		t.Fatalf("D after B landed must report retest naming E at queued, got %+v", q)
	}
}

// When the verifier of an isolated retest's failed base is no longer
// verifying, the retest names the running test in the earliest lane.
func TestIsolatedRetryEarliestLaneBlocker(t *testing.T) {
	s, ids, must := laneStore(t, 5, 4)
	ctx := t.Context()
	prepare := func(i int, base string) Assignment {
		a, err := s.ClaimAutomatic(ctx, ids[i], time.Minute)
		must(err)
		if a.QueueBase != "" {
			base = a.QueueBase
		}
		cand := sha(t, fmt.Sprint("earlylane", i, base))
		must(s.PrepareCandidates(ctx, []Assignment{a}, base, cand))
		a.Base, a.Candidate = base, cand
		return a
	}
	v1 := prepare(0, "m1")
	v2 := prepare(1, v1.Candidate)
	v3 := prepare(2, v2.Candidate)
	retest := prepare(3, v3.Candidate)
	must(s.Finish(ctx, retest, Result{Outcome: "failed", Detail: "inventory mismatch"}))
	// v3 finishes verifying and moves to review, so v3.Candidate is no longer
	// verifying. Both v1 (lane 1) and v2 (lane 2) still verify; retest must
	// name v1, the earliest lane.
	must(s.Finish(ctx, v3, Result{Outcome: "passed", Base: v3.Base, Candidate: v3.Candidate}))
	state, err := s.State(ctx)
	must(err)
	var got QueueReason
	found := false
	for _, q := range state.Queue {
		if q.WorkID == retest.ID {
			got, found = q, true
		}
	}
	if !found || got.Reason != "lane" || got.Blocker != v1.ID || got.BlockerStage != "verifying" {
		t.Fatalf("retest must name earliest verifying lane %d (not %d), got %+v (found %v)", v1.ID, v2.ID, got, found)
	}
}
