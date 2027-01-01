package main

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"mainworks.local/v3/internal/ledger"
	"mainworks.local/v3/internal/pgtest"
	"mainworks.local/v3/internal/runner"
)

// extend-early-review toggles EarlyReview on a bound, paused project with
// unfinished work - the case plain Bind refuses - and flips it back. The
// queue, the work rows and the rest of the policy stay untouched.
func TestExtendEarlyReviewWaitsForIdlePreservesQueue(t *testing.T) {
	db := pgtest.URL(t)
	ctx := t.Context()
	root, path, key, closeStore := testLanesBoundProject(t, ctx, db)
	defer closeStore()

	s, err := ledger.Open(ctx, db, key)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	// Unfinished work: one active assignment, the rest queued.
	w, err := s.Create(ctx, "queue early", "criteria", 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	a, err := s.Claim(ctx, w.ID, time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	if err = s.Pause(ctx, true); err != nil {
		t.Fatal(err)
	}

	t.Setenv("MW_DATABASE_URL", db)
	t.Setenv("MW_PROJECT", path)
	// The opted-in project changes only EarlyReview.
	next := testLanesWrite(t, path, func(p *runner.Project) { p.EarlyReview = true }, nil)
	// An active assignment must still stop the swap.
	err = extendEarlyReview([]string{next})
	if err == nil || !strings.Contains(err.Error(), "no assignment is active") {
		t.Fatalf("err=%v", err)
	}

	admin, err := pgx.Connect(ctx, db)
	if err != nil {
		t.Fatal(err)
	}
	defer admin.Close(ctx)
	var policy string
	if err = admin.QueryRow(ctx, "SELECT policy FROM mw3_projects WHERE repo=$1", filepath.Join(root, "repo")).Scan(&policy); err != nil {
		t.Fatal(err)
	}
	if policy != key {
		t.Fatal("the refusal still changed the policy")
	}

	if err = s.Finish(ctx, a, ledger.Result{Outcome: "retry", Detail: "interrupted"}); err != nil {
		t.Fatal(err)
	}
	if err = extendEarlyReview([]string{next}); err != nil {
		t.Fatal(err)
	}
	_, expected, err := runner.Load(next)
	if err != nil {
		t.Fatal(err)
	}
	if err = admin.QueryRow(ctx, "SELECT policy FROM mw3_projects WHERE repo=$1", filepath.Join(root, "repo")).Scan(&policy); err != nil || policy != expected {
		t.Fatal(policy, err)
	}
	var work, history int
	if err = admin.QueryRow(ctx, "SELECT count(*) FROM mw3_work WHERE project=(SELECT project FROM mw3_projects WHERE repo=$1)", filepath.Join(root, "repo")).Scan(&work); err != nil || work != 1 {
		t.Fatal(work, err)
	}
	if err = admin.QueryRow(ctx, "SELECT count(*) FROM mw3_policy_history WHERE repo=$1", filepath.Join(root, "repo")).Scan(&history); err != nil || history != 1 {
		t.Fatal(history, err)
	}

	// Roll back with the same command: point MW_PROJECT at the opted-in
	// file and swap to the original one (no EarlyReview).
	t.Setenv("MW_PROJECT", next)
	if err = extendEarlyReview([]string{path}); err != nil {
		t.Fatalf("roll back: %v", err)
	}
	_, back, err := runner.Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if err = admin.QueryRow(ctx, "SELECT policy FROM mw3_projects WHERE repo=$1", filepath.Join(root, "repo")).Scan(&policy); err != nil || policy != back {
		t.Fatalf("policy=%q back=%q err=%v", policy, back, err)
	}
	if err = admin.QueryRow(ctx, "SELECT count(*) FROM mw3_policy_history WHERE repo=$1", filepath.Join(root, "repo")).Scan(&history); err != nil || history != 2 {
		t.Fatal(history, err)
	}
	// Mismatched settings are refused before the ledger.
	bad := testLanesWrite(t, path, func(p *runner.Project) { p.Seconds = 900 }, nil)
	if err = extendEarlyReview([]string{bad}); err == nil || !strings.Contains(err.Error(), "changes more than") {
		t.Fatalf("err=%v", err)
	}
}

// The approved legacy isolated policy includes EarlyReview in its digest, so
// the operator command needs both approvals: the current bound digest in
// MW_LEGACY_ISOLATED_POLICY and the proposed digest in
// MW_LEGACY_ISOLATED_NEXT_POLICY. Nothing else may change, the swap stays
// atomic and recorded, and the same command with EarlyReview false restores
// the previous digest and its approval.
func TestExtendEarlyReviewLegacyApprovedProject(t *testing.T) {
	ctx, db := t.Context(), pgtest.URL(t)
	_, path, _, closeStore := testLanesBoundProject(t, ctx, db)
	defer closeStore()
	root := filepath.Dir(path)
	const legacyRunner = `if [ "$PWD" = /work ]; then echo historical; else exec /private/isolated-test full; fi`
	bound := testLanesWrite(t, path, func(p *runner.Project) {
		p.TestRunner = legacyRunner
		p.MigrationChecks = map[string]string{"old": "exit 1"}
		p.MigrationSandbox = &runner.MigrationSandbox{TempMiB: 512}
		p.Registry = filepath.Join(root, "registry")
		p.ScenarioProducer = filepath.Join(root, "producer")
		p.BuilderAccounts, p.ReviewAccounts = []string{"b"}, []string{"r"}
	}, nil)
	digest := func(file string) string {
		t.Helper()
		b, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		var p runner.Project
		if err = json.Unmarshal(b, &p); err != nil {
			t.Fatal(err)
		}
		return p.PolicyKey()
	}
	old := digest(bound)
	staged := testLanesWrite(t, bound, func(p *runner.Project) { p.EarlyReview = true }, nil)
	next := digest(staged)

	s, err := ledger.Open(ctx, db, old)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	var lp runner.Project
	b, err := os.ReadFile(bound)
	if err != nil {
		t.Fatal(err)
	}
	if err = json.Unmarshal(b, &lp); err != nil {
		t.Fatal(err)
	}
	repo := lp.Repo
	// Rebind the store from the plain helper policy to the legacy one while
	// nothing is assigned, then park unfinished work on it.
	if err = s.Bind(ctx, repo); err != nil {
		t.Fatal(err)
	}
	w, err := s.Create(ctx, "legacy queue", "keeps its state", 0, 1)
	if err != nil {
		t.Fatal(err)
	}
	// Claim before pausing: an active assignment must stop the swap below.
	a, err := s.Claim(ctx, w.ID, time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	if err = s.Pause(ctx, true); err != nil {
		t.Fatal(err)
	}

	t.Setenv("MW_DATABASE_URL", db)
	t.Setenv("MW_PROJECT", bound)
	t.Setenv("MW_LEGACY_ISOLATED_POLICY", old)
	refuse := func(file, nextPin, reason string) {
		t.Helper()
		t.Setenv("MW_LEGACY_ISOLATED_NEXT_POLICY", nextPin)
		err := extendEarlyReview([]string{file})
		if err == nil || !strings.Contains(err.Error(), reason) {
			t.Fatalf("expected refusal containing %q, got %v", reason, err)
		}
		if got, err := s.BoundPolicy(ctx, repo); err != nil || got != old {
			t.Fatal("the refusal changed the binding", got, err)
		}
	}
	// Missing, equal or wrong proposed pins are refused.
	refuse(staged, "", "requires both MW_LEGACY_ISOLATED_POLICY and MW_LEGACY_ISOLATED_NEXT_POLICY")
	// Equal pins cannot name two different policies, so the staged decode
	// against the current approval refuses the proposal first.
	refuse(staged, old, next)
	refuse(staged, strings.Repeat("0", len(next)), next)
	// A proposal that also changes the Test Runner is refused even when the
	// operator pins that changed file's digest.
	changed := testLanesWrite(t, staged, func(p *runner.Project) { p.TestRunner = legacyRunner + "\ntrue" }, nil)
	refuse(changed, digest(changed), "changes more than EarlyReview")

	// An active assignment still stops the swap.
	t.Setenv("MW_LEGACY_ISOLATED_NEXT_POLICY", next)
	if err = extendEarlyReview([]string{staged}); err == nil || !strings.Contains(err.Error(), "no assignment is active") {
		t.Fatalf("swapped during an active assignment: %v", err)
	}
	if err = s.Finish(ctx, a, ledger.Result{Outcome: "retry", Detail: "interrupted"}); err != nil {
		t.Fatal(err)
	}

	// The opt-in succeeds and the guidance names the new runtime pin.
	out, err := captureStdout(t, func() error { return extendEarlyReview([]string{staged}) })
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, next) || !strings.Contains(out, "MW_LEGACY_ISOLATED_POLICY") || !strings.Contains(out, "MW_LEGACY_ISOLATED_NEXT_POLICY") {
		t.Fatalf("guidance does not name the new digest pin: %s", out)
	}
	if got, err := s.BoundPolicy(ctx, repo); err != nil || got != next {
		t.Fatalf("bound policy after the opt-in: %q %v", got, err)
	}
	if n, err := s.PolicyHistory(ctx, old, next); err != nil || n != 1 {
		t.Fatalf("policy history after the opt-in: %d %v", n, err)
	}
	var work int
	admin, err := pgx.Connect(ctx, db)
	if err != nil {
		t.Fatal(err)
	}
	defer admin.Close(ctx)
	if err = admin.QueryRow(ctx, "SELECT count(*) FROM mw3_work WHERE project=(SELECT project FROM mw3_projects WHERE repo=$1)", repo).Scan(&work); err != nil || work != 1 {
		t.Fatal(work, err)
	}

	// Roll back with EarlyReview false: the previous digest and its
	// approval are restored and recorded.
	t.Setenv("MW_PROJECT", staged)
	t.Setenv("MW_LEGACY_ISOLATED_POLICY", next)
	t.Setenv("MW_LEGACY_ISOLATED_NEXT_POLICY", old)
	if err = extendEarlyReview([]string{bound}); err != nil {
		t.Fatalf("roll back: %v", err)
	}
	if got, err := s.BoundPolicy(ctx, repo); err != nil || got != old {
		t.Fatalf("bound policy after the roll back: %q %v", got, err)
	}
	if n, err := s.PolicyHistory(ctx, next, old); err != nil || n != 1 {
		t.Fatalf("policy history after the roll back: %d %v", n, err)
	}
}

// Early review is an optional idle-capacity feature: any RunEarlyReview
// error beyond the ordinary busy, stale and conflict signals must never
// terminate the dispatch worker. The worker logs the error and keeps
// today's sequential order.
func TestDispatchWorkerSurvivesEarlyReviewError(t *testing.T) {
	db := pgtest.URL(t)
	ctx := t.Context()
	_, path, key, closeStore := testLanesBoundProject(t, ctx, db)
	defer closeStore()
	s, err := ledger.Open(ctx, db, key)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	s.SetEarlyReview(true)
	p, _, err := runner.Load(path)
	if err != nil {
		t.Fatal(err)
	}
	p.EarlyReview = true
	// A missing Machines file makes RunEarlyReview fail with a plain,
	// non-busy error before any claim, deterministically.
	p.Machines = filepath.Join(t.TempDir(), "machines.json")
	stop, cancel := context.WithCancel(ctx)
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- worker(ctx, stop, s, p, nil, false, false, &goalBackoff{}) }()
	// Let the worker hit the failing early review and keep going.
	time.Sleep(300 * time.Millisecond)
	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("an early review error terminated the dispatch worker: %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the worker did not stop")
	}
}
