package main

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"mainworks.local/v3/internal/launcher"
	"mainworks.local/v3/internal/ledger"
	"mainworks.local/v3/internal/pgtest"
	"mainworks.local/v3/internal/runner"
)

// launchersFixture builds a disposable bare repository bound to a project
// whose Builder and Code Reviewer commands run private copies of the
// launchers, an engine directory holding this engine's released copies, and
// returns everything the switch tests need.
func launchersFixture(t *testing.T, ctx context.Context, db string) (boundPath, engineDir, forkDir, key string, closeStore func()) {
	t.Helper()
	root := t.TempDir()
	repo := filepath.Join(root, "repo")
	inRepo := root
	git := func(args ...string) string {
		cmd := exec.Command("git", args...)
		cmd.Dir = inRepo
		cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1", "GIT_AUTHOR_NAME=T", "GIT_AUTHOR_EMAIL=t@example.invalid", "GIT_COMMITTER_NAME=T", "GIT_COMMITTER_EMAIL=t@example.invalid"}
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %s", args, out)
		}
		return strings.TrimSpace(string(out))
	}
	git("init", "--bare", "-b", "main", repo)
	inRepo = repo
	tree := git("mktree")
	base := git("commit-tree", tree, "-m", "base")
	git("update-ref", "refs/heads/main", base)

	// The released copies beside this fixture engine, and forked copies with
	// the same names but different content in the private directory.
	engineDir = filepath.Join(root, "bin")
	forkDir = filepath.Join(root, "private-launchers")
	for _, dir := range []string{engineDir, forkDir} {
		if err := os.MkdirAll(dir, 0700); err != nil {
			t.Fatal(err)
		}
	}
	for _, name := range []string{launcher.BuilderName, launcher.ReviewName} {
		if err := os.WriteFile(filepath.Join(engineDir, name), []byte("#!/bin/sh\n# released "+name+" for "+t.Name()+"\n"), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(forkDir, name), []byte("#!/bin/sh\n# installation fork of "+name+" (work 6402)\n"), 0700); err != nil {
			t.Fatal(err)
		}
	}
	p := runner.Project{
		Repo:       repo,
		Seconds:    600,
		Builder:    "python3 -IB " + filepath.Join(forkDir, launcher.BuilderName) + " && echo built > \"$MW_CRITERIA\"",
		TestRunner: "exit 0",
		Review:     `REVIEWER_ADAPTER="python3 -IB /opt/adapters/model" python3 -IB ` + filepath.Join(forkDir, launcher.ReviewName),
		Validate:   "exit 0",
		Deploy:     "exit 0",
		Live:       "exit 0",
	}
	data, err := json.Marshal(p)
	if err != nil {
		t.Fatal(err)
	}
	boundPath = filepath.Join(root, "project.json")
	if err = os.WriteFile(boundPath, data, 0600); err != nil {
		t.Fatal(err)
	}
	_, key, err = runner.Load(boundPath)
	if err != nil {
		t.Fatal(err)
	}
	s, err := ledger.Open(ctx, db, key)
	if err != nil {
		t.Fatal(err)
	}
	if err = s.Bind(ctx, repo); err != nil {
		t.Fatal(err)
	}
	if err = s.Pause(ctx, true); err != nil {
		t.Fatal(err)
	}
	return boundPath, engineDir, forkDir, key, s.Close
}

// mustOut runs fn through the package captureStdout helper and fails when
// the command itself fails.
func mustOut(t *testing.T, fn func() error) string {
	t.Helper()
	out, err := captureStdout(t, fn)
	if err != nil {
		t.Fatalf("command failed: %v; output:\n%s", err, out)
	}
	return out
}

func TestReleaseLaunchersPreviewApplyRollback(t *testing.T) {
	db := pgtest.URL(t)
	ctx := t.Context()
	boundPath, engineDir, forkDir, key, closeStore := launchersFixture(t, ctx, db)
	defer closeStore()
	defer func(orig func() string) { launcherDir = orig }(launcherDir)
	engine := func() string { return engineDir }
	launcherDir = engine
	t.Setenv("MW_PROJECT", boundPath)
	t.Setenv("MW_DATABASE_URL", db)

	// The preview is read-only: it names both forks and shows the exact
	// commands the switch would write, without touching the ledger.
	out := mustOut(t, func() error { return releaseLaunchers(nil) })
	for _, want := range []string{forkDir, launcher.BuilderName, launcher.ReviewName, "would become", "transactional"} {
		if !strings.Contains(out, want) {
			t.Fatal("preview lacks", want, out)
		}
	}
	// Apply: one transactional policy change with the previous commands
	// recorded beside the new project file.
	nextPath := strings.TrimSuffix(boundPath, ".json") + "-released.json"
	out = mustOut(t, func() error { return releaseLaunchers([]string{"apply"}) })
	for _, want := range []string{nextPath, "rollback"} {
		if !strings.Contains(out, want) {
			t.Fatal("apply output lacks", want, out)
		}
	}
	if _, err := os.Stat(nextPath + previousSuffix); err != nil {
		t.Fatal("the previous commands are not recorded for rollback:", err)
	}
	next, nextKey, err := runner.Load(nextPath)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(next.Builder, engineDir) || !strings.Contains(next.Review, engineDir) || strings.Contains(next.Builder, forkDir) {
		t.Fatalf("the switched commands do not run the released launchers: %q / %q", next.Builder, next.Review)
	}
	if nextKey == key {
		t.Fatal("the switch did not change the policy key")
	}
	// The ledger is bound to the new policy; a store opened with the old key
	// refuses, so no worker can keep dispatching the forked commands.
	s2, err := ledger.Open(ctx, db, nextKey)
	if err != nil {
		t.Fatal(err)
	}
	defer s2.Close()
	if _, err = s2.State(ctx); err != nil {
		t.Fatal(err)
	}
	// The ledger binding moved: repeating the same validated swap with the
	// old policy refuses, so no stale MW_PROJECT can cross the change again.
	s1, err := ledger.Open(ctx, db, key)
	if err != nil {
		t.Fatal(err)
	}
	defer s1.Close()
	if err = s1.ExtendLaunchers(ctx, next.Repo, key, nextKey); err == nil || !strings.Contains(err.Error(), "differs from MW_PROJECT") {
		t.Fatalf("the old policy was still accepted: %v", err)
	}

	// An already released installation has nothing to preview or switch.
	t.Setenv("MW_PROJECT", nextPath)
	if out = mustOut(t, func() error { return releaseLaunchers(nil) }); !strings.Contains(out, "nothing to switch") {
		t.Fatal("a released installation still previews a switch:", out)
	}
	if out = mustOut(t, func() error { return releaseLaunchers([]string{"apply"}) }); !strings.Contains(out, "nothing to switch") {
		t.Fatal("a released installation still applies a switch:", out)
	}

	// Rollback restores the recorded previous commands through the same
	// validated policy swap and consumes the record.
	rollbackPath := strings.TrimSuffix(nextPath, ".json") + "-rollback.json"
	out = mustOut(t, func() error { return releaseLaunchers([]string{"rollback"}) })
	if !strings.Contains(out, rollbackPath) {
		t.Fatal("rollback output lacks the new project file:", out)
	}
	if _, err = os.Stat(nextPath + previousSuffix); !os.IsNotExist(err) {
		t.Fatal("the rollback record survived the rollback:", err)
	}
	restored, restoredKey, err := runner.Load(rollbackPath)
	if err != nil {
		t.Fatal(err)
	}
	if restoredKey != key || !strings.Contains(restored.Builder, forkDir) {
		t.Fatalf("the rollback did not restore the forked commands: %q key=%v", restored.Builder, restoredKey == key)
	}
	s3, err := ledger.Open(ctx, db, restoredKey)
	if err != nil {
		t.Fatal(err)
	}
	defer s3.Close()
	if _, err = s3.State(ctx); err != nil {
		t.Fatal(err)
	}
}

func TestReleaseLaunchersRefusesBusyProject(t *testing.T) {
	db := pgtest.URL(t)
	ctx := t.Context()
	boundPath, engineDir, _, key, closeStore := launchersFixture(t, ctx, db)
	defer closeStore()
	defer func(orig func() string) { launcherDir = orig }(launcherDir)
	launcherDir = func() string { return engineDir }
	t.Setenv("MW_PROJECT", boundPath)
	t.Setenv("MW_DATABASE_URL", db)
	s, err := ledger.Open(ctx, db, key)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if err = s.Pause(ctx, false); err != nil {
		t.Fatal(err)
	}
	w, err := s.Create(ctx, "queue", "criteria", 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.Claim(ctx, w.ID, time.Minute); err != nil {
		t.Fatal(err)
	}
	if err = s.Pause(ctx, true); err != nil {
		t.Fatal(err)
	}
	if err = releaseLaunchers([]string{"apply"}); err == nil {
		t.Fatal("a project with an active assignment was switched")
	}
	// The ledger binding is unchanged, so the queued work still dispatches
	// under the forked policy once the assignment finishes.
	// The generated proposal files stay, but the ledger binding is unchanged.
	nextPath := strings.TrimSuffix(boundPath, ".json") + "-released.json"
	if _, err = os.Stat(nextPath + previousSuffix); err != nil {
		t.Fatal(err)
	}
	if _, nextKey, err := runner.Load(nextPath); err != nil || nextKey == key {
		t.Fatalf("proposal file: err=%v same=%v", err, nextKey == key)
	}
	s2, err := ledger.Open(ctx, db, key)
	if err != nil {
		t.Fatal(err)
	}
	defer s2.Close()
	if _, err = s2.State(ctx); err != nil {
		t.Fatal(err)
	}
}

func TestDoctorReportsForkedLaunchers(t *testing.T) {
	db := pgtest.URL(t)
	ctx := t.Context()
	boundPath, engineDir, forkDir, key, closeStore := launchersFixture(t, ctx, db)
	defer closeStore()
	defer func(orig func() string) { launcherDir = orig }(launcherDir)
	p, _, err := runner.Load(boundPath)
	if err != nil {
		t.Fatal(err)
	}
	s, err := ledger.Open(ctx, db, key)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	// A forked installation gets one plain statement per role before the
	// unchanged JSON document.
	launcherDir = func() string { return engineDir }
	out := mustOut(t, func() error { return doctorInspect(ctx, s, p) })
	head, jsonPart, found := strings.Cut(out, `{"configured"`)
	if !found {
		t.Fatal("the doctor JSON document is missing:", out)
	}
	for _, want := range []string{"Builder", "Code Reviewer", forkDir, engineDir, "misses every launcher improvement", "mw release-launchers"} {
		if !strings.Contains(head, want) {
			t.Fatal("doctor statement lacks", want, head)
		}
	}
	var doc struct {
		Configured bool `json:"configured"`
	}
	if err = json.Unmarshal([]byte(`{"configured"`+jsonPart), &doc); err != nil {
		t.Fatal(err)
	}
	// An installation on the released launchers prints nothing but the JSON.
	released := runner.Project{Seconds: 60,
		Builder:    "python3 -IB " + filepath.Join(engineDir, launcher.BuilderName),
		TestRunner: "exit 0",
		Review:     "python3 -IB " + filepath.Join(engineDir, launcher.ReviewName)}
	if out = mustOut(t, func() error { return doctorInspect(ctx, s, released) }); strings.Contains(out, forkDir) || strings.HasPrefix(out, "The ") {
		t.Fatal("a released installation reported a launcher statement:", out)
	}
	if !strings.HasPrefix(out, `{"configured"`) {
		t.Fatal("the unchanged JSON document is missing:", out)
	}
}

func TestReleaseLaunchersSwitchesForkBesideCustomWrapper(t *testing.T) {
	db := pgtest.URL(t)
	ctx := t.Context()
	boundPath, engineDir, forkDir, _, closeStore := launchersFixture(t, ctx, db)
	defer closeStore()
	defer func(orig func() string) { launcherDir = orig }(launcherDir)
	launcherDir = func() string { return engineDir }
	// The Code Reviewer runs a custom wrapper; the Builder keeps the fork.
	p, _, err := runner.Load(boundPath)
	if err != nil {
		t.Fatal(err)
	}
	p.Review = "python3 -IB /opt/private/own-reviewer"
	data, err := json.Marshal(p)
	if err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(boundPath, data, 0600); err != nil {
		t.Fatal(err)
	}
	_, key, err := runner.Load(boundPath)
	if err != nil {
		t.Fatal(err)
	}
	s, err := ledger.Open(ctx, db, key)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if err = s.Bind(ctx, p.Repo); err != nil {
		t.Fatal(err)
	}
	if err = s.Pause(ctx, true); err != nil {
		t.Fatal(err)
	}
	t.Setenv("MW_PROJECT", boundPath)
	t.Setenv("MW_DATABASE_URL", db)

	// The preview reports both roles in a fixed order and rewrites only the
	// forked Builder command.
	out := mustOut(t, func() error { return releaseLaunchers(nil) })
	// The findings print in a fixed order: the Builder first.
	if strings.Index(out, "Builder: ") > strings.Index(out, "Code Reviewer: ") {
		t.Fatalf("preview findings are out of order: %s", out)
	}
	builderAt := strings.Index(out, "Builder command would become")
	reviewAt := strings.Index(out, "Code Reviewer: ")
	if builderAt < 0 || reviewAt < 0 {
		t.Fatalf("preview order or content is wrong: %s", out)
	}
	if !strings.Contains(out, engineDir) || !strings.Contains(out, forkDir) {
		t.Fatal("preview lacks the released and forked paths:", out)
	}
	// Apply switches the fork and leaves the custom wrapper in place.
	if out = mustOut(t, func() error { return releaseLaunchers([]string{"apply"}) }); !strings.Contains(out, "Switched") {
		t.Fatal("apply failed:", out)
	}
	nextPath := strings.TrimSuffix(boundPath, ".json") + "-released.json"
	next, _, err := runner.Load(nextPath)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(next.Builder, engineDir) || strings.Contains(next.Builder, forkDir) {
		t.Fatalf("the forked Builder was not switched: %q", next.Builder)
	}
	if next.Review != p.Review {
		t.Fatalf("the custom Code Reviewer command was rewritten: %q", next.Review)
	}
}
