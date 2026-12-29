package runner

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"mainworks.local/v3/internal/ledger"
)

// Repairs of an accepted submission, on disposable synthetic Git fixtures:
// a prior implementation, then main advances, then a tiny deliberate fix.

const repairCommitCmd = "git -c user.email=b@local -c user.name=b commit -qm"

const repairFirstBuild = `printf 'def impl(): return 42\n' > impl.py
printf 'def test(): pass\n' > test.py
git add -A
` + repairCommitCmd + ` item`

// repairMainCommit pushes one synthetic commit to main and returns it.
func repairMainCommit(t *testing.T, repo, script string) string {
	t.Helper()
	work := filepath.Join(t.TempDir(), "main")
	run := func(dir string, args ...string) string {
		t.Helper()
		cmd := exec.Command(args[0], args[1:]...)
		cmd.Dir = dir
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("%v: %s: %v", args, out, err)
		}
		return strings.TrimSpace(string(out))
	}
	run("", "git", "clone", "-q", repo, work)
	run(work, "/bin/sh", "-ec", script)
	run(work, "git", "add", "-A")
	run(work, "git", "-c", "user.email=main@local", "-c", "user.name=main", "-c", "commit.gpgsign=false", "commit", "-qm", "main moves")
	run(work, "git", "push", "-q", "origin", "HEAD:main")
	return run(work, "git", "rev-parse", "HEAD")
}

func repairShow(repo, rev, path string) (string, bool) {
	out, err := exec.Command("git", "--git-dir="+repo, "show", rev+":"+path).Output()
	return string(out), err == nil
}

func repairChanged(t *testing.T, repo, from, to string) []string {
	t.Helper()
	out, err := exec.Command("git", "--git-dir="+repo, "diff", "--name-only", from, to).Output()
	if err != nil {
		t.Fatal(err)
	}
	return strings.Fields(string(out))
}

// repairParents lists the parents of a submitted commit.
func repairParents(t *testing.T, repo, rev string) []string {
	t.Helper()
	out, err := exec.Command("git", "--git-dir="+repo, "rev-list", "--parents", "-n", "1", rev).Output()
	if err != nil {
		t.Fatal(err)
	}
	return strings.Fields(string(out))[1:]
}

// repairPrior submits the first implementation and returns the repair
// assignment the ledger hands out after that submission was rejected.
func repairPrior(t *testing.T, before, first string) (Project, ledger.Assignment, string) {
	t.Helper()
	p, _ := fixture(t)
	if before != "" {
		repairMainCommit(t, p.Repo, before)
	}
	a := ledger.Assignment{Work: ledger.Work{ID: 41, Title: "Impl", Criteria: "Return 42", Stage: "building"}}
	r, err := repairRun(t, p, a, first)
	if err != nil {
		t.Fatalf("first build: %v: %s", err, r.Detail)
	}
	// The ledger accepted the handoff, as Step does after Finish.
	if err = os.RemoveAll(p.recovery(a.ID)); err != nil {
		t.Fatal(err)
	}
	a.Head, a.Reason = r.Head, "Review: the test misses the edge case"
	a.Epoch++
	return p, a, r.Head
}

func repairRun(t *testing.T, p Project, a ledger.Assignment, script string) (ledger.Result, error) {
	t.Helper()
	p.Builder = script
	r := ledger.Result{Outcome: "retry"}
	err := p.execute(t.Context(), a, &r)
	return r, err
}

// repairAttempts runs a repair and, when resume is set, expects the first
// attempt to be interrupted and resumes it with the next epoch.
func repairAttempts(t *testing.T, p Project, a ledger.Assignment, repair, resume string) (ledger.Result, error) {
	t.Helper()
	r, err := repairRun(t, p, a, repair)
	if resume == "" {
		return r, err
	}
	if err == nil || r.Outcome != "retry" {
		t.Fatalf("expected an interruption, got %v %+v", err, r)
	}
	a.Epoch++
	return repairRun(t, p, a, resume)
}

// The repair keeps the item implementation, adds the deliberate fix and
// builds on the newer main, for native and patch-based launchers alike.
func TestRepairReconcilesPriorSubmission(t *testing.T) {
	patch := filepath.Join(t.TempDir(), "edge.patch")
	if err := os.WriteFile(patch, []byte("diff --git a/test.py b/test.py\n--- a/test.py\n+++ b/test.py\n@@ -1 +1,2 @@\n def test(): pass\n+# edge case\n"), 0600); err != nil {
		t.Fatal(err)
	}
	patchCommit := "git -c user.email=b@local -c user.name=b commit -qam"
	for _, tc := range []struct {
		name, repair, resume, fails string
	}{
		// A full-submission launcher commits the whole tree.
		{name: "native", repair: "printf '# edge case\\n' >> test.py\ngit add -A\n" + repairCommitCmd + " repair"},
		// An incremental-patch launcher applies and commits only its tiny fix.
		{name: "patch", repair: "git apply " + testShellQuote(patch) + "\n" + patchCommit + " repair"},
		// An interrupted repair resumes from its saved edits on the same base.
		{name: "interrupted", repair: "printf '# edge case\\n' >> test.py\nexit 75", resume: "test \"$MW_RESUMED\" = 1\ngit add -A\n" + repairCommitCmd + " resumed"},
		// An interrupted patch launcher commits tracked changes only, so the
		// resumed checkout must stage the prior implementation again.
		{name: "interrupted-patch", repair: "git apply " + testShellQuote(patch) + "\nexit 75", resume: "test \"$MW_RESUMED\" = 1\n" + patchCommit + " resumed"},
		// Resubmitting the reconciliation alone is not a repair.
		{name: "unchanged", repair: repairCommitCmd + " same", fails: "no repair commit"},
		// Neither is leaving the checkout without a commit.
		{name: "no-commit", repair: "true", fails: "made no commit"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p, a, prior := repairPrior(t, "", repairFirstBuild)
			base := repairMainCommit(t, p.Repo, `printf 'Synthetic invoice demo\nmain line\n' > README`)
			check := "test \"$MW_PRIOR_SUBMISSION\" = " + prior + `
test -d "$HOME/previous"
test "$(git rev-parse HEAD)" = "$MW_REPAIR_START"
test "$(cat impl.py)" = 'def impl(): return 42'
grep -qx 'main line' README
`
			resume := ""
			if tc.resume != "" {
				resume = check + tc.resume
			}
			r, err := repairAttempts(t, p, a, check+tc.repair, resume)
			if tc.fails != "" {
				if err == nil || r.Outcome != "failed" || !strings.Contains(err.Error(), tc.fails) {
					t.Fatalf("expected %q failure, got %v %+v", tc.fails, err, r)
				}
				return
			}
			if err != nil {
				t.Fatalf("repair failed %v: %s", err, r.Detail)
			}
			if r.Base != base {
				t.Fatalf("repair built on %s, want current main %s", r.Base, base)
			}
			for name, data := range map[string]string{
				"impl.py": "def impl(): return 42\n",
				"test.py": "def test(): pass\n# edge case\n",
				"README":  "Synthetic invoice demo\nmain line\n",
			} {
				if got, _ := repairShow(p.Repo, r.Head, name); got != data {
					t.Errorf("%s at the submission is %q, want %q", name, got, data)
				}
			}
			if got := repairChanged(t, p.Repo, base, r.Head); !slices.Equal(got, []string{"impl.py", "test.py"}) {
				t.Errorf("submitted diff %v lost the item implementation or the repair", got)
			}
			if got := repairParents(t, p.Repo, r.Head); !slices.Equal(got, []string{base}) {
				t.Errorf("submission parents %v, want only current main %s", got, base)
			}
		})
	}
}

// A resumed repair stages the prior work again from Git rather than from the
// saved edits, so files the recovery filters skip survive and deliberate
// deletions of prior files stay deleted.
func TestRepairResumeKeepsPriorWork(t *testing.T) {
	p, a, _ := repairPrior(t, "", `printf 'PORT=8080\n' > .env.example
printf 'def impl(): return 42\n' > impl.py
printf 'def test(): pass\n' > test.py
printf 'old\n' > old.py
git add -A
git add -f .env.example
`+repairCommitCmd+` item`)
	base := repairMainCommit(t, p.Repo, `printf 'Synthetic invoice demo\nmain line\n' > README`)
	r, err := repairAttempts(t, p, a, `printf '# edge case\n' >> test.py
rm old.py
exit 75`, `test "$MW_RESUMED" = 1
test ! -e old.py
test "$(cat .env.example)" = PORT=8080
git -c user.email=b@local -c user.name=b commit -qam resumed`)
	if err != nil || r.Base != base {
		t.Fatalf("resume failed %v: %s", err, r.Detail)
	}
	if got := repairChanged(t, p.Repo, base, r.Head); !slices.Equal(got, []string{".env.example", "impl.py", "test.py"}) {
		t.Errorf("submitted diff %v lost prior work or revived a deleted file", got)
	}
	if got, _ := repairShow(p.Repo, r.Head, "test.py"); got != "def test(): pass\n# edge case\n" {
		t.Errorf("repair edit lost: %q", got)
	}
}

// Conflicts are exposed to the Builder and an unresolved one never submits.
func TestRepairExposesConflicts(t *testing.T) {
	first := `printf 'prior\n' > README
printf 'def impl(): return 42\n' > impl.py
git add -A
` + repairCommitCmd + ` item`
	example := "Example:\n<<<<<<< HEAD\nours\n=======\ntheirs\n>>>>>>> feature\n"
	for _, tc := range []struct {
		name, repair, resume, want string
	}{
		{name: "resolved", repair: `test -s "$MW_REPAIR_CONFLICTS"
grep -qx README "$MW_REPAIR_CONFLICTS"
grep -q '^<<<<<<< ' README
grep -qx ">>>>>>> $MW_PRIOR_SUBMISSION" README
printf 'prior and main\n' > README
git add -A
` + repairCommitCmd + ` resolve`, want: "prior and main\n"},
		// A resolution may legitimately contain a conflict marker example.
		{name: "example", repair: "printf '%s' " + testShellQuote(example) + " > README\ngit add -A\n" + repairCommitCmd + " resolve", want: example},
		// An interrupted resolution resumes with the resolved path staged.
		{name: "resumed", repair: "printf 'prior and main\\n' > README\nexit 75", resume: "test \"$MW_RESUMED\" = 1\ntest -s \"$MW_REPAIR_CONFLICTS\"\ngit -c user.email=b@local -c user.name=b commit -qam resumed", want: "prior and main\n"},
		// Committing the markers is never a resolution.
		{name: "unresolved", repair: "git add -A\n" + repairCommitCmd + " markers"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p, a, prior := repairPrior(t, "", first)
			base := repairMainCommit(t, p.Repo, `printf 'main\n' > README`)
			r, err := repairAttempts(t, p, a, tc.repair, tc.resume)
			if tc.want == "" {
				if err == nil || r.Outcome != "failed" || !strings.Contains(err.Error(), "README") {
					t.Fatalf("unresolved conflict submitted: %v %+v", err, r)
				}
				var c checkpoint
				b, err := os.ReadFile(filepath.Join(p.recovery(a.ID), "checkpoint.json"))
				if err == nil {
					err = json.Unmarshal(b, &c)
				}
				if err != nil || c.Prior != prior || !slices.Equal(c.Conflicts, []string{"README"}) {
					t.Fatalf("checkpoint lost the repair state: %s %v", b, err)
				}
				return
			}
			if err != nil {
				t.Fatalf("repair failed %v: %s", err, r.Detail)
			}
			if got, _ := repairShow(p.Repo, r.Head, "README"); r.Base != base || got != tc.want {
				t.Fatalf("resolution lost: base %s README %q", r.Base, got)
			}
			if got, ok := repairShow(p.Repo, r.Head, "impl.py"); !ok || got != "def impl(): return 42\n" || !slices.Equal(repairParents(t, p.Repo, r.Head), []string{base}) {
				t.Fatalf("prior implementation lost: %q", got)
			}
		})
	}
}

// Prior deletions stay deleted, changes already on main merge cleanly and
// newer main content is never overwritten by the stale submission.
func TestRepairKeepsDeletionsAndMain(t *testing.T) {
	p, a, _ := repairPrior(t, `printf 'old\n' > obsolete`, `git rm -q obsolete
printf 'def impl(): return 42\n' > impl.py
git add -A
`+repairCommitCmd+` item`)
	base := repairMainCommit(t, p.Repo, `printf 'def impl(): return 42\n' > impl.py
printf 'Synthetic invoice demo\nmain line\n' > README`)
	r, err := repairRun(t, p, a, `test ! -e obsolete
grep -qx 'main line' README
printf 'def test(): pass\n' > test.py
git add -A
`+repairCommitCmd+` repair`)
	if err != nil || r.Base != base {
		t.Fatalf("repair failed %v: %s", err, r.Detail)
	}
	if _, ok := repairShow(p.Repo, r.Head, "obsolete"); ok {
		t.Error("intentional deletion was reverted")
	}
	if got, _ := repairShow(p.Repo, r.Head, "README"); got != "Synthetic invoice demo\nmain line\n" {
		t.Errorf("newer main overwritten: %q", got)
	}
	if got := repairChanged(t, p.Repo, base, r.Head); !slices.Equal(got, []string{"obsolete", "test.py"}) || !slices.Equal(repairParents(t, p.Repo, r.Head), []string{base}) {
		t.Errorf("submitted diff %v", got)
	}
}

// A prior submission that already landed on main is not merged again.
func TestRepairAfterPriorLanded(t *testing.T) {
	p, a, prior := repairPrior(t, "", repairFirstBuild)
	if out, err := exec.Command("git", "--git-dir="+p.Repo, "update-ref", "refs/heads/main", prior).CombinedOutput(); err != nil {
		t.Fatalf("%s: %v", out, err)
	}
	r, err := repairRun(t, p, a, `test "$MW_REPAIR_START" = "$MW_BASE"
test "$(git rev-parse HEAD)" = "$MW_BASE"
printf '# edge case\n' >> test.py
git add -A
`+repairCommitCmd+` repair`)
	if err != nil || r.Base != prior {
		t.Fatalf("repair failed %v: %s", err, r.Detail)
	}
	if got := repairChanged(t, p.Repo, prior, r.Head); !slices.Equal(got, []string{"test.py"}) {
		t.Errorf("submitted diff %v", got)
	}
	if got := repairParents(t, p.Repo, r.Head); !slices.Equal(got, []string{prior}) {
		t.Errorf("submission parents %v, want %s", got, prior)
	}
}

// A stopped attempt with no edits must not keep testing a base that main
// has already repaired. Actual edits still belong to the original tree.
func TestResumeMovingMain(t *testing.T) {
	for _, tc := range []string{"empty", "legacy-repair", "active", "edited", "rehearsal"} {
		t.Run(tc, func(t *testing.T) {
			p, a, prior := repairPrior(t, "", repairFirstBuild)
			if tc == "active" {
				a.Head = ""
			}
			ctx := t.Context()
			c, resume, err := p.prepare(ctx, a)
			if err != nil || resume {
				t.Fatalf("first prepare: %v %v", resume, err)
			}
			root := p.recovery(a.ID)
			tree := filepath.Join(root, "tree")
			if tc == "edited" {
				if err := os.Remove(filepath.Join(tree, "impl.py")); err != nil {
					t.Fatal(err)
				}
			}
			if tc != "active" {
				if err := c.capture(ctx, p.Repo, root); err != nil {
					t.Fatal(err)
				}
			}
			if tc == "legacy-repair" {
				// Older checkpoints only bound the prior submission in the brief.
				c = checkpoint{Base: c.Base, Brief: c.Brief, Reason: c.Reason}
				if err := c.save(root); err != nil {
					t.Fatal(err)
				}
			}
			if tc == "rehearsal" {
				a.RehearsalBase = c.Base
			}
			moved := repairMainCommit(t, p.Repo, "echo repaired > fix")
			a.Epoch++
			got, resume, err := p.prepare(ctx, a)
			if tc == "rehearsal" {
				if err == nil || !strings.Contains(err.Error(), "rehearsal main changed") {
					t.Fatal("rehearsal must stay pinned", err)
				}
				return
			}
			if err != nil || !resume || got.Reason != c.Reason {
				t.Fatalf("resume: %v %v %q", resume, err, got.Reason)
			}
			data, err := os.ReadFile(filepath.Join(tree, "impl.py"))
			if tc == "edited" {
				if got.Base != c.Base || !os.IsNotExist(err) {
					t.Fatal("lost saved deletion or changed its base", got.Base, err)
				}
				return
			}
			if got.Base != moved {
				t.Fatalf("empty checkpoint kept %s, want %s", got.Base, moved)
			}
			if b, err := os.ReadFile(filepath.Join(tree, "fix")); err != nil || string(b) != "repaired\n" {
				t.Fatal("missing repair on main", err)
			}
			if a.Head != "" && (got.Prior != prior || got.Start != moved || string(data) != "def impl(): return 42\n") {
				t.Fatal("lost prior implementation", got.Prior, got.Start, err)
			}
		})
	}
}

// Old main contained a file removed during a rewrite. A repair must never
// stage it just because Git now finds an ancestor before the original base.
func TestRepairAfterMainRewrite(t *testing.T) {
	for _, conflict := range []bool{false, true} {
		name := "resume"
		first := "rm obsolete\n" + repairFirstBuild
		if conflict {
			name = "conflict"
			first = "echo prior > README\n" + first
		}
		t.Run(name, func(t *testing.T) {
			p, a, prior := repairPrior(t, "echo old > retired-only; echo del > obsolete", first)
			old := repairParents(t, p.Repo, prior)[0]
			common := repairParents(t, p.Repo, old)[0]
			if out, err := exec.Command("git", "--git-dir="+p.Repo, "update-ref", "refs/heads/main", common, old).CombinedOutput(); err != nil {
				t.Fatalf("%v: %s", err, out)
			}
			current := repairMainCommit(t, p.Repo, "echo main > README; echo del > obsolete")
			a.Base, a.SubmissionBase = current, old
			check := `test ! -e retired-only && test ! -e obsolete && test -f impl.py || exit 1
`
			resume := `test "$MW_RESUMED" = 1 || exit 1
git add -A
` + repairCommitCmd + " resumed"
			if conflict {
				check += `grep -Fx README "$MW_REPAIR_CONFLICTS" || exit 1
grep -Fx ">>>>>>> $MW_PRIOR_SUBMISSION" README || exit 1
echo resolved > README
`
			}
			r, err := repairAttempts(t, p, a, check+"echo fix >> test.py\nexit 75", resume)
			if err != nil {
				t.Fatalf("%v: %s", err, r.Detail)
			}
			want := []string{"impl.py", "obsolete", "test.py"}
			if conflict {
				want = append([]string{"README"}, want...)
			}
			if got := repairChanged(t, p.Repo, current, r.Head); !slices.Equal(got, want) {
				t.Fatalf("changed %v, want %v", got, want)
			}
			if got := repairParents(t, p.Repo, r.Head); !slices.Equal(got, []string{current}) {
				t.Fatalf("unexpected parents %v", got)
			}
		})
	}
}
