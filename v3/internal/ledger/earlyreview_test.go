package ledger

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"testing"
	"time"
)

// earlyFixture walks one work item to a verifying assignment whose exact
// candidate is prepared and published, the state an early review claims.
func earlyFixture(t *testing.T, ctx context.Context, s *Store) (Work, Assignment) {
	t.Helper()
	w, err := s.Create(ctx, "early review", "the change works", 1, 0)
	if err != nil {
		t.Fatal(err)
	}
	a, err := s.Claim(ctx, w.ID, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	if err = s.Finish(ctx, a, Result{Outcome: "passed", Base: "main0", Head: "head1"}); err != nil {
		t.Fatal(err)
	}
	va, err := s.Claim(ctx, w.ID, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	if va.Stage != "verifying" || va.Head != "head1" {
		t.Fatalf("unexpected verifying assignment %+v", va.Work)
	}
	if err = s.PrepareCandidates(ctx, []Assignment{va}, "main1", "cand1"); err != nil {
		t.Fatal(err)
	}
	stored, err := s.Preview(ctx, w.ID)
	if err != nil {
		t.Fatal(err)
	}
	if stored.Base != "main1" || stored.Candidate != "cand1" || stored.Stage != "verifying" {
		t.Fatalf("prepared candidate missing: %+v", stored)
	}
	// Mirror the runner, which adopts the published base and candidate into
	// its assignment before Finish compares them.
	va.Base, va.Candidate = "main1", "cand1"
	return stored, va
}

func openEarly(t *testing.T, ctx context.Context, on bool) *Store {
	t.Helper()
	url := os.Getenv("MW_TEST_DATABASE_URL")
	if url == "" {
		t.Skip("set MW_TEST_DATABASE_URL to a disposable database")
	}
	s, err := Open(ctx, url, rand.Text())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	s.SetEarlyReview(on)
	s.SetLanes(2)
	return s
}

// An early rejection that names a source defect returns the item to its
// Builder at once, cancels the test run and frees the lane.
func TestEarlyReviewRejectionCancelsTest(t *testing.T) {
	ctx := context.Background()
	s := openEarly(t, ctx, true)
	w, test := earlyFixture(t, ctx, s)
	// The item's Builders are excluded from early review, like a review
	// stage claim.
	if _, err := s.db.Exec(ctx, "UPDATE mw3_work SET body=jsonb_set(body,'{builders}','[\"builder-a\"]') WHERE id=$1", w.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.ClaimEarlyReview(ctx, time.Hour, "builder-a"); !errors.Is(err, ErrBusy) {
		t.Fatalf("a Builder claimed the early review: %v", err)
	}
	ra, err := s.ClaimEarlyReview(ctx, time.Hour, "")
	if err != nil {
		t.Fatal(err)
	}
	if ra.Stage != "review" || ra.Candidate != "cand1" || ra.Head != "head1" {
		t.Fatalf("unexpected early assignment %+v", ra.Work)
	}
	// The reviewer must not be one of the item's Builders.
	if _, err := s.ClaimEarlyReview(ctx, time.Hour, "builder-a"); !errors.Is(err, ErrBusy) {
		t.Fatal("claimed without a lease")
	}
	finding := "auth.go line 42: the download handler never checks the caller's account"
	if err := s.FinishEarlyReview(ctx, ra, Result{Outcome: "failed", Base: "main1", Head: "head1", Candidate: "cand1", Detail: finding}); err != nil {
		t.Fatal(err)
	}
	stored, err := s.Preview(ctx, w.ID)
	if err != nil {
		t.Fatal(err)
	}
	if stored.Stage != "rework" || stored.Candidate != "" || stored.Reason == "" || !strings.Contains(stored.Reason, "download handler") {
		t.Fatalf("rejection did not return the item with its finding: %+v", stored)
	}
	if stored.FailedGate != "review" || stored.Failures != 1 {
		t.Fatalf("failure accounting changed: %+v", stored)
	}
	if stored.EarlyReview != earlyRejected || stored.EarlyWastedSeconds != 0 {
		t.Fatalf("a rejection counted cancelled test time as waste: %+v", stored)
	}
	// The saved test minutes: this store has no recorded test duration
	// anywhere (first test run of the item), so the value is the unexpired
	// test lease remainder — the explicit upper bound, on a one-hour lease
	// far above any elapsed time.
	if stored.EarlySavedSeconds <= 600 {
		t.Fatalf("saved test minutes not recorded as the lease bound: %+v", stored)
	}
	// The test run is over: its lease was released, so the lease watcher
	// stops it and its verdict can never land.
	held, err := s.Holds(ctx, test)
	if err != nil {
		t.Fatal(err)
	}
	if held {
		t.Fatal("test lease still held after the rejection")
	}
	if err = s.Finish(ctx, test, Result{Outcome: "passed", Base: "main1", Candidate: "cand1"}); !errors.Is(err, ErrStale) {
		t.Fatalf("test verdict after rejection: %v", err)
	}
}

// An early approval counts only once the Test Runner passed the same
// candidate; until then the item keeps verifying under the test's lease.
func TestEarlyReviewApprovalWaitsForTest(t *testing.T) {
	ctx := context.Background()
	s := openEarly(t, ctx, true)
	w, test := earlyFixture(t, ctx, s)
	ra, err := s.ClaimEarlyReview(ctx, time.Hour, "")
	if err != nil {
		t.Fatal(err)
	}
	if err = s.FinishEarlyReview(ctx, ra, Result{Outcome: "passed", Base: "main1", Head: "head1", Candidate: "cand1", Detail: "looks right"}); err != nil {
		t.Fatal(err)
	}
	stored, err := s.Preview(ctx, w.ID)
	if err != nil {
		t.Fatal(err)
	}
	if stored.Stage != "verifying" || stored.EarlyReview != earlyApproved {
		t.Fatalf("approval changed the running test: %+v", stored)
	}
	// The approval cannot be replayed: the lease is gone.
	if err = s.FinishEarlyReview(ctx, ra, Result{Outcome: "passed", Base: "main1", Head: "head1", Candidate: "cand1"}); !errors.Is(err, ErrStale) {
		t.Fatalf("approval replay: %v", err)
	}
	if held, err := s.Holds(ctx, test); err != nil || !held {
		t.Fatalf("test lease: %v %v", held, err)
	}
	// The Test Runner passes the same candidate: the approval is consumed
	// and the item advances straight to validation, without a second review.
	if err = s.Finish(ctx, test, Result{Outcome: "passed", Base: "main1", Candidate: "cand1", Detail: "all checks passed"}); err != nil {
		t.Fatal(err)
	}
	stored, err = s.Preview(ctx, w.ID)
	if err != nil {
		t.Fatal(err)
	}
	if stored.Stage != "validation" {
		t.Fatalf("consumed approval did not skip the review run: %+v", stored)
	}
	if stored.EarlyReview != earlyConsumed || stored.EarlyWastedSeconds != 0 {
		t.Fatalf("consumption misrecorded the metrics: %+v", stored)
	}
	// Reviewer minutes are not saved test minutes; they stay recorded so a
	// later test failure can report them as waste.
	if stored.EarlySeconds <= 0 {
		t.Fatalf("reviewer minutes lost at consumption: %+v", stored)
	}
	// The verdict is recorded as the review evidence for this candidate.
	var stage, action, candidate string
	if err = s.db.QueryRow(ctx, `SELECT stage,action,result->>'Candidate' FROM mw3_events
 WHERE work_id=$1 AND actor='Code Reviewer' AND action='early-approved' ORDER BY id DESC LIMIT 1`, w.ID).Scan(&stage, &action, &candidate); err != nil {
		t.Fatal(err)
	}
	if stage != "review" || candidate != "cand1" {
		t.Fatalf("approval evidence: %s %s %s", stage, action, candidate)
	}
}

// A test failure after an early approval still fails the item; the approval
// is never reused and the review minutes are recorded as wasted.
func TestEarlyReviewApprovalStillFailsOnTestFailure(t *testing.T) {
	ctx := context.Background()
	s := openEarly(t, ctx, true)
	w, test := earlyFixture(t, ctx, s)
	ra, err := s.ClaimEarlyReview(ctx, time.Hour, "")
	if err != nil {
		t.Fatal(err)
	}
	if err = s.FinishEarlyReview(ctx, ra, Result{Outcome: "passed", Base: "main1", Head: "head1", Candidate: "cand1"}); err != nil {
		t.Fatal(err)
	}
	if err = s.Finish(ctx, test, Result{Outcome: "failed", Base: "main1", Candidate: "cand1", Detail: "check b failed"}); err != nil {
		t.Fatal(err)
	}
	stored, err := s.Preview(ctx, w.ID)
	if err != nil {
		t.Fatal(err)
	}
	if stored.Stage != "rework" || stored.Failures != 1 {
		t.Fatalf("test failure after approval: %+v", stored)
	}
	if stored.EarlyWastedSeconds <= 0 || stored.EarlyReview != "" {
		t.Fatalf("wasted review minutes not recorded: %+v", stored)
	}
}

// A reviewer fault records no verdict; another attempt can start, and the
// attempt bound falls back to today's order.
func TestEarlyReviewRetryAndBound(t *testing.T) {
	ctx := context.Background()
	s := openEarly(t, ctx, true)
	w, test := earlyFixture(t, ctx, s)
	for i := 0; i < earlyReviewAttempts; i++ {
		ra, err := s.ClaimEarlyReview(ctx, time.Hour, "")
		if err != nil {
			t.Fatal(err)
		}
		if err = s.FinishEarlyReview(ctx, ra, Result{Outcome: "retry", Base: "main1", Head: "head1", Candidate: "cand1", Detail: "reviewer launcher fault"}); err != nil {
			t.Fatal(err)
		}
		stored, err := s.Preview(ctx, w.ID)
		if err != nil {
			t.Fatal(err)
		}
		if stored.Stage != "verifying" || stored.Failures != 0 {
			t.Fatalf("fault changed the work: %+v", stored)
		}
	}
	// The bound keeps today's order: no more early claims for this
	// candidate, and the item finishes verifying into the ordinary review.
	if _, err := s.ClaimEarlyReview(ctx, time.Hour, ""); !errors.Is(err, ErrBusy) {
		t.Fatalf("claim past the attempt bound: %v", err)
	}
	stored, err := s.Preview(ctx, w.ID)
	if err != nil {
		t.Fatal(err)
	}
	if stored.EarlyReview != earlySkipped {
		t.Fatalf("bound not recorded: %+v", stored)
	}
	// Today's order still applies: the test keeps its lease, and a claimed
	// verifying run can only be replaced after that lease expires.
	if held, err := s.Holds(ctx, test); err != nil || !held {
		t.Fatalf("today's order lease: %v %v", held, err)
	}
	// The review seconds spent on the faulted attempts survive the skip: a
	// later test failure of the same candidate reports them as waste.
	if stored.EarlySeconds <= 0 {
		t.Fatalf("skip dropped the spent review seconds: %+v", stored)
	}
	spent := stored.EarlySeconds
	if err = s.Finish(ctx, test, Result{Outcome: "failed", Base: "main1", Candidate: "cand1", Detail: "check c failed"}); err != nil {
		t.Fatal(err)
	}
	if stored, err = s.Preview(ctx, w.ID); err != nil {
		t.Fatal(err)
	}
	if stored.EarlyWastedSeconds < spent {
		t.Fatalf("skipped candidate's review seconds lost on test failure: spent %v, wasted %v", spent, stored.EarlyWastedSeconds)
	}
}

// An expired or superseded early review lease rejects the verdict; a fresh
// reviewer attempt can still start.
func TestEarlyReviewStaleVerdicts(t *testing.T) {
	ctx := context.Background()
	s := openEarly(t, ctx, true)
	_, _ = earlyFixture(t, ctx, s)
	ra, err := s.ClaimEarlyReview(ctx, time.Hour, "")
	if err != nil {
		t.Fatal(err)
	}
	// Epoch change during the review: the verdict is stale.
	if _, err := s.db.Exec(ctx, "UPDATE mw3_work SET body=jsonb_set(body,'{epoch}','999') WHERE id=$1", ra.ID); err != nil {
		t.Fatal(err)
	}
	if err := s.FinishEarlyReview(ctx, ra, Result{Outcome: "failed", Base: "main1", Head: "head1", Candidate: "cand1", Detail: "x"}); !errors.Is(err, ErrStale) {
		t.Fatalf("epoch change during review: %v", err)
	}
	if _, err := s.db.Exec(ctx, "UPDATE mw3_work SET body=jsonb_set(body,'{epoch}',$1) WHERE id=$2", ra.Epoch, ra.ID); err != nil {
		t.Fatal(err)
	}
	// A wrong candidate is never accepted.
	if err := s.FinishEarlyReview(ctx, ra, Result{Outcome: "failed", Base: "main1", Head: "head1", Candidate: "other", Detail: "x"}); !errors.Is(err, ErrStale) {
		t.Fatalf("wrong candidate accepted: %v", err)
	}
	// Let the lease expire, then a fresh attempt claims it.
	if _, err := s.db.Exec(ctx, `UPDATE mw3_work SET body=jsonb_set(body,'{early_expires}',to_jsonb(clock_timestamp()-interval '1s')) WHERE id=$1`, ra.ID); err != nil {
		t.Fatal(err)
	}
	ra2, err := s.ClaimEarlyReview(ctx, time.Hour, "")
	if err != nil {
		t.Fatal(err)
	}
	if ra2.Epoch != ra.Epoch || ra2.Candidate != "cand1" {
		t.Fatalf("unexpected replacement claim %+v", ra2.Work)
	}
}

// A re-prepared candidate never reuses an approval: the new candidate is
// reviewed again, and today's order applies to the stale approval's item.
func TestEarlyReviewNewBaseDiscardsApproval(t *testing.T) {
	ctx := context.Background()
	s := openEarly(t, ctx, true)
	w, test := earlyFixture(t, ctx, s)
	ra, err := s.ClaimEarlyReview(ctx, time.Hour, "")
	if err != nil {
		t.Fatal(err)
	}
	if err = s.FinishEarlyReview(ctx, ra, Result{Outcome: "passed", Base: "main1", Head: "head1", Candidate: "cand1"}); err != nil {
		t.Fatal(err)
	}
	// Main moved: the run is superseded, the item re-verifies on the new
	// base (a fresh epoch, like the base-moved path), and the candidate is
	// re-prepared. The approval for the old candidate is never reused.
	if _, err := s.db.Exec(ctx, "UPDATE mw3_work SET expires=clock_timestamp() WHERE id=$1", w.ID); err != nil {
		t.Fatal(err)
	}
	test, err = s.Claim(ctx, w.ID, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	if err = s.PrepareCandidates(ctx, []Assignment{test}, "main2", "cand2"); err != nil {
		t.Fatal(err)
	}
	stored, err := s.Preview(ctx, w.ID)
	if err != nil {
		t.Fatal(err)
	}
	if stored.EarlyReview != "" || stored.EarlyCandidate != "" {
		t.Fatalf("approval reused across candidates: %+v", stored)
	}
	test.Base, test.Candidate = "main2", "cand2"
	if err = s.Finish(ctx, test, Result{Outcome: "passed", Base: "main2", Candidate: "cand2"}); err != nil {
		t.Fatal(err)
	}
	stored, err = s.Preview(ctx, w.ID)
	if err != nil {
		t.Fatal(err)
	}
	if stored.Stage != "review" {
		t.Fatalf("stale approval changed the order: %+v", stored)
	}
}

// A reviewer that asks for the test evidence keeps today's order for that
// candidate: the item advances into the ordinary review with the report.
func TestEarlyReviewAsksForTestEvidence(t *testing.T) {
	ctx := context.Background()
	s := openEarly(t, ctx, true)
	w, test := earlyFixture(t, ctx, s)
	ra, err := s.ClaimEarlyReview(ctx, time.Hour, "")
	if err != nil {
		t.Fatal(err)
	}
	if err = s.FinishEarlyReview(ctx, ra, Result{Outcome: "passed", WantsTestEvidence: true, Base: "main1", Head: "head1", Candidate: "cand1"}); err != nil {
		t.Fatal(err)
	}
	stored, err := s.Preview(ctx, w.ID)
	if err != nil {
		t.Fatal(err)
	}
	if stored.EarlyReview != earlyDeferred {
		t.Fatalf("evidence request not recorded: %+v", stored)
	}
	if err = s.Finish(ctx, test, Result{Outcome: "passed", Base: "main1", Candidate: "cand1"}); err != nil {
		t.Fatal(err)
	}
	stored, err = s.Preview(ctx, w.ID)
	if err != nil {
		t.Fatal(err)
	}
	if stored.Stage != "review" {
		t.Fatalf("evidence request did not keep today's order: %+v", stored)
	}
}

// Without the option, nothing changes: no early claim, and a passed test
// leads to the ordinary review stage.
func TestEarlyReviewOffKeepsTodayOrder(t *testing.T) {
	ctx := context.Background()
	s := openEarly(t, ctx, false)
	w, test := earlyFixture(t, ctx, s)
	if _, err := s.ClaimEarlyReview(ctx, time.Hour, ""); !errors.Is(err, ErrBusy) {
		t.Fatalf("early claim with the option off: %v", err)
	}
	if err := s.Finish(ctx, test, Result{Outcome: "passed", Base: "main1", Candidate: "cand1"}); err != nil {
		t.Fatal(err)
	}
	stored, err := s.Preview(ctx, w.ID)
	if err != nil {
		t.Fatal(err)
	}
	if stored.Stage != "review" || stored.EarlyReview != "" {
		t.Fatalf("option off changed the order: %+v", stored)
	}
}

// A closed early review verdict (rejected, consumed or skipped) never
// blocks the Builder's next candidate: the next prepared candidate resets
// the early state and a new early review can start.
func TestEarlyReviewClosedVerdictClearsForNextCandidate(t *testing.T) {
	ctx := context.Background()
	s := openEarly(t, ctx, true)
	w, _ := earlyFixture(t, ctx, s)
	ra, err := s.ClaimEarlyReview(ctx, time.Hour, "")
	if err != nil {
		t.Fatal(err)
	}
	if err = s.FinishEarlyReview(ctx, ra, Result{Outcome: "failed", Base: "main1", Head: "head1", Candidate: "cand1", Detail: "the handler leaks the account"}); err != nil {
		t.Fatal(err)
	}
	stored, err := s.Preview(ctx, w.ID)
	if err != nil {
		t.Fatal(err)
	}
	if stored.Owner != "" {
		t.Fatalf("rejection left the row owned: %+v", stored)
	}
	// The Builder fixes the finding and passes: a normal claim, never a
	// charged recovery of a still-owned row.
	a, err := s.Claim(ctx, w.ID, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	if a.Recoveries != 0 {
		t.Fatalf("rejection charged a phantom recovery: %+v", a)
	}
	if err = s.Finish(ctx, a, Result{Outcome: "passed", Base: "main1", Head: "head2"}); err != nil {
		t.Fatal(err)
	}
	va, err := s.Claim(ctx, w.ID, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	if err = s.PrepareCandidates(ctx, []Assignment{va}, "main1", "cand2"); err != nil {
		t.Fatal(err)
	}
	ra2, err := s.ClaimEarlyReview(ctx, time.Hour, "")
	if err != nil {
		t.Fatalf("closed verdict blocked the next candidate: %v", err)
	}
	if ra2.Candidate != "cand2" {
		t.Fatalf("unexpected early candidate %+v", ra2.Work)
	}
	// Same after a consumed approval followed by a validation failure.
	if err = s.FinishEarlyReview(ctx, ra2, Result{Outcome: "passed", Base: "main1", Head: "head2", Candidate: "cand2"}); err != nil {
		t.Fatal(err)
	}
	va.Base, va.Candidate = "main1", "cand2"
	if err = s.Finish(ctx, va, Result{Outcome: "passed", Base: "main1", Candidate: "cand2"}); err != nil {
		t.Fatal(err)
	}
	stored, err = s.Preview(ctx, w.ID)
	if err != nil {
		t.Fatal(err)
	}
	if stored.Stage != "validation" {
		t.Fatalf("consumed approval skipped validation: %+v", stored)
	}
	val, err := s.Claim(ctx, w.ID, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	if err = s.Finish(ctx, val, Result{Outcome: "failed", Base: "main1", Candidate: "cand2", Detail: "validation broke"}); err != nil {
		t.Fatal(err)
	}
	a, err = s.Claim(ctx, w.ID, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	if a.Recoveries != 0 {
		t.Fatalf("consumed approval left a phantom recovery: %+v", a)
	}
	if err = s.Finish(ctx, a, Result{Outcome: "passed", Base: "main1", Head: "head3"}); err != nil {
		t.Fatal(err)
	}
	va3, err := s.Claim(ctx, w.ID, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	if err = s.PrepareCandidates(ctx, []Assignment{va3}, "main1", "cand3"); err != nil {
		t.Fatal(err)
	}
	if _, err = s.ClaimEarlyReview(ctx, time.Hour, ""); err != nil {
		t.Fatalf("consumed verdict blocked the next candidate: %v", err)
	}
}

// A follower bound to the rejected candidate is requeued once on the new
// base, like an ordinary review stage failure; it never keeps testing a
// commit that will never land.
func TestEarlyReviewRejectionRequeuesFollower(t *testing.T) {
	ctx := context.Background()
	s := openEarly(t, ctx, true)
	w, _ := earlyFixture(t, ctx, s)
	// A follower already bound to the leader's candidate, like the ordered
	// queue builds behind an in-flight predecessor.
	fw, err := s.Create(ctx, "follower", "the follower works", 1, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(ctx, `UPDATE mw3_work SET body=jsonb_set(jsonb_set(jsonb_set(jsonb_set(body,'{stage}','"verifying"'),'{queue_base}','"cand1"'),'{queue_after}',$2),'{candidate}','"candB"') WHERE id=$1`, fw.ID, w.ID); err != nil {
		t.Fatal(err)
	}
	ra, err := s.ClaimEarlyReview(ctx, time.Hour, "")
	if err != nil {
		t.Fatal(err)
	}
	if err = s.FinishEarlyReview(ctx, ra, Result{Outcome: "failed", Base: "main1", Head: "head1", Candidate: "cand1", Detail: "the export path skips the check"}); err != nil {
		t.Fatal(err)
	}
	follow, err := s.Preview(ctx, fw.ID)
	if err != nil {
		t.Fatal(err)
	}
	if follow.Stage != "queued" || follow.Candidate != "" || follow.QueueBase != "" || !strings.Contains(follow.Reason, "early review") {
		t.Fatalf("follower kept the discarded candidate: %+v", follow)
	}
}

// Every early review verdict bumps the dashboard stamp, so shared views
// never serve the old stage past a visible change.
func TestEarlyReviewVerdictBumpsStamp(t *testing.T) {
	ctx := context.Background()
	s := openEarly(t, ctx, true)
	_, _ = earlyFixture(t, ctx, s)
	stamp := func() string {
		t.Helper()
		var stamp string
		if err := s.db.QueryRow(ctx, "SELECT coalesce((SELECT stamp FROM mw3_changes WHERE project=$1),'initial')", s.project).Scan(&stamp); err != nil {
			t.Fatal(err)
		}
		return stamp
	}
	before := stamp()
	ra, err := s.ClaimEarlyReview(ctx, time.Hour, "")
	if err != nil {
		t.Fatal(err)
	}
	if err = s.FinishEarlyReview(ctx, ra, Result{Outcome: "passed", WantsTestEvidence: true, Base: "main1", Head: "head1", Candidate: "cand1"}); err != nil {
		t.Fatal(err)
	}
	if after := stamp(); after == before {
		t.Fatal("deferred verdict did not bump the dashboard stamp")
	}
	// The shared dashboard never carries the live early review token.
	state, _, err := s.Dashboard(ctx, false, "")
	if err != nil {
		t.Fatal(err)
	}
	for _, w := range state.Work {
		if w.EarlyLease != "" {
			t.Fatalf("shared view leaked the early lease: %+v", w)
		}
	}
}

// A consumed early approval leaves the same trusted evidence an ordinary
// review pass leaves, so manual recovery derives "reviewed" from the same
// predicate retire uses: the early-approved verdict event, actor Code
// Reviewer, keyed by the exact candidate.
func TestEarlyReviewConsumedRecordsReviewerPassedEvent(t *testing.T) {
	ctx := context.Background()
	s := openEarly(t, ctx, true)
	w, test := earlyFixture(t, ctx, s)
	ra, err := s.ClaimEarlyReview(ctx, time.Hour, "")
	if err != nil {
		t.Fatal(err)
	}
	if err = s.FinishEarlyReview(ctx, ra, Result{Outcome: "passed", Base: "main1", Head: "head1", Candidate: "cand1"}); err != nil {
		t.Fatal(err)
	}
	if err = s.Finish(ctx, test, Result{Outcome: "passed", Base: "main1", Candidate: "cand1"}); err != nil {
		t.Fatal(err)
	}
	// The same derivation retire.go uses for reviewed evidence now counts
	// the consumed approval: actor Code Reviewer, passed or an early
	// approval of exactly this candidate, after the latest failure.
	var n int
	if err = s.db.QueryRow(ctx, `SELECT count(*) FROM mw3_events
 WHERE work_id=$1 AND actor='Code Reviewer' AND (action='passed'
      OR (action='early-approved' AND result->>'Candidate'=$2))`, w.ID, "cand1").Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 1 {
		t.Fatalf("consumed approval does not count as reviewed evidence: %d events", n)
	}
	// A consumed approval for another candidate never counts.
	if err = s.db.QueryRow(ctx, `SELECT count(*) FROM mw3_events
 WHERE work_id=$1 AND actor='Code Reviewer' AND (action='passed'
      OR (action='early-approved' AND result->>'Candidate'=$2))`, w.ID, "other").Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 0 {
		t.Fatalf("approval evidence leaked across candidates: %d events", n)
	}
}

// An early rejection never leaves a reviewer passed event behind: only a
// consumed approval counts as reviewed evidence.
func TestEarlyReviewRejectionNoPassedEvent(t *testing.T) {
	ctx := context.Background()
	s := openEarly(t, ctx, true)
	w, _ := earlyFixture(t, ctx, s)
	ra, err := s.ClaimEarlyReview(ctx, time.Hour, "")
	if err != nil {
		t.Fatal(err)
	}
	if err = s.FinishEarlyReview(ctx, ra, Result{Outcome: "failed", Base: "main1", Head: "head1", Candidate: "cand1", Detail: "the handler leaks the account"}); err != nil {
		t.Fatal(err)
	}
	var n int
	if err = s.db.QueryRow(ctx, `SELECT count(*) FROM mw3_events
 WHERE work_id=$1 AND actor='Code Reviewer' AND action='passed'`, w.ID).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 0 {
		t.Fatalf("a rejection recorded %d reviewer passed events", n)
	}
}

// Verdict and fault events carry the principal of the reviewer lease that
// produced them, even though the branches clear the lease before recording:
// review evidence stays bound to the reviewer assignment.
func TestEarlyReviewVerdictsCarryLeasePrincipal(t *testing.T) {
	ctx := context.Background()
	s := openEarly(t, ctx, true)
	w, _ := earlyFixture(t, ctx, s)
	cases := []struct {
		action  string
		outcome string
		evid    bool
	}{
		{"early-approved", "passed", false},
		{"early-review-2-fault", "retry", false},
		{"early-deferred", "passed", true},
		{"failed", "failed", false},
	}
	for i, c := range cases {
		if i > 0 {
			// Reopen the same candidate for the next verdict: the claim
			// counter never refunds, so every claim and fault event action
			// stays unique per epoch.
			// Reopen the candidate: clear the verdict and the attempt
			// bound (claims stay, so event actions remain unique).
			if _, err := s.db.Exec(ctx, "UPDATE mw3_work SET body=jsonb_set(body #- '{early_review}','{early_attempts}','0') WHERE id=$1", w.ID); err != nil {
				t.Fatal(err)
			}
		}
		ra, err := s.ClaimEarlyReview(ctx, time.Hour, "")
		if err != nil {
			t.Fatal(err)
		}
		if ra.Work.EarlyClaims != i+1 {
			t.Fatalf("claims: %+v", ra.Work)
		}
		lease := ra.Work.EarlyLease
		r := Result{Outcome: c.outcome, Base: "main1", Head: "head1", Candidate: "cand1", WantsTestEvidence: c.evid}
		if c.outcome == "failed" {
			r.Detail = "the handler leaks the account"
		} else {
			r.Detail = fmt.Sprintf("verdict %d", i)
		}
		if err = s.FinishEarlyReview(ctx, ra, r); err != nil {
			t.Fatal(err)
		}
		var principal string
		if err = s.db.QueryRow(ctx, `SELECT coalesce(principal,'') FROM mw3_events
   WHERE work_id=$1 AND action=$2 ORDER BY id DESC LIMIT 1`, w.ID, c.action).Scan(&principal); err != nil {
			t.Fatal(c.action, err)
		}
		if principal == "" {
			t.Fatalf("%s event lost its principal", c.action)
		}
		if principal != lease {
			t.Fatalf("%s event principal %q is not the reviewer lease %q", c.action, principal, lease)
		}
	}
}

// An inconclusive dispatch (reviewer pool busy) consumes no attempt: the
// claim is released, the next dispatch is deferred by the backoff, and an
// eligible reviewer afterwards still reviews the same candidate.
func TestEarlyReviewReleaseDoesNotConsumeAttempt(t *testing.T) {
	ctx := context.Background()
	s := openEarly(t, ctx, true)
	w, _ := earlyFixture(t, ctx, s)
	s.SetEarlyReviewBackoff(20 * time.Millisecond)
	for i := 0; i < 3; i++ {
		ra, err := s.ClaimEarlyReview(ctx, time.Hour, "")
		if err != nil {
			t.Fatal(err)
		}
		if err = s.ReleaseEarlyReview(ctx, ra, "no reviewer account is currently eligible"); err != nil {
			t.Fatal(err)
		}
		stored, err := s.Preview(ctx, w.ID)
		if err != nil {
			t.Fatal(err)
		}
		if stored.EarlyAttempts != 0 || stored.EarlyLease != "" {
			t.Fatalf("a wait consumed the claim: %+v", stored)
		}
		time.Sleep(30 * time.Millisecond)
	}
	// Still dispatchable after three waits: the bound never degraded the
	// candidate to today's order.
	ra, err := s.ClaimEarlyReview(ctx, time.Hour, "")
	if err != nil {
		t.Fatalf("waits blocked the candidate: %v", err)
	}
	if ra.Candidate != "cand1" {
		t.Fatalf("unexpected candidate %+v", ra.Work)
	}
	if ra.Work.EarlyAttempts != 1 {
		t.Fatalf("attempts miscounted: %+v", ra.Work)
	}
}

// Wait events stay unique per epoch even when the wait reason changes
// within one epoch: a reserve wait followed by a role-lookup failure must
// release cleanly (events are unique per work, epoch and action) and leave
// one wait event per distinct reason, each with its own action key.
func TestEarlyReviewWaitReasonsStayUniquePerEpoch(t *testing.T) {
	ctx := context.Background()
	s := openEarly(t, ctx, true)
	w, _ := earlyFixture(t, ctx, s)
	s.SetEarlyReviewBackoff(20 * time.Millisecond)
	reasons := []string{
		"no reviewer account is currently eligible",
		"reviewer role lookup failed",
	}
	for i, reason := range reasons {
		ra, err := s.ClaimEarlyReview(ctx, time.Hour, "")
		if err != nil {
			t.Fatalf("claim %d: %v", i, err)
		}
		if err = s.ReleaseEarlyReview(ctx, ra, reason); err != nil {
			t.Fatalf("wait %d release failed: %v", i, err)
		}
		time.Sleep(30 * time.Millisecond)
	}
	rows, err := s.db.Query(ctx, `SELECT action,detail FROM mw3_events
   WHERE work_id=$1 AND epoch=$2 AND action LIKE 'early-review-wait-%' ORDER BY id`, w.ID, w.Epoch)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	actions := map[string]string{}
	var got []string
	for rows.Next() {
		var action, detail string
		if err = rows.Scan(&action, &detail); err != nil {
			t.Fatal(err)
		}
		if other, dup := actions[action]; dup {
			t.Fatalf("duplicate wait event action %q (%q and %q)", action, other, detail)
		}
		actions[action] = detail
		got = append(got, detail)
	}
	if err = rows.Err(); err != nil {
		t.Fatal(err)
	}
	for _, reason := range reasons {
		if !slices.Contains(got, reason) {
			t.Fatalf("wait reason %q not recorded: %q", reason, got)
		}
	}
	// Both releases stayed inconclusive: the candidate is still dispatchable.
	if _, err = s.ClaimEarlyReview(ctx, time.Hour, ""); err != nil {
		t.Fatalf("changed wait reasons blocked the candidate: %v", err)
	}
}

// Re-preparing a candidate within one verifying epoch keeps the claim
// counter, so the next early claim records a fresh unique event key instead
// of repeating early-review-1 in the same epoch.
func TestEarlyReviewReprepareKeepsClaimKeysUnique(t *testing.T) {
	ctx := context.Background()
	s := openEarly(t, ctx, true)
	w, test := earlyFixture(t, ctx, s)
	ra, err := s.ClaimEarlyReview(ctx, time.Hour, "")
	if err != nil {
		t.Fatal(err)
	}
	if ra.Work.EarlyClaims != 1 {
		t.Fatalf("claims: %+v", ra.Work)
	}
	// An inconclusive fault keeps the early state bound to cand1.
	if err = s.FinishEarlyReview(ctx, ra, Result{Outcome: "retry", Base: "main1", Head: "head1", Candidate: "cand1", Detail: "transient reviewer fault"}); err != nil {
		t.Fatal(err)
	}
	// The candidate is re-prepared as a different commit, in the same
	// verifying epoch (the test lease never expired).
	if err = s.PrepareCandidates(ctx, []Assignment{test}, "main1", "cand2"); err != nil {
		t.Fatal(err)
	}
	stored, err := s.Preview(ctx, w.ID)
	if err != nil {
		t.Fatal(err)
	}
	if stored.EarlyCandidate != "" || stored.EarlyClaims != 1 {
		t.Fatalf("re-prepare kept stale early state or reset the claim counter: %+v", stored)
	}
	// The next claim must record early-review-2, never a second
	// early-review-1 (events are unique per work, epoch and action).
	ra2, err := s.ClaimEarlyReview(ctx, time.Hour, "")
	if err != nil {
		t.Fatalf("claim after re-prepare: %v", err)
	}
	if ra2.Work.EarlyClaims != 2 || ra2.Candidate != "cand2" {
		t.Fatalf("unexpected claim %+v", ra2.Work)
	}
}

// An early claim carries the same reviewer context as an ordinary review
// claim: the latest Code Reviewer rejection (MW_PREVIOUS_REVIEW) and the
// late findings the reviewer has not confirmed (MW_LATE_FINDINGS). A
// consumed approval would otherwise advance the item past a review that
// never saw them.
func TestEarlyReviewClaimCarriesReviewContext(t *testing.T) {
	ctx := context.Background()
	s := openEarly(t, ctx, true)
	w, _ := earlyFixture(t, ctx, s)
	// A prior review rejection and a handed-off late finding for this item.
	if _, err := s.db.Exec(ctx, `INSERT INTO mw3_events(work_id,at,actor,action,stage,detail,epoch,principal,result)
 VALUES ($1,clock_timestamp(),'Code Reviewer','failed','review','the export path skipped the ownership check',$2,'','{}'::jsonb)`, w.ID, w.Epoch); err != nil {
		t.Fatal(err)
	}
	if _, err := s.AddFinding(ctx, w.ID, "c1def1c1", "operator", "the download handler never checks the caller's account"); err != nil {
		t.Fatal(err)
	}
	ra, err := s.ClaimEarlyReview(ctx, time.Hour, "")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(ra.PreviousReview, "ownership check") {
		t.Fatalf("early claim lost the previous review: %q", ra.PreviousReview)
	}
	if len(ra.LateFindings) != 1 || !strings.Contains(ra.LateFindings[0].Body, "caller's account") {
		t.Fatalf("early claim lost the late findings: %+v", ra.LateFindings)
	}
	if ra.Owner != "Code Reviewer" {
		t.Fatalf("early claim role: %q", ra.Owner)
	}
}

// An early verdict records what the request did with the late findings it
// was offered: a confirmed acknowledgement of the exact receipt marks the
// finding delivered for the Code Reviewer role, like Finish does for any
// launched outcome.
func TestEarlyReviewVerdictRecordsFindingsDelivery(t *testing.T) {
	ctx := context.Background()
	s := openEarly(t, ctx, true)
	w, _ := earlyFixture(t, ctx, s)
	f, err := s.AddFinding(ctx, w.ID, "c1def1c1", "operator", "the parser drops the second record")
	if err != nil {
		t.Fatal(err)
	}
	ra, err := s.ClaimEarlyReview(ctx, time.Hour, "")
	if err != nil {
		t.Fatal(err)
	}
	_, d := ra.LateFindingsBundle()
	if len(d.IDs) != 1 || d.IDs[0] != f.ID {
		t.Fatalf("unexpected delivery %+v", d)
	}
	d.Confirmed, d.Delivered = true, d.IDs
	d.Ack = map[int64]string{f.ID: "checked against the parser"}
	if err = s.FinishEarlyReview(ctx, ra, Result{Outcome: "passed", Base: "main1", Head: "head1", Candidate: "cand1", Findings: &d}); err != nil {
		t.Fatal(err)
	}
	var confirmed bool
	var ack *time.Time
	if err = s.db.QueryRow(ctx, `SELECT confirmed, acknowledged FROM mw3_finding_deliveries
   WHERE finding_id=$1 AND role='Code Reviewer'`, f.ID).Scan(&confirmed, &ack); err != nil {
		t.Fatal(err)
	}
	if !confirmed || ack == nil {
		t.Fatalf("early verdict lost the findings delivery: confirmed=%v ack=%v", confirmed, ack)
	}
	// A forged receipt records nothing: a second fixture carries a pending
	// early verdict, so the forged case runs in its own store.
	s2 := openEarly(t, ctx, true)
	w2, test2 := earlyFixture(t, ctx, s2)
	f2, err := s2.AddFinding(ctx, w2.ID, "c1def1c1", "operator", "the export path skips the check")
	if err != nil {
		t.Fatal(err)
	}
	forged := FindingsDelivery{Role: "Code Reviewer", Receipt: "deadbeef", IDs: []int64{f2.ID},
		Confirmed: true, Delivered: []int64{f2.ID}}
	ra2, err := s2.ClaimEarlyReview(ctx, time.Hour, "")
	if err != nil {
		t.Fatal(err)
	}
	if err = s2.FinishEarlyReview(ctx, ra2, Result{Outcome: "passed", WantsTestEvidence: true, Base: "main1", Head: "head1", Candidate: "cand1", Findings: &forged}); err != nil {
		t.Fatal(err)
	}
	var n int
	if err = s2.db.QueryRow(ctx, `SELECT count(*) FROM mw3_finding_deliveries WHERE finding_id=$1`, f2.ID).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 0 {
		t.Fatalf("a forged receipt recorded %d deliveries", n)
	}
	// The item keeps today's order; release the test cleanly.
	if err = s2.Finish(ctx, test2, Result{Outcome: "passed", Base: "main1", Candidate: "cand1"}); err != nil {
		t.Fatal(err)
	}
}

// A consumed early approval lifts the review gate hold a prior review
// rejection left on the item, exactly as an ordinary review pass does, so
// queued followers are not held only while the option is on.
func TestEarlyReviewConsumedApprovalLiftsReviewHold(t *testing.T) {
	ctx := context.Background()
	s := openEarly(t, ctx, true)
	w, test := earlyFixture(t, ctx, s)
	// A prior review rejection left the review gate hold on the item.
	if _, err := s.db.Exec(ctx, "UPDATE mw3_work SET body=jsonb_set(body,'{failed_gate}','\"review\"') WHERE id=$1", w.ID); err != nil {
		t.Fatal(err)
	}
	ra, err := s.ClaimEarlyReview(ctx, time.Hour, "")
	if err != nil {
		t.Fatal(err)
	}
	if err = s.FinishEarlyReview(ctx, ra, Result{Outcome: "passed", Base: "main1", Head: "head1", Candidate: "cand1"}); err != nil {
		t.Fatal(err)
	}
	if err = s.Finish(ctx, test, Result{Outcome: "passed", Base: "main1", Candidate: "cand1"}); err != nil {
		t.Fatal(err)
	}
	stored, err := s.Preview(ctx, w.ID)
	if err != nil {
		t.Fatal(err)
	}
	if stored.Stage != "validation" || stored.FailedGate != "" {
		t.Fatalf("the consumed approval kept the review gate hold: %+v", stored)
	}
}

// early_saved_seconds records the remaining Test Runner runtime the
// rejection avoided, estimated from the item's recorded last test
// duration (LastTestSeconds, produced by the real Finish of a previous
// verifying attempt) minus the elapsed seconds — never the unexpired
// command timeout lease and never the elapsed time alone.
func TestEarlyReviewSavedSecondsIsRemainingTestTime(t *testing.T) {
	ctx := context.Background()
	s := openEarly(t, ctx, true)
	w, test := earlyFixture(t, ctx, s)
	// A real completed verifying attempt records its observed runtime:
	// Finish stamps LastTestSeconds when the Test Runner passes or fails.
	time.Sleep(500 * time.Millisecond)
	if err := s.Finish(ctx, test, Result{Outcome: "failed", Base: "main1", Candidate: "cand1", Head: "head1", Detail: "check a failed"}); err != nil {
		t.Fatal(err)
	}
	stored, err := s.Preview(ctx, w.ID)
	if err != nil {
		t.Fatal(err)
	}
	if stored.LastTestSeconds < 0.4 || stored.LastTestSeconds > 2 {
		t.Fatalf("recorded test duration %v, want ~0.5s", stored.LastTestSeconds)
	}
	// The item re-verifies on a fresh head and candidate: the ordinary
	// building and verifying claims of the real path.
	a, err := s.Claim(ctx, w.ID, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	if err = s.Finish(ctx, a, Result{Outcome: "passed", Base: "main1", Head: "head2"}); err != nil {
		t.Fatal(err)
	}
	va, err := s.Claim(ctx, w.ID, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	if err = s.PrepareCandidates(ctx, []Assignment{va}, "main1", "cand2"); err != nil {
		t.Fatal(err)
	}
	ra, err := s.ClaimEarlyReview(ctx, time.Hour, "")
	if err != nil {
		t.Fatal(err)
	}
	if ra.Candidate != "cand2" {
		t.Fatalf("unexpected candidate %+v", ra.Work)
	}
	// A rejection ~150ms into the fresh run avoids the rest of the previous
	// ~500ms runtime, about 350ms. The verifying lease is one hour, so a
	// lease-derived value would be ~3600s and an elapsed-derived value ~0.15s.
	time.Sleep(150 * time.Millisecond)
	if err = s.FinishEarlyReview(ctx, ra, Result{Outcome: "failed", Base: "main1", Head: "head2", Candidate: "cand2", Detail: "the handler leaks the account"}); err != nil {
		t.Fatal(err)
	}
	stored, err = s.Preview(ctx, w.ID)
	if err != nil {
		t.Fatal(err)
	}
	if stored.EarlySavedSeconds < 0.2 || stored.EarlySavedSeconds > stored.LastTestSeconds {
		t.Fatalf("saved %v seconds, want the remaining ~0.35s of the recorded ~0.5s test runtime, not the lease remainder (~3600s) or the elapsed ~0.15s", stored.EarlySavedSeconds)
	}
	if err = s.Finish(ctx, va, Result{Outcome: "passed", Base: "main1", Candidate: "cand2"}); !errors.Is(err, ErrStale) {
		t.Fatalf("stale test verdict after rejection: %v", err)
	}
}

// The early claim records the reserved reviewer alias and the agent record
// on its assigned event, and an early review retry updates the launch memory
// and classification like a review stage retry.
func TestEarlyReviewClaimAuditAndLaunchMemory(t *testing.T) {
	ctx := context.Background()
	s := openEarly(t, ctx, true)
	w, test := earlyFixture(t, ctx, s)
	ra, err := s.ClaimEarlyReview(ctx, time.Hour, "")
	if err != nil {
		t.Fatal(err)
	}
	if err = s.RecordEarlyReviewAccount(ctx, ra, "rev-alias", "codex-harness", "gpt-model"); err != nil {
		t.Fatal(err)
	}
	var detail string
	var agent AgentRecord
	if err = s.db.QueryRow(ctx, `SELECT detail, agent FROM mw3_events
   WHERE work_id=$1 AND epoch=$2 AND action='early-review-1'`, w.ID, ra.Epoch).Scan(&detail, &agent); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(detail, "Reserved alias rev-alias") {
		t.Fatalf("claim event lost the reserved alias: %q", detail)
	}
	if agent.Harness != "codex-harness" || agent.Model != "gpt-model" {
		t.Fatalf("claim event lost the agent record: %+v", agent)
	}
	// A validated launch-classified retry records the alias in the launch
	// memory with the fixed note, like a review stage retry. The runner sets
	// the reserved alias on the assignment before the verdict, like
	// p.reserve does in RunEarlyReview.
	ra.Account = "rev-alias"
	if err = s.FinishEarlyReview(ctx, ra, Result{Outcome: "retry", Base: "main1", Head: "head1", Candidate: "cand1",
		Launch: "availability", LaunchNote: AlternateNote, Detail: "reviewer launcher fault"}); err != nil {
		t.Fatal(err)
	}
	stored, err := s.Preview(ctx, w.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(stored.Launches) != 1 || stored.Launches[0] != "rev-alias" || stored.LaunchNote != AlternateNote {
		t.Fatalf("early retry lost the launch bookkeeping: %+v", stored)
	}
	// A retry without a valid launch code records neither code nor note, and
	// a passing verdict clears the memory.
	ra2, err := s.ClaimEarlyReview(ctx, time.Hour, "")
	if err != nil {
		t.Fatal(err)
	}
	if err = s.FinishEarlyReview(ctx, ra2, Result{Outcome: "retry", Base: "main1", Head: "head1", Candidate: "cand1",
		Launch: "HTTP 429", LaunchNote: "made up", Detail: "another fault"}); err != nil {
		t.Fatal(err)
	}
	stored, err = s.Preview(ctx, w.ID)
	if err != nil {
		t.Fatal(err)
	}
	if stored.LaunchNote != "" {
		t.Fatalf("an unclassified retry kept a launch note: %+v", stored)
	}
	ra3, err := s.ClaimEarlyReview(ctx, time.Hour, "")
	if err != nil {
		t.Fatal(err)
	}
	if err = s.FinishEarlyReview(ctx, ra3, Result{Outcome: "passed", WantsTestEvidence: true, Base: "main1", Head: "head1", Candidate: "cand1"}); err != nil {
		t.Fatal(err)
	}
	stored, err = s.Preview(ctx, w.ID)
	if err != nil {
		t.Fatal(err)
	}
	if stored.Launches != nil || stored.LaunchNote != "" {
		t.Fatalf("a verdict did not clear the launch memory: %+v", stored)
	}
	// Today's order completes the item after the evidence request.
	if err = s.Finish(ctx, test, Result{Outcome: "passed", Base: "main1", Candidate: "cand1"}); err != nil {
		t.Fatal(err)
	}
}

// early_saved_seconds on a candidate's first test run (no recorded last
// test duration of its own) uses the recent recorded Test Runner durations
// of the project and records the estimate's source on the rejection event;
// with no recorded duration anywhere the value is the unexpired lease
// remainder, recorded as an explicit upper bound.
func TestEarlyReviewSavedSecondsFirstAttemptUsesProjectEstimate(t *testing.T) {
	ctx := context.Background()
	s := openEarly(t, ctx, true)
	// Project history: another item completes a ~0.5s verifying attempt,
	// which Finish records as its last_test_seconds.
	prior, priorTest := earlyFixture(t, ctx, s)
	time.Sleep(500 * time.Millisecond)
	if err := s.Finish(ctx, priorTest, Result{Outcome: "failed", Base: "main1", Candidate: "cand1", Head: "head1", Detail: "check a failed"}); err != nil {
		t.Fatal(err)
	}
	stored, err := s.Preview(ctx, prior.ID)
	if err != nil {
		t.Fatal(err)
	}
	priorDur := stored.LastTestSeconds
	if priorDur < 0.4 || priorDur > 2 {
		t.Fatalf("recorded test duration %v, want ~0.5s", priorDur)
	}
	// The measured item: a fresh first verifying attempt, no recorded
	// duration of its own.
	w, err := s.Create(ctx, "first attempt", "the change works", 1, 0)
	if err != nil {
		t.Fatal(err)
	}
	a, err := s.Claim(ctx, w.ID, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	if err = s.Finish(ctx, a, Result{Outcome: "passed", Base: "main1", Head: "headB"}); err != nil {
		t.Fatal(err)
	}
	va, err := s.Claim(ctx, w.ID, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	if err = s.PrepareCandidates(ctx, []Assignment{va}, "main1", "candB"); err != nil {
		t.Fatal(err)
	}
	ra, err := s.ClaimEarlyReview(ctx, time.Hour, "")
	if err != nil {
		t.Fatal(err)
	}
	// A rejection ~150ms into the first run avoids the rest of the
	// project's recent ~0.5s runtime, about 0.35s. An elapsed-derived
	// value would be ~0.15s, a lease-derived value ~3600s.
	time.Sleep(150 * time.Millisecond)
	if err = s.FinishEarlyReview(ctx, ra, Result{Outcome: "failed", Base: "main1", Head: "headB", Candidate: "candB", Detail: "the handler leaks the account"}); err != nil {
		t.Fatal(err)
	}
	stored, err = s.Preview(ctx, w.ID)
	if err != nil {
		t.Fatal(err)
	}
	if stored.EarlySavedSeconds < 0.2 || stored.EarlySavedSeconds > priorDur {
		t.Fatalf("saved %v seconds, want the remaining ~0.35s of the project's recent ~0.5s runtime, not elapsed (~0.15s) or the lease (~3600s)", stored.EarlySavedSeconds)
	}
	var detail string
	if err = s.db.QueryRow(ctx, `SELECT detail FROM mw3_events
   WHERE work_id=$1 AND action='failed' AND actor='Code Reviewer' ORDER BY id DESC LIMIT 1`, w.ID).Scan(&detail); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(detail, "recent recorded test durations of the project") {
		t.Fatalf("rejection event lost the estimate source: %q", detail)
	}
	// A fresh store with no recorded duration anywhere: the saved value is
	// the unexpired lease remainder, an explicit upper bound, and the
	// event says so.
	s2 := openEarly(t, ctx, true)
	w2, _ := earlyFixture(t, ctx, s2)
	ra2, err := s2.ClaimEarlyReview(ctx, time.Hour, "")
	if err != nil {
		t.Fatal(err)
	}
	if err = s2.FinishEarlyReview(ctx, ra2, Result{Outcome: "failed", Base: "main1", Head: "head1", Candidate: "cand1", Detail: "the handler leaks the account"}); err != nil {
		t.Fatal(err)
	}
	stored2, err := s2.Preview(ctx, w2.ID)
	if err != nil {
		t.Fatal(err)
	}
	// One-hour lease, rejected immediately: clearly lease-scale, not the
	// elapsed milliseconds and not a runtime estimate.
	if stored2.EarlySavedSeconds < 3000 {
		t.Fatalf("no-history rejection recorded %v, want the lease upper bound (~3600s)", stored2.EarlySavedSeconds)
	}
	if err = s2.db.QueryRow(ctx, `SELECT detail FROM mw3_events
   WHERE work_id=$1 AND action='failed' AND actor='Code Reviewer' ORDER BY id DESC LIMIT 1`, w2.ID).Scan(&detail); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(detail, "explicit upper bound") {
		t.Fatalf("bounded estimate not labelled: %q", detail)
	}
}

// An operator pause stops every new assignment, the early review included:
// a paused project never claims an early reviewer, and no rejection can
// move an item or charge a failure while paused. Resuming dispatches again.
func TestEarlyReviewRefusesWhilePaused(t *testing.T) {
	ctx := context.Background()
	s := openEarly(t, ctx, true)
	w, _ := earlyFixture(t, ctx, s)
	if err := s.Pause(ctx, true); err != nil {
		t.Fatal(err)
	}
	a, err := s.ClaimEarlyReview(ctx, time.Hour, "")
	if !errors.Is(err, ErrBusy) {
		t.Fatalf("an early review was claimed while the project is paused: %v %v", a, err)
	}
	stored, err := s.Preview(ctx, w.ID)
	if err != nil {
		t.Fatal(err)
	}
	if stored.EarlyClaims != 0 || stored.EarlyLease != "" {
		t.Fatalf("the paused claim left early state behind: %+v", stored)
	}
	if err = s.Pause(ctx, false); err != nil {
		t.Fatal(err)
	}
	ra, err := s.ClaimEarlyReview(ctx, time.Hour, "")
	if err != nil {
		t.Fatalf("resumed project did not dispatch the early review: %v", err)
	}
	if ra.Candidate != "cand1" {
		t.Fatalf("unexpected candidate %+v", ra.Work)
	}
}

// A live early review lease is an active assignment: with an early reviewer
// running, PausedIdle and extendPolicy refuse the swap (and the transactional
// extend-early-review mechanism with it), exactly as for an ordinary
// assignment. Once the early verdict and the test have cleared every lease,
// the paused swap succeeds.
func TestEarlyReviewLeaseBlocksPolicySwap(t *testing.T) {
	ctx := context.Background()
	url := os.Getenv("MW_TEST_DATABASE_URL")
	if url == "" {
		t.Skip("set MW_TEST_DATABASE_URL to a disposable database")
	}
	key, next := "old-"+rand.Text(), "next-"+rand.Text()
	s, err := Open(ctx, url, key)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	s.SetEarlyReview(true)
	s.SetLanes(2)
	repo := t.TempDir()
	if err = s.Bind(ctx, repo); err != nil {
		t.Fatal(err)
	}
	w, test := earlyFixture(t, ctx, s)
	ra, err := s.ClaimEarlyReview(ctx, time.Hour, "")
	if err != nil {
		t.Fatal(err)
	}
	if err = s.Pause(ctx, true); err != nil {
		t.Fatal(err)
	}
	// The early reviewer process is still live: the policy swap must refuse.
	err = s.ExtendEarlyReview(ctx, repo, key, next, "test swap")
	if err == nil || !strings.Contains(err.Error(), "assignment is active") {
		t.Fatalf("a live early review lease did not block the swap: %v", err)
	}
	// The early reviewer asks for the test evidence (its lease clears) and
	// the Test Runner stops (its lease clears): now the swap succeeds.
	// The early reviewer asks for the test evidence: its lease clears.
	if err = s.FinishEarlyReview(ctx, ra, Result{Outcome: "passed", WantsTestEvidence: true, Base: "main1", Head: "head1", Candidate: "cand1"}); err != nil {
		t.Fatal(err)
	}
	if err = s.Finish(ctx, test, Result{Outcome: "retry", Detail: "paused"}); err != nil {
		t.Fatal(err)
	}
	if err = s.Pause(ctx, true); err != nil {
		t.Fatal(err)
	}
	if err = s.ExtendEarlyReview(ctx, repo, key, next, "test swap"); err != nil {
		t.Fatalf("swap refused after every lease cleared: %v", err)
	}
	// The same predicate PausedIdle uses for manual commands.
	if err = s.PausedIdle(ctx, repo); err != nil {
		t.Fatalf("PausedIdle refused an idle paused project: %v", err)
	}
	_ = w
}
