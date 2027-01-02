package ledger

import (
	"crypto/rand"
	"testing"
	"time"

	"mainworks.local/v3/internal/pgtest"
)

// TestPriorRetriesOnEveryClaimPath checks that PriorRetries mirrors Work.Retries
// on every claim path, not only a reserved claim: the runner caps free
// interactive-QA environment-fault retries by it when a project dispatches with
// ClaimAutomatic or Claim, so a persistent environment fault holds for a person
// instead of cycling silently through the retry budget.
func TestPriorRetriesOnEveryClaimPath(t *testing.T) {
	ctx := t.Context()
	s, err := Open(ctx, pgtest.URL(t), rand.Text())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Close)
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	w, err := s.Create(ctx, "guide page layout", "the guide loads", 1, 0)
	must(err)
	// One retry raises Work.Retries; the release re-queues the item.
	a, err := s.Claim(ctx, w.ID, time.Minute)
	must(err)
	must(s.Finish(ctx, a, Result{Outcome: "retry", Detail: "environment fault"}))
	a, err = s.Claim(ctx, w.ID, time.Minute)
	must(err)
	if a.Retries < 1 {
		t.Fatalf("Retries %d, want >= 1", a.Retries)
	}
	if a.PriorRetries != a.Retries {
		t.Fatalf("Claim: PriorRetries %d != Retries %d", a.PriorRetries, a.Retries)
	}
	must(s.Finish(ctx, a, Result{Outcome: "retry", Detail: "environment fault"}))
	// A retry outcome parks the item with a retry_at backoff; drop it so the
	// automatic dispatch considers the item again right away.
	if _, err := s.db.Exec(ctx, "UPDATE mw3_work SET body=body-'retry_at' WHERE project=$1 AND id=$2", s.project, w.ID); err != nil {
		t.Fatal(err)
	}
	a, err = s.ClaimAutomatic(ctx, w.ID, time.Minute)
	must(err)
	if a.Retries < 2 {
		t.Fatalf("Retries %d, want >= 2", a.Retries)
	}
	if a.PriorRetries != a.Retries {
		t.Fatalf("ClaimAutomatic: PriorRetries %d != Retries %d", a.PriorRetries, a.Retries)
	}
	// A fresh item starts at zero on the plain claim path too.
	fresh, err := s.Create(ctx, "unrelated change", "nothing to see", 1, 0)
	must(err)
	a, err = s.Claim(ctx, fresh.ID, time.Minute)
	must(err)
	if a.PriorRetries != 0 {
		t.Fatalf("fresh claim: PriorRetries %d, want 0", a.PriorRetries)
	}
}
