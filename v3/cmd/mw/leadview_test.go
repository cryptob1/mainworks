package main

// Tests for the sandboxed Lead view. The setup tests run without a database.
// TestLeadViewServesSandboxedLead drives the real mw binary as a coordinator
// on two disposable projects and then as a connection-denied Lead that reads
// only files: no model, no reachable database, no network service, no
// production data. Every refresh that the assertions depend on happens inside
// a real mw process (mw state, mw add, mw operator), never as a direct call,
// so the main.go hook is exercised.
// Run it with
//
//	MW_REQUIRE_DATABASE_TESTS=1 MW_TEST_POSTGRES_BIN=/pg/bin \
//	go test -count=1 -run TestLeadView -v ./cmd/mw
//
// The operator periodic refresh is shortened with MW_LEADVIEW_INTERVAL so the
// test proves periodic recapture without waiting 30 seconds.

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"mainworks.local/v3/internal/leadview"
	"mainworks.local/v3/internal/ledger"
	"mainworks.local/v3/internal/pgtest"
	"mainworks.local/v3/internal/runner"
)

func viewProject(t *testing.T, dir, repo string) string {
	t.Helper()
	path, _ := leadProject(t, dir, map[string]any{"Repo": repo})
	return path
}

func TestLeadViewSetupWiresDirectory(t *testing.T) {
	dir := t.TempDir()
	project := viewProject(t, dir, filepath.Join(dir, "repo.git"))
	view := filepath.Join(dir, "view")
	if err := leadViewSetup(os.Stdout, project, view); err != nil {
		t.Fatalf("setup: %v", err)
	}
	p, _, err := runner.Load(project)
	if err != nil || p.LeadView != view {
		t.Fatalf("LeadView not wired: %q %v", p.LeadView, err)
	}
	// The view directory is private to the Lead: operator-created 0700.
	if info, err := os.Stat(view); err != nil || info.Mode().Perm() != 0o700 {
		t.Fatalf("view directory mode: %v %v", info, err)
	}
	// Unrelated settings, including unknown fields, survive the rewrite.
	raw, _ := os.ReadFile(project)
	if !strings.Contains(string(raw), "FutureUnknownField") {
		t.Fatal("unknown field was dropped")
	}
	if info, err := os.Stat(project); err != nil || !info.Mode().IsRegular() || info.Mode().Perm() != 0o600 {
		t.Fatalf("project file mode changed: %v %v", info, err)
	}
	if _, err := os.Stat(project + ".lead-view-setup.bak"); err != nil {
		t.Fatalf("rollback backup missing: %v", err)
	}
	// Repeating the same path succeeds without rewriting anything.
	before, _ := os.ReadFile(project)
	if err := leadViewSetup(os.Stdout, project, view); err != nil {
		t.Fatalf("repeat setup: %v", err)
	}
	after, _ := os.ReadFile(project)
	if !bytes.Equal(before, after) {
		t.Fatal("repeat setup rewrote the project file")
	}
	// A different directory is refused, never silently overwritten.
	if err := leadViewSetup(os.Stdout, project, filepath.Join(dir, "other")); err == nil {
		t.Fatal("overwriting a configured LeadView succeeded")
	}
	// Relative paths and paths inside the repository are rejected.
	if err := leadViewSetup(os.Stdout, project, "relative/view"); err == nil {
		t.Fatal("relative LeadView accepted")
	}
	if err := leadViewSetup(os.Stdout, project, filepath.Join(dir, "repo.git", "view")); err == nil {
		t.Fatal("LeadView inside the repository accepted")
	}
}

func TestLeadViewSetupReport(t *testing.T) {
	dir := t.TempDir()
	var out bytes.Buffer
	if err := reportLeadView(&out, ""); err == nil {
		t.Fatal("report without a project succeeded")
	}
	project := viewProject(t, dir, filepath.Join(dir, "repo.git"))
	out.Reset()
	if err := reportLeadView(&out, project); err == nil || !strings.Contains(out.String(), "lead-view-setup -dir") {
		t.Fatalf("unconfigured report: %v\n%s", err, out.String())
	}
	view := filepath.Join(dir, "view")
	if err := leadViewSetup(os.Stdout, project, view); err != nil {
		t.Fatal(err)
	}
	out.Reset()
	if err := reportLeadView(&out, project); err == nil || !strings.Contains(out.String(), "no Lead view snapshot") {
		t.Fatalf("report without a snapshot: %v\n%s", err, out.String())
	}
	// A snapshot of another project must not make this project's report ready.
	snap := leadview.Snapshot{Format: leadview.Format, Project: "other-project", Repo: "/elsewhere.git", CapturedAt: time.Now().UTC()}
	b, _ := json.Marshal(snap)
	if err := os.MkdirAll(view, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(leadview.Path(view), b, 0o600); err != nil {
		t.Fatal(err)
	}
	out.Reset()
	if err := reportLeadView(&out, project); err == nil || !strings.Contains(out.String(), "another project") {
		t.Fatalf("foreign-project snapshot accepted: %v\n%s", err, out.String())
	}
	// Capture a snapshot for this project by hand, then the report is ready.
	_, key, err := runner.LoadView(project)
	if err != nil {
		t.Fatal(err)
	}
	snap.Project = key
	snap.Repo = filepath.Join(dir, "repo.git")
	b, _ = json.Marshal(snap)
	if err := os.WriteFile(leadview.Path(view), b, 0o600); err != nil {
		t.Fatal(err)
	}
	out.Reset()
	if err := reportLeadView(&out, project); err != nil || !strings.Contains(out.String(), "ready") {
		t.Fatalf("ready report: %v\n%s", err, out.String())
	}
	// The readiness report applies the same staleness limit the Lead-side
	// reader applies: a stale snapshot must be reported stale (nonzero
	// exit), never ready, so "rerun a command when the report says stale"
	// is actionable.
	f := viewFixture{dir: dir, project: project, view: view}
	bumpCaptured(t, f, -2*leadview.DefaultMaxAge)
	out.Reset()
	if err := reportLeadView(&out, project); err == nil || !strings.Contains(out.String(), "stale") {
		t.Fatalf("stale snapshot reported ready: %v\n%s", err, out.String())
	}
}

func TestLeadViewRejectsBadItemID(t *testing.T) {
	dir := t.TempDir()
	project := viewProject(t, dir, filepath.Join(dir, "repo.git"))
	t.Setenv("MW_PROJECT", project)
	var out bytes.Buffer
	if err := leadViewRead(&out, []string{"item", "zero"}); err == nil {
		t.Fatal("non-numeric item ID accepted")
	}
	if err := leadViewRead(&out, []string{"nonsense"}); err == nil {
		t.Fatal("unknown subcommand accepted")
	}
}

// Regression: a negative -max-age disables the staleness check inside
// leadview.Read, so the CLI must reject it instead of letting a sandboxed
// Lead read an arbitrarily old snapshot as success. 0 stays allowed as the
// strictest limit.
func TestLeadViewRejectsNegativeMaxAge(t *testing.T) {
	dir := t.TempDir()
	project := viewProject(t, dir, filepath.Join(dir, "repo.git"))
	t.Setenv("MW_PROJECT", project)
	var out bytes.Buffer
	for _, arg := range []string{"-1", "-30"} {
		if err := leadViewRead(&out, []string{"-max-age", arg, "status"}); err == nil {
			t.Fatalf("-max-age %s accepted", arg)
		}
	}
}

// viewFixture is one disposable project with its own bare repository and view
// directory, wired through the real setup command.
type viewFixture struct {
	dir, repo, project, view string
}

func newViewFixture(t *testing.T, root, name string) viewFixture {
	t.Helper()
	f := viewFixture{
		dir:     filepath.Join(root, name),
		repo:    filepath.Join(root, name, "repo.git"),
		project: filepath.Join(root, name, "project.json"),
		view:    filepath.Join(root, name, "view"),
	}
	if err := os.MkdirAll(f.dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if out, err := exec.Command("git", "init", "-q", "--bare", "-b", "main", f.repo).CombinedOutput(); err != nil {
		t.Fatalf("git init: %v\n%s", err, out)
	}
	_ = viewProject(t, f.dir, f.repo)
	if err := leadViewSetup(os.Stdout, f.project, f.view); err != nil {
		t.Fatal(err)
	}
	return f
}

// openStore mirrors how every mw command opens the coordinator.
func openStore(t *testing.T, url string, f viewFixture) *ledger.Store {
	t.Helper()
	p, key, err := runner.Load(f.project)
	if err != nil {
		t.Fatal(err)
	}
	s, err := ledger.Open(t.Context(), url, key)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Close)
	if err := s.Bind(t.Context(), p.Repo); err != nil {
		t.Fatal(err)
	}
	return s
}

// mw runs the real binary as the Coordinator would. The refresh hook in
// main.go fires inside that process, never in the test process.
func (f viewFixture) mw(t *testing.T, bin, dbURL string, args ...string) (string, error) {
	t.Helper()
	cmd := exec.Command(bin, args...)
	env := []string{"MW_PROJECT=" + f.project, "HOME=" + filepath.Join(f.dir, "home"), "PATH=" + os.Getenv("PATH")}
	if dbURL != "" {
		env = append(env, "MW_DATABASE_URL="+dbURL)
	}
	cmd.Env = env
	b, err := cmd.CombinedOutput()
	return string(b), err
}

func readView(t *testing.T, f viewFixture, args ...string) (string, error) {
	t.Helper()
	t.Setenv("MW_PROJECT", f.project)
	var out bytes.Buffer
	err := leadViewRead(&out, args)
	return out.String(), err
}

// denyDB is a database URL whose connections are always refused: a closed
// local port. It reproduces the sandbox that denies the Lead's local database
// connections. A command that dials it fails loudly; the Lead view reader
// must succeed against it without ever dialing.
const denyDB = "postgres://mw@127.0.0.1:1/mw?sslmode=disable&connect_timeout=2"

// The full reproduction: a real coordinator with two disposable projects, and
// a connection-denied Lead that reads fresh status, recent events and one item
// before and after a state change. Stale, future-dated, corrupt,
// foreign-format and wrong-project data, coordinator restarts and a real
// older-binary-to-newer-binary upgrade are all rejected or recovered, every
// recovery performed by a real mw process.
func TestLeadViewServesSandboxedLead(t *testing.T) {
	url := pgtest.URL(t)
	root := t.TempDir()
	a := newViewFixture(t, root, "alpha")
	b := newViewFixture(t, root, "beta")

	// Build the real binary twice: the current build, and a genuinely newer
	// build whose snapshot format is one ahead (the leadviewformat2 tag).
	// Everything below drives these processes.
	goTool, err := exec.LookPath("go")
	if err != nil {
		goTool = filepath.Join(runtime.GOROOT(), "bin", "go")
	}
	bin := filepath.Join(root, "mw")
	if out, err := exec.Command(goTool, "build", "-o", bin, ".").CombinedOutput(); err != nil {
		t.Fatalf("build mw: %v\n%s", err, out)
	}
	binNew := filepath.Join(root, "mw-next")
	if out, err := exec.Command(goTool, "build", "-tags", "leadviewformat2", "-o", binNew, ".").CombinedOutput(); err != nil {
		t.Fatalf("build mw-next: %v\n%s", err, out)
	}

	// The Coordinator creates the first work item and the first snapshot in
	// one real mw process (mw add); the hook captures before and after the
	// command, so the view already carries the new item.
	out, err := a.mw(t, bin, url, "add", "-title", "Download my invoice", "-criteria", "Alice gets invoice 123", "-feature", "4", "-priority", "0")
	if err != nil {
		t.Fatalf("mw add: %v\n%s", err, out)
	}
	id, err := strconv.ParseInt(strings.TrimSpace(out), 10, 64)
	if err != nil || id <= 0 {
		t.Fatalf("mw add printed %q: %v", out, err)
	}

	// The Lead reads fresh status, recent events and the item with no
	// database in the environment at all.
	statusJSON, err := readView(t, a, "status")
	if err != nil || !strings.Contains(statusJSON, "Download my invoice") {
		t.Fatalf("status: %v\n%s", err, statusJSON)
	}
	eventsJSON, err := readView(t, a, "events")
	if err != nil || !strings.Contains(eventsJSON, `"events"`) {
		t.Fatalf("events: %v\n%s", err, eventsJSON)
	}
	itemJSON, err := readView(t, a, "item", strconv.FormatInt(id, 10))
	if err != nil || !strings.Contains(itemJSON, "Alice gets invoice 123") {
		t.Fatalf("item: %v\n%s", err, itemJSON)
	}
	firstCapture := decodeCapture(t, statusJSON)
	beforeStage := firstStage(t, itemJSON)

	// The snapshot is private to the Lead: file 0600 inside a 0700 directory.
	if info, err := os.Stat(a.view); err != nil || info.Mode().Perm() != 0o700 {
		t.Fatalf("view directory mode: %v %v", info, err)
	}
	if info, err := os.Stat(leadview.Path(a.view)); err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("snapshot mode: %v %v", info, err)
	}

	// The Lead of project B reading project A's view is refused: point B's
	// wired view at A's directory, exactly the misconfiguration a shared
	// sandbox would create.
	rewire(b, a.view)
	t.Setenv("MW_PROJECT", b.project)
	var buf bytes.Buffer
	if err := leadViewRead(&buf, []string{"status"}); err == nil || !strings.Contains(err.Error(), "another project") {
		t.Fatalf("wrong-project view accepted: %v\n%s", err, buf.String())
	}

	// A failed assignment records raw runner output in the ledger for
	// operators, and private hold bookkeeping lands in the work row itself.
	// Neither may ever reach the Lead view.
	sa := openStore(t, url, a)
	a1, err := sa.Claim(t.Context(), id, time.Minute)
	if err != nil || a1.Stage == "" {
		t.Fatalf("claim: %v %+v", err, a1)
	}
	if err = sa.Finish(t.Context(), a1, ledger.Result{Outcome: "failed", Detail: "SECRET-RAW-RUNNER-OUTPUT boom", Base: "base", Head: "head"}); err != nil {
		t.Fatalf("failed finish: %v", err)
	}
	injectPrivateWorkFields(t, url, decodeSnapshot(t, a).Project, id, map[string]any{
		"hold_note": "SECRET-HOLD-NOTE", "attention": "SECRET-ATTENTION-TEXT", "account": "SECRET-ACCOUNT",
	})
	if out, err = a.mw(t, bin, url, "state"); err != nil {
		t.Fatalf("mw state: %v\n%s", err, out)
	}
	raw, err := os.ReadFile(leadview.Path(a.view))
	if err != nil {
		t.Fatal(err)
	}
	// The whole sanitized snapshot must be free of raw detail and private
	// work fields: event detail, hold notes, attention text, accounts, and
	// the queue reasons copied from the dashboard projection.
	for _, secret := range []string{"SECRET-RAW-RUNNER-OUTPUT", "SECRET-HOLD-NOTE", "SECRET-ATTENTION-TEXT", "SECRET-ACCOUNT"} {
		if strings.Contains(string(raw), secret) {
			t.Fatalf("%s leaked into the Lead view snapshot", secret)
		}
	}
	var snapView struct {
		Queue []ledger.QueueReason `json:"queue"`
	}
	if err := json.Unmarshal(raw, &snapView); err != nil {
		t.Fatal(err)
	}
	queueJSON, _ := json.Marshal(snapView.Queue)
	for _, key := range []string{"SECRET", "hold_note", "attention", "account"} {
		if strings.Contains(string(queueJSON), key) {
			t.Fatalf("queue reasons leaked %s: %s", key, queueJSON)
		}
	}
	eventsJSON, err = readView(t, a, "events")
	if err != nil || strings.Contains(eventsJSON, "SECRET-RAW-RUNNER-OUTPUT") {
		t.Fatalf("events leaked raw detail: %v\n%s", err, eventsJSON)
	}
	itemJSON, err = readView(t, a, "item", strconv.FormatInt(id, 10))
	if err != nil {
		t.Fatal(err)
	}
	for _, secret := range []string{"SECRET-HOLD-NOTE", "SECRET-ATTENTION-TEXT", "SECRET-ACCOUNT"} {
		if strings.Contains(itemJSON, secret) {
			t.Fatalf("%s leaked into lead-view item output", secret)
		}
	}

	// A second, successful assignment moves the item. The change is captured
	// only because a real mw command (mw state) refreshed the view. First the
	// injected attention text is cleared again: attention is a dispatch gate
	// that withholds the item, exactly like a real QA hold.
	clearWorkField(t, url, decodeSnapshot(t, a).Project, id, "attention")
	sa2 := openStore(t, url, a)
	a2, err := sa2.Claim(t.Context(), id, time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	if err = sa2.Finish(t.Context(), a2, ledger.Result{Outcome: "passed", Base: "base", Head: "head"}); err != nil {
		t.Fatal(err)
	}
	if out, err = a.mw(t, bin, url, "state"); err != nil {
		t.Fatalf("mw state: %v\n%s", err, out)
	}
	afterJSON, err := readView(t, a, "item", strconv.FormatInt(id, 10))
	if err != nil {
		t.Fatal(err)
	}
	// The item moved past its first recorded stage.
	if afterStage := firstStage(t, afterJSON); afterStage == "" || afterStage == beforeStage {
		t.Fatalf("item did not move: %q then %q", beforeStage, afterStage)
	}
	secondCapture := decodeCapture(t, afterJSON)
	if !secondCapture.After(firstCapture) {
		t.Fatalf("capture timestamp did not advance: %v then %v", firstCapture, secondCapture)
	}

	// Stale state: the Lead must refuse an old snapshot, and a real mw
	// process refreshes it.
	bumpCaptured(t, a, -2*leadview.DefaultMaxAge)
	if err = readErr(t, a, "-max-age", "0", "status"); err == nil || !strings.Contains(err.Error(), "stale") {
		t.Fatalf("stale snapshot accepted: %v", err)
	}
	if out, err = a.mw(t, bin, url, "state"); err != nil {
		t.Fatalf("mw state after stale: %v\n%s", err, out)
	}
	if _, err = readView(t, a, "status"); err != nil {
		t.Fatalf("read after refresh: %v", err)
	}

	// Future-dated state: a corrupt clock must freeze nothing. The reader
	// rejects the file, and one real mw command repairs it.
	bumpCaptured(t, a, time.Hour)
	if err = readErr(t, a, "status"); err == nil || !strings.Contains(err.Error(), "future") {
		t.Fatalf("future-dated snapshot accepted: %v", err)
	}
	if out, err = a.mw(t, bin, url, "state"); err != nil {
		t.Fatalf("mw state after future: %v\n%s", err, out)
	}
	if _, err = readView(t, a, "status"); err != nil {
		t.Fatalf("future-dated snapshot was not repaired by a coordinator command: %v", err)
	}

	// Upgrade, as it really happens: the snapshot on disk was written by the
	// older binary (format 1). The genuinely newer binary (format 2) refuses
	// it until one of its own commands recaptures it; after that the older
	// binary refuses the newer file until the old binary recaptures again.
	if out, err = a.mw(t, binNew, url, "state"); err != nil {
		t.Fatalf("mw-next state: %v\n%s", err, out)
	}
	if got := decodeSnapshot(t, a).Format; got != leadview.Format+1 {
		t.Fatalf("newer binary wrote format %d, want %d", got, leadview.Format+1)
	}
	if err = readErr(t, a, "status"); err == nil || !strings.Contains(err.Error(), "format") {
		t.Fatalf("this build accepted a newer-format snapshot: %v", err)
	}
	if out, err = a.mw(t, binNew, url, "lead-view", "status"); err != nil {
		t.Fatalf("newer binary cannot read its own snapshot: %v\n%s", err, out)
	}
	// Downgrade: the old binary recaptures, the newer one then refuses.
	if out, err = a.mw(t, bin, url, "state"); err != nil {
		t.Fatalf("mw state after downgrade: %v\n%s", err, out)
	}
	if got := decodeSnapshot(t, a).Format; got != leadview.Format {
		t.Fatalf("old binary wrote format %d, want %d", got, leadview.Format)
	}
	if out, err := a.mw(t, binNew, url, "lead-view", "status"); err == nil || !strings.Contains(out, "format") {
		t.Fatalf("newer binary accepted old format: %v\n%s", err, out)
	}
	// And an older layout with no format version at all is refused the same
	// way, repaired by a real mw process.
	writeSnap(t, a, func() leadview.Snapshot { s := decodeSnapshot(t, a); s.Format = 0; return s }())
	if err = readErr(t, a, "status"); err == nil || !strings.Contains(err.Error(), "format") {
		t.Fatalf("formatless snapshot accepted: %v", err)
	}
	if out, err = a.mw(t, bin, url, "state"); err != nil {
		t.Fatalf("mw state: %v\n%s", err, out)
	}

	// Corrupt data is rejected, never silently parsed as success, and a real
	// mw process repairs it in place.
	if err = os.WriteFile(leadview.Path(a.view), []byte("{truncated"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err = readErr(t, a, "status"); err == nil || !strings.Contains(err.Error(), "corrupt") {
		t.Fatalf("corrupt snapshot accepted: %v", err)
	}
	if out, err = a.mw(t, bin, url, "state"); err != nil {
		t.Fatalf("mw state: %v\n%s", err, out)
	}
	if err = readErr(t, a, "status"); err != nil {
		t.Fatalf("view not repaired by a coordinator command: %v", err)
	}

	// The real binary as a connection-denied Lead: every database connection
	// is refused (denyDB), exactly the sandbox defect. lead-view succeeds
	// from files alone — proving it dials nothing — while a database-backed
	// command fails loudly on the same environment instead of silently
	// succeeding, the original defect.
	for _, args := range [][]string{{"lead-view", "status"}, {"lead-view", "events"}, {"lead-view", "item", strconv.FormatInt(id, 10)}} {
		if out, err := a.mw(t, bin, denyDB, args...); err != nil {
			t.Fatalf("connection-denied lead %v: %v\n%s", args, err, out)
		}
	}
	if out, err := a.mw(t, bin, denyDB, "state"); err == nil {
		t.Fatalf("database-backed command succeeded with denied connections:\n%s", out)
	}

	// The long-running coordinator (mw operator) keeps the view current while
	// it works: the capture timestamp advances without any new command. The
	// first advance is the hook's refresh at startup; the second can only be
	// the periodic refresher while the server runs. MW_LEADVIEW_INTERVAL
	// shortens the tick so the test does not wait 30 seconds.
	sa.Close()
	sa2.Close()
	runOperator := func() {
		beforeOperator := decodeSnapshot(t, a).CapturedAt
		port := freePort(t)
		op := exec.Command(bin, "operator", "-port", port)
		op.Env = []string{
			"MW_PROJECT=" + a.project, "MW_DATABASE_URL=" + url,
			"MW_LEADVIEW_INTERVAL=2s",
			"HOME=" + filepath.Join(a.dir, "home"), "PATH=" + os.Getenv("PATH"),
		}
		if err := op.Start(); err != nil {
			t.Fatalf("start operator: %v", err)
		}
		defer func() {
			op.Process.Kill()
			op.Wait()
		}()
		if !waitForCapture(t, a, beforeOperator, 15*time.Second) {
			t.Fatal("operator did not refresh the Lead view at startup")
		}
		mid := decodeSnapshot(t, a).CapturedAt
		if !waitForCapture(t, a, mid, 20*time.Second) {
			t.Fatal("operator did not refresh the Lead view periodically while running")
		}
	}
	runOperator()
	// Coordinator restart: a second operator run keeps refreshing and the
	// view stays readable afterwards.
	runOperator()
	if _, err = readView(t, a, "status"); err != nil {
		t.Fatalf("read after operator stopped: %v", err)
	}
}

// helpers

// TestLeadViewServesApprovedLegacyIsolatedProject covers the defect this view
// was shipped against, on the project class that motivated it: an approved
// legacy isolated full-gate project (MW_LEGACY_ISOLATED_POLICY), which plain
// Load rejects by design. The real mw binary must still wire the view, and a
// connection-denied Lead must read it. The snapshot here is written through
// the same leadview.Write path a coordinator command uses; TestLeadView
// ServesSandboxedLead proves the refresh hook on a standard project.
func TestLeadViewServesApprovedLegacyIsolatedProject(t *testing.T) {
	root := t.TempDir()
	repo := filepath.Join(root, "repo.git")
	if out, err := exec.Command("git", "init", "-q", "--bare", "-b", "main", repo).CombinedOutput(); err != nil {
		t.Fatalf("git init: %v\n%s", err, out)
	}
	wrapper := filepath.Join(root, "isolated-test")
	deps := filepath.Join(root, "deps")
	data := []byte("pinned\n")
	if err := os.WriteFile(deps, data, 0o600); err != nil {
		t.Fatal(err)
	}
	cfg := map[string]any{
		"Repo": repo, "Seconds": 60,
		"Builder": "true", "Review": "true", "Validate": "true", "Deploy": "true", "Live": "true",
		"TestRunner": `if [ "$PWD" = /work ]; then
  grep -qx pinned /dependencies
  echo historical-build
else
  exec ` + wrapper + ` full
fi`,
		"Registry":         filepath.Join(root, "accounts"),
		"ScenarioProducer": filepath.Join(root, "producer"),
		"BuilderAccounts":  []string{"b"}, "ReviewAccounts": []string{"r"},
		"MigrationChecks":  map[string]string{"old": `grep -qx pinned /dependencies; echo source-ran`, "unused": "exit 1"},
		"MigrationSandbox": map[string]any{"Dependencies": deps, "SHA256": fmt.Sprintf("%x", sha256.Sum256(data))},
	}
	b, err := json.Marshal(cfg)
	if err != nil {
		t.Fatal(err)
	}
	project := filepath.Join(root, "project.json")
	if err := os.WriteFile(project, b, 0o600); err != nil {
		t.Fatal(err)
	}
	var proj runner.Project
	if err := json.Unmarshal(b, &proj); err != nil {
		t.Fatal(err)
	}
	key := proj.PolicyKey()
	// Plain Load refuses exactly this class of project.
	if _, _, err := runner.Load(project); err == nil {
		t.Fatal("plain Load accepted an approved legacy isolated policy")
	}
	goTool, err := exec.LookPath("go")
	if err != nil {
		goTool = filepath.Join(runtime.GOROOT(), "bin", "go")
	}
	bin := filepath.Join(root, "mw")
	if out, err := exec.Command(goTool, "build", "-o", bin, ".").CombinedOutput(); err != nil {
		t.Fatalf("build mw: %v\n%s", err, out)
	}
	run := func(dbURL string, args ...string) (string, error) {
		t.Helper()
		cmd := exec.Command(bin, args...)
		cmd.Env = []string{
			"MW_PROJECT=" + project, "MW_LEGACY_ISOLATED_POLICY=" + key,
			"HOME=" + filepath.Join(root, "home"), "PATH=" + os.Getenv("PATH"),
		}
		if dbURL != "" {
			cmd.Env = append(cmd.Env, "MW_DATABASE_URL="+dbURL)
		}
		out, err := cmd.CombinedOutput()
		return string(out), err
	}
	// The real binary wires the view under the approved policy.
	view := filepath.Join(root, "view")
	if out, err := run("", "lead-view-setup", "-dir", view); err != nil {
		t.Fatalf("lead-view-setup under approved policy: %v\n%s", err, out)
	}
	// The reader refuses until a capture exists.
	if out, err := run(denyDB, "lead-view", "status"); err == nil || !strings.Contains(out, "no Lead view snapshot") {
		t.Fatalf("missing snapshot accepted: %v\n%s", err, out)
	}
	// Capture the way a coordinator command would.
	snap := leadview.Snapshot{Format: leadview.Format, Project: key, Repo: repo,
		CapturedAt: time.Now().UTC(), Paused: false,
		Work:   []ledger.Work{{ID: 1, Title: "legacy gate item", Criteria: "prove the view", Stage: "queued"}},
		Events: []ledger.Event{}, Queue: []ledger.QueueReason{}}
	if err := leadview.Write(view, snap); err != nil {
		t.Fatal(err)
	}
	// The real binary as a connection-denied Lead reads the fresh view.
	for _, args := range [][]string{{"lead-view", "status"}, {"lead-view", "events"}, {"lead-view", "item", "1"}} {
		out, err := run(denyDB, args...)
		if err != nil || !strings.Contains(out, "legacy gate item") && args[1] != "events" {
			t.Fatalf("connection-denied lead %v under approved policy: %v\n%s", args, err, out)
		}
	}
	// And a database-backed command still fails loudly on the same sandbox.
	if out, err := run(denyDB, "state"); err == nil {
		t.Fatalf("state succeeded with denied connections:\n%s", out)
	}
}

// injectPrivateWorkFields writes private hold and attention bookkeeping
// straight into the work row over the ledger connection, the way a real QA
// hold leaves it, so the test can prove the Lead view strips private work
// fields, not just event detail. It uses the same pgx driver the ledger uses,
// so the test never depends on an external psql binary and never skips: a
// failure here fails the test.
func injectPrivateWorkFields(t *testing.T, url, project string, id int64, fields map[string]any) {
	t.Helper()
	setPrivateWorkFields(t, url, project, id, fields)
}

// clearWorkField removes one injected key from the work body again.
func clearWorkField(t *testing.T, url, project string, id int64, key string) {
	t.Helper()
	setPrivateWorkFields(t, url, project, id, map[string]any{key: nil})
}

func setPrivateWorkFields(t *testing.T, url, project string, id int64, fields map[string]any) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	conn, err := pgx.Connect(ctx, url)
	if err != nil {
		t.Fatalf("open ledger connection to inject work fields: %v", err)
	}
	defer conn.Close(ctx)
	if _, err = conn.Exec(ctx,
		`UPDATE mw3_work SET body = body || $1::jsonb WHERE project=$2 AND id=$3`,
		mustJSON(t, fields), project, id); err != nil {
		t.Fatalf("inject work fields: %v", err)
	}
}

func mustJSON(t *testing.T, v any) []byte {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func rewire(f viewFixture, view string) {
	raw, _ := os.ReadFile(f.project)
	var config map[string]any
	if json.Unmarshal(raw, &config) != nil {
		panic("project file")
	}
	config["LeadView"] = view
	rewired, _ := json.MarshalIndent(config, "", "  ")
	if err := os.WriteFile(f.project, rewired, 0o600); err != nil {
		panic(err)
	}
}

// waitForCapture polls the snapshot until its capture timestamp moves past
// since, or the deadline passes.
func waitForCapture(t *testing.T, f viewFixture, since time.Time, within time.Duration) bool {
	t.Helper()
	deadline := time.Now().Add(within)
	for time.Now().Before(deadline) {
		if b, err := os.ReadFile(leadview.Path(f.view)); err == nil {
			var snap leadview.Snapshot
			if json.Unmarshal(b, &snap) == nil && snap.CapturedAt.After(since) {
				return true
			}
		}
		time.Sleep(200 * time.Millisecond)
	}
	return false
}

func readErr(t *testing.T, f viewFixture, args ...string) error {
	t.Helper()
	_, err := readView(t, f, args...)
	return err
}

func decodeCapture(t *testing.T, statusJSON string) time.Time {
	t.Helper()
	var body struct {
		CapturedAt time.Time `json:"captured_at"`
	}
	if err := json.Unmarshal([]byte(statusJSON), &body); err != nil {
		t.Fatalf("captured_at: %v\n%s", err, statusJSON)
	}
	return body.CapturedAt
}

func firstStage(t *testing.T, itemJSON string) string {
	t.Helper()
	var body struct {
		Item struct {
			Stage string `json:"stage"`
		} `json:"item"`
	}
	if err := json.Unmarshal([]byte(itemJSON), &body); err != nil {
		t.Fatal(err)
	}
	return body.Item.Stage
}

func decodeSnapshot(t *testing.T, f viewFixture) leadview.Snapshot {
	t.Helper()
	b, err := os.ReadFile(leadview.Path(f.view))
	if err != nil {
		t.Fatal(err)
	}
	var snap leadview.Snapshot
	if err := json.Unmarshal(b, &snap); err != nil {
		t.Fatal(err)
	}
	return snap
}

func writeSnap(t *testing.T, f viewFixture, snap leadview.Snapshot) {
	t.Helper()
	b, err := json.Marshal(snap)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(leadview.Path(f.view), b, 0o600); err != nil {
		t.Fatal(err)
	}
}

func bumpCaptured(t *testing.T, f viewFixture, shift time.Duration) {
	t.Helper()
	snap := decodeSnapshot(t, f)
	snap.CapturedAt = snap.CapturedAt.Add(shift)
	writeSnap(t, f, snap)
}
