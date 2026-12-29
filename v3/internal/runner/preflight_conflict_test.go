package runner

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"mainworks.local/v3/internal/ledger"
	"mainworks.local/v3/internal/pgtest"
)

// Run with MW_REQUIRE_DATABASE_TESTS=1 go test ./internal/runner -run TestPreflightConflict -v
// Offline divergent histories on a disposable repository and PostgreSQL
// ledger, with a preflight that counts its invocations. Unchanged main and
// clean drift run the full preflight. A genuine conflict with current main
// returns the exact submission to its Builder without running it. The next
// Builder receives the reconciled repair checkout with the conflict, and its
// resolution runs the full preflight and the normal Test Runner gate.
func TestPreflightConflict(t *testing.T) {
	url := pgtest.URL(t)
	p, key := fixture(t)
	ctx := t.Context()
	s, err := ledger.Open(ctx, url, key)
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
	preview := func(id int64) ledger.Work {
		t.Helper()
		w, err := s.Preview(ctx, id)
		must(err)
		return w
	}
	counter := filepath.Join(t.TempDir(), "preflight-runs")
	runs := func() []string {
		t.Helper()
		b, err := os.ReadFile(counter)
		if os.IsNotExist(err) {
			return nil
		}
		must(err)
		return strings.Fields(string(b))
	}
	p.Builder = builderCommit
	p.TestRunner, p.Review, p.Validate = "true", "true", "true"
	p.Preflight = `printf '%s\n' "$MW_REVISION" >> ` + testShellQuote(counter)
	seed := filepath.Join(filepath.Dir(p.Repo), "seed")
	moveMain := func(file, content string) {
		t.Helper()
		must(os.WriteFile(filepath.Join(seed, file), []byte(content), 0600))
		batchGit(t, "-C", seed, "add", file)
		batchGit(t, "-C", seed, "-c", "user.email=test@localhost", "-c", "user.name=Test", "commit", "-qm", "Main moved: "+file)
		batchGit(t, "-C", seed, "push", "-q", p.Repo, "main")
	}
	t.Cleanup(func() { beforePreflightConflict = func() {} })
	// build runs one Builder step. When file is set, main moves after the
	// submission and before its preflight, like an outside merge would.
	build := func(id int64, file, content string) ledger.Result {
		t.Helper()
		moved := file == ""
		beforePreflightConflict = func() {
			if !moved {
				moved = true
				moveMain(file, content)
			}
		}
		r, err := p.Step(ctx, s, id)
		beforePreflightConflict = func() {}
		if err != nil || !moved {
			t.Fatalf("%v moved=%v %+v", err, moved, r)
		}
		return r
	}
	create := func(title, file string) int64 {
		t.Helper()
		w, err := s.Create(ctx, title, file, 1, 1)
		must(err)
		return w.ID
	}

	// Unchanged main: the full preflight runs on the exact submission.
	steady := create("steady", "steady.txt")
	r := build(steady, "", "")
	if got := runs(); r.Outcome != "passed" || len(got) != 1 || got[0] != r.Head {
		t.Fatal("unchanged main skipped the preflight", got, r)
	}
	if w := preview(steady); w.Stage != "queued" || w.Head != r.Head {
		t.Fatal(w)
	}

	// Clean drift: main moves without touching the submission. Nothing is
	// returned and the full preflight still runs.
	drift := create("drift", "drift.txt")
	r = build(drift, "other.txt", "main moved\n")
	if got := runs(); r.Outcome != "passed" || len(got) != 2 || got[1] != r.Head || mustBase(t, p) == r.Base {
		t.Fatal("clean drift skipped the preflight", got, r)
	}
	if w := preview(drift); w.Stage != "queued" || w.Conflicts != 0 {
		t.Fatal(w)
	}

	// A genuine conflict with current main: the exact submission returns to
	// its Builder with the path and its original base, and no preflight runs.
	conflicting := create("conflicting", "shared.txt")
	original := mustBase(t, p)
	r = build(conflicting, "shared.txt", "main version\n")
	tip := mustBase(t, p)
	if got := runs(); r.Outcome != "conflict" || len(got) != 2 || r.Base != original || r.Head == "" {
		t.Fatal("a known conflict ran the preflight", got, r)
	}
	w := preview(conflicting)
	if w.Stage != "rework" || w.Conflicts != 1 || w.Failures != 0 || w.Candidate != "" || w.Head != r.Head || w.Base != original ||
		!strings.Contains(w.Reason, "\n- shared.txt") || !strings.Contains(w.Reason, tip) || !strings.Contains(w.Reason, "Original submission base "+original) {
		t.Fatal("conflict not returned to the Builder", w)
	}
	prior := w.Head

	// The next Builder receives the prior submission reconciled onto current
	// main with the conflict exposed. Its resolution runs the full preflight.
	p.Builder = `test "$MW_PRIOR_SUBMISSION" = ` + prior + `
grep -qx shared.txt "$MW_REPAIR_CONFLICTS"
grep -q '^<<<<<<< ' shared.txt
printf '%s' "$MW_REASON" | grep -q shared.txt
printf 'resolved\n' > shared.txt
git add -A
git -c user.email=builder@localhost -c user.name=Builder commit -qm resolved`
	r = build(conflicting, "", "")
	if got := runs(); r.Outcome != "passed" || len(got) != 3 || got[2] != r.Head || r.Base != tip {
		t.Fatalf("repair did not run the full preflight %v %+v", got, r)
	}
	if got, _ := repairShow(p.Repo, r.Head, "shared.txt"); got != "resolved\n" {
		t.Fatalf("resolution lost: %q", got)
	}
	if w = preview(conflicting); w.Stage != "queued" || w.Failures != 0 {
		t.Fatal(w)
	}
	// The normal exact-candidate gates still run.
	if r, err := p.Step(ctx, s, conflicting); err != nil || r.Outcome != "passed" {
		t.Fatalf("%v %+v", err, r)
	}
	if w = preview(conflicting); w.Stage != "review" || w.Candidate == "" {
		t.Fatal(w)
	}
}

// A Git fault is neither a conflict nor a pass: the check reports nothing,
// records no outcome and leaves the full preflight to decide.
func TestPreflightConflictGitFault(t *testing.T) {
	p, _ := fixture(t)
	missing := strings.Repeat("1", 40)
	r := ledger.Result{Outcome: "retry", Base: strings.Repeat("2", 40), Head: missing}
	returned, err := p.preflightConflict(t.Context(), ledger.Assignment{}, &r)
	if returned || err != nil || r.Outcome != "retry" || !strings.Contains(r.Detail, "running the full preflight") {
		t.Fatal(returned, err, r)
	}
}
