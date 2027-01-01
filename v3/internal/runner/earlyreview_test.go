package runner

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"mainworks.local/v3/internal/ledger"
)

// An early review rejection ends the item's test run at once and returns
// the item to its Builder with the finding, while the Test Runner is still
// executing.
func TestEarlyReviewRunnerRejectionCancelsTest(t *testing.T) {
	p, s, dir, ids := batchProject(t, "individual", "review me during the test")
	if len(ids) != 1 {
		t.Fatal("expected one item")
	}
	p.EarlyReview = true
	// A 30s sleep: a run that is never cancelled cannot return inside the
	// 8s window asserted below, so passing here proves the rejection really
	// stopped the running Test Runner process instead of outliving it.
	p.TestRunner = fmt.Sprintf("touch '%s'; exec sleep 30", filepath.Join(dir, "tests"))
	p.Review = `echo "early finding: item-$MW_ID repeats the base handler"; exit 1`
	s.SetEarlyReview(true)
	testRun := make(chan error, 1)
	go func() {
		_, err := p.Automatic(t.Context(), s, ids[0])
		testRun <- err
	}()
	// Wait until the Test Runner prepared the candidate and started.
	deadline := time.Now().Add(30 * time.Second)
	for {
		if _, err := os.Stat(filepath.Join(dir, "tests")); err == nil {
			break
		} else if !os.IsNotExist(err) {
			t.Fatal(err)
		}
		if time.Now().After(deadline) {
			t.Fatal("the Test Runner never prepared its candidate")
		}
		time.Sleep(20 * time.Millisecond)
	}
	r, err := p.RunEarlyReview(t.Context(), s)
	if err != nil {
		t.Fatal(err)
	}
	if r.Outcome != "failed" || !strings.Contains(r.Detail, "repeats the base handler") {
		t.Fatalf("unexpected early verdict %+v", r)
	}
	w, err := s.Preview(t.Context(), ids[0])
	if err != nil {
		t.Fatal(err)
	}
	if w.Stage != "rework" || w.Candidate != "" || !strings.Contains(w.Reason, "repeats the base handler") {
		t.Fatalf("rejection did not return the item: %+v", w)
	}
	// The test run is cancelled through the released lease: the lease
	// watcher stops the running Test Runner process well before its 30s
	// sleep, the released lease no longer holds, and the stale verdict is
	// refused, so the item keeps the finding and its lane frees.
	started := time.Now()
	select {
	case err := <-testRun:
		if !errors.Is(err, ledger.ErrStale) && !errors.Is(err, ledger.ErrConflict) {
			t.Fatalf("test run error: %v", err)
		}
	case <-time.After(8 * time.Second):
		t.Fatal("the test run was not cancelled within 8s of the rejection")
	}
	if elapsed := time.Since(started); elapsed > 8*time.Second {
		t.Fatalf("the cancelled test returned after %v", elapsed)
	}
	// The freed lane serves the next item at once: drive a second item
	// through a full verifying run while nothing else occupies the lane.
	p.TestRunner = `exit 0`
	w2, err := s.Create(t.Context(), "next in the freed lane", "Adds its own file", 1, 1)
	if err != nil {
		t.Fatal(err)
	}
	if r, err := p.Step(t.Context(), s, w2.ID); err != nil || r.Outcome != "passed" {
		t.Fatalf("%v %+v", err, r)
	}
	if r, err := p.Automatic(t.Context(), s, w2.ID); err != nil {
		t.Fatalf("the freed lane did not serve the next item: %v", err)
	} else if r.Outcome != "passed" {
		t.Fatalf("unexpected outcome for the next item: %+v", r)
	}
	w, err = s.Preview(t.Context(), ids[0])
	if err != nil {
		t.Fatal(err)
	}
	if w.Stage != "rework" || w.Failures != 1 {
		t.Fatalf("item changed after the cancelled test: %+v", w)
	}
}

// An early review approval is consumed by the passed test of the same
// candidate: validation follows without a second review run.
func TestEarlyReviewRunnerApprovalConsumed(t *testing.T) {
	p, s, dir, ids := batchProject(t, "individual", "approved during the test")
	if len(ids) != 1 {
		t.Fatal("expected one item")
	}
	p.EarlyReview = true
	p.TestRunner = fmt.Sprintf("touch '%s'; exec sleep 10", filepath.Join(dir, "tests"))
	p.Review = "exit 0"
	s.SetEarlyReview(true)
	testRun := make(chan error, 1)
	go func() {
		_, err := p.Automatic(t.Context(), s, ids[0])
		testRun <- err
	}()
	deadline := time.Now().Add(30 * time.Second)
	for {
		if _, err := os.Stat(filepath.Join(dir, "tests")); err == nil {
			break
		} else if !os.IsNotExist(err) {
			t.Fatal(err)
		}
		if time.Now().After(deadline) {
			t.Fatal("the Test Runner never prepared its candidate")
		}
		time.Sleep(20 * time.Millisecond)
	}
	if r, err := p.RunEarlyReview(t.Context(), s); err != nil || r.Outcome != "passed" {
		t.Fatalf("%v %+v", err, r)
	}
	w, err := s.Preview(t.Context(), ids[0])
	if err != nil {
		t.Fatal(err)
	}
	if w.Stage != "verifying" || w.EarlyReview != "approved" {
		t.Fatalf("approval disturbed the test: %+v", w)
	}
	if err := <-testRun; err != nil {
		t.Fatalf("test run error: %v", err)
	}
	w, err = s.Preview(t.Context(), ids[0])
	if err != nil {
		t.Fatal(err)
	}
	if w.Stage != "validation" {
		t.Fatalf("consumed approval did not skip the review run: %+v", w)
	}
	// Reviewer minutes are not saved test minutes; the test ran to the end,
	// so nothing was avoided and nothing failed.
	if w.EarlySavedSeconds != 0 || w.EarlyWastedSeconds != 0 {
		t.Fatalf("consumption misrecorded the metrics: %+v", w)
	}
}

// The early review claims its reviewer account through the same
// reservation path as an ordinary review: the mapped alias is never one of
// the item's Builders, and the review executes with MW_ACCOUNT set.
func TestEarlyReviewRunnerReviewerAccount(t *testing.T) {
	p, s, dir, _ := batchProject(t, "individual")
	p.EarlyReview = true
	p.BuilderAccounts = []string{"builder-alias"}
	p.ReviewAccounts = []string{"builder-alias", "reviewer-alias"}
	// Build a fresh item under the configured accounts, so the work row
	// really records builder-alias among its Builders (the fixture items
	// were built before any accounts were configured) and the reservation
	// can prove the exclusion for every pool rotation, not just some IDs.
	built, err := s.Create(t.Context(), "reviewed under its own account", "Adds its own file", 1, 1)
	if err != nil {
		t.Fatal(err)
	}
	if r, err := p.Step(t.Context(), s, built.ID); err != nil || r.Outcome != "passed" {
		t.Fatalf("%v %+v", err, r)
	}
	id := built.ID
	p.TestRunner = fmt.Sprintf("touch '%s'; exec sleep 30", filepath.Join(dir, "tests"))
	p.Review = `printf '%s' "$MW_ACCOUNT" > '` + filepath.Join(dir, "account") + `'
echo "the parser drops the second record"; exit 1`
	s.SetEarlyReview(true)
	testRun := make(chan error, 1)
	go func() {
		_, err := p.Automatic(t.Context(), s, id)
		testRun <- err
	}()
	deadline := time.Now().Add(30 * time.Second)
	for {
		if _, err := os.Stat(filepath.Join(dir, "tests")); err == nil {
			break
		} else if !os.IsNotExist(err) {
			t.Fatal(err)
		}
		if time.Now().After(deadline) {
			t.Fatal("the Test Runner never prepared its candidate")
		}
		time.Sleep(20 * time.Millisecond)
	}
	r, err := p.RunEarlyReview(t.Context(), s)
	if err != nil {
		t.Fatal(err)
	}
	if r.Outcome != "failed" {
		t.Fatalf("unexpected early verdict %+v", r)
	}
	account, err := os.ReadFile(filepath.Join(dir, "account"))
	if err != nil {
		t.Fatal(err)
	}
	if string(account) != "reviewer-alias" {
		t.Fatalf("early review ran as %q, not the independent reviewer", account)
	}
	// Cancel the still-running test cleanly: the item is already in rework,
	// so the stale test verdict never lands.
	w, err := s.Preview(t.Context(), id)
	if err != nil {
		t.Fatal(err)
	}
	if w.Stage != "rework" || w.Failures != 1 || w.Recoveries != 0 {
		t.Fatalf("rejection accounting: %+v", w)
	}
	if _, err := s.ClaimEarlyReview(t.Context(), time.Hour, ""); err == nil {
		t.Fatal("claimed a second early review after a rejection")
	}
	// The rejection cancelled the running test: the lease watcher stops the
	// 30s sleep well before it ends, and the stale verdict never lands.
	started := time.Now()
	select {
	case err := <-testRun:
		if !errors.Is(err, ledger.ErrStale) && !errors.Is(err, ledger.ErrConflict) {
			t.Fatalf("test run error: %v", err)
		}
	case <-time.After(8 * time.Second):
		t.Fatal("the test run was not cancelled within 8s of the rejection")
	}
	if elapsed := time.Since(started); elapsed > 8*time.Second {
		t.Fatalf("the cancelled test returned after %v", elapsed)
	}
}

// The early review receives no MW_TEST_REPORT and the launcher learns the
// early order from MW_EARLY_REVIEW; an approval that asks for the test
// evidence (exit 85) keeps today's order, and the ordinary review after the
// test runs with the accepted report attached.
func TestEarlyReviewRunnerEvidenceExitKeepsOrder(t *testing.T) {
	p, s, dir, ids := batchProject(t, "individual", "evidence asked during the test")
	if len(ids) != 1 {
		t.Fatal("expected one item")
	}
	p.EarlyReview = true
	p.TestRunner = fmt.Sprintf("touch '%s'; exec sleep 10", filepath.Join(dir, "tests"))
	p.Review = `if [ -n "$MW_EARLY_REVIEW" ]; then
  if [ -n "${MW_TEST_REPORT:-}" ]; then echo "early review saw a report"; exit 9; fi
  printf early > '` + filepath.Join(dir, "early-env") + `'
  exit 85
fi
if [ -z "${MW_TEST_REPORT:-}" ]; then echo "ordinary review lost the report"; exit 9; fi
printf '%s' "$MW_TEST_REPORT" > '` + filepath.Join(dir, "report-env") + `'
exit 0`
	s.SetEarlyReview(true)
	testRun := make(chan error, 1)
	go func() {
		_, err := p.Automatic(t.Context(), s, ids[0])
		testRun <- err
	}()
	deadline := time.Now().Add(30 * time.Second)
	for {
		if _, err := os.Stat(filepath.Join(dir, "tests")); err == nil {
			break
		} else if !os.IsNotExist(err) {
			t.Fatal(err)
		}
		if time.Now().After(deadline) {
			t.Fatal("the Test Runner never prepared its candidate")
		}
		time.Sleep(20 * time.Millisecond)
	}
	r, err := p.RunEarlyReview(t.Context(), s)
	if err != nil {
		t.Fatal(err)
	}
	if r.Outcome != "passed" || !r.WantsTestEvidence {
		t.Fatalf("exit 85 not recorded as an evidence request: %+v", r)
	}
	w, err := s.Preview(t.Context(), ids[0])
	if err != nil {
		t.Fatal(err)
	}
	if w.EarlyReview != "deferred" || w.Stage != "verifying" {
		t.Fatalf("evidence request changed the running test: %+v", w)
	}
	// The test passes the same candidate: today's order applies, the
	// ordinary review runs with the accepted report and validation follows.
	if err := <-testRun; err != nil {
		t.Fatalf("test run error: %v", err)
	}
	for i := 0; i < 4; i++ {
		if w, err := s.Preview(t.Context(), ids[0]); err != nil {
			t.Fatal(err)
		} else if w.Stage == "validation" {
			break
		}
		if _, err := p.Step(t.Context(), s, ids[0]); err != nil {
			t.Fatal(err)
		}
	}
	w, err = s.Preview(t.Context(), ids[0])
	if err != nil {
		t.Fatal(err)
	}
	if w.Stage != "validation" {
		if st, err := s.State(t.Context()); err == nil {
			for _, e := range st.Events {
				if e.WorkID == ids[0] {
					t.Logf("event %s %s %s %.200s", e.Actor, e.Action, e.Stage, e.Detail)
				}
			}
		}
		t.Fatalf("evidence request did not keep today's order: %+v", w)
	}
	if _, err := os.Stat(filepath.Join(dir, "report-env")); err != nil {
		t.Fatalf("ordinary review never ran with the report: %v", err)
	}
}

// earlyRunnerFixture walks one item into a running Test Runner whose
// candidate is prepared, the state an early review claims.
func earlyRunnerFixture(t *testing.T, p Project, s *ledger.Store, dir string, id int64, testRun chan error) {
	t.Helper()
	p.TestRunner = fmt.Sprintf("touch '%s'; exec sleep 10", filepath.Join(dir, "tests"))
	go func() {
		_, err := p.Automatic(t.Context(), s, id)
		testRun <- err
	}()
	deadline := time.Now().Add(30 * time.Second)
	for {
		if _, err := os.Stat(filepath.Join(dir, "tests")); err == nil {
			return
		} else if !os.IsNotExist(err) {
			t.Fatal(err)
		}
		if time.Now().After(deadline) {
			t.Fatal("the Test Runner never prepared its candidate")
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// A reviewer launcher fault (the ordinary exit 75 contract: provider
// unavailable, malformed reply, exhausted allowance) records no verdict and
// charges no failure: the item stays verifying under its test lease, and
// the running test is untouched.
func TestEarlyReviewRunnerLauncherFaultStaysRetry(t *testing.T) {
	p, s, dir, ids := batchProject(t, "individual", "fault during the early review")
	if len(ids) != 1 {
		t.Fatal("expected one item")
	}
	p.EarlyReview = true
	p.Review = `echo "reviewer provider unavailable"; exit 75`
	s.SetEarlyReview(true)
	testRun := make(chan error, 1)
	earlyRunnerFixture(t, p, s, dir, ids[0], testRun)
	r, err := p.RunEarlyReview(t.Context(), s)
	if err != nil {
		t.Fatal(err)
	}
	if r.Outcome != "retry" {
		t.Fatalf("a launcher fault became %q: %+v", r.Outcome, r)
	}
	w, err := s.Preview(t.Context(), ids[0])
	if err != nil {
		t.Fatal(err)
	}
	if w.Stage != "verifying" || w.Failures != 0 {
		t.Fatalf("fault charged the item: %+v", w)
	}
	// The still-running test is untouched and finishes normally.
	if err := <-testRun; err != nil {
		t.Fatalf("test run error: %v", err)
	}
}

// Factory Settings: a reviewer role switched off for the alias is never
// used by an early review, exactly like an ordinary reservation. The attempt
// stays inconclusive and the review command never runs.
func TestEarlyReviewRunnerReviewerRoleOff(t *testing.T) {
	p, s, dir, ids := batchProject(t, "individual", "reviewer switched off")
	if len(ids) != 1 {
		t.Fatal("expected one item")
	}
	p.EarlyReview = true
	p.ReviewAccounts = []string{"rev-alias"}
	marker := filepath.Join(dir, "review-ran")
	p.Review = `touch '` + marker + `'; exit 0`
	s.SetEarlyReview(true)
	if _, err := s.SetRole(t.Context(), "rev-alias", ledger.RoleReview, false, 0, "test", nil); err != nil {
		t.Fatal(err)
	}
	testRun := make(chan error, 1)
	earlyRunnerFixture(t, p, s, dir, ids[0], testRun)
	r, err := p.RunEarlyReview(t.Context(), s)
	if err != nil {
		t.Fatal(err)
	}
	if r.Outcome != "retry" {
		t.Fatalf("a switched-off reviewer ran: %+v", r)
	}
	if _, err := os.Stat(marker); !os.IsNotExist(err) {
		t.Fatal("the review command ran under a switched-off reviewer")
	}
	// An ordinary reservation is refused the same way, proving the switch
	// (not the pool) stopped the early review.
	q := p
	q.RolesOff, _ = func() (map[string]bool, error) {
		roles, err := s.Roles(t.Context())
		return roles.Off, err
	}()
	name, slot, wait, err := q.reserve(ledger.Work{Stage: "review"})
	if err != nil || name != "" || slot != nil || wait == "" {
		t.Fatalf("ordinary reserve ignored the switch: %q %q %v", name, wait, err)
	}
	if err := <-testRun; err != nil {
		t.Fatalf("test run error: %v", err)
	}
}

// Machines placement: a review runs only on a host whose Machines entry
// admits the review stage. A host excluded from review never hosts an early
// review, and an admitting host counts the review against its slot limit.
func TestEarlyReviewRunnerMachinesPlacement(t *testing.T) {
	p, s, dir, ids := batchProject(t, "individual", "machine placement")
	if len(ids) != 1 {
		t.Fatal("expected one item")
	}
	p.EarlyReview = true
	p.Review = `exit 0`
	s.SetEarlyReview(true)
	host, _ := os.Hostname()
	machines := filepath.Join(dir, "machines.json")
	write := func(stages []string, slots int) {
		data, _ := json.Marshal(map[string]Machine{host: {Stages: stages, Slots: slots}})
		if err := os.WriteFile(machines, data, 0600); err != nil {
			t.Fatal(err)
		}
	}
	write([]string{"building", "verifying"}, 4)
	p.Machines = machines
	testRun := make(chan error, 1)
	earlyRunnerFixture(t, p, s, dir, ids[0], testRun)
	if _, err := p.RunEarlyReview(t.Context(), s); !errors.Is(err, ledger.ErrBusy) {
		t.Fatalf("review ran on a host excluded from review: %v", err)
	}
	w, err := s.Preview(t.Context(), ids[0])
	if err != nil {
		t.Fatal(err)
	}
	if w.EarlyLease != "" || w.EarlyAttempts != 0 {
		t.Fatalf("excluded host still claimed the review: %+v", w)
	}
	// Admitting review: the early review runs and its approval is consumed
	// by the passed test, as with every other host. Two slots: the running
	// Test Runner holds the verifying slot, the early review takes a review
	// slot.
	write([]string{"building", "verifying", "review"}, 2)
	if r, err := p.RunEarlyReview(t.Context(), s); err != nil || r.Outcome != "passed" {
		t.Fatalf("%v %+v", err, r)
	}
	// The single review slot is free again while the test still runs: the
	// next reservation of the host's slot succeeds.
	slot, err := p.machine(host, "review")
	if err != nil || slot == nil {
		t.Fatalf("the review slot leaked: %v %v", slot, err)
	}
	slot.Close()
	if err := <-testRun; err != nil {
		t.Fatalf("test run error: %v", err)
	}
	w, err = s.Preview(t.Context(), ids[0])
	if err != nil {
		t.Fatal(err)
	}
	if w.Stage != "validation" {
		t.Fatalf("consumed approval did not skip the review run: %+v", w)
	}
}

// The reviewer login slot is closed when RunEarlyReview returns: the next
// reservation of the same alias succeeds instead of waiting on a slot
// nobody holds.
func TestEarlyReviewRunnerReviewerSlotReleased(t *testing.T) {
	p, s, dir, ids := batchProject(t, "individual", "reviewer slot released")
	if len(ids) != 1 {
		t.Fatal("expected one item")
	}
	p.EarlyReview = true
	p.Registry = filepath.Join(dir, "accounts.json")
	p.ReviewAccounts = []string{"rev-alias"}
	host, _ := os.Hostname()
	account := Account{Host: host, Roles: []string{"reviewer"}, State: "available", Slots: 1, ValidUntil: time.Now().Add(time.Hour)}
	data, _ := json.Marshal(map[string]Account{"rev-alias": account})
	if err := os.WriteFile(p.Registry, data, 0600); err != nil {
		t.Fatal(err)
	}
	p.Review = `exit 0`
	s.SetEarlyReview(true)
	testRun := make(chan error, 1)
	earlyRunnerFixture(t, p, s, dir, ids[0], testRun)
	if r, err := p.RunEarlyReview(t.Context(), s); err != nil || r.Outcome != "passed" {
		t.Fatalf("%v %+v", err, r)
	}
	slot, err := p.reserveCurrent("rev-alias", account)
	if err != nil || slot == nil {
		t.Fatalf("the reviewer login slot leaked: %v %v", slot, err)
	}
	slot.Close()
	// Cancel the still-running test cleanly; the approval is pending until
	// the test passes the same candidate.
	if err := <-testRun; err != nil {
		t.Fatalf("test run error: %v", err)
	}
}

// Waits for an eligible reviewer account must not consume attempts: three
// consecutive reserve-waits (a briefly busy reviewer pool on consecutive
// idle polls) leave the candidate dispatchable, and an eligible reviewer
// afterwards still reviews it, with the approval consumed by the test.
func TestEarlyReviewRunnerWaitsDoNotExhaustAttempts(t *testing.T) {
	p, s, dir, ids := batchProject(t, "individual", "waits never skip the candidate")
	if len(ids) != 1 {
		t.Fatal("expected one item")
	}
	p.EarlyReview = true
	p.Registry = filepath.Join(dir, "accounts.json")
	p.ReviewAccounts = []string{"rev-alias"}
	host, _ := os.Hostname()
	account := Account{Host: host, Roles: []string{"reviewer"}, State: "available", Slots: 1, ValidUntil: time.Now().Add(time.Hour)}
	data, _ := json.Marshal(map[string]Account{"rev-alias": account})
	if err := os.WriteFile(p.Registry, data, 0600); err != nil {
		t.Fatal(err)
	}
	p.Review = `exit 0`
	s.SetEarlyReview(true)
	// Keep the inconclusive-dispatch backoff short: it defers the next
	// dispatch, it must never degrade the candidate.
	s.SetEarlyReviewBackoff(20 * time.Millisecond)
	// The reviewer role is switched off: every reservation returns a wait.
	off, err := s.SetRole(t.Context(), "rev-alias", ledger.RoleReview, false, 0, "test", nil)
	if err != nil {
		t.Fatal(err)
	}
	testRun := make(chan error, 1)
	earlyRunnerFixture(t, p, s, dir, ids[0], testRun)
	for i := 0; i < 3; i++ {
		r, err := p.RunEarlyReview(t.Context(), s)
		if err != nil {
			t.Fatalf("wait %d: %v", i, err)
		}
		if r.Outcome != "retry" {
			t.Fatalf("wait %d became %q: %+v", i, r.Outcome, r)
		}
		w, err := s.Preview(t.Context(), ids[0])
		if err != nil {
			t.Fatal(err)
		}
		if w.EarlyAttempts != 0 || w.EarlyReview != "" {
			t.Fatalf("wait %d consumed the claim: %+v", i, w)
		}
		time.Sleep(40 * time.Millisecond)
	}
	// An eligible reviewer afterwards still dispatches: nothing was
	// skipped, no fault was charged.
	if _, err := s.SetRole(t.Context(), "rev-alias", ledger.RoleReview, true, off.Revision, "test", nil); err != nil {
		t.Fatal(err)
	}
	r, err := p.RunEarlyReview(t.Context(), s)
	if err != nil || r.Outcome != "passed" {
		t.Fatalf("eligible reviewer after waits: %v %+v", err, r)
	}
	w, err := s.Preview(t.Context(), ids[0])
	if err != nil {
		t.Fatal(err)
	}
	if w.EarlyReview != "approved" || w.EarlyAttempts != 1 {
		t.Fatalf("unexpected state after the real review: %+v", w)
	}
	var waits int
	if st, err := s.State(t.Context()); err != nil {
		t.Fatal(err)
	} else {
		for _, e := range st.Events {
			if e.WorkID == ids[0] && strings.HasPrefix(e.Action, "early-review-wait") {
				waits++
			}
		}
	}
	// One event per distinct wait reason; no fault events, and every wait
	// left the candidate dispatchable (attempts stayed 0 above).
	if waits != 1 {
		t.Fatalf("recorded %d wait events, want 1", waits)
	}
	if err := <-testRun; err != nil {
		t.Fatalf("test run error: %v", err)
	}
	w, err = s.Preview(t.Context(), ids[0])
	if err != nil {
		t.Fatal(err)
	}
	if w.Stage != "validation" {
		t.Fatalf("approval not consumed: %+v", w)
	}
}

// A transient reserve error (a corrupt account spend record behind a valid
// registry entry) is inconclusive, no verdict and no attempt consumed: the
// claim is refunded with the backoff, and the candidate is still reviewed
// once the transient condition clears instead of being silently skipped.
func TestEarlyReviewRunnerReserveErrorRefundsAttempt(t *testing.T) {
	p, s, dir, ids := batchProject(t, "individual", "reserve error is transient")
	if len(ids) != 1 {
		t.Fatal("expected one item")
	}
	p.EarlyReview = true
	p.Registry = filepath.Join(dir, "accounts.json")
	p.ReviewAccounts = []string{"rev-alias"}
	host, _ := os.Hostname()
	account := Account{Host: host, Roles: []string{"reviewer"}, State: "available", Slots: 1,
		ValidUntil: time.Now().Add(time.Hour), DailyCents: 500, MaxCents: 100}
	data, _ := json.Marshal(map[string]Account{"rev-alias": account})
	if err := os.WriteFile(p.Registry, data, 0600); err != nil {
		t.Fatal(err)
	}
	// The transient fault: an unreadable spend record for today.
	spent := filepath.Join(dir, fmt.Sprintf("spent-rev-alias-%s.json", time.Now().UTC().Format("2006-01-02")))
	if err := os.WriteFile(spent, []byte("{not json"), 0600); err != nil {
		t.Fatal(err)
	}
	p.Review = `exit 0`
	s.SetEarlyReview(true)
	s.SetEarlyReviewBackoff(20 * time.Millisecond)
	testRun := make(chan error, 1)
	earlyRunnerFixture(t, p, s, dir, ids[0], testRun)
	r, err := p.RunEarlyReview(t.Context(), s)
	if err != nil {
		t.Fatalf("transient reserve error: %v", err)
	}
	if r.Outcome != "retry" {
		t.Fatalf("a reserve error became %q: %+v", r.Outcome, r)
	}
	w, err := s.Preview(t.Context(), ids[0])
	if err != nil {
		t.Fatal(err)
	}
	if w.EarlyAttempts != 0 || w.EarlyLease != "" || w.EarlyReview != "" {
		t.Fatalf("a transient reserve error consumed the claim: %+v", w)
	}
	// The transient condition clears: the candidate is still reviewed.
	if err := os.Remove(spent); err != nil {
		t.Fatal(err)
	}
	time.Sleep(30 * time.Millisecond)
	if r, err = p.RunEarlyReview(t.Context(), s); err != nil || r.Outcome != "passed" {
		t.Fatalf("review after the transient error: %v %+v", err, r)
	}
	w, err = s.Preview(t.Context(), ids[0])
	if err != nil {
		t.Fatal(err)
	}
	if w.EarlyReview != "approved" || w.EarlyAttempts != 1 {
		t.Fatalf("unexpected state after the real review: %+v", w)
	}
	if err := <-testRun; err != nil {
		t.Fatalf("test run error: %v", err)
	}
}
