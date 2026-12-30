package ledger

import (
	"context"
	"crypto/rand"
	"errors"
	"os"
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

func acceptanceStore(t *testing.T) (*Store, func()) {
	t.Helper()
	ctx := context.Background()
	url := os.Getenv("MW_TEST_DATABASE_URL")
	if url == "" {
		t.Skip("set MW_TEST_DATABASE_URL to a disposable database")
	}
	s, err := Open(ctx, url, rand.Text())
	if err != nil {
		t.Fatal(err)
	}
	return s, func() { s.Close() }
}

// TestFinishAcceptanceUnsafeDetail pins the receipt-write regression: a
// detail containing a NUL byte and a multibyte rune straddling the byte
// limit must not make the UPDATE fail (which would strand the claim as
// 'running' and rerun the suite after lease expiry). The stored detail is
// valid NUL-free UTF-8 within the limit.
func TestFinishAcceptanceUnsafeDetail(t *testing.T) {
	ctx := context.Background()
	s, close := acceptanceStore(t)
	defer close()
	const target, deployment = StagingTarget, "dep-unsafe"
	const revision = "0123456789012345678901234567890123456789"
	proofs := []string{"own-file"}
	a, lease, wait, err := s.ClaimAcceptance(ctx, target, deployment, revision, proofs, time.Minute)
	if err != nil || wait || lease == "" {
		t.Fatalf("claim: %+v wait=%v err=%v", a, wait, err)
	}
	// Build a detail with a NUL and a multibyte rune cut mid-rune at byte
	// 4000.
	detail := "assertion: the second customer saw the file\x00"
	detail += strings.Repeat("\u00e9", acceptanceDetailLimit) // multibyte, well past the limit
	if err := s.FinishAcceptance(ctx, target, deployment, revision, lease, "failed", detail, "", "", nil); err != nil {
		t.Fatalf("FinishAcceptance must sanitize unsafe detail instead of failing the UPDATE: %v", err)
	}
	// The claim must have settled, not stayed 'running'.
	b, _, wait, err := s.ClaimAcceptance(ctx, target, deployment, revision, proofs, time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	if wait || b.State != "failed" {
		t.Fatalf("the receipt must be settled as failed, got state %q wait=%v", b.State, wait)
	}
	if b.Detail == "" || len(b.Detail) > acceptanceDetailLimit {
		t.Fatalf("stored detail must be bounded and non-empty: len=%d", len(b.Detail))
	}
	if strings.ContainsRune(b.Detail, 0) || !utf8.ValidString(b.Detail) {
		t.Fatal("stored detail must be NUL-free valid UTF-8")
	}
}

// TestCheckEvidenceGenuineDenialObservations pins the verdict-word rule: a
// genuine denial observation is still evidence even though it contains the
// common word "not"; only explicit skip/no-verdict markers are refused.
func TestCheckEvidenceGenuineDenialObservations(t *testing.T) {
	const revision = "0123456789012345678901234567890123456789"
	w := Work{Stage: "released", Candidate: revision, Deployment: "dep-deny", Proofs: []string{"deny"}}
	for _, value := range []string{"required case not found", "403 not shared", "403", "present",
		"access blocked with HTTP 403", "guest cannot run admin export", "unauthorized user did not receive protected data"} {
		e := &Evidence{Revision: revision, Environment: "live", Deployment: "dep-deny", Passed: map[string]string{"deny": value}}
		if err := w.CheckEvidence(e); err != nil {
			t.Fatalf("genuine denial observation %q must count as evidence: %v", value, err)
		}
	}
	for _, value := range []string{"NOT RUN", "SKIPPED: fixture unavailable", "blocked: missing test business", "no-verdict: producer stalled", "Inconclusive",
		"case skipped: fixture unavailable", "fixture missing, skipped", "result inconclusive", "the case was SKIPPED after setup", "inconclusive verdict recorded"} {
		e := &Evidence{Revision: revision, Environment: "live", Deployment: "dep-deny", Passed: map[string]string{"deny": value}}
		if err := w.CheckEvidence(e); err == nil {
			t.Fatalf("%q must not count as evidence", value)
		}
	}
}

func TestStagingAcceptanceReceipts(t *testing.T) {
	ctx := context.Background()
	s, close := acceptanceStore(t)
	defer close()
	const target, deployment, revision = StagingTarget, "dep-1", "0123456789012345678901234567890123456789"
	proofs := []string{"download", "deny"}
	// attempt is the next attempt number the store records for this key.
	attempt := 0
	claim := func(deployment string) (Acceptance, string, bool) {
		a, lease, wait, err := s.ClaimAcceptance(ctx, target, deployment, revision, proofs, time.Minute)
		if err != nil {
			t.Fatal(err)
		}
		return a, lease, wait
	}
	// settleClaim finishes a held claim with the given receipt and reports
	// that the next claim takes the key over again (a fresh run).
	settle := func(lease string, evidence *Evidence) {
		t.Helper()
		attempt++
		if err := s.FinishAcceptance(ctx, target, deployment, revision, lease, "passed", "", revision, revision, evidence); err != nil {
			t.Fatalf("attempt %d: %v", attempt, err)
		}
	}
	valid := func(deployment string) *Evidence {
		return &Evidence{Revision: revision, Environment: "live", Deployment: deployment,
			Passed: map[string]string{"download": "200", "deny": "403"}}
	}

	// Every receipt a producer could hand back that fails to prove exactly
	// this deployment, revision and proofs is recorded but never trusted:
	// the next request reruns the suite instead of reusing it.
	stale := valid(deployment)
	stale.Deployment = "another-deployment"
	_, lease, wait := claim(deployment)
	if wait || lease == "" {
		t.Fatalf("first claim: %+v wait=%v", wait, lease)
	}
	if err := s.FinishAcceptance(ctx, target, deployment, revision, "other-lease", "passed", "", revision, revision, valid(deployment)); !errors.Is(err, ErrStale) {
		t.Fatalf("a result from a lost or released attempt must be rejected, got %v", err)
	}
	settle(lease, stale)
	partial := valid(deployment)
	delete(partial.Passed, "deny")
	_, lease, wait = claim(deployment)
	if wait || lease == "" {
		t.Fatalf("a receipt bound to another deployment must rerun: %+v wait=%v", wait, lease)
	}
	settle(lease, partial)
	skipped := valid(deployment)
	skipped.Passed["deny"] = "skipped"
	_, lease, wait = claim(deployment)
	if wait || lease == "" {
		t.Fatalf("a partial receipt must rerun: %+v wait=%v", wait, lease)
	}
	settle(lease, skipped)
	wrongEnv := valid(deployment)
	wrongEnv.Environment = "candidate"
	_, lease, wait = claim(deployment)
	if wait || lease == "" {
		t.Fatalf("a skipped proof must rerun: %+v wait=%v", wait, lease)
	}
	settle(lease, wrongEnv)
	_, lease, wait = claim(deployment)
	if wait || lease == "" {
		t.Fatalf("candidate evidence must not satisfy the staging contract: %+v wait=%v", wait, lease)
	}
	settle(lease, valid(deployment))
	if attempt != 5 {
		t.Fatalf("expected five reruns before a receipt proved this deployment, got %d", attempt)
	}
	// A receipt that proves exactly this deployment, revision and every
	// declared proof is reused without a new execution.
	a, lease, wait := claim(deployment)
	if wait || lease != "" || a.State != "passed" || a.Evidence == nil || a.Evidence.Deployment != deployment {
		t.Fatalf("reuse: %+v wait=%v lease=%q", a, wait, lease)
	}

	// A failed receipt is returned as failed and never rerun blindly.
	const failed = "dep-2"
	_, lease, _ = claim(failed)
	attempt = 0
	if err := s.FinishAcceptance(ctx, target, failed, revision, lease, "failed", "denied customer saw the file", "", "", nil); err != nil {
		t.Fatal(err)
	}
	a, lease, wait = claim(failed)
	if wait || lease != "" || a.State != "failed" || a.Detail == "" {
		t.Fatalf("failed receipt: %+v wait=%v lease=%q", a, wait, lease)
	}

	// An interrupted attempt whose lease expired is taken over and rerun,
	// and the interrupted attempt's late result is rejected.
	const lost = "dep-3"
	_, lease, wait = claim(lost)
	if wait || lease == "" {
		t.Fatal("expected a fresh claim for dep-3")
	}
	if _, err := s.db.Exec(ctx, `UPDATE mw3_staging_acceptance SET expires=clock_timestamp()-interval '1 second'
 WHERE project=$1 AND target=$2 AND deployment=$3`, s.project, target, lost); err != nil {
		t.Fatal(err)
	}
	a, taken, wait := claim(lost)
	if wait || a.State != "running" || a.Attempts != 2 || taken == lease || taken == "" {
		t.Fatalf("expired lease must be taken over: %+v wait=%v", a, wait)
	}
	if err := s.FinishAcceptance(ctx, target, lost, revision, lease, "passed", "", revision, revision, valid(lost)); !errors.Is(err, ErrStale) {
		t.Fatalf("the interrupted attempt's late finish must be rejected, got %v", err)
	}
	// A claim with no verdict is released so the next request reruns fresh
	// instead of waiting for the lease or trusting a partial attempt.
	if err := s.ReleaseAcceptance(ctx, target, lost, revision, taken); err != nil {
		t.Fatal(err)
	}
	a, _, wait = claim(lost)
	if wait || a.State != "running" {
		t.Fatalf("released claim must rerun: %+v wait=%v", a, wait)
	}

	// Concurrent requests reconcile: exactly one lease, the other waits.
	const shared = "dep-4"
	done := make(chan int, 2)
	for range 2 {
		go func() {
			_, l, w, err := s.ClaimAcceptance(ctx, target, shared, revision, proofs, time.Minute)
			if err != nil {
				t.Error(err)
				done <- 2
				return
			}
			if l != "" {
				done <- 1 // the lease holder
			} else if w {
				done <- 0 // the waiter
			} else {
				done <- 2 // unexpected reuse while running
			}
		}()
	}
	first, second := <-done, <-done
	if first+second != 1 {
		t.Fatalf("two concurrent claims must yield one lease and one waiter, got %d and %d", first, second)
	}
}

// TestStagingAcceptanceOwnerLease pins the takeover rule: the expiry stored
// with the owner's claim decides, never a contender's own remaining budget.
func TestStagingAcceptanceOwnerLease(t *testing.T) {
	ctx := context.Background()
	s, close := acceptanceStore(t)
	defer close()
	const target, revision = StagingTarget, "0123456789012345678901234567890123456789"
	proofs := []string{"download"}
	valid := func(deployment string) *Evidence {
		return &Evidence{Revision: revision, Environment: "live", Deployment: deployment,
			Passed: map[string]string{"download": "200"}}
	}
	// A duplicate with much less remaining budget than the owner must wait:
	// the owner keeps the lease it was granted, and its own finish succeeds.
	const held = "dep-owner"
	_, owner, wait, err := s.ClaimAcceptance(ctx, target, held, revision, proofs, 2*time.Minute)
	if err != nil || wait || owner == "" {
		t.Fatalf("owner claim: lease=%q wait=%v err=%v", owner, wait, err)
	}
	_, lease, wait, err := s.ClaimAcceptance(ctx, target, held, revision, proofs, 20*time.Millisecond)
	if err != nil || !wait || lease != "" {
		t.Fatalf("a shorter-budget duplicate must wait for the owner's lease: wait=%v lease=%q err=%v", wait, lease, err)
	}
	if err := s.FinishAcceptance(ctx, target, held, revision, owner, "passed", "", revision, revision, valid(held)); err != nil {
		t.Fatalf("the owner must keep its original lease: %v", err)
	}

	// Only the owner's actual expiry allows one takeover, and the taken-over
	// attempt rejects the interrupted owner's late finish.
	const lost = "dep-expired"
	_, owner, wait, err = s.ClaimAcceptance(ctx, target, lost, revision, proofs, time.Minute)
	if err != nil || wait || owner == "" {
		t.Fatalf("second owner claim: lease=%q wait=%v err=%v", owner, wait, err)
	}
	if _, err := s.db.Exec(ctx, `UPDATE mw3_staging_acceptance SET expires=clock_timestamp()-interval '1 second'
 WHERE project=$1 AND target=$2 AND deployment=$3`, s.project, target, lost); err != nil {
		t.Fatal(err)
	}
	a, taken, wait, err := s.ClaimAcceptance(ctx, target, lost, revision, proofs, 20*time.Millisecond)
	if err != nil || wait || a.State != "running" || a.Attempts != 2 || taken == "" || taken == owner {
		t.Fatalf("an expired owner lease must be taken over once: %+v wait=%v err=%v", a, wait, err)
	}
	if err := s.FinishAcceptance(ctx, target, lost, revision, owner, "passed", "", revision, revision, valid(lost)); !errors.Is(err, ErrStale) {
		t.Fatalf("the interrupted owner's late finish must be rejected, got %v", err)
	}
	if err := s.FinishAcceptance(ctx, target, lost, revision, taken, "passed", "", revision, revision, valid(lost)); err != nil {
		t.Fatalf("the takeover must settle its own run: %v", err)
	}
}

func TestDeploymentIdentity(t *testing.T) {
	ctx := context.Background()
	s, close := acceptanceStore(t)
	defer close()
	// The deployment identity is minted only for declared (proof-carrying)
	// work; undeclared projects mint no binding.
	s.RequiredProofs = []string{"download"}
	w, err := s.Create(ctx, "download", "deny bob", 1, 0)
	if err != nil {
		t.Fatal(err)
	}
	claim := func() Assignment {
		a, err := s.Claim(ctx, w.ID, time.Minute)
		if err != nil {
			t.Fatal(err)
		}
		return a
	}
	finish := func(stage, outcome string, r Result) {
		t.Helper()
		a := claim()
		if a.Stage != stage {
			t.Fatalf("expected stage %s, got %s", stage, a.Stage)
		}
		r.Outcome = outcome
		if err := s.Finish(ctx, a, r); err != nil {
			t.Fatalf("%s: %v", stage, err)
		}
	}
	finish("building", "passed", Result{Base: "base", Head: "head"})
	finish("verifying", "passed", Result{Candidate: "c1", Base: "base"})
	finish("review", "passed", Result{})
	finish("validation", "passed", Result{Candidate: "c1", Base: "base", Evidence: &Evidence{Revision: "c1", Environment: "candidate", Passed: map[string]string{"download": "200"}}})
	a := claim()
	if a.Stage != "approved" || a.Deployment != "" {
		t.Fatalf("no deployment before the installed release: %+v", a)
	}
	if err := s.Finish(ctx, a, Result{Outcome: "passed"}); err != nil {
		t.Fatal(err)
	}
	a = claim()
	if a.Stage != "merged" || a.Deployment != "" {
		t.Fatalf("deployment mints at the installed release, not before: %+v", a)
	}
	if err := s.Finish(ctx, a, Result{Outcome: "passed"}); err != nil {
		t.Fatal(err)
	}
	a = claim()
	if a.Stage != "released" || a.Deployment == "" {
		t.Fatalf("released work must carry a deployment identity: %+v", a)
	}
	first := a.Deployment
	// A failed live check without a repair policy retries the same
	// deployment: the acceptance receipt for this exact deployment stays
	// authoritative, so a retry neither reruns the suite nor mints a
	// second identity for the same installed release.
	if err := s.Finish(ctx, a, Result{Outcome: "failed"}); err != nil {
		t.Fatal(err)
	}
	a = claim()
	if a.Stage != "released" || a.Deployment != first {
		t.Fatalf("a retry of the same deployment keeps its identity: %+v (was %s)", a, first)
	}
}

// TestStagingAcceptanceSkipReasons pins finding 104: any producer reason
// carrying a verdict word — with spaces, prefixes or punctuation — is not
// evidence. Such a value is refused on the initial decision, never stored as
// a passed receipt, and a stored receipt carrying it is never reused.
func TestStagingAcceptanceSkipReasons(t *testing.T) {
	ctx := context.Background()
	s, close := acceptanceStore(t)
	defer close()
	const target, revision = StagingTarget, "0123456789012345678901234567890123456789"
	proofs := []string{"own-file"}
	w := Work{Stage: "released", Candidate: revision, Deployment: "dep-skip", Proofs: proofs}
	// Initial decision: every verdict-word reason is refused, genuine
	// observations still pass.
	for _, value := range []string{"NOT RUN", "SKIPPED: fixture unavailable", "blocked: missing test business", "no-verdict: producer stalled", "Inconclusive"} {
		e := &Evidence{Revision: revision, Environment: "live", Deployment: "dep-skip", Passed: map[string]string{"own-file": value}}
		if err := w.CheckEvidence(e); err == nil {
			t.Fatalf("%q must not count as evidence", value)
		}
	}
	if err := w.CheckEvidence(&Evidence{Revision: revision, Environment: "live", Deployment: "dep-skip", Passed: map[string]string{"own-file": "200"}}); err != nil {
		t.Fatalf("a genuine observation must still pass: %v", err)
	}
	// A receipt settled with a skip reason is stored but never reused.
	a, lease, wait, err := s.ClaimAcceptance(ctx, target, "dep-skip", revision, proofs, time.Minute)
	if err != nil || wait || lease == "" {
		t.Fatalf("claim: %+v wait=%v err=%v", a, wait, err)
	}
	skipReceipt := &Evidence{Revision: revision, Environment: "live", Deployment: "dep-skip",
		Passed: map[string]string{"own-file": "SKIPPED: fixture unavailable"}}
	if err := s.FinishAcceptance(ctx, target, "dep-skip", revision, lease, "passed", "", revision, revision, skipReceipt); err != nil {
		t.Fatal(err)
	}
	a, _, wait, err = s.ClaimAcceptance(ctx, target, "dep-skip", revision, proofs, time.Minute)
	if err != nil || wait || a.State != "running" || a.Attempts != 2 {
		t.Fatalf("a skipped receipt must rerun, not be reused: %+v wait=%v err=%v", a, wait, err)
	}
	// A passed receipt requires both observed served revisions.
	valid := &Evidence{Revision: revision, Environment: "live", Deployment: "dep-sha", Passed: map[string]string{"own-file": "200"}}
	for _, pair := range [][2]string{{"", ""}, {"", revision}, {revision, ""}} {
		_, lease, _, _ := s.ClaimAcceptance(ctx, target, "dep-sha", revision, proofs, time.Minute)
		if err := s.FinishAcceptance(ctx, target, "dep-sha", revision, lease, "passed", "", pair[0], pair[1], valid); err == nil {
			t.Fatalf("a passed receipt without both observed SHAs (pre=%q post=%q) must be refused", pair[0], pair[1])
		}
		if err := s.ReleaseAcceptance(ctx, target, "dep-sha", revision, lease); err != nil {
			t.Fatal(err)
		}
	}
	_, lease, _, _ = s.ClaimAcceptance(ctx, target, "dep-sha", revision, proofs, time.Minute)
	if err := s.FinishAcceptance(ctx, target, "dep-sha", revision, lease, "passed", "", revision, revision, valid); err != nil {
		t.Fatal(err)
	}
	// The stored receipt keeps both observed SHAs retrievable for p24
	// verification against the release's live observations.
	a, _, wait, err = s.ClaimAcceptance(ctx, target, "dep-sha", revision, proofs, time.Minute)
	if err != nil || wait || a.State != "passed" || a.ObservedPre != revision || a.ObservedPost != revision || a.Evidence == nil {
		t.Fatalf("receipt must persist both observed SHAs: %+v wait=%v err=%v", a, wait, err)
	}
}
