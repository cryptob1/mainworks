package main

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"mainworks.local/v3/internal/ledger"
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

func TestRevalidateEscalatedLandsAndRefusesChangedHeadAndIntermittent(t *testing.T) {
	ctx := t.Context()
	dir := t.TempDir()
	repo := leadGitRepoWithMain(t, dir)
	flagFile := filepath.Join(dir, "fail-validate")
	countFile := filepath.Join(dir, "validate-count")
	if err := os.WriteFile(flagFile, []byte("fail"), 0600); err != nil {
		t.Fatal(err)
	}
	validateScript := fmt.Sprintf(`count=0
if [ -f %q ]; then count=$(cat %q); fi
count=$((count + 1))
echo "$count" > %q
if [ -f %q ]; then
  echo "--- FAIL: TestUnrelatedIntermittent"
  echo "    unrelated_test.go:42: transient network glitch"
  exit 1
fi
echo "validation ok"
`, countFile, countFile, countFile, flagFile)
	serveFile := filepath.Join(dir, "served-rev")
	deployScript := fmt.Sprintf("git rev-parse HEAD > %q; if [ -n \"$MW_OBSERVED_REVISION\" ]; then cat %q > \"$MW_OBSERVED_REVISION\"; fi", serveFile, serveFile)
	path, _ := leadProject(t, dir, map[string]any{
		"Builder":    "echo work >>submission; git add submission; git -c user.name=Test -c user.email=t@example.invalid commit -qm edit",
		"TestRunner": "test -f submission",
		"Review":     "test -f submission",
		"Validate":   validateScript,
		"Deploy":     deployScript,
		"Live":       fmt.Sprintf("cat %q > \"$MW_OBSERVED_REVISION\"", serveFile),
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
	stepTo := func(want string) {
		t.Helper()
		r, err := p.Automatic(ctx, s, w.ID)
		if err != nil {
			t.Fatalf("step to %s: %v", want, err)
		}
		w, err = s.Preview(ctx, w.ID)
		if err != nil {
			t.Fatalf("preview after %s: %v", want, err)
		}
		if want != "" && w.Stage != want {
			t.Fatalf("want %s, got %s (detail: %s)", want, w.Stage, r.Detail)
		}
	}
	// Reach validation, then fail validation 3 times so it parks & escalates,
	// and verify no automatic rerun happened (validation ran once per attempt).
	stepTo("queued")
	stepTo("review")
	stepTo("validation")
	for failNum := 1; failNum <= 3; failNum++ {
		stepTo("rework")
		// Must stay in rework with no automatic rerun of validation.
		data, err := os.ReadFile(countFile)
		if err != nil {
			t.Fatal(err)
		}
		if strings.TrimSpace(string(data)) != fmt.Sprint(failNum) {
			t.Fatalf("unexpected automatic rerun: validate ran %s times, want %d", strings.TrimSpace(string(data)), failNum)
		}
		if failNum < 3 {
			// Clear backoff so Builder can rebuild and reach validation again.
			w, err = s.Preview(ctx, w.ID)
			if err != nil {
				t.Fatal(err)
			}
			stepTo("queued")
			stepTo("review")
			stepTo("validation")
		}
	}
	// Clear any backoff so we can test immediately.
	w, err = s.Preview(ctx, w.ID)
	if err != nil {
		t.Fatal(err)
	}
	if w.Stage != "rework" || !w.Parked() {
		t.Fatalf("expected parked rework, got stage=%s failures=%d", w.Stage, w.Failures)
	}
	// Escalate via LeadDecision.
	if err := s.LeadDecision(ctx, w, false); err != nil {
		t.Fatal(err)
	}
	w, err = s.Preview(ctx, w.ID)
	if err != nil {
		t.Fatal(err)
	}
	// Refusal on stale epoch.
	if err := run([]string{"revalidate", fmt.Sprint(w.ID), fmt.Sprint(w.Epoch - 1), "stale epoch"}); err == nil {
		t.Fatal("accepted stale epoch")
	}
	// Refusal on changed head (main advances past recorded base, even if ancestor).
	origMain := docsGitT(t, repo, "rev-parse", "main")
	origTree := strings.TrimSpace(docsGitT(t, repo, "rev-parse", "main^{tree}"))
	commitCmd := exec.Command("git", "--git-dir", repo, "-c", "user.name=Test", "-c", "user.email=t@example.invalid", "commit-tree", origTree, "-p", origMain, "-m", "advance main")
	commitOut, err := commitCmd.Output()
	if err != nil {
		t.Fatal(err)
	}
	newMain := strings.TrimSpace(string(commitOut))
	docsGitT(t, repo, "update-ref", "refs/heads/main", newMain)
	if err := run([]string{"revalidate", fmt.Sprint(w.ID), fmt.Sprint(w.Epoch), "moved main"}); err == nil || !strings.Contains(err.Error(), "base") {
		t.Fatalf("expected refusal when main moved past base, got: %v", err)
	}
	// Restore main back to original base so revalidate can proceed.
	docsGitT(t, repo, "update-ref", "refs/heads/main", origMain)
	// Check intermittent item was filed once naming the test with failing output.
	st, err := s.State(ctx)
	if err != nil {
		t.Fatal(err)
	}
	intermittentItems := 0
	for _, item := range st.Work {
		if strings.Contains(item.Title, "TestUnrelatedIntermittent") || strings.Contains(item.Criteria, "TestUnrelatedIntermittent") {
			intermittentItems++
			t.Logf("found intermittent item %d: title=%q criteria=%q", item.ID, item.Title, item.Criteria)
		}
	}
	if intermittentItems != 1 {
		for _, item := range st.Work {
			t.Logf("work %d: title=%q stage=%s goal=%q", item.ID, item.Title, item.Stage, item.Goal)
		}
		for _, ev := range st.Events {
			if ev.Action == "failed" {
				t.Logf("failed event: stage=%s actor=%s detail=%q", ev.Stage, ev.Actor, ev.Detail)
			}
		}
		t.Fatalf("expected 1 intermittent item, got %d", intermittentItems)
	}
	// Remove failure flag, revalidate the escalated item, and land it.
	if err := os.Remove(flagFile); err != nil {
		t.Fatal(err)
	}
	if err := run([]string{"revalidate", fmt.Sprint(w.ID), fmt.Sprint(w.Epoch), "unrelated intermittent failure cleared"}); err != nil {
		t.Fatal(err)
	}
	w, err = s.Preview(ctx, w.ID)
	if err != nil {
		t.Fatal(err)
	}
	if w.Stage != "validation" {
		t.Fatalf("revalidate must not approve by itself, got stage=%s", w.Stage)
	}
	// Step validation -> approved -> merged -> released -> live.
	stepTo("approved")
	stepTo("merged")
	// Deployer writes serveFile when deploying.
	stepTo("released")
	stepTo("live")
	// Also check retest refusal message names the failed condition through CLI run().
	mainTip := docsGitT(t, repo, "rev-parse", "main")
	if err := run([]string{"retest", fmt.Sprint(w.ID), fmt.Sprint(w.Epoch), w.Head, mainTip, "note"}); err == nil || !strings.Contains(err.Error(), "repair already present in the failed candidate") {
		t.Fatalf("expected retest refusal naming repair-present condition, got: %v", err)
	}
	if err := run([]string{"retest", fmt.Sprint(w.ID), fmt.Sprint(w.Epoch - 1), w.Head, mainTip, "note"}); err == nil || !strings.Contains(err.Error(), "epoch mismatch") {
		t.Fatalf("expected CLI retest refusal naming epoch mismatch, got: %v", err)
	}
	if err := run([]string{"retest", fmt.Sprint(w.ID), fmt.Sprint(w.Epoch), "wrong-head", mainTip, "note"}); err == nil || !strings.Contains(err.Error(), "head mismatch") {
		t.Fatalf("expected CLI retest refusal naming head mismatch, got: %v", err)
	}
	if err := s.Retest(ctx, w, mainTip, "note"); err == nil || !strings.Contains(err.Error(), "stage") {
		t.Fatalf("expected ledger retest refusal naming stage condition, got: %v", err)
	}
}

func TestRevalidatePostReviewChecksCLI(t *testing.T) {
	ctx := t.Context()
	dir := t.TempDir()
	repo := leadGitRepoWithMain(t, dir)
	flagFile := filepath.Join(dir, "fail-live")
	if err := os.WriteFile(flagFile, []byte("fail"), 0600); err != nil {
		t.Fatal(err)
	}
	serveFile := filepath.Join(dir, "served-rev")
	baseRev := docsGitT(t, repo, "rev-parse", "main")
	if err := os.WriteFile(serveFile, []byte(baseRev+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	deployScript := fmt.Sprintf("git rev-parse HEAD > %q; if [ -n \"$MW_OBSERVED_REVISION\" ]; then cat %q > \"$MW_OBSERVED_REVISION\"; fi", serveFile, serveFile)
	rollbackScript := filepath.Join(dir, "rollback.sh")
	if err := os.WriteFile(rollbackScript, []byte("#!/bin/sh\necho \"$MW_REVISION\" > \"$MW_OBSERVED_REVISION\"\n"), 0700); err != nil {
		t.Fatal(err)
	}
	liveScript := fmt.Sprintf(`if [ -f %q ]; then
  echo "live check intermittent failure"
  exit 1
fi
cat %q > "$MW_OBSERVED_REVISION"
`, flagFile, serveFile)
	path, _ := leadProject(t, dir, map[string]any{
		"Builder":    "echo work >>submission; git add submission; git -c user.name=Test -c user.email=t@example.invalid commit -qm edit",
		"TestRunner": "test -f submission",
		"Review":     "test -f submission",
		"Validate":   "test -f submission",
		"RepairLive": true,
		"TestLanes":  2,
		"Rollback":   rollbackScript,
		"Deploy":     deployScript,
		"Live":       liveScript,
	})
	db := pgtest.URL(t)
	t.Setenv("MW_PROJECT", path)
	t.Setenv("MW_DATABASE_URL", db)
	p, s, err := runner.OpenBound(ctx, path, db)
	if err != nil {
		t.Fatal(err)
	}
	s.RepairLive = p.RepairLive
	defer s.Close()
	// First land a seed item so there is a distinct verified live revision for rollback.
	seed, err := s.Create(ctx, "seed feature", "keep seed", 1, 1)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(flagFile); err != nil {
		t.Fatal(err)
	}
	stepSeed := func(want string) {
		t.Helper()
		r, err := p.Automatic(ctx, s, seed.ID)
		if err != nil {
			t.Fatalf("seed step to %s: %v", want, err)
		}
		seed, err = s.Preview(ctx, seed.ID)
		if err != nil {
			t.Fatalf("seed preview after %s: %v", want, err)
		}
		if want != "" && seed.Stage != want {
			t.Fatalf("seed want %s, got %s (detail: %s)", want, seed.Stage, r.Detail)
		}
	}
	stepSeed("queued")
	stepSeed("review")
	stepSeed("validation")
	stepSeed("approved")
	stepSeed("merged")
	stepSeed("released")
	stepSeed("live")
	// Now enable failure flag and create the target item.
	if err := os.WriteFile(flagFile, []byte("fail"), 0600); err != nil {
		t.Fatal(err)
	}
	w, err := s.Create(ctx, "feature", "keep submission", 1, 1)
	if err != nil {
		t.Fatal(err)
	}
	stepTo := func(want string) {
		t.Helper()
		r, err := p.Automatic(ctx, s, w.ID)
		if err != nil {
			t.Fatalf("step to %s: %v", want, err)
		}
		w, err = s.Preview(ctx, w.ID)
		if err != nil {
			t.Fatalf("preview after %s: %v", want, err)
		}
		if want != "" && w.Stage != want {
			t.Fatalf("want %s, got %s (detail: %s)", want, w.Stage, r.Detail)
		}
	}
	// Advance to released stage, where live check fails, rolls back, and moves item to rework.
	stepTo("queued")
	stepTo("review")
	stepTo("validation")
	stepTo("approved")
	stepTo("merged")
	stepTo("released")
	stepTo("rework")
	cand := docsGitT(t, repo, "rev-parse", "main")
	if cand == "" || cand == w.Base {
		t.Fatalf("expected main (%s) to have advanced to merged candidate past base (%s)", cand, w.Base)
	}
	// Main has already moved to cand (past w.Base), so CLI revalidate must succeed.
	if tip := docsGitT(t, repo, "rev-parse", "main"); tip == w.Base {
		t.Fatalf("expected main (%s) to have advanced past base (%s)", tip, w.Base)
	}
	// If candidate is reverted on main, CLI revalidate must refuse.
	baseCommit := w.Base
	revertTree := strings.TrimSpace(docsGitT(t, repo, "rev-parse", baseCommit+"^{tree}"))
	revertCmd := exec.Command("git", "--git-dir", repo, "-c", "user.name=Test", "-c", "user.email=t@example.invalid", "commit-tree", revertTree, "-p", cand, "-m", "revert candidate")
	revertOut, err := revertCmd.Output()
	if err != nil {
		t.Fatal(err)
	}
	revertedMain := strings.TrimSpace(string(revertOut))
	docsGitT(t, repo, "update-ref", "refs/heads/main", revertedMain)
	if err := run([]string{"revalidate", fmt.Sprint(w.ID), fmt.Sprint(w.Epoch), "reverted candidate"}); err == nil || !strings.Contains(err.Error(), "merged revision") {
		t.Fatalf("expected refusal when merged candidate was reverted on main, got: %v", err)
	}
	// Restore main to cand and also test advancing main with an unrelated commit.
	docsGitT(t, repo, "update-ref", "refs/heads/main", cand)
	if err := os.Remove(flagFile); err != nil {
		t.Fatal(err)
	}
	// Advance main with an unrelated commit; candidate's changes are still on main.
	advTree := strings.TrimSpace(docsGitT(t, repo, "rev-parse", cand+"^{tree}"))
	advCmd := exec.Command("git", "--git-dir", repo, "-c", "user.name=Test", "-c", "user.email=t@example.invalid", "commit-tree", advTree, "-p", cand, "-m", "unrelated advance")
	advOut, err := advCmd.Output()
	if err != nil {
		t.Fatal(err)
	}
	advMain := strings.TrimSpace(string(advOut))
	docsGitT(t, repo, "update-ref", "refs/heads/main", advMain)
	// Revalidate via CLI run(): must transition rework -> released with Recheck=true, then pass live check -> live.
	if err := run([]string{"revalidate", fmt.Sprint(w.ID), fmt.Sprint(w.Epoch), "live check flake cleared"}); err != nil {
		t.Fatalf("CLI revalidate on live check failure failed: %v", err)
	}
	w, err = s.Preview(ctx, w.ID)
	if err != nil {
		t.Fatal(err)
	}
	if w.Stage != "released" || w.Candidate != cand || w.FailedRelease != "" || !w.Recheck {
		t.Fatalf("unexpected state after live check revalidate: stage=%s cand=%s failedRelease=%s recheck=%v", w.Stage, w.Candidate, w.FailedRelease, w.Recheck)
	}
	// Step released -> live.
	stepTo("live")
}

func TestRevalidateWithLeadPlanAndDoctorIncidentCLI(t *testing.T) {
	setupParked := func(t *testing.T) (string, *ledger.Store, ledger.Work, string, string) {
		t.Helper()
		ctx := t.Context()
		dir := t.TempDir()
		repo := leadGitRepoWithMain(t, dir)
		flagFile := filepath.Join(dir, "fail-validate")
		if err := os.WriteFile(flagFile, []byte("fail"), 0600); err != nil {
			t.Fatal(err)
		}
		validateScript := fmt.Sprintf(`if [ -f %q ]; then
  echo "--- FAIL: TestUnrelatedFlakeCLI"
  echo "    flake_test.go:19: intermittent failure"
  exit 1
fi
echo "validation ok"
`, flagFile)
		serveFile := filepath.Join(dir, "served-rev")
		deployScript := fmt.Sprintf("git rev-parse HEAD > %q; if [ -n \"$MW_OBSERVED_REVISION\" ]; then cat %q > \"$MW_OBSERVED_REVISION\"; fi", serveFile, serveFile)
		path, _ := leadProject(t, dir, map[string]any{
			"Builder":    "echo work >>submission; git add submission; git -c user.name=Test -c user.email=t@example.invalid commit -qm edit",
			"TestRunner": "test -f submission",
			"Review":     "test -f submission",
			"Validate":   validateScript,
			"Deploy":     deployScript,
			"Live":       fmt.Sprintf("cat %q > \"$MW_OBSERVED_REVISION\"", serveFile),
		})
		db := pgtest.URL(t)
		t.Setenv("MW_PROJECT", path)
		t.Setenv("MW_DATABASE_URL", db)
		p, s, err := runner.OpenBound(ctx, path, db)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { s.Close() })
		w, err := s.Create(ctx, "feature", "keep submission", 1, 1)
		if err != nil {
			t.Fatal(err)
		}
		stepTo := func(want string) {
			t.Helper()
			r, err := p.Automatic(ctx, s, w.ID)
			if err != nil {
				t.Fatalf("step to %s: %v", want, err)
			}
			w, err = s.Preview(ctx, w.ID)
			if err != nil {
				t.Fatalf("preview after %s: %v", want, err)
			}
			if want != "" && w.Stage != want {
				t.Fatalf("want %s, got %s (detail: %s)", want, w.Stage, r.Detail)
			}
		}
		stepTo("queued")
		stepTo("review")
		stepTo("validation")
		for failNum := 1; failNum <= 3; failNum++ {
			stepTo("rework")
			if failNum < 3 {
				stepTo("queued")
				stepTo("review")
				stepTo("validation")
			}
		}
		w, err = s.Preview(ctx, w.ID)
		if err != nil {
			t.Fatal(err)
		}
		if w.Stage != "rework" || !w.Parked() {
			t.Fatalf("expected parked rework, got stage=%s failures=%d", w.Stage, w.Failures)
		}
		return repo, s, w, flagFile, path
	}

	t.Run("lead_plan", func(t *testing.T) {
		ctx := t.Context()
		_, s, w, flagFile, _ := setupParked(t)
		action, err := s.LeadFollowUp(ctx, w, ledger.FollowUpAnswer{
			Action:     "retry",
			Diagnosis:  "Validation failed on an unrelated intermittent test.",
			Correction: "Do not modify the candidate.",
			Regression: "Re-run validation on the unchanged candidate.",
			Revision:   w.Head,
		})
		if err != nil {
			t.Fatal(err)
		}
		if action != "retry-authorized" {
			t.Fatalf("expected retry-authorized, got %q", action)
		}
		w, err = s.Preview(ctx, w.ID)
		if err != nil {
			t.Fatal(err)
		}
		if w.LeadPlan == nil {
			t.Fatal("expected active LeadPlan")
		}
		if err := os.Remove(flagFile); err != nil {
			t.Fatal(err)
		}
		if err := run([]string{"revalidate", fmt.Sprint(w.ID), fmt.Sprint(w.Epoch), "revalidate after Lead plan"}); err != nil {
			t.Fatalf("CLI revalidate with Lead plan failed: %v", err)
		}
		w, err = s.Preview(ctx, w.ID)
		if err != nil {
			t.Fatal(err)
		}
		if w.Stage != "validation" {
			t.Fatalf("revalidate must not approve by itself, got stage=%s", w.Stage)
		}
	})

	t.Run("doctor_incident", func(t *testing.T) {
		ctx := t.Context()
		_, s, w, flagFile, _ := setupParked(t)
		if err := s.DoctorEscalate(ctx, w, "flake-incident"); err != nil {
			t.Fatal(err)
		}
		if err := os.Remove(flagFile); err != nil {
			t.Fatal(err)
		}
		if err := run([]string{"revalidate", fmt.Sprint(w.ID), fmt.Sprint(w.Epoch), "revalidate after Doctor incident"}); err != nil {
			t.Fatalf("CLI revalidate with Doctor incident failed: %v", err)
		}
		w, err := s.Preview(ctx, w.ID)
		if err != nil {
			t.Fatal(err)
		}
		if w.Stage != "validation" {
			t.Fatalf("revalidate must not approve by itself, got stage=%s", w.Stage)
		}
	})

	t.Run("post_review_parked", func(t *testing.T) {
		ctx := t.Context()
		dir := t.TempDir()
		repo := leadGitRepoWithMain(t, dir)
		testCountFile := filepath.Join(dir, "test-count")
		testFlagFile := filepath.Join(dir, "fail-test")
		if err := os.WriteFile(testFlagFile, []byte("fail"), 0600); err != nil {
			t.Fatal(err)
		}
		testScript := fmt.Sprintf(`count=0
if [ -f %q ]; then count=$(cat %q); fi
count=$((count + 1))
echo "$count" > %q
if [ -f %q ] && [ "$count" -le 2 ]; then
  echo "early test failure $count"
  exit 1
fi
test -f submission
`, testCountFile, testCountFile, testCountFile, testFlagFile)
		liveCountFile := filepath.Join(dir, "live-count")
		liveFlagFile := filepath.Join(dir, "fail-live")
		if err := os.WriteFile(liveFlagFile, []byte("fail"), 0600); err != nil {
			t.Fatal(err)
		}
		serveFile := filepath.Join(dir, "served-rev")
		baseRev := docsGitT(t, repo, "rev-parse", "main")
		if err := os.WriteFile(serveFile, []byte(baseRev+"\n"), 0600); err != nil {
			t.Fatal(err)
		}
		deployScript := fmt.Sprintf("git rev-parse HEAD > %q; if [ -n \"$MW_OBSERVED_REVISION\" ]; then cat %q > \"$MW_OBSERVED_REVISION\"; fi", serveFile, serveFile)
		rollbackScript := filepath.Join(dir, "rollback.sh")
		if err := os.WriteFile(rollbackScript, []byte("#!/bin/sh\necho \"$MW_REVISION\" > \"$MW_OBSERVED_REVISION\"\n"), 0700); err != nil {
			t.Fatal(err)
		}
		liveScript := fmt.Sprintf(`count=0
if [ -f %q ]; then count=$(cat %q); fi
count=$((count + 1))
echo "$count" > %q
if [ -f %q ]; then
  echo "live check intermittent failure"
  exit 1
fi
cat %q > "$MW_OBSERVED_REVISION"
`, liveCountFile, liveCountFile, liveCountFile, liveFlagFile, serveFile)
		path, _ := leadProject(t, dir, map[string]any{
			"Builder":    "echo work >>submission; git add submission; git -c user.name=Test -c user.email=t@example.invalid commit -qm edit",
			"TestRunner": testScript,
			"Review":     "test -f submission",
			"Validate":   "test -f submission",
			"RepairLive": true,
			"TestLanes":  2,
			"Rollback":   rollbackScript,
			"Deploy":     deployScript,
			"Live":       liveScript,
		})
		db := pgtest.URL(t)
		t.Setenv("MW_PROJECT", path)
		t.Setenv("MW_DATABASE_URL", db)
		p, s, err := runner.OpenBound(ctx, path, db)
		if err != nil {
			t.Fatal(err)
		}
		s.RepairLive = p.RepairLive
		defer s.Close()
		// Land a seed item so there is a distinct verified live revision for rollback.
		seed, err := s.Create(ctx, "seed feature", "keep seed", 1, 1)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(testCountFile, []byte("2\n"), 0600); err != nil {
			t.Fatal(err)
		}
		if err := os.Remove(liveFlagFile); err != nil {
			t.Fatal(err)
		}
		stepItem := func(id int64, want string) ledger.Work {
			t.Helper()
			r, err := p.Automatic(ctx, s, id)
			if err != nil {
				t.Fatalf("step %d to %s: %v", id, want, err)
			}
			w, err := s.Preview(ctx, id)
			if err != nil {
				t.Fatalf("preview %d after %s: %v", id, want, err)
			}
			if want != "" && w.Stage != want {
				t.Fatalf("step %d want %s, got %s (detail: %s)", id, want, w.Stage, r.Detail)
			}
			return w
		}
		for _, st := range []string{"queued", "review", "validation", "approved", "merged", "released", "live"} {
			stepItem(seed.ID, st)
		}
		// Reset test counter and enable live failure flag for the target item.
		if err := os.WriteFile(testCountFile, []byte("0\n"), 0600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(liveFlagFile, []byte("fail"), 0600); err != nil {
			t.Fatal(err)
		}
		w, err := s.Create(ctx, "feature", "keep submission", 1, 1)
		if err != nil {
			t.Fatal(err)
		}
		// Fail Test Runner twice so Failures == 2, then pass on 3rd attempt.
		for failNum := 1; failNum <= 2; failNum++ {
			stepItem(w.ID, "queued")
			stepItem(w.ID, "rework")
		}
		// 3rd attempt passes through review, validation, merge, deploy, then fails live check -> Failures == 3 (parked).
		for _, st := range []string{"queued", "review", "validation", "approved", "merged", "released", "rework"} {
			stepItem(w.ID, st)
		}
		w, err = s.Preview(ctx, w.ID)
		if err != nil {
			t.Fatal(err)
		}
		if w.Stage != "rework" || w.Failures < 3 || !w.Parked() {
			t.Fatalf("expected parked rework after live check failure, got stage=%s failures=%d parked=%v", w.Stage, w.Failures, w.Parked())
		}
		if err := s.LeadDecision(ctx, w, false); err != nil {
			t.Fatal(err)
		}
		w, err = s.Preview(ctx, w.ID)
		if err != nil {
			t.Fatal(err)
		}
		cand := docsGitT(t, repo, "rev-parse", "main")
		if err := os.Remove(liveFlagFile); err != nil {
			t.Fatal(err)
		}
		if err := run([]string{"revalidate", fmt.Sprint(w.ID), fmt.Sprint(w.Epoch), "live flake cleared on parked item"}); err != nil {
			t.Fatalf("CLI revalidate on parked released item failed: %v", err)
		}
		w, err = s.Preview(ctx, w.ID)
		if err != nil {
			t.Fatal(err)
		}
		if w.Stage != "released" || w.Candidate != cand || w.FailedRelease != "" || !w.Recheck || w.Failures >= 3 || w.Parked() {
			t.Fatalf("unexpected state after CLI revalidate on parked released item: stage=%s cand=%s failedRelease=%s recheck=%v failures=%d parked=%v", w.Stage, w.Candidate, w.FailedRelease, w.Recheck, w.Failures, w.Parked())
		}
		// Automatic dispatch must claim and rerun the live check without approving by itself, then land.
		stepItem(w.ID, "live")
	})
}
