package main

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"mainworks.local/v3/internal/pgtest"
	"mainworks.local/v3/internal/runner"
)

func TestRetestOnRepairedMain(t *testing.T) {
	ctx := t.Context()
	dir := t.TempDir()
	repo := leadGitRepoWithMain(t, dir)
	seed := filepath.Join(dir, "seed")
	old := docsGitT(t, repo, "rev-parse", "main")
	path, _ := leadProject(t, dir, map[string]any{
		"Builder":    "echo work >>submission; git add submission; git -c user.name=Test -c user.email=t@example.invalid commit -qm edit",
		"TestRunner": "test -f submission && test -f fixed",
		"Review":     "test -f submission && test -f fixed",
	})
	db := pgtest.URL(t)
	t.Setenv("MW_PROJECT", path)
	t.Setenv("MW_DATABASE_URL", db)
	p, s, err := runner.OpenBound(ctx, path, db)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	w, err := s.Create(ctx, "feature", "keep submission", 1, 1)
	if err != nil {
		t.Fatal(err)
	}
	step := func(stage string) {
		t.Helper()
		r, err := p.Automatic(ctx, s, w.ID)
		if err != nil {
			t.Fatalf("%s: %v", stage, err)
		}
		w, err = s.Preview(ctx, w.ID)
		if err != nil || w.Stage != stage {
			t.Fatalf("want %s, got %s: %v %s", stage, w.Stage, err, r.Detail)
		}
	}
	for range 3 {
		step("queued")
		step("rework")
	}
	head := w.Head
	retest := func(rev string) error {
		return run([]string{"retest", fmt.Sprint(w.ID), fmt.Sprint(w.Epoch), head, rev, "missing shared test fixture restored"})
	}
	if retest(old) == nil || retest(head) == nil {
		t.Fatal("accepted unchanged base or unpublished repair")
	}
	if err = os.WriteFile(filepath.Join(seed, "fixed"), []byte("fixed"), 0600); err != nil {
		t.Fatal(err)
	}
	docsGitT(t, seed, "add", "fixed")
	docsGitT(t, seed, "commit", "-qm", "fix")
	docsGitT(t, seed, "push", repo, "main")
	fix := docsGitT(t, repo, "rev-parse", "main")
	if err = retest(fix); err != nil {
		t.Fatal(err)
	}
	step("review")
	if w.Base != fix || w.Head != head || w.Candidate == head || w.Candidate == fix {
		t.Fatal("did not test the integrated submission")
	}
	step("validation")
}
