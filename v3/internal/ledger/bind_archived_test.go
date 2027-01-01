package ledger

import (
	"crypto/rand"
	"os"
	"strings"
	"testing"
	"time"
)

// bindFixture opens a bound project under a fresh policy on a disposable
// database and returns the store, the repository and the database URL.
func bindFixture(t *testing.T) (*Store, string, string, func(error)) {
	t.Helper()
	url := os.Getenv("MW_TEST_DATABASE_URL")
	if url == "" {
		t.Skip("requires disposable database")
	}
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	repo := t.TempDir()
	s, err := Open(t.Context(), url, "old-"+rand.Text())
	must(err)
	t.Cleanup(s.Close)
	must(s.Bind(t.Context(), repo))
	return s, repo, url, must
}

// rebind tries a fresh Store.Bind of a different policy to the same repo.
func rebind(t *testing.T, url, repo string) (*Store, error) {
	t.Helper()
	n, err := Open(t.Context(), url, "next-"+rand.Text())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(n.Close)
	return n, n.Bind(t.Context(), repo)
}

// queue builds one submission so it waits as queued work.
func queue(t *testing.T, s *Store, title string, must func(error)) Work {
	t.Helper()
	ctx := t.Context()
	w, err := s.Create(ctx, title, "criteria for "+title, 0, 1)
	must(err)
	a, err := s.Claim(ctx, w.ID, time.Minute)
	must(err)
	must(s.Finish(ctx, a, Result{Outcome: "passed", Base: "base", Head: "head-" + title}))
	w, err = s.Preview(ctx, w.ID)
	must(err)
	if w.Stage != "queued" {
		t.Fatal("expected queued", w.Stage)
	}
	return w
}

// archive supersedes queued work through the operator path.
func archive(t *testing.T, s *Store, w Work, must func(error)) Work {
	t.Helper()
	ctx := t.Context()
	must(s.Pause(ctx, true))
	must(s.Supersede(ctx, w.ID, w.Epoch, w.Head, "replacement", "covered on main"))
	a, err := s.Preview(ctx, w.ID)
	must(err)
	if a.Stage != "archived" {
		t.Fatal("expected archived", a.Stage)
	}
	return a
}

func eventCount(t *testing.T, s *Store, ids ...int64) int {
	t.Helper()
	var n int
	if err := s.db.QueryRow(t.Context(), "SELECT count(*) FROM mw3_events WHERE work_id=ANY($1)", ids).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// A drained project whose only work is terminal archived history accepts a
// reviewed policy. History and identity stay untouched and the old writer is
// fenced.
func TestBindAfterArchiveOnly(t *testing.T) {
	s, repo, url, must := bindFixture(t)
	ctx := t.Context()
	w := queue(t, s, "only", must)
	if _, err := rebind(t, url, repo); err == nil {
		t.Fatal("a queued row inherited a new policy")
	}
	before := archive(t, s, w, must)
	events := eventCount(t, s, w.ID)
	n, err := rebind(t, url, repo)
	must(err)
	if n.project != s.project || n.BoundRepo() != s.BoundRepo() {
		t.Fatal("binding changed project identity")
	}
	after, err := n.Preview(ctx, w.ID)
	must(err)
	if after.Stage != before.Stage || after.Epoch != before.Epoch || after.Head != before.Head || after.Reason != before.Reason {
		t.Fatal("archived history changed", before, after)
	}
	if got := eventCount(t, s, w.ID); got != events {
		t.Fatal("binding wrote events", events, got)
	}
	if _, err := s.Create(ctx, "stale", "stale writer", 0, 1); err == nil || !strings.Contains(err.Error(), "policy changed") {
		t.Fatal("stale writer accepted", err)
	}
}

// Live and archived rows together, after pause and drain, accept the bind.
func TestBindAfterArchiveMixed(t *testing.T) {
	s, repo, url, must := bindFixture(t)
	ctx := t.Context()
	live, err := s.Create(ctx, "shipped", "already live", 0, 1)
	must(err)
	for range 7 {
		a, err := s.ClaimAutomatic(ctx, live.ID, time.Minute)
		must(err)
		must(s.Finish(ctx, a, Result{Outcome: "passed", Head: "head", Candidate: "candidate", Base: "base"}))
	}
	shipped, err := s.Preview(ctx, live.ID)
	must(err)
	if shipped.Stage != "live" {
		t.Fatal("expected live", shipped.Stage)
	}
	w := queue(t, s, "replaced", must)
	if _, err := rebind(t, url, repo); err == nil {
		t.Fatal("a queued row inherited a new policy beside live work")
	}
	before := archive(t, s, w, must)
	events := eventCount(t, s, live.ID, w.ID)
	n, err := rebind(t, url, repo)
	must(err)
	after, err := n.Preview(ctx, w.ID)
	must(err)
	if after.Stage != before.Stage || after.Epoch != before.Epoch || after.Head != before.Head || after.Reason != before.Reason {
		t.Fatal("archived history changed", before, after)
	}
	again, err := n.Preview(ctx, live.ID)
	must(err)
	if again.Stage != "live" || again.Epoch != shipped.Epoch || again.Candidate != shipped.Candidate {
		t.Fatal("live history changed", shipped, again)
	}
	if got := eventCount(t, s, live.ID, w.ID); got != events {
		t.Fatal("binding wrote events or approvals", events, got)
	}
	if err := s.Supersede(ctx, w.ID, after.Epoch, after.Head, "replacement", "stale"); err == nil {
		t.Fatal("stale writer edited the ledger")
	}
	if _, err := s.Create(ctx, "stale", "stale writer", 0, 1); err == nil {
		t.Fatal("stale writer created work")
	}
}

// A single leased row keeps blocking even when archived history exists.
func TestBindAfterArchiveLeasedBlocks(t *testing.T) {
	s, repo, url, must := bindFixture(t)
	ctx := t.Context()
	archive(t, s, queue(t, s, "old", must), must)
	must(s.Pause(ctx, false))
	c, err := s.Create(ctx, "leased", "in flight", 0, 1)
	must(err)
	a, err := s.Claim(ctx, c.ID, time.Minute)
	must(err)
	must(s.Pause(ctx, true))
	if _, err := rebind(t, url, repo); err == nil {
		t.Fatal("a leased row inherited a new policy")
	}
	must(s.Finish(ctx, a, Result{Outcome: "passed", Base: "base", Head: "head-leased"}))
	if _, err := rebind(t, url, repo); err == nil {
		t.Fatal("a pending row inherited a new policy")
	}
	if _, err := s.Create(ctx, "still bound", "old policy stays", 0, 1); err != nil {
		t.Fatal("refused bind changed the policy", err)
	}
}

// An archived row that still records a lease is not finished.
func TestBindAfterArchiveWithLeaseBlocks(t *testing.T) {
	s, repo, url, must := bindFixture(t)
	ctx := t.Context()
	w := archive(t, s, queue(t, s, "lingering", must), must)
	// Simulate an outstanding lease left on a terminal row (test only).
	if _, err := s.db.Exec(ctx, "UPDATE mw3_work SET expires=clock_timestamp()+interval '1 minute' WHERE id=$1", w.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := rebind(t, url, repo); err == nil {
		t.Fatal("an archived row with a lease inherited a new policy")
	}
}

// An empty project still accepts a new policy.
func TestBindEmptyProject(t *testing.T) {
	_, repo, url, must := bindFixture(t)
	_, err := rebind(t, url, repo)
	must(err)
}
