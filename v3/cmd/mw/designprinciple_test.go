package main

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"mainworks.local/v3/internal/design"
	"mainworks.local/v3/internal/ledger"
	"mainworks.local/v3/internal/pgtest"
	"mainworks.local/v3/internal/runner"
)

// designFixture commits a tiny project, optionally with its own design
// document and a Mainworks dashboard. It returns the bare repo and a project
// bound to it with an automatic planner, like a factory project.
func designFixture(t *testing.T, designDoc string, mainworks bool) (string, runner.Project) {
	t.Helper()
	dir := t.TempDir()
	repo := filepath.Join(dir, "origin.git")
	work := filepath.Join(dir, "work")
	git := func(in string, args ...string) {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = in
		cmd.Env = append(os.Environ(), "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null", "GIT_AUTHOR_NAME=test", "GIT_AUTHOR_EMAIL=test@localhost", "GIT_COMMITTER_NAME=test", "GIT_COMMITTER_EMAIL=test@localhost")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatal(args, err, string(out))
		}
	}
	write := func(path, body string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write(filepath.Join(work, "src", "app.ts"), "export const app = () => 'ok'\n")
	if designDoc != "" {
		write(filepath.Join(work, "docs", "DESIGN.md"), designDoc)
	}
	if mainworks {
		write(filepath.Join(work, "v3", "internal", "dashboard", "documents.go"), "package dashboard\n")
	}
	git(dir, "init", "-q", "--bare", repo)
	git(dir, "init", "-q", work)
	git(work, "add", ".")
	git(work, "commit", "-qm", "initial")
	git(work, "push", "-q", repo, "HEAD:refs/heads/main")
	return repo, runner.Project{Repo: repo, Planner: "/usr/bin/true"}
}

// Upgraded and fresh projects: exactly one item without a design document,
// none when it already carries the principle, none after the opt-out, and
// Mainworks itself also gets the dashboard audit item.
func TestDesignPrincipleItems(t *testing.T) {
	url := pgtest.URL(t)
	ctx := t.Context()
	principle := "# Design\n\n" + design.Statement() + "\n"
	repoNo, pNo := designFixture(t, "", false)
	// The common upgrade case: a committed design document that predates
	// the principle. DesignCarries reads the blob, Carries returns false and
	// the path is reported, so exactly one item must be planned.
	repoOld, pOld := designFixture(t, "# Design principles\n\nConcrete rules that make work here look like it belongs.\n", false)
	repoYes, pYes := designFixture(t, principle, false)
	repoDash, pDash := designFixture(t, "", true)
	// Mainworks itself whose design document already carries the principle:
	// the design item is skipped but the dashboard audit must still appear.
	repoYesDash, pYesDash := designFixture(t, principle, true)
	// A fresh project for the opt-out: the opt-out is recorded before any
	// item exists, so a pass cannot hide behind an earlier item.
	repoOpt, pOpt := designFixture(t, "", false)
	// A separate fresh project for the loop=true first-start path so the
	// silent planning is observed on a ledger with no earlier item.
	repoLoop, pLoop := designFixture(t, "", false)
	// A manual project without a planner still gets the item in its own
	// ledger (criterion 5 covers every project, not only planned ones).
	repoManual, pManual := designFixture(t, "", false)
	pManual.Planner = ""

	run := func(p runner.Project, repo string) (string, error) {
		s, err := ledger.Open(ctx, url, repo)
		if err != nil {
			t.Fatal(err)
		}
		defer s.Close()
		if err := s.Bind(ctx, repo); err != nil {
			t.Fatal(err)
		}
		var out bytes.Buffer
		err = ensureDesignWork(ctx, p, s, &out, false)
		st, _ := s.State(ctx)
		return out.String() + "\nitems=" + itoa(len(st.Work)), err
	}
	// runLoop mirrors the mw loop first start, which passes loop=true and
	// stays silent on routine idempotence.
	runLoop := func(p runner.Project, repo string) (string, error) {
		s, err := ledger.Open(ctx, url, repo)
		if err != nil {
			t.Fatal(err)
		}
		defer s.Close()
		if err := s.Bind(ctx, repo); err != nil {
			t.Fatal(err)
		}
		var out bytes.Buffer
		err = ensureDesignWork(ctx, p, s, &out, true)
		st, _ := s.State(ctx)
		return out.String() + "\nitems=" + itoa(len(st.Work)), err
	}

	// A project without a design document gets exactly one item, idempotent.
	out, err := run(pNo, repoNo)
	if err != nil || !strings.Contains(out, "work item 1") || !strings.Contains(out, "items=1") {
		t.Fatal("first ensure", out, err)
	}
	out, err = run(pNo, repoNo)
	if err != nil || !strings.Contains(out, "items=1") {
		t.Fatal("repeat ensure created a second item", out, err)
	}

	// An upgraded project with an existing design document that lacks the
	// principle gets exactly one item, and a repeat does not add a second.
	out, err = run(pOld, repoOld)
	if err != nil || !strings.Contains(out, "docs/DESIGN.md") || !strings.Contains(out, "work item ") || !strings.Contains(out, "items=1") {
		t.Fatal("upgraded project with a design document", out, err)
	}
	out, err = run(pOld, repoOld)
	if err != nil || !strings.Contains(out, "items=1") {
		t.Fatal("upgraded repeat created a second item", out, err)
	}
	// The loop=true first start of the same fresh project plans the item
	// silently: no output, but the item is in the ledger. A repeat plans
	// nothing new.
	out, err = runLoop(pLoop, repoLoop)
	if err != nil || strings.Contains(out, "work item") || !strings.Contains(out, "items=1") {
		t.Fatal("loop first start", out, err)
	}
	out, err = runLoop(pLoop, repoLoop)
	if err != nil || !strings.Contains(out, "items=1") {
		t.Fatal("loop repeat created a second item", out, err)
	}

	// A project that already carries the principle gets no item.
	out, err = run(pYes, repoYes)
	if err != nil || !strings.Contains(out, "carried by docs/DESIGN.md") || !strings.Contains(out, "items=0") {
		t.Fatal("carrying project got an item", out, err)
	}

	// Mainworks's own dashboard gets its own audit item as well.
	out, err = run(pDash, repoDash)
	if err != nil || !strings.Contains(out, "items=2") || !strings.Contains(out, "own dashboard") {
		t.Fatal("dashboard audit item", out, err)
	}

	// Criterion 6: even when the design document already carries the
	// principle, Mainworks itself still gets the dashboard audit item.
	out, err = run(pYesDash, repoYesDash)
	if err != nil || !strings.Contains(out, "carried by docs/DESIGN.md") || !strings.Contains(out, "own dashboard") || !strings.Contains(out, "items=1") {
		t.Fatal("carrying Mainworks lost the dashboard audit item", out, err)
	}

	// A manual project without a planner still gets exactly one item in its
	// own ledger on upgrade or first start.
	out, err = run(pManual, repoManual)
	if err != nil || !strings.Contains(out, "work item ") || !strings.Contains(out, "audit the main screens") || !strings.Contains(out, "items=1") {
		t.Fatal("manual project without a planner got no item", out, err)
	}

	// The opt-out is recorded once on a project that has no item yet, and
	// neither that ensure nor any later one creates an item. The note is
	// kept on a repeat: the first recorded reason never changes.
	s, err := ledger.Open(ctx, url, repoOpt)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Bind(ctx, repoOpt); err != nil {
		t.Fatal(err)
	}
	if err := s.RecordDesignOptOut(ctx, "owner decision, revisit next quarter"); err != nil {
		t.Fatal(err)
	}
	if err := s.RecordDesignOptOut(ctx, "a second note must not win"); err != nil {
		t.Fatal(err)
	}
	note, ok, err := s.DesignOptOut(ctx)
	if err != nil || !ok || note != "owner decision, revisit next quarter" {
		t.Fatal("opt-out record", note, ok, err)
	}
	s.Close()
	out, err = run(pOpt, repoOpt)
	if err != nil || !strings.Contains(out, "opted out") || !strings.Contains(out, "items=0") {
		t.Fatal("opted-out project received an item", out, err)
	}
	// A later start respects the opt-out too.
	out, err = run(pOpt, repoOpt)
	if err != nil || !strings.Contains(out, "opted out") || !strings.Contains(out, "items=0") {
		t.Fatal("later start ignored the opt-out", out, err)
	}
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	digits := ""
	for n > 0 {
		digits = string(rune('0'+n%10)) + digits
		n /= 10
	}
	return digits
}
