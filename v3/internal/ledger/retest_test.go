package ledger

import (
	"errors"
	"fmt"
	"testing"
	"time"
)

func TestRetestAfterSeparateFix(t *testing.T) {
	s, ids, must := queuedStore(t, false, false)
	ctx := t.Context()
	claim := func(id int64) Assignment {
		t.Helper()
		a, err := s.ClaimAutomatic(ctx, id, time.Minute)
		must(err)
		return a
	}
	for i, id := range ids {
		for attempt := 1; attempt <= 3; attempt++ {
			if attempt > 1 {
				b := claim(id)
				must(s.Finish(ctx, b, Result{Outcome: "passed", Base: "old", Head: fmt.Sprint("edit", attempt)}))
			}
			a := claim(id)
			must(s.PrepareCandidates(ctx, []Assignment{a}, "old", "tested"))
			a.Base, a.Candidate = "old", "tested"
			result := Result{Head: a.Head, Base: "old", Candidate: "tested", Outcome: "failed"}
			if i == 1 {
				result.Outcome = "passed"
				must(s.Finish(ctx, a, result))
				a = claim(id)
				result.Outcome = "failed"
			}
			must(s.Finish(ctx, a, result))
		}
		w, err := s.Preview(ctx, id)
		must(err)
		if w.Stage != "rework" || !w.Parked() {
			t.Fatal(w)
		}
		// The Lead's escalation advances the epoch without running any work.
		before := w
		must(s.LeadDecision(ctx, w, false))
		w, err = s.Preview(ctx, id)
		must(err)
		if !errors.Is(s.Retest(ctx, before, "fix", "stale decision"), ErrStale) {
			t.Fatal("accepted pre-escalation epoch")
		}
		retest := func(seen Work) error { return s.Retest(ctx, seen, "fix", "fixture repaired on main") }
		if i == 1 {
			if !errors.Is(retest(w), ErrStale) {
				t.Fatal("review rejection retested")
			}
			continue
		}
		stale := w
		stale.Epoch--
		if !errors.Is(retest(stale), ErrStale) {
			t.Fatal("stale epoch")
		}
		stale = w
		stale.Head = "different"
		if !errors.Is(retest(stale), ErrStale) {
			t.Fatal("different submission")
		}
		must(retest(w))
		if !errors.Is(retest(w), ErrStale) {
			t.Fatal("repeated decision")
		}
		a := claim(id)
		if a.Stage != "verifying" || a.Head != w.Head || a.Candidate != "" || !a.Isolated || !a.NeedsTestedBase || a.Failures != 2 || a.Criteria != w.Criteria {
			t.Fatal(a)
		}
		must(s.PrepareCandidates(ctx, []Assignment{a}, "new", "fresh"))
		a.Base, a.Candidate = "new", "fresh"
		must(s.Finish(ctx, a, Result{Outcome: "failed", Head: a.Head, Base: "new", Candidate: "fresh"}))
		after, err := s.Preview(ctx, id)
		must(err)
		if !after.Parked() || after.Stage != "rework" {
			t.Fatal("fresh failure must park", after)
		}
	}
}
