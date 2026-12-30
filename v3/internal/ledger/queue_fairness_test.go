package ledger

import (
	"errors"
	"sync"
	"testing"
	"time"
)

// Queue fairness at one operator priority: reviewed retests first, then the
// longest waiting current submission, then ID. See docs/queue-fairness.md.

// queueBuilt runs the Builder stage of id and returns the queued row.
func queueBuilt(t *testing.T, s *Store, id int64, tag string) Work {
	t.Helper()
	ctx := t.Context()
	a, err := s.Claim(ctx, id, time.Minute)
	if err != nil {
		t.Fatalf("builder claim %d: %v", id, err)
	}
	if err := s.Finish(ctx, a, Result{Outcome: "passed", Base: "m1", Head: sha(t, tag)}); err != nil {
		t.Fatalf("builder finish %d: %v", id, err)
	}
	w, err := s.Preview(ctx, id)
	if err != nil || w.Stage != "queued" || w.QueuedSince == nil {
		t.Fatalf("work %d not queued with an age: %+v %v", id, w, err)
	}
	return w
}

func queueReasonMap(t *testing.T, s *Store) map[int64]QueueReason {
	t.Helper()
	st, err := s.State(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	m := map[int64]QueueReason{}
	for _, q := range st.Queue {
		m[q.WorkID] = q
	}
	return m
}

func wantNext(t *testing.T, s *Store, want int64) {
	t.Helper()
	if next, err := s.Next(t.Context()); err != nil || next != want {
		t.Fatalf("Next picked %d (%v), want %d", next, err, want)
	}
}

// The Dec 29 sample: a low-ID repair that is resubmitted must not jump
// older queued work, while predecessor losses and infrastructure retries
// keep each waiting submission's place.
func TestFreshResubmissionJoinsBack(t *testing.T) {
	s, _, must := laneStore(t, 2, 0)
	ctx := t.Context()
	mk := func(title string) int64 {
		w, err := s.CreateBrief(ctx, Brief{Title: title, Criteria: "independent"})
		must(err)
		return w.ID
	}
	repair, a, b, c := mk("low-ID repair"), mk("older a"), mk("older b"), mk("clean c")
	queueBuilt(t, s, repair, "r1")
	aQ := queueBuilt(t, s, a, "a1")
	bQ := queueBuilt(t, s, b, "b1")
	cQ := queueBuilt(t, s, c, "c1")
	wantNext(t, s, repair)
	candR := passVerify(t, s, repair, "m1")
	wantNext(t, s, a)
	follower, err := s.ClaimAutomatic(ctx, a, time.Minute)
	must(err)
	if follower.QueueBase != candR {
		t.Fatal("follower must build on the repair candidate", follower.QueueBase)
	}
	// The repair fails review and costs a its candidate.
	rv, err := s.ClaimAutomatic(ctx, repair, time.Minute)
	must(err)
	must(s.Finish(ctx, rv, Result{Outcome: "failed", Detail: "review rejected"}))
	wa, err := s.Preview(ctx, a)
	must(err)
	if wa.Stage != "queued" || wa.Failures != 0 || wa.QueuedSince == nil || !wa.QueuedSince.Equal(*aQ.QueuedSince) {
		t.Fatalf("predecessor loss reset the queue age: %+v", wa)
	}
	// The repaired submission joins at the back despite its low ID.
	wr := queueBuilt(t, s, repair, "r2")
	if !wr.QueuedSince.After(*cQ.QueuedSince) {
		t.Fatal("fresh resubmission kept an old queue age")
	}
	wantNext(t, s, a)
	if _, err := s.ClaimAutomatic(ctx, repair, time.Minute); !errors.Is(err, ErrBusy) {
		t.Fatalf("resubmitted repair jumped older work: %v", err)
	}
	reasons := queueReasonMap(t, s)
	if reasons[a].Reason != "next" || reasons[repair].Reason != "order" || reasons[b].Reason != "order" {
		t.Fatalf("queue reasons disagree with selection: %+v", reasons)
	}
	passVerify(t, s, a, "m1")
	wantNext(t, s, b)
	ba, err := s.ClaimAutomatic(ctx, b, time.Minute)
	must(err)
	// An infrastructure retry keeps b's age; its backoff lets c go next.
	must(s.Finish(ctx, ba, Result{Outcome: "retry", Detail: "runner lost"}))
	wb, err := s.Preview(ctx, b)
	must(err)
	if wb.Stage != "queued" || wb.QueuedSince == nil || !wb.QueuedSince.Equal(*bQ.QueuedSince) {
		t.Fatalf("infrastructure retry reset the queue age: %+v", wb)
	}
	wantNext(t, s, c)
	if _, err := s.ClaimAutomatic(ctx, repair, time.Minute); !errors.Is(err, ErrBusy) {
		t.Fatalf("repair overtook older clean work: %v", err)
	}
	reasons = queueReasonMap(t, s)
	if reasons[b].Reason != "retry" || reasons[c].Reason != "next" || reasons[repair].Reason != "order" {
		t.Fatalf("queue reasons after retry: %+v", reasons)
	}
}

// Priority still dominates age, and a reviewed retest still leads a lower
// ranked older submission.
func TestQueueAgeRespectsPriorityAndReviewedRetest(t *testing.T) {
	s, _, must := laneStore(t, 2, 0)
	ctx := t.Context()
	mk := func(title string, p int) int64 {
		w, err := s.CreateBrief(ctx, Brief{Title: title, Criteria: "independent", Priority: p})
		must(err)
		return w.ID
	}
	older1, older2 := mk("p1 old", 1), mk("p1 older", 1)
	urgent := mk("p0 fresh", 0)
	queueBuilt(t, s, older1, "o1")
	queueBuilt(t, s, older2, "o2")
	queueBuilt(t, s, urgent, "u")
	wantNext(t, s, urgent)

	r, ids, must2 := laneStore(t, 3, 3)
	base := passVerify(t, r, ids[0], "main")
	next := passVerify(t, r, ids[1], base)
	passVerify(t, r, ids[2], next)
	v, err := r.ClaimAutomatic(ctx, ids[2], time.Minute)
	must2(err)
	must2(r.Finish(ctx, v, Result{Outcome: "passed"}))
	f, err := r.ClaimAutomatic(ctx, ids[0], time.Minute)
	must2(err)
	must2(r.Finish(ctx, f, Result{Outcome: "failed", Detail: "review rejected"}))
	w1, err := r.Preview(ctx, ids[1])
	must2(err)
	w2, err := r.Preview(ctx, ids[2])
	must2(err)
	if !w2.RetestFirst || w1.RetestFirst || !w1.QueuedSince.Before(*w2.QueuedSince) {
		t.Fatalf("fixture: %+v %+v", w1, w2)
	}
	wantNext(t, r, ids[2])
	reasons := queueReasonMap(t, r)
	if reasons[ids[2]].Reason != "next" || reasons[ids[1]].Reason != "order" {
		t.Fatalf("reviewed retest precedence: %+v", reasons)
	}
}

// Queue age is durable: a restarted dispatcher and concurrent claims admit
// the oldest submission, and clean capacity still fills every lane.
func TestQueueAgeSurvivesRestartAndConcurrentClaims(t *testing.T) {
	s, _, must := laneStore(t, 2, 0)
	ctx := t.Context()
	mk := func(title string) int64 {
		w, err := s.CreateBrief(ctx, Brief{Title: title, Criteria: "independent"})
		must(err)
		return w.ID
	}
	late, old1, old2 := mk("low-ID late"), mk("old 1"), mk("old 2")
	queueBuilt(t, s, old1, "o1")
	queueBuilt(t, s, old2, "o2")
	queueBuilt(t, s, late, "late")
	url, project := s.db.Config().ConnString(), s.project
	s.Close()
	reopened, err := Open(ctx, url, project)
	must(err)
	defer reopened.Close()
	reopened.SetLanes(2)
	wantNext(t, reopened, old1)
	var mu sync.Mutex
	var wg sync.WaitGroup
	claimed := map[int64]Assignment{}
	var failures []error
	for _, id := range []int64{late, old2, old1} {
		wg.Add(1)
		go func(id int64) {
			defer wg.Done()
			a, err := reopened.ClaimAutomatic(ctx, id, time.Minute)
			mu.Lock()
			defer mu.Unlock()
			if err == nil {
				claimed[id] = a
			} else if !errors.Is(err, ErrBusy) {
				failures = append(failures, err)
			}
		}(id)
	}
	wg.Wait()
	if len(failures) > 0 {
		t.Fatal(failures)
	}
	first, ok := claimed[old1]
	if !ok || len(claimed) != 1 {
		t.Fatalf("concurrent claims admitted %v, want only %d", claimed, old1)
	}
	cand := sha(t, "old1cand")
	must(reopened.Finish(ctx, first, Result{Outcome: "passed", Base: "m1", Candidate: cand}))
	wantNext(t, reopened, old2)
	second, err := reopened.ClaimAutomatic(ctx, old2, time.Minute)
	must(err)
	if second.QueueBase != cand {
		t.Fatal("second lane must build on the proven candidate", second.QueueBase)
	}
	if _, err := reopened.ClaimAutomatic(ctx, late, time.Minute); !errors.Is(err, ErrBusy) {
		t.Fatalf("capacity exceeded: %v", err)
	}
	if q := queueReasonMap(t, reopened)[late]; q.Reason != "lane" || q.TestLanes != 2 || q.LanesBusy != 2 {
		t.Fatalf("both configured lanes must be busy: %+v", q)
	}
}

// Rows written before queued_since existed rank oldest, in ID order, so an
// older ledger drains without starving anything.
func TestLegacyRowsWithoutQueueAgeDrainFirst(t *testing.T) {
	s, ids, must := laneStore(t, 2, 3)
	ctx := t.Context()
	_, err := s.db.Exec(ctx, `UPDATE mw3_work SET body=body-'queued_since' WHERE id=$1`, ids[2])
	must(err)
	wantNext(t, s, ids[2])
	reasons := queueReasonMap(t, s)
	if reasons[ids[2]].Reason != "next" || reasons[ids[0]].Reason != "order" {
		t.Fatalf("legacy drain reasons: %+v", reasons)
	}
	if _, err := s.ClaimAutomatic(ctx, ids[0], time.Minute); !errors.Is(err, ErrBusy) {
		t.Fatalf("newer row overtook the legacy row: %v", err)
	}
	if _, err := s.ClaimAutomatic(ctx, ids[2], time.Minute); err != nil {
		t.Fatal(err)
	}
}
