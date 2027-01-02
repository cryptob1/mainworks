package ledger

import (
	"context"
	"errors"
	"fmt"
	"strings"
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

func TestRevalidateUnchangedCandidate(t *testing.T) {
	s, ids, must := queuedStore(t, false, false)
	ctx := t.Context()
	claim := func(id int64) Assignment {
		t.Helper()
		a, err := s.ClaimAutomatic(ctx, id, time.Minute)
		must(err)
		return a
	}
	id := ids[0]
	clearBackoff := func(wid int64) {
		t.Helper()
		_, err := s.db.Exec(ctx, `UPDATE mw3_work SET body = body - 'retry_at' WHERE project=$1 AND id=$2`, s.project, wid)
		must(err)
	}
	// Escalate to validation failure (with failures reaching 3 so it is parked & escalated).
	for attempt := 1; attempt <= 3; attempt++ {
		if attempt > 1 {
			clearBackoff(id)
			b := claim(id)
			must(s.Finish(ctx, b, Result{Outcome: "passed", Base: "base1", Head: fmt.Sprintf("head%d", attempt)}))
		}
		v := claim(id)
		if v.Stage != "verifying" {
			t.Fatalf("attempt %d: expected verifying claim, got stage=%s", attempt, v.Stage)
		}
		cand := fmt.Sprintf("cand%d", attempt)
		head := fmt.Sprintf("head%d", attempt)
		must(s.PrepareCandidates(ctx, []Assignment{v}, "base1", cand))
		v.Base, v.Candidate = "base1", cand
		must(s.Finish(ctx, v, Result{Outcome: "passed", Base: "base1", Head: head, Candidate: cand}))
		r := claim(id)
		if r.Stage != "review" {
			t.Fatalf("attempt %d: expected review claim, got stage=%s", attempt, r.Stage)
		}
		must(s.Finish(ctx, r, Result{Outcome: "passed", Base: "base1", Head: head, Candidate: cand}))
		va := claim(id)
		if va.Stage != "validation" {
			t.Fatalf("attempt %d: expected validation claim, got stage=%s", attempt, va.Stage)
		}
		must(s.Finish(ctx, va, Result{
			Outcome:   "failed",
			Base:      "base1",
			Head:      head,
			Candidate: cand,
			Detail:    "--- FAIL: TestUnrelatedFlake\n    flaky_test.go:42: transient timeout",
		}))
		w, err := s.Preview(ctx, id)
		must(err)
		if attempt == 3 {
			if w.Stage != "rework" || !w.Parked() {
				t.Fatalf("expected parked rework, got stage=%s failures=%d", w.Stage, w.Failures)
			}
			// Escalate via LeadDecision; this advances epoch by 1.
			must(s.LeadDecision(ctx, w, false))
			w, err = s.Preview(ctx, id)
			must(err)
			// Refusal when base no longer matches main.
			noMatch := func(context.Context, string, string) (bool, error) { return false, nil }
			if err := s.Revalidate(ctx, w, noMatch, "retry flake"); err == nil || !errors.Is(err, ErrStale) {
				t.Fatalf("expected ErrStale when base does not match, got %v", err)
			}
			// Refusal when candidate changed (stale head).
			staleHead := w
			staleHead.Head = "changed-head"
			yesMatch := func(context.Context, string, string) (bool, error) { return true, nil }
			if err := s.Revalidate(ctx, staleHead, yesMatch, "retry flake"); err == nil || !errors.Is(err, ErrStale) {
				t.Fatalf("expected ErrStale when head changed, got %v", err)
			}
			// Refusal on empty note.
			if err := s.Revalidate(ctx, w, yesMatch, "   "); err == nil {
				t.Fatal("expected error on empty note")
			}
			// Succeed on escalated parked item; never approves by itself.
			must(s.Revalidate(ctx, w, yesMatch, "transient unrelated flake confirmed"))
			revalidated, err := s.Preview(ctx, id)
			must(err)
			if revalidated.Stage != "validation" || revalidated.Candidate != "cand3" || revalidated.Base != "base1" || revalidated.Head != "head3" {
				t.Fatalf("unexpected revalidated state: stage=%s cand=%s base=%s head=%s", revalidated.Stage, revalidated.Candidate, revalidated.Base, revalidated.Head)
			}
			if !strings.Contains(revalidated.Reason, "transient unrelated flake confirmed") {
				t.Fatalf("revalidate note not recorded in reason: %q", revalidated.Reason)
			}
			st, err := s.State(ctx)
			must(err)
			foundEvent := false
			for _, ev := range st.Events {
				if ev.WorkID == id && ev.Actor == "Operator" && ev.Action == "revalidate" && strings.Contains(ev.Detail, "transient unrelated flake confirmed") {
					foundEvent = true
				}
			}
			if !foundEvent {
				t.Fatal("operator revalidate event not recorded")
			}
			// Now validation passes.
			clearBackoff(id)
			va2 := claim(id)
			if va2.Stage != "validation" || va2.Candidate != "cand3" {
				t.Fatalf("expected validation claim on cand3, got stage=%s cand=%s", va2.Stage, va2.Candidate)
			}
			must(s.Finish(ctx, va2, Result{Outcome: "passed", Base: "base1", Head: "head3", Candidate: "cand3"}))
			passed, err := s.Preview(ctx, id)
			must(err)
			if passed.Stage != "approved" {
				t.Fatalf("expected approved after passing revalidation, got %s", passed.Stage)
			}
		}
	}
}

func TestRetestRefusalNamesCondition(t *testing.T) {
	s, ids, must := queuedStore(t, false, false)
	ctx := t.Context()
	claim := func(id int64) Assignment {
		t.Helper()
		a, err := s.ClaimAutomatic(ctx, id, time.Minute)
		must(err)
		return a
	}
	for i, wid := range ids[:2] {
		for attempt := 1; attempt <= 3; attempt++ {
			if attempt > 1 {
				b := claim(wid)
				must(s.Finish(ctx, b, Result{Outcome: "passed", Base: "old", Head: fmt.Sprint("edit", attempt)}))
			}
			a := claim(wid)
			must(s.PrepareCandidates(ctx, []Assignment{a}, "old", "tested"))
			a.Base, a.Candidate = "old", "tested"
			result := Result{Head: a.Head, Base: "old", Candidate: "tested", Outcome: "failed"}
			if i == 1 {
				result.Outcome = "passed"
				must(s.Finish(ctx, a, result))
				a = claim(wid)
				result.Outcome = "failed"
			}
			must(s.Finish(ctx, a, result))
		}
	}
	w, err := s.Preview(ctx, ids[0])
	must(err)
	// Wrong stage (review rejection on ids[1]).
	wRev, err := s.Preview(ctx, ids[1])
	must(err)
	if err := s.Retest(ctx, wRev, "fix", "note"); err == nil || !strings.Contains(err.Error(), "Test Runner failure") {
		t.Fatalf("retest refusal for review rejection must name Test Runner failure, got: %v", err)
	}
	// Wrong epoch.
	staleEpoch := w
	staleEpoch.Epoch--
	if err := s.Retest(ctx, staleEpoch, "fix", "note"); err == nil || !strings.Contains(err.Error(), "epoch mismatch") {
		t.Fatalf("retest refusal for wrong epoch must name epoch mismatch, got: %v", err)
	}
	// Wrong head.
	staleHead := w
	staleHead.Head = "other-head"
	if err := s.Retest(ctx, staleHead, "fix", "note"); err == nil || !strings.Contains(err.Error(), "head mismatch") {
		t.Fatalf("retest refusal for wrong head must name head mismatch, got: %v", err)
	}
	// Wrong base.
	staleBase := w
	staleBase.Base = "other-base"
	if err := s.Retest(ctx, staleBase, "fix", "note"); err == nil || !strings.Contains(err.Error(), "base mismatch") {
		t.Fatalf("retest refusal for wrong base must name base mismatch, got: %v", err)
	}
}

func TestIntermittentTestFiledOnceNoRerun(t *testing.T) {
	s, _, must := queuedStore(t, false, false)
	ctx := t.Context()
	id1, created1, err := s.UpsertIntermittentTest(ctx, IntermittentFailure{
		WorkID:    42,
		Stage:     "validation",
		Base:      "base1",
		Candidate: "cand1",
		Test:      "TestFlakyNetwork",
		Output:    "--- FAIL: TestFlakyNetwork\n    net_test.go:10: i/o timeout",
	})
	must(err)
	if !created1 || id1 == 0 {
		t.Fatalf("expected new intermittent item, got id=%d created=%v", id1, created1)
	}
	id2, created2, err := s.UpsertIntermittentTest(ctx, IntermittentFailure{
		WorkID:    43,
		Stage:     "validation",
		Base:      "base2",
		Candidate: "cand2",
		Test:      "TestFlakyNetwork",
		Output:    "--- FAIL: TestFlakyNetwork\n    net_test.go:10: connection reset",
	})
	must(err)
	if created2 || id2 != id1 {
		t.Fatalf("expected update of existing item %d, got id=%d created=%v", id1, id2, created2)
	}
	w, err := s.Preview(ctx, id1)
	must(err)
	if !strings.Contains(w.Criteria, "TestFlakyNetwork") ||
		!strings.Contains(w.Criteria, "net_test.go:10: i/o timeout") ||
		!strings.Contains(w.Criteria, "net_test.go:10: connection reset") {
		t.Fatalf("intermittent item criteria missing expected test/output:\n%s", w.Criteria)
	}
}

func TestRevalidatePostReviewChecks(t *testing.T) {
	ctx := t.Context()
	yesMatch := func(context.Context, string, string) (bool, error) { return true, nil }
	must := func(t *testing.T, err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	clearBackoff := func(t *testing.T, s *Store, wid int64) {
		t.Helper()
		_, err := s.db.Exec(ctx, `UPDATE mw3_work SET body = body - 'retry_at' WHERE project=$1 AND id=$2`, s.project, wid)
		must(t, err)
	}
	advanceToValidation := func(t *testing.T, s *Store, id int64) {
		t.Helper()
		claim := func() Assignment {
			a, err := s.ClaimAutomatic(ctx, id, time.Minute)
			must(t, err)
			return a
		}
		v := claim()
		if v.Stage != "verifying" {
			t.Fatalf("expected verifying claim, got %s", v.Stage)
		}
		must(t, s.PrepareCandidates(ctx, []Assignment{v}, "base1", "cand1"))
		v.Base, v.Candidate = "base1", "cand1"
		must(t, s.Finish(ctx, v, Result{Outcome: "passed", Base: "base1", Head: "head0", Candidate: "cand1"}))
		r := claim()
		if r.Stage != "review" {
			t.Fatalf("expected review claim, got %s", r.Stage)
		}
		must(t, s.Finish(ctx, r, Result{Outcome: "passed", Base: "base1", Head: "head0", Candidate: "cand1"}))
	}

	t.Run("merged", func(t *testing.T) {
		s, ids, _ := queuedStore(t, false, false)
		s.PostMerge = true
		s.RepairLive = true
		s.lanes = 2
		id := ids[0]
		advanceToValidation(t, s, id)
		va, err := s.ClaimAutomatic(ctx, id, time.Minute)
		must(t, err)
		must(t, s.Finish(ctx, va, Result{Outcome: "passed", Base: "base1", Head: "head0", Candidate: "cand1"}))
		// Transition approved -> merged: Merge writer claims approved.
		ap, err := s.ClaimAutomatic(ctx, id, time.Minute)
		must(t, err)
		if ap.Stage != "approved" {
			t.Fatalf("expected approved claim, got %s", ap.Stage)
		}
		must(t, s.Finish(ctx, ap, Result{Outcome: "passed", Base: "base1", Head: "head0", Candidate: "cand1"}))
		// Claim merged post-merge check (Test Runner checks CheckedRevision != Candidate).
		m, err := s.ClaimAutomatic(ctx, id, time.Minute)
		must(t, err)
		if m.Stage != "merged" || m.CheckedRevision == m.Candidate {
			t.Fatalf("expected merged post-merge check claim, got stage=%s checked=%s cand=%s", m.Stage, m.CheckedRevision, m.Candidate)
		}
		must(t, s.Finish(ctx, m, Result{
			Outcome:   "failed",
			Base:      "base1",
			Head:      "head0",
			Candidate: "cand1",
			Detail:    "post-merge check failed",
		}))
		w, err := s.Preview(ctx, id)
		must(t, err)
		if w.Stage != "rework" || w.FailedRelease != "cand1" {
			t.Fatalf("expected rework with FailedRelease=cand1, got stage=%s failedRelease=%s", w.Stage, w.FailedRelease)
		}
		must(t, s.Revalidate(ctx, w, yesMatch, "post-merge flake cleared"))
		w, err = s.Preview(ctx, id)
		must(t, err)
		if w.Stage != "merged" || w.Candidate != "cand1" || w.FailedRelease != "" || w.Recheck {
			t.Fatalf("unexpected state after merged revalidate: stage=%s cand=%s failedRelease=%s recheck=%v", w.Stage, w.Candidate, w.FailedRelease, w.Recheck)
		}
		clearBackoff(t, s, id)
		// Claim merged again: Test Runner runs post-merge check (outcome "checked"), then Deployer.
		m2, err := s.ClaimAutomatic(ctx, id, time.Minute)
		must(t, err)
		if m2.Stage != "merged" || m2.Candidate != "cand1" || m2.CheckedRevision == m2.Candidate {
			t.Fatalf("expected merged post-merge check claim on cand1, got stage=%s cand=%s checked=%s", m2.Stage, m2.Candidate, m2.CheckedRevision)
		}
		must(t, s.Finish(ctx, m2, Result{
			Outcome:   "checked",
			Base:      "base1",
			Head:      "head0",
			Candidate: "cand1",
		}))
		dep, err := s.ClaimAutomatic(ctx, id, time.Minute)
		must(t, err)
		if dep.Stage != "merged" || dep.CheckedRevision != dep.Candidate {
			t.Fatalf("expected merged Deployer claim, got stage=%s checked=%s cand=%s", dep.Stage, dep.CheckedRevision, dep.Candidate)
		}
		must(t, s.Finish(ctx, dep, Result{Outcome: "passed", Base: "base1", Head: "head0", Candidate: "cand1"}))
		w, err = s.Preview(ctx, id)
		must(t, err)
		if w.Stage != "released" {
			t.Fatalf("expected released after deploy, got %s", w.Stage)
		}
	})

	t.Run("released", func(t *testing.T) {
		s, ids, _ := queuedStore(t, false, false)
		s.RepairLive = true
		s.lanes = 2
		id := ids[0]
		advanceToValidation(t, s, id)
		va, err := s.ClaimAutomatic(ctx, id, time.Minute)
		must(t, err)
		must(t, s.Finish(ctx, va, Result{Outcome: "passed", Base: "base1", Head: "head0", Candidate: "cand1"}))
		ap, err := s.ClaimAutomatic(ctx, id, time.Minute)
		must(t, err)
		must(t, s.Finish(ctx, ap, Result{Outcome: "passed", Base: "base1", Head: "head0", Candidate: "cand1"}))
		dep, err := s.ClaimAutomatic(ctx, id, time.Minute)
		must(t, err)
		must(t, s.Finish(ctx, dep, Result{Outcome: "passed", Base: "base1", Head: "head0", Candidate: "cand1"}))
		rel, err := s.ClaimAutomatic(ctx, id, time.Minute)
		must(t, err)
		if rel.Stage != "released" {
			t.Fatalf("expected released claim, got %s", rel.Stage)
		}
		must(t, s.Finish(ctx, rel, Result{
			Outcome:    "failed",
			Base:       "base1",
			Head:       "head0",
			Candidate:  "cand1",
			RolledBack: true,
			Detail:     "live check failed",
		}))
		w, err := s.Preview(ctx, id)
		must(t, err)
		if w.Stage != "rework" || w.FailedRelease != "cand1" {
			t.Fatalf("expected rework with FailedRelease=cand1, got stage=%s failedRelease=%s", w.Stage, w.FailedRelease)
		}
		must(t, s.Revalidate(ctx, w, yesMatch, "live check flake cleared"))
		w, err = s.Preview(ctx, id)
		must(t, err)
		if w.Stage != "released" || w.Candidate != "cand1" || w.FailedRelease != "" || !w.Recheck {
			t.Fatalf("unexpected state after released revalidate: stage=%s cand=%s failedRelease=%s recheck=%v", w.Stage, w.Candidate, w.FailedRelease, w.Recheck)
		}
		clearBackoff(t, s, id)
		rel2, err := s.ClaimAutomatic(ctx, id, time.Minute)
		must(t, err)
		if rel2.Stage != "released" || rel2.Candidate != "cand1" {
			t.Fatalf("expected released Live claim on cand1, got stage=%s cand=%s", rel2.Stage, rel2.Candidate)
		}
		must(t, s.Finish(ctx, rel2, Result{Outcome: "passed", Base: "base1", Head: "head0", Candidate: "cand1"}))
		w, err = s.Preview(ctx, id)
		must(t, err)
		if w.Stage != "live" {
			t.Fatalf("expected live after passing live check, got %s", w.Stage)
		}
	})

	t.Run("merged_parked", func(t *testing.T) {
		s, ids, _ := queuedStore(t, false)
		s.PostMerge = true
		s.RepairLive = true
		s.lanes = 2
		id := ids[0]
		claim := func() Assignment {
			a, err := s.ClaimAutomatic(ctx, id, time.Minute)
			must(t, err)
			return a
		}
		// Accumulate 2 earlier failures before reaching post-merge check.
		for attempt := 1; attempt <= 2; attempt++ {
			v := claim()
			cand := fmt.Sprintf("pre%d", attempt)
			head := fmt.Sprintf("prehead%d", attempt)
			must(t, s.PrepareCandidates(ctx, []Assignment{v}, "base1", cand))
			v.Base, v.Candidate = "base1", cand
			must(t, s.Finish(ctx, v, Result{Outcome: "passed", Base: "base1", Head: head, Candidate: cand}))
			r := claim()
			must(t, s.Finish(ctx, r, Result{Outcome: "failed", Base: "base1", Head: head, Candidate: cand}))
			clearBackoff(t, s, id)
			// Rebuild from rework -> queued -> verifying with a fresh head.
			b := claim()
			must(t, s.Finish(ctx, b, Result{Outcome: "passed", Base: "base1", Head: fmt.Sprintf("rebuild%d", attempt)}))
		}
		// Third attempt passes verify, review, validation, and merge, then fails post-merge check (Failures == 3, parked).
		v := claim()
		base := "base1"
		if v.QueueBase != "" {
			base = v.QueueBase
		}
		must(t, s.PrepareCandidates(ctx, []Assignment{v}, base, "cand1"))
		v.Base, v.Candidate = base, "cand1"
		must(t, s.Finish(ctx, v, Result{Outcome: "passed", Base: base, Head: "rebuild2", Candidate: "cand1"}))
		r := claim()
		must(t, s.Finish(ctx, r, Result{Outcome: "passed", Base: base, Head: "rebuild2", Candidate: "cand1"}))
		va := claim()
		must(t, s.Finish(ctx, va, Result{Outcome: "passed", Base: base, Head: "rebuild2", Candidate: "cand1"}))
		ap := claim()
		must(t, s.Finish(ctx, ap, Result{Outcome: "passed", Base: base, Head: "rebuild2", Candidate: "cand1"}))
		m := claim()
		if m.Stage != "merged" || m.CheckedRevision == m.Candidate {
			t.Fatalf("expected merged post-merge check claim, got stage=%s checked=%s cand=%s", m.Stage, m.CheckedRevision, m.Candidate)
		}
		must(t, s.Finish(ctx, m, Result{
			Outcome:   "failed",
			Base:      base,
			Head:      "rebuild2",
			Candidate: "cand1",
			Detail:    "post-merge check failed",
		}))
		w, err := s.Preview(ctx, id)
		must(t, err)
		if w.Stage != "rework" || w.Failures < 3 || !w.Parked() || w.FailedRelease != "cand1" {
			t.Fatalf("expected parked rework with failures>=3 and FailedRelease=cand1, got stage=%s failures=%d parked=%v failedRelease=%s", w.Stage, w.Failures, w.Parked(), w.FailedRelease)
		}
		// Escalate via LeadDecision so epoch advances past the failure.
		clearBackoff(t, s, id)
		must(t, s.LeadDecision(ctx, w, false))
		w, err = s.Preview(ctx, id)
		must(t, err)
		must(t, s.Revalidate(ctx, w, yesMatch, "post-merge flake cleared on parked item"))
		w, err = s.Preview(ctx, id)
		must(t, err)
		if w.Stage != "merged" || w.Candidate != "cand1" || w.FailedRelease != "" || w.Recheck || w.Failures >= 3 || w.Parked() {
			t.Fatalf("unexpected state after parked merged revalidate: stage=%s cand=%s failedRelease=%s recheck=%v failures=%d parked=%v", w.Stage, w.Candidate, w.FailedRelease, w.Recheck, w.Failures, w.Parked())
		}
		// Without clearing backoff manually, ClaimAutomatic must claim and rerun the post-merge check.
		m2 := claim()
		if m2.Stage != "merged" || m2.Candidate != "cand1" || m2.CheckedRevision == m2.Candidate {
			t.Fatalf("expected merged post-merge check claim on cand1, got stage=%s cand=%s checked=%s", m2.Stage, m2.Candidate, m2.CheckedRevision)
		}
		must(t, s.Finish(ctx, m2, Result{
			Outcome:   "checked",
			Base:      base,
			Head:      "rebuild2",
			Candidate: "cand1",
		}))
		dep := claim()
		if dep.Stage != "merged" || dep.CheckedRevision != dep.Candidate {
			t.Fatalf("expected merged Deployer claim, got stage=%s checked=%s cand=%s", dep.Stage, dep.CheckedRevision, dep.Candidate)
		}
		must(t, s.Finish(ctx, dep, Result{Outcome: "passed", Base: base, Head: "rebuild2", Candidate: "cand1"}))
		w, err = s.Preview(ctx, id)
		must(t, err)
		if w.Stage != "released" {
			t.Fatalf("expected released after deploy, got %s", w.Stage)
		}
	})

	t.Run("released_parked", func(t *testing.T) {
		s, ids, _ := queuedStore(t, false)
		s.RepairLive = true
		s.lanes = 2
		id := ids[0]
		claim := func() Assignment {
			a, err := s.ClaimAutomatic(ctx, id, time.Minute)
			must(t, err)
			return a
		}
		// Accumulate 2 earlier failures before reaching live check.
		for attempt := 1; attempt <= 2; attempt++ {
			v := claim()
			cand := fmt.Sprintf("pre%d", attempt)
			head := fmt.Sprintf("prehead%d", attempt)
			must(t, s.PrepareCandidates(ctx, []Assignment{v}, "base1", cand))
			v.Base, v.Candidate = "base1", cand
			must(t, s.Finish(ctx, v, Result{Outcome: "passed", Base: "base1", Head: head, Candidate: cand}))
			r := claim()
			must(t, s.Finish(ctx, r, Result{Outcome: "failed", Base: "base1", Head: head, Candidate: cand}))
			clearBackoff(t, s, id)
			// Rebuild from rework -> queued -> verifying with a fresh head.
			b := claim()
			must(t, s.Finish(ctx, b, Result{Outcome: "passed", Base: "base1", Head: fmt.Sprintf("rebuild%d", attempt)}))
		}
		// Third attempt passes verify, review, validation, merge, and deploy, then fails live check (Failures == 3, parked).
		v := claim()
		base := "base1"
		if v.QueueBase != "" {
			base = v.QueueBase
		}
		must(t, s.PrepareCandidates(ctx, []Assignment{v}, base, "cand1"))
		v.Base, v.Candidate = base, "cand1"
		must(t, s.Finish(ctx, v, Result{Outcome: "passed", Base: base, Head: "rebuild2", Candidate: "cand1"}))
		r := claim()
		must(t, s.Finish(ctx, r, Result{Outcome: "passed", Base: base, Head: "rebuild2", Candidate: "cand1"}))
		va := claim()
		must(t, s.Finish(ctx, va, Result{Outcome: "passed", Base: base, Head: "rebuild2", Candidate: "cand1"}))
		ap := claim()
		must(t, s.Finish(ctx, ap, Result{Outcome: "passed", Base: base, Head: "rebuild2", Candidate: "cand1"}))
		dep := claim()
		must(t, s.Finish(ctx, dep, Result{Outcome: "passed", Base: base, Head: "rebuild2", Candidate: "cand1"}))
		rel := claim()
		if rel.Stage != "released" {
			t.Fatalf("expected released claim, got %s", rel.Stage)
		}
		must(t, s.Finish(ctx, rel, Result{
			Outcome:    "failed",
			Base:       base,
			Head:       "rebuild2",
			Candidate:  "cand1",
			RolledBack: true,
			Detail:     "live check failed",
		}))
		w, err := s.Preview(ctx, id)
		must(t, err)
		if w.Stage != "rework" || w.Failures < 3 || !w.Parked() || w.FailedRelease != "cand1" {
			t.Fatalf("expected parked rework with failures>=3 and FailedRelease=cand1, got stage=%s failures=%d parked=%v failedRelease=%s", w.Stage, w.Failures, w.Parked(), w.FailedRelease)
		}
		// Escalate via LeadDecision so epoch advances past the failure.
		clearBackoff(t, s, id)
		must(t, s.LeadDecision(ctx, w, false))
		w, err = s.Preview(ctx, id)
		must(t, err)
		must(t, s.Revalidate(ctx, w, yesMatch, "live check flake cleared on parked item"))
		w, err = s.Preview(ctx, id)
		must(t, err)
		if w.Stage != "released" || w.Candidate != "cand1" || w.FailedRelease != "" || !w.Recheck || w.Failures >= 3 || w.Parked() {
			t.Fatalf("unexpected state after parked released revalidate: stage=%s cand=%s failedRelease=%s recheck=%v failures=%d parked=%v", w.Stage, w.Candidate, w.FailedRelease, w.Recheck, w.Failures, w.Parked())
		}
		// Without clearing backoff manually, ClaimAutomatic must claim and rerun the live check.
		rel2 := claim()
		if rel2.Stage != "released" || rel2.Candidate != "cand1" {
			t.Fatalf("expected released Live claim on cand1, got stage=%s cand=%s", rel2.Stage, rel2.Candidate)
		}
		must(t, s.Finish(ctx, rel2, Result{Outcome: "passed", Base: base, Head: "rebuild2", Candidate: "cand1"}))
		w, err = s.Preview(ctx, id)
		must(t, err)
		if w.Stage != "live" {
			t.Fatalf("expected live after passing live check, got %s", w.Stage)
		}
	})
}

func TestRevalidateWithLeadPlanAndDoctorIncident(t *testing.T) {
	ctx := t.Context()
	yesMatch := func(context.Context, string, string) (bool, error) { return true, nil }
	must := func(t *testing.T, err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	failValidationThreeTimes := func(t *testing.T, s *Store, id int64) Work {
		t.Helper()
		claim := func() Assignment {
			a, err := s.ClaimAutomatic(ctx, id, time.Minute)
			must(t, err)
			return a
		}
		clearBackoff := func() {
			_, err := s.db.Exec(ctx, `UPDATE mw3_work SET body = body - 'retry_at' WHERE project=$1 AND id=$2`, s.project, id)
			must(t, err)
		}
		for attempt := 1; attempt <= 3; attempt++ {
			if attempt > 1 {
				clearBackoff()
				b := claim()
				must(t, s.Finish(ctx, b, Result{Outcome: "passed", Base: "base1", Head: fmt.Sprintf("head%d", attempt)}))
			}
			v := claim()
			cand := fmt.Sprintf("cand%d", attempt)
			head := fmt.Sprintf("head%d", attempt)
			must(t, s.PrepareCandidates(ctx, []Assignment{v}, "base1", cand))
			v.Base, v.Candidate = "base1", cand
			must(t, s.Finish(ctx, v, Result{Outcome: "passed", Base: "base1", Head: head, Candidate: cand}))
			r := claim()
			must(t, s.Finish(ctx, r, Result{Outcome: "passed", Base: "base1", Head: head, Candidate: cand}))
			va := claim()
			must(t, s.Finish(ctx, va, Result{
				Outcome:   "failed",
				Base:      "base1",
				Head:      head,
				Candidate: cand,
				Detail:    "--- FAIL: TestUnrelatedFlake\n    flaky_test.go:42: transient timeout",
			}))
		}
		w, err := s.Preview(ctx, id)
		must(t, err)
		return w
	}

	t.Run("lead_plan", func(t *testing.T) {
		s, ids, _ := queuedStore(t, false, false)
		id := ids[0]
		w := failValidationThreeTimes(t, s, id)
		if w.Stage != "rework" || !w.Parked() {
			t.Fatalf("expected parked rework, got stage=%s failures=%d", w.Stage, w.Failures)
		}
		action, err := s.LeadFollowUp(ctx, w, FollowUpAnswer{
			Action:     "retry",
			Diagnosis:  "Validation failed on an unrelated intermittent test.",
			Correction: "Inspect the candidate without modifying it.",
			Regression: "Run validation again on the unchanged candidate.",
			Revision:   w.Head,
		})
		must(t, err)
		if action != "retry-authorized" {
			t.Fatalf("expected retry-authorized, got %q", action)
		}
		w, err = s.Preview(ctx, id)
		must(t, err)
		if w.LeadPlan == nil {
			t.Fatal("expected active LeadPlan after LeadFollowUp retry")
		}
		epochBefore := w.Epoch
		must(t, s.Revalidate(ctx, w, yesMatch, "operator revalidates despite Lead plan"))
		w, err = s.Preview(ctx, id)
		must(t, err)
		if w.Stage != "validation" || w.Candidate != "cand3" || w.Base != "base1" || w.Head != "head3" {
			t.Fatalf("unexpected state after revalidate with Lead plan: stage=%s cand=%s base=%s head=%s", w.Stage, w.Candidate, w.Base, w.Head)
		}
		if w.Epoch != epochBefore+1 {
			t.Fatalf("expected epoch %d, got %d", epochBefore+1, w.Epoch)
		}
		_, err = s.db.Exec(ctx, `UPDATE mw3_work SET body = body - 'retry_at' WHERE project=$1 AND id=$2`, s.project, id)
		must(t, err)
		va, err := s.ClaimAutomatic(ctx, id, time.Minute)
		must(t, err)
		if va.Stage != "validation" || va.Candidate != "cand3" {
			t.Fatalf("expected validation claim on cand3, got stage=%s cand=%s", va.Stage, va.Candidate)
		}
		must(t, s.Finish(ctx, va, Result{Outcome: "passed", Base: "base1", Head: "head3", Candidate: "cand3"}))
		w, err = s.Preview(ctx, id)
		must(t, err)
		if w.Stage != "approved" {
			t.Fatalf("expected approved after passing revalidation, got %s", w.Stage)
		}
	})

	t.Run("doctor_incident", func(t *testing.T) {
		s, ids, _ := queuedStore(t, false, false)
		id := ids[0]
		w := failValidationThreeTimes(t, s, id)
		// Record a Doctor incident marker and escalation at the parked epoch,
		// then also simulate a Doctor-driven epoch transition.
		must(t, s.DoctorSeen(ctx, id, "flake-check", DoctorMarker{
			Task:  id,
			Epoch: w.Epoch,
			Until: time.Now().Add(time.Hour),
		}))
		must(t, s.DoctorEscalate(ctx, w, "flake-check"))
		// Also test when a Doctor incident has advanced the epoch (failure at epoch-1,
		// Doctor marker at current epoch).
		must(t, s.LeadDecision(ctx, w, true)) // plain retry advances epoch by 1
		w, err := s.Preview(ctx, id)
		must(t, err)
		must(t, s.DoctorSeen(ctx, id, "post-retry-flake", DoctorMarker{
			Task:  id,
			Epoch: w.Epoch,
			Until: time.Now().Add(time.Hour),
		}))
		must(t, s.Revalidate(ctx, w, yesMatch, "operator revalidates after Doctor incident"))
		w, err = s.Preview(ctx, id)
		must(t, err)
		if w.Stage != "validation" || w.Candidate != "cand3" || w.Base != "base1" || w.Head != "head3" {
			t.Fatalf("unexpected state after revalidate with Doctor incident: stage=%s cand=%s base=%s head=%s", w.Stage, w.Candidate, w.Base, w.Head)
		}
	})
}
