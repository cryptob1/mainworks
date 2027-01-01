package main

import (
	"context"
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
