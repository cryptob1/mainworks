package main

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"mainworks.local/v3/internal/ledger"
	"mainworks.local/v3/internal/pgtest"
	"mainworks.local/v3/internal/runner"
)

const gapReplyGood = `{"findings":[
{"id":"download","status":"missing","note":"No download endpoint exists on this revision."},
{"id":"export","status":"unverified","evidence":["src/export.js"],"note":"Export exists but no test covers it."},
{"id":"list","status":"complete","evidence":["tests/list.test.js","download-case"]}
]}`

const gapReplyDone = `{"findings":[
{"id":"download","status":"complete","evidence":["download-case"],"note":"Delivered and covered."},
{"id":"export","status":"underway","note":"Open work covers it."},
{"id":"list","status":"complete","evidence":["tests/list.test.js"]}
]}`

const gapSpecOff = `{
 "requirements": [
  {"id":"download","title":"Download my invoice","detail":"Alice gets invoice 123. Bob gets HTTP 403 and no bytes.","references":["README.md#download"]},
  {"id":"export","title":"Export invoices as CSV","detail":"A logged-in user exports every invoice.","references":["README.md#export"]},
  {"id":"list","title":"List invoices","detail":"The user sees their own invoices.","references":["README.md#list"]}
 ],
 "gapReview": {"enabled": true}
}`

const gapPlanReply = `[{"title":"Commissioned outcome","criteria":"The commissioned behavior is demonstrated."}]`

func TestGapResultChecks(t *testing.T) {
	spec := gapSpecFor(t, gapSpecOff)
	if _, err := readGapResult(strings.NewReader(gapReplyGood)); err != nil {
		t.Fatal(err)
	}
	for _, bad := range []string{
		"", "not json", `{"findings":[]}{"findings":[]}`, `{"findings":[],"extra":1}`,
		`{"findings":[{"id":"download","status":"missing","note":"x","proofs":["p"]}]}`,
	} {
		if _, err := readGapResult(strings.NewReader(bad)); err == nil {
			t.Fatal("accepted", bad)
		}
	}
	// The Lead cannot invent requirements, statuses, notes or evidence.
	isTrue, isFalse := func(string) bool { return true }, func(string) bool { return false }
	for _, bad := range []string{
		`{"findings":[{"id":"nope","status":"missing","note":"x"}]}`,
		`{"findings":[{"id":"download","status":"missing","note":"x"},{"id":"download","status":"complete"}]}`,
		`{"findings":[{"id":"download","status":"delivered","note":"x"}]}`,
		`{"findings":[{"id":"download","status":"missing"}]}`,
		`{"findings":[]}`,
	} {
		if _, err := readGapFindings(mustGapResult(t, bad), spec, isTrue, isTrue); err == nil {
			t.Fatal("accepted finding", bad)
		}
	}
	// complete needs test evidence, not just any file, and a source file is
	// not test evidence.
	for _, bad := range []string{
		`{"findings":[{"id":"download","status":"missing","note":"x"},{"id":"export","status":"unverified","note":"y"},{"id":"list","status":"complete","evidence":["src/app.js"],"note":"z"}]}`,
		`{"findings":[{"id":"download","status":"missing","note":"x"},{"id":"export","status":"unverified","note":"y"},{"id":"list","status":"complete","note":"z"}]}`,
		// Every requirement in the scope must be reported.
		`{"findings":[{"id":"download","status":"missing","note":"x"},{"id":"export","status":"unverified","note":"y"}]}`,
	} {
		if _, err := readGapFindings(mustGapResult(t, bad), spec, isTrue, isFalse); err == nil {
			t.Fatal("accepted finding", bad)
		}
	}
	// A missing requirement may cite behavior files; complete cites tests.
	ok := `{"findings":[{"id":"download","status":"missing","note":"x","evidence":["src/app.js"]},{"id":"export","status":"unverified","evidence":["src/export.js"],"note":"y"},{"id":"list","status":"complete","evidence":["tests/list.test.js"],"note":"z"}]}`
	if _, err := readGapFindings(mustGapResult(t, ok), spec, isTrue, isFalse); err != nil {
		t.Fatal(err)
	}
	findings, err := readGapFindings(mustGapResult(t, gapReplyGood), spec, isTrue, isTrue)
	if err != nil || len(findings) != 3 {
		t.Fatal(err, findings)
	}
	// Evidence must exist on the revision.
	if _, err = readGapFindings(mustGapResult(t, gapReplyGood), spec, isFalse, isFalse); err == nil {
		t.Fatal("accepted invented evidence")
	}
	// Every evidence item is checked alone: a valid first item must not
	// carry later invented items past the revision or test-evidence check.
	for _, bad := range []string{
		`{"findings":[{"id":"download","status":"missing","note":"x"},{"id":"export","status":"unverified","evidence":["src/export.js"],"note":"y"},{"id":"list","status":"complete","evidence":["tests/list.test.js","no-such-thing"],"note":"z"}]}`,
	} {
		isCase := func(s string) bool { return s == "download-case" }
		isFile := func(s string) bool { return s == "tests/list.test.js" }
		if _, err = readGapFindings(mustGapResult(t, bad), spec, isFile, isCase); err == nil {
			t.Fatal("accepted invented evidence after a valid item", bad)
		}
	}
}

func gapSpecFor(t *testing.T, body string) gapSpec {
	t.Helper()
	path := filepath.Join(t.TempDir(), "scope.json")
	if err := os.WriteFile(path, []byte(body), 0600); err != nil {
		t.Fatal(err)
	}
	spec, _, _, _, err := readGapSpec(path)
	if err != nil {
		t.Fatal(err)
	}
	return spec
}

func mustGapResult(t *testing.T, body string) gapLeadResult {
	t.Helper()
	res, err := readGapResult(strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	return res
}

// gapFixture is a disposable project with real Git, real PostgreSQL and a
// fixture Lead that answers gap review and planning from files.
type gapFixture struct {
	t         *testing.T
	ctx       context.Context
	dir       string
	work      string
	repo      string
	dbURL     string
	project   string
	specFile  string
	stateFile string
	s         *ledger.Store
	p         runner.Project
	logFile   string
}

func newGapFixture(t *testing.T) *gapFixture {
	t.Helper()
	f := &gapFixture{t: t, ctx: t.Context(), dir: t.TempDir()}
	f.work = filepath.Join(f.dir, "work")
	f.repo = filepath.Join(f.dir, "origin.git")
	f.dbURL = pgtest.URL(t)
	f.specFile = filepath.Join(f.dir, "private", "scope.json")
	f.stateFile = f.specFile + ".gaps.json"
	f.logFile = filepath.Join(f.dir, "lead.log")
	write := func(path, body string, mode os.FileMode) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(body), mode); err != nil {
			t.Fatal(err)
		}
	}
	git := func(in string, args ...string) {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = in
		cmd.Env = append(os.Environ(), "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null", "GIT_AUTHOR_NAME=test", "GIT_AUTHOR_EMAIL=test@localhost", "GIT_COMMITTER_NAME=test", "GIT_COMMITTER_EMAIL=test@localhost")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatal(args, err, string(out))
		}
	}
	if err := os.MkdirAll(f.work, 0700); err != nil {
		t.Fatal(err)
	}
	git(f.dir, "init", "-q", "--bare", f.repo)
	git(f.work, "init", "-q")
	lead := filepath.Join(f.dir, "lead")
	write(lead, `#!/bin/sh
req=$(cat)
printf '%s\n' "$req" >>'`+f.logFile+`'
[ -f '`+filepath.Join(f.dir, "fail")+`' ] && exit 5
case "$MW_PLANNER_MODE" in
  gap-review) exec cat '`+filepath.Join(f.dir, "lead-reply.json")+`' ;;
  *) exec cat '`+filepath.Join(f.dir, "lead-plan.json")+`' ;;
esac
exit 4
`, 0700)
	t.Setenv("MW_PLANNER", lead)
	f.commit(map[string]string{
		"README.md":                    "# Invoices\nApproved scope: download, export and list invoices.\n",
		"src/app.js":                   "export const list = () => []\n",
		"src/export.js":                "export const csv = () => ''\n",
		"tests/list.test.js":           "test('list', () => {})\n",
		"e2e/cases/download-case.json": `{"id":"download-case","steps":[{"action":"open"}]}`,
	})
	// The repository path is unique per fixture, so tests that share the
	// disposable database never collide on the project key.
	f.project = f.repo
	s, err := ledger.Open(f.ctx, f.dbURL, f.project)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Close)
	if err = s.Bind(f.ctx, f.repo); err != nil {
		t.Fatal(err)
	}
	f.s, f.p = s, runner.Project{Repo: f.repo}
	f.writeSpec(gapSpecOff)
	t.Setenv("MW_PRODUCT_SPEC", f.specFile)
	write(filepath.Join(f.dir, "lead-reply.json"), gapReplyGood, 0600)
	write(filepath.Join(f.dir, "lead-plan.json"), gapPlanReply, 0600)
	return f
}

func (f *gapFixture) commit(files map[string]string) {
	f.t.Helper()
	for path, body := range files {
		path = filepath.Join(f.work, path)
		if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			f.t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(body), 0600); err != nil {
			f.t.Fatal(err)
		}
	}
	git := func(in string, args ...string) {
		f.t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = in
		cmd.Env = append(os.Environ(), "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null", "GIT_AUTHOR_NAME=test", "GIT_AUTHOR_EMAIL=test@localhost", "GIT_COMMITTER_NAME=test", "GIT_COMMITTER_EMAIL=test@localhost")
		if out, err := cmd.CombinedOutput(); err != nil {
			f.t.Fatal(args, err, string(out))
		}
	}
	git(f.work, "add", ".")
	git(f.work, "commit", "-qm", "change")
	git(f.work, "push", "-q", f.repo, "HEAD:refs/heads/main")
}

func (f *gapFixture) writeSpec(settings string) {
	f.t.Helper()
	body := gapSpecOff
	if settings != gapSpecOff {
		body = strings.Replace(gapSpecOff, `"gapReview": {"enabled": true}`, `"gapReview": `+settings, 1)
	}
	if err := os.MkdirAll(filepath.Dir(f.specFile), 0700); err != nil {
		f.t.Fatal(err)
	}
	if err := os.WriteFile(f.specFile, []byte(body), 0600); err != nil {
		f.t.Fatal(err)
	}
}

func (f *gapFixture) setReply(body string) {
	f.t.Helper()
	if err := os.WriteFile(filepath.Join(f.dir, "lead-reply.json"), []byte(body), 0600); err != nil {
		f.t.Fatal(err)
	}
}

func (f *gapFixture) calls(mode string) int {
	data, _ := os.ReadFile(f.logFile)
	return strings.Count(string(data), `"mode":"`+mode+`"`)
}

func (f *gapFixture) gapCalls() int { return f.calls("gap-review") }

// setAllStages moves every work item of this project to the given stage, as
// an operator would by pausing or resolving items, so ready work drains.
func (f *gapFixture) setAllStages(stage string) error {
	conn, err := pgx.Connect(f.ctx, f.dbURL)
	if err != nil {
		return err
	}
	defer conn.Close(f.ctx)
	_, err = conn.Exec(f.ctx, `UPDATE mw3_work SET body=jsonb_set(body,'{stage}',to_jsonb($1::text)) WHERE project=$2`, stage, f.project)
	return err
}

func (f *gapFixture) run(mode string) gapReport {
	f.t.Helper()
	r, err := runGapReview(f.ctx, f.s, f.p, f.specFile, f.stateFile, mode)
	if err != nil {
		log, _ := os.ReadFile(f.logFile)
		f.t.Fatalf("run: %v\nlead log:\n%s", err, log)
	}
	return r
}

// setStage moves one work item to a terminal stage, as an operator
// archiving a superseded commission would.
func (f *gapFixture) setStage(id int64, stage string) {
	f.t.Helper()
	conn, err := pgx.Connect(f.ctx, f.dbURL)
	if err != nil {
		f.t.Fatal(err)
	}
	defer conn.Close(f.ctx)
	if _, err = conn.Exec(f.ctx, `UPDATE mw3_work SET body=jsonb_set(body,'{stage}',to_jsonb($1::text)) WHERE id=$2 AND project=$3`, stage, id, f.project); err != nil {
		f.t.Fatal(err)
	}
}

func (f *gapFixture) workCount() int {
	f.t.Helper()
	st, err := f.s.State(f.ctx)
	if err != nil {
		f.t.Fatal(err)
	}
	return len(st.Work)
}

// insertParked writes one parked work item for an unrelated requirement
// straight into the ledger, the way a real stalled item looks after retries.
func (f *gapFixture) insertParked() {
	f.t.Helper()
	id := f.insertWork("Unrelated parked item", "Requirement unrelated-parked: An unrelated parked item.", "queued", 3)
	// Prove the fixture really produced a parked item, not just a queued one.
	st, err := f.s.State(f.ctx)
	if err != nil {
		f.t.Fatal(err)
	}
	for _, wk := range st.Work {
		if wk.ID == id && !wk.Parked() {
			f.t.Fatal("fixture item is not parked", wk)
		}
	}
}

// insertWork writes one work item straight into the ledger.
func (f *gapFixture) insertWork(title, goal, stage string, failures int64) int64 {
	f.t.Helper()
	conn, err := pgx.Connect(f.ctx, f.dbURL)
	if err != nil {
		f.t.Fatal(err)
	}
	defer conn.Close(f.ctx)
	body := map[string]any{"title": title, "criteria": "unrelated", "stage": stage, "goal": goal}
	if failures > 0 {
		body["failures"] = failures
	}
	var id int64
	if err = conn.QueryRow(f.ctx, `INSERT INTO mw3_work(project,body) VALUES($2,$1) RETURNING id`, body, f.project).Scan(&id); err != nil {
		f.t.Fatal(err)
	}
	if _, err = conn.Exec(f.ctx, `UPDATE mw3_work SET body=jsonb_set(body,'{id}',to_jsonb($1::bigint)) WHERE id=$1`, id); err != nil {
		f.t.Fatal(err)
	}
	return id
}

func TestGapReviewLifecycle(t *testing.T) {
	f := newGapFixture(t)

	// Pause: nothing is asked and nothing is written.
	if err := f.s.Pause(f.ctx, true); err != nil {
		t.Fatal(err)
	}
	r, err := runGapReview(f.ctx, f.s, f.p, f.specFile, f.stateFile, "run")
	if err != nil || !r.Paused || f.gapCalls() != 0 {
		t.Fatal("paused review asked the Lead", err, r)
	}
	if _, err = os.Stat(f.stateFile); !os.IsNotExist(err) {
		t.Fatal("paused review wrote state")
	}
	// Lead status names the pause as the reason for inactivity.
	if line := gapStatusLine(true); !strings.Contains(line, "paused") {
		t.Fatal("status line omits the pause", line)
	}
	if err = f.s.Pause(f.ctx, false); err != nil {
		t.Fatal(err)
	}

	// Reporting never creates work while building stays off. The unrelated
	// parked item is present from the start and never stops the review.
	f.insertParked()
	r = f.run("run")
	if f.gapCalls() != 1 || !r.Asked || len(r.Findings) != 3 || f.workCount() != 1 {
		t.Fatal("first review", r, f.workCount())
	}
	find := func(id string) gapFinding {
		for _, fi := range r.Findings {
			if fi.ID == id {
				return fi
			}
		}
		t.Fatal("missing finding", id, r.Findings)
		return gapFinding{}
	}
	if find("download").Status != "missing" || find("download").References[0] != "README.md#download" || find("export").Status != "unverified" || find("list").Status != "complete" {
		t.Fatal("statuses", r.Findings)
	}
	if !strings.Contains(find("download").Note, "No download endpoint") {
		t.Fatal("gap note", find("download"))
	}
	if info, err := os.Stat(f.stateFile); err != nil || info.Mode().Perm() != 0600 {
		t.Fatal("report file is not private", err)
	}
	// The request carries scope, guidance, feature map fields and open work.
	data, _ := os.ReadFile(f.logFile)
	req := string(data)
	for _, want := range []string{`"mode":"gap-review"`, `"requirements":[{`, `"id":"download"`, `"open_work":[`, `"live_work":0`, `"guidance":["README.md"]`, `"feature_map":[`} {
		if !strings.Contains(req, want) {
			t.Fatal("Lead request lacks", want)
		}
	}

	// A repeat on the same revision does not ask again and shows the reason.
	r = f.run("run")
	if f.gapCalls() != 1 || r.Asked || r.Skipped == "" {
		t.Fatal("repeat asked the Lead", r)
	}
	if r = f.run("startup"); r.Asked || r.Skipped == "" {
		t.Fatal("startup with a review already recorded asked again", r)
	}

	// A failed Lead call backs off: the loop does not retry this revision.
	if err = os.WriteFile(filepath.Join(f.dir, "fail"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	f.commit(map[string]string{"src/app.js": "export const list = () => [{}]\n"})
	if _, err = runGapReview(f.ctx, f.s, f.p, f.specFile, f.stateFile, "run"); err == nil {
		t.Fatal("failed Lead accepted")
	}
	st, err := readGapState(f.stateFile)
	if err != nil || st.Failed == "" || st.Idle == "" {
		t.Fatal("failure not recorded", err, st)
	}
	if r = f.run("startup"); r.Asked || r.Skipped == "" {
		t.Fatal("backoff asked the Lead again", r)
	}
	if err = os.Remove(filepath.Join(f.dir, "fail")); err != nil {
		t.Fatal(err)
	}

	// The operator enables building from the approved scope. The new spec
	// digest triggers a fresh review on the same revision, and exactly one
	// missing requirement is commissioned, bounded by maxBuild (default 1).
	f.writeSpec(`{"enabled": true, "build": true}`)
	f.commit(map[string]string{"src/app.js": "export const list = () => [1]\n"})
	r = f.run("run")
	if f.gapCalls() != 3 || len(r.Commissioned) != 1 || f.workCount() != 2 { // parked item + one commissioned
		t.Fatal("commissioning", r, f.workCount(), f.gapCalls())
	}
	if r.Findings[0].Status != "underway" || len(r.Findings[0].Work) != 1 {
		t.Fatal("commissioned finding", r.Findings[0])
	}
	// The goal carries the requirement text and references verbatim.
	var commissionedID int64
	st2, err := f.s.State(f.ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, wk := range st2.Work {
		if strings.Contains(wk.Goal, "Requirement download: Download my invoice") {
			commissionedID = wk.ID
		}
	}
	if commissionedID == 0 || commissionedID != r.Commissioned[0] {
		t.Fatal("commissioned goal missing", st2.Work, r.Commissioned)
	}
	for _, wk := range st2.Work {
		if wk.ID == commissionedID && (!strings.Contains(wk.Goal, "README.md#download") || !strings.Contains(wk.Goal, "Alice gets invoice 123")) {
			t.Fatal("commissioned goal text", wk.Goal)
		}
	}

	// A restart never repeats the requirement: even with the state file gone,
	// the ledger deduplicates the identical goal without planning it again.
	spec, _, _, _, err := readGapSpec(f.specFile)
	if err != nil {
		t.Fatal(err)
	}
	if err = os.Remove(f.stateFile); err != nil {
		t.Fatal(err)
	}
	r = f.run("startup")
	if len(r.Commissioned) != 0 || f.workCount() != 2 {
		t.Fatal("repeated commission after restart", r, f.workCount())
	}
	ids, err := f.s.Goal(f.ctx, gapGoal(spec.Requirements[0]))
	if err != nil || len(ids) != 1 || ids[0] != commissionedID {
		t.Fatal("goal dedup", err, ids)
	}

	// Exhausted scope: a review that finds nothing missing reports the reason
	// and never invents work, and Lead status shows the result and the reason.
	// Export gets real ledger work so its underway claim is backed by the
	// ledger, the only place an underway status is real.
	f.insertWork("Export work", "Requirement export: Export invoices as CSV. A logged-in user exports every invoice.", "ready", 0)
	f.setReply(gapReplyDone)
	f.writeSpec(`{"enabled": true}`)
	r = f.run("run")
	if f.gapCalls() != 5 {
		t.Fatal("unexpected ask", r, f.gapCalls())
	}
	if r.Commissioned != nil || !strings.Contains(r.Idle, "scope exhausted") {
		t.Fatal("idle reason", r)
	}
	line := gapStatusLine(false)
	if !strings.Contains(line, "last result") || !strings.Contains(line, "scope exhausted") {
		t.Fatal("lead status line", line)
	}

	// No busy loop: an idle review never asks the Lead again.
	stop, cancel := context.WithCancel(f.ctx)
	done := make(chan struct{})
	go func() { gapLoop(stop, f.s, f.p, 20*time.Millisecond); close(done) }()
	time.Sleep(150 * time.Millisecond)
	cancel()
	<-done
	if f.gapCalls() != 5 {
		t.Fatal("busy loop asked the Lead", f.gapCalls())
	}
}

func TestGapShowReport(t *testing.T) {
	f := newGapFixture(t)
	f.run("run")
	_, _, _, digest, err := readGapSpec(f.specFile)
	if err != nil {
		t.Fatal(err)
	}
	r, err := showGapReview(f.specFile, f.stateFile)
	if err != nil || len(r.Findings) != 3 || r.Skipped != "" {
		t.Fatal("show", err, r)
	}
	// A changed scope is flagged for a fresh review.
	f.writeSpec(`{"enabled": true, "build": true}`)
	if r, err = showGapReview(f.specFile, f.stateFile); err != nil || r.Skipped == "" {
		t.Fatal("stale scope not flagged", err, r)
	}
	_ = digest
}

// Building stays off without an explicit operator setting: an enabled review
// with no build flag never plans anything, even when a requirement is missing.
func TestGapReviewNeverBuildsWithoutConsent(t *testing.T) {
	f := newGapFixture(t)
	f.writeSpec(`{"enabled": true}`)
	r := f.run("run")
	if len(r.Commissioned) != 0 || f.workCount() != 0 {
		t.Fatal("work created without consent", r)
	}
	if find := func() gapFinding {
		for _, fi := range r.Findings {
			if fi.ID == "download" {
				return fi
			}
		}
		t.Fatal("no finding")
		return gapFinding{}
	}(); find.Status != "missing" || len(find.Work) != 0 {
		t.Fatal("missing finding commissioned", find)
	}
}

// Builder-ready work counts the stages waiting for a Builder (ready, rework,
// building) and not items already with the Test Runner (queued), and a test
// directory must be a whole path segment.
func TestGapReadyWorkAndTestPath(t *testing.T) {
	open := []gapWorkRef{
		{Stage: "ready"}, {Stage: "rework"}, {Stage: "building"},
		{Stage: "queued"}, {Stage: "ready", Parked: true},
	}
	if n := gapReadyWork(open); n != 3 {
		t.Fatal("gapReadyWork", n)
	}
	for _, good := range []string{"tests/list.test.js", "src/app_test.go", "a/b/__tests__/x.js", "e2e/cases/c.json", "internal/spec/helper.go"} {
		if !gapTestPath(good) {
			t.Fatal("not test evidence", good)
		}
	}
	for _, bad := range []string{"src/contests/x.js", "src/latest/app.js", "src/app.js", "docs/testing.md"} {
		if gapTestPath(bad) {
			t.Fatal("accepted as test evidence", bad)
		}
	}
}

// An archived commission must not block recommissioning or be reported as
// underway: this test archives the actual gap-review commission (not a
// synthetic goal) and proves the requirement is recommissioned once with
// fresh work, deduplicated on reruns and replaced again after a second
// archive.
func TestGapReviewArchivedCommissionReplaced(t *testing.T) {
	f := newGapFixture(t)
	f.writeSpec(`{"enabled": true, "build": true}`)
	r := f.run("run")
	if len(r.Commissioned) != 1 {
		t.Fatal("no commission", r.Commissioned)
	}
	archived := r.Commissioned[0]
	f.setStage(archived, "archived")
	// Confirm the archived ids are what the ledger returns for the goal text,
	// the exact defect reported: the goal still resolves, but only to
	// archived work.
	spec, _, _, _, err := readGapSpec(f.specFile)
	if err != nil {
		t.Fatal(err)
	}
	ids, err := f.s.Goal(f.ctx, gapGoal(spec.Requirements[0]))
	if err != nil || len(ids) != 1 || ids[0] != archived {
		t.Fatal("fixture goal lookup", err, ids)
	}
	// A new revision with the operator still building from the scope: the
	// archived commission must not hold the requirement underway and must not
	// stop a fresh commission.
	f.commit(map[string]string{"src/app.js": "export const list = () => [11]\n"})
	r = f.run("run")
	if len(r.Commissioned) != 1 || r.Commissioned[0] == archived || f.workCount() != 2 {
		t.Fatal("archived commission blocked or duplicated", r, f.workCount())
	}
	var d *gapFinding
	for i := range r.Findings {
		if r.Findings[i].ID == "download" {
			d = &r.Findings[i]
		}
	}
	if d == nil || d.Status != "underway" || len(d.Work) != 1 || d.Work[0] != r.Commissioned[0] {
		t.Fatal("recommissioned finding", d)
	}
	replacement := r.Commissioned[0]
	// A rerun (new revision) deduplicates: no second replacement.
	f.commit(map[string]string{"src/app.js": "export const list = () => [12]\n"})
	r = f.run("run")
	if len(r.Commissioned) != 0 || f.workCount() != 2 {
		t.Fatal("rerun repeated the replacement", r, f.workCount())
	}
	// The replacement archived in turn chains a further replacement.
	f.setStage(replacement, "archived")
	f.commit(map[string]string{"src/app.js": "export const list = () => [13]\n"})
	r = f.run("run")
	if len(r.Commissioned) != 1 || r.Commissioned[0] == replacement || f.workCount() != 3 {
		t.Fatal("second archive not replaced", r, f.workCount())
	}
}

// A pause issued while the Lead is still planning fences the commission:
// PlanWhileRunning takes the dispatch lock, refuses with ErrPaused and no
// work is created. The pass keeps its state without marking the revision
// failed and reports the pause.
func TestGapReviewPauseDuringPlanning(t *testing.T) {
	f := newGapFixture(t)
	f.writeSpec(`{"enabled": true, "build": true}`)
	// Slow the fixture Lead's gap-review branch so the pause lands during the
	// planning call, after runGapReview has already passed its start check.
	slow := filepath.Join(f.dir, "lead-slow")
	script := "#!/bin/sh\nreq=$(cat)\ncase \"$MW_PLANNER_MODE\" in\n  gap-review) sleep 1; exec cat '" + filepath.Join(f.dir, "lead-reply.json") + "' ;;\n  *) exec cat '" + filepath.Join(f.dir, "lead-plan.json") + "' ;;\nesac\nexit 4\n"
	if err := os.WriteFile(slow, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("MW_PLANNER", slow)
	done := make(chan error, 1)
	go func() {
		time.Sleep(200 * time.Millisecond)
		done <- f.s.Pause(f.ctx, true)
	}()
	t.Cleanup(func() { f.s.Pause(context.Background(), false) })
	r, err := runGapReview(f.ctx, f.s, f.p, f.specFile, f.stateFile, "run")
	if perr := <-done; perr != nil {
		t.Fatal(perr)
	}
	if err != nil || !r.Paused || !r.Asked || len(r.Commissioned) != 0 {
		t.Fatal("pause during planning not fenced", err, r)
	}
	if f.workCount() != 0 {
		t.Fatal("work created despite the pause", f.workCount())
	}
}

// A Lead-reported underway without ledger work is a bare claim: it must not
// block commissioning or hide a gap, so it is reported as unverified.
func TestGapReviewUnderwayClaimNeedsLedgerWork(t *testing.T) {
	f := newGapFixture(t)
	f.setReply(`{"findings":[
{"id":"download","status":"underway","note":"Someone said work is open."},
{"id":"export","status":"unverified","evidence":["src/export.js"],"note":"No test covers it."},
{"id":"list","status":"complete","evidence":["tests/list.test.js"]}
]}`)
	r := f.run("run")
	for _, fi := range r.Findings {
		if fi.ID == "download" {
			if fi.Status != "unverified" || len(fi.Work) != 0 {
				t.Fatal("underway claim accepted without ledger work", fi)
			}
		}
	}
	// With the operator enabling build and a missing finding (no work was
	// ever opened by the false claim), the missing requirement is commissioned:
	// the false underway claim never blocked it.
	f.setReply(gapReplyGood)
	f.writeSpec(`{"enabled": true, "build": true}`)
	f.commit(map[string]string{"src/app.js": "export const list = () => [5]\n"})
	r = f.run("run")
	if len(r.Commissioned) != 1 {
		t.Fatal("claim blocked commissioning", r)
	}
}

// At startup the Lead is asked only when Builder-ready (ready, rework or
// building, unparked) work is
// low. With plenty of ready work the startup review waits.
func TestGapReviewStartupWaitsForHighReadyWork(t *testing.T) {
	f := newGapFixture(t)
	for i := 0; i < 3; i++ {
		f.insertWork(fmt.Sprintf("Ready item %d", i), fmt.Sprintf("Requirement ready-%d: unrelated", i), "ready", 0)
	}
	r := f.run("startup")
	if r.Asked || f.gapCalls() != 0 || !strings.Contains(r.Skipped, "ready work is high") {
		t.Fatal("startup review ran with high ready work", r)
	}
	// An explicit operator run always asks.
	r = f.run("run")
	if !r.Asked || f.gapCalls() != 1 {
		t.Fatal("explicit run did not ask", r)
	}
}

// A planner error while commissioning keeps the state, preserves any
// commission already made in the pass and backs off: the loop never retries
// that revision automatically.
func TestGapReviewCommissionBackoff(t *testing.T) {
	f := newGapFixture(t)
	f.writeSpec(`{"enabled": true, "build": true}`)
	// Break planning only: the gap reply still reports a missing requirement.
	if err := os.WriteFile(filepath.Join(f.dir, "lead-plan.json"), []byte("[]"), 0600); err != nil {
		t.Fatal(err)
	}
	f.commit(map[string]string{"src/app.js": "export const list = () => [2]\n"})
	r, err := runGapReview(f.ctx, f.s, f.p, f.specFile, f.stateFile, "run")
	if err == nil || !strings.Contains(err.Error(), "commission download") {
		t.Fatal("expected a commission error", err, r)
	}
	st, err := readGapState(f.stateFile)
	if err != nil || st.Failed == "" || !strings.Contains(st.Idle, "commission download failed") {
		t.Fatal("failure not recorded", err, st)
	}
	if f.gapCalls() != 1 || f.workCount() != 0 {
		t.Fatal("unexpected calls or work", f.gapCalls(), f.workCount())
	}
	// The loop backs off: startup and ticks do not ask again.
	if r = f.run("startup"); r.Asked || f.gapCalls() != 1 {
		t.Fatal("backoff asked the Lead again", r)
	}
	// An explicit run may retry and commissions exactly once.
	if err = os.WriteFile(filepath.Join(f.dir, "lead-plan.json"), []byte(gapPlanReply), 0600); err != nil {
		t.Fatal(err)
	}
	r = f.run("run")
	if f.gapCalls() != 2 || len(r.Commissioned) != 1 || f.workCount() != 1 {
		t.Fatal("retry after backoff", r, f.gapCalls(), f.workCount())
	}
	if r = f.run("run"); r.Asked || f.workCount() != 1 {
		t.Fatal("repeat commissioned again", r, f.workCount())
	}
}

// A stale ledger status must not survive: a requirement that was complete
// but has no current ledger work, or whose content was edited, is re-judged
// by the fresh Lead finding so a regression is reportable again.
func TestGapReviewStaleStatusDoesNotOverride(t *testing.T) {
	f := newGapFixture(t)
	spec, _, _, _, err := readGapSpec(f.specFile)
	if err != nil {
		t.Fatal(err)
	}
	st := gapState{}.normal()
	st.Requirements["download"] = gapReqState{Hash: gapRequirementHash(spec.Requirements[0]), Status: "complete", Revision: "old"}
	st.Requirements["export"] = gapReqState{Hash: "stale-hash", Status: "underway", Work: []int64{99}}
	if err = writeGapState(f.stateFile, st); err != nil {
		t.Fatal(err)
	}
	f.commit(map[string]string{"src/app.js": "export const list = () => [9]\n"})
	r := f.run("run")
	find := func(id string) gapFinding {
		for _, fi := range r.Findings {
			if fi.ID == id {
				return fi
			}
		}
		t.Fatal("missing finding", id, r.Findings)
		return gapFinding{}
	}
	// The Lead reports download missing and export unverified (gapReplyGood);
	// neither stale status may override the fresh finding.
	if find("download").Status != "missing" || find("download").Work != nil {
		t.Fatal("stale complete survived", find("download"))
	}
	if find("export").Status != "unverified" || len(find("export").Work) != 0 {
		t.Fatal("stale underway from an edited requirement survived", find("export"))
	}
}

// The loop keeps startup mode while ready work is high, runs the startup
// review once ready work drains and only then switches to later passes.
func TestGapReviewLoopDefersStartupUntilReadyLow(t *testing.T) {
	f := newGapFixture(t)
	for i := 0; i < 3; i++ {
		f.insertWork(fmt.Sprintf("Ready item %d", i), fmt.Sprintf("Requirement ready-%d: unrelated", i), "ready", 0)
	}
	stop, cancel := context.WithCancel(f.ctx)
	done := make(chan struct{})
	go func() { gapLoop(stop, f.s, f.p, 20*time.Millisecond); close(done) }()
	defer func() {
		cancel()
		<-done
	}()
	time.Sleep(100 * time.Millisecond)
	if f.gapCalls() != 0 {
		t.Fatal("loop asked while ready work was high", f.gapCalls())
	}
	// Drain the queue: the deferred startup review may now run.
	if err := f.setAllStages("live"); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(3 * time.Second)
	for f.gapCalls() == 0 {
		if time.Now().After(deadline) {
			t.Fatal("deferred startup review never ran")
		}
		time.Sleep(10 * time.Millisecond)
	}
	time.Sleep(80 * time.Millisecond)
	if f.gapCalls() != 1 {
		t.Fatal("loop asked again after the startup review", f.gapCalls())
	}
}

// Live work reconciles a delivered requirement to complete without a new
// commission, but a fresh missing finding is never forced back to complete:
// a regression of delivered behavior is reportable again while the live item
// exists.
func TestGapReviewLiveWorkReconciles(t *testing.T) {
	f := newGapFixture(t)
	liveID := f.insertWork("Live download", "Requirement download: Download my invoice. Delivered.", "live", 0)
	f.commit(map[string]string{"src/app.js": "export const list = () => [3]\n"})
	// The Lead reports the requirement missing: the regression is reported,
	// the live item does not hide it, and no work is commissioned.
	r := f.run("run")
	find := func(id string) gapFinding {
		for _, fi := range r.Findings {
			if fi.ID == id {
				return fi
			}
		}
		t.Fatal("missing finding", id, r.Findings)
		return gapFinding{}
	}
	d := find("download")
	if d.Status != "missing" || !strings.Contains(d.Note, "Live work exists") || len(d.Work) != 1 || d.Work[0] != liveID {
		t.Fatal("regression not reported against live work", d)
	}
	if f.workCount() != 1 || r.Commissioned != nil {
		t.Fatal("unexpected work or commission", r.Commissioned, f.workCount())
	}
	// When the Lead confirms delivery with test evidence, the live item
	// reconciles the requirement to complete on a later revision.
	f.setReply(gapReplyDone)
	f.commit(map[string]string{"src/app.js": "export const list = () => [4]\n"})
	r = f.run("run")
	for i := range r.Findings {
		if r.Findings[i].ID == "download" && (r.Findings[i].Status != "complete" || r.Commissioned != nil) {
			t.Fatal("complete requirement changed", r.Findings[i], r.Commissioned)
		}
	}
	if f.gapCalls() != 2 {
		t.Fatal("unexpected asks", f.gapCalls())
	}
}

// A fresh Lead finding of unverified or blocked is never hidden by ledger
// work: with a live item present the finding stays unverified or blocked
// instead of being rewritten to complete, and an open item does not rewrite
// a blocked finding to underway.
func TestGapReviewLiveWorkKeepsUnverifiedAndBlocked(t *testing.T) {
	f := newGapFixture(t)
	f.insertWork("Live download", "Requirement download: Download my invoice. Delivered.", "live", 0)
	f.insertWork("Open export", "Requirement export: Export invoices as CSV. In progress.", "ready", 0)
	f.setReply(`{"findings":[
{"id":"download","status":"unverified","evidence":["src/app.js"],"note":"Behavior exists but no test covers it."},
{"id":"export","status":"blocked","note":"Behavior exists but the provider is blocked."},
{"id":"list","status":"complete","evidence":["tests/list.test.js"]}
]}`)
	r := f.run("run")
	find := func(id string) gapFinding {
		for _, fi := range r.Findings {
			if fi.ID == id {
				return fi
			}
		}
		t.Fatal("missing finding", id, r.Findings)
		return gapFinding{}
	}
	d := find("download")
	if d.Status != "unverified" || len(d.Work) != 1 {
		t.Fatal("live work hid an unverified finding", d)
	}
	b := find("export")
	if b.Status != "blocked" || len(b.Work) != 1 {
		t.Fatal("open work rewrote a blocked finding to underway", b)
	}
	// Unverified still counts as a gap, so the scope is not exhausted.
	if !strings.Contains(r.Idle, "unverified") && !strings.Contains(r.Result, "unverified") {
		t.Fatal("unverified not reported as a gap", r.Idle, r.Result)
	}
	if strings.Contains(r.Idle, "scope exhausted") {
		t.Fatal("scope reported exhausted with an unverified requirement", r.Idle)
	}
}

// Archived work is terminal: an operator-superseded commission must not hold
// its requirement underway, must not stop a fresh missing report, and must
// not block recommissioning when the operator enables building.
func TestGapReviewArchivedWorkDoesNotHold(t *testing.T) {
	f := newGapFixture(t)
	f.insertWork("Archived download", "Requirement download: Download my invoice. Superseded.", "archived", 0)
	// The archived item is not open work: download is reported missing again.
	r := f.run("run")
	find := func(id string) gapFinding {
		for _, fi := range r.Findings {
			if fi.ID == id {
				return fi
			}
		}
		t.Fatal("missing finding", id, r.Findings)
		return gapFinding{}
	}
	if find("download").Status != "missing" || find("download").Work != nil {
		t.Fatal("archived work held the requirement", find("download"))
	}
	// With building enabled the requirement is recommissioned despite the
	// archived commission (the archived item stays in the ledger).
	f.writeSpec(`{"enabled": true, "build": true}`)
	f.commit(map[string]string{"src/app.js": "export const list = () => [6]\n"})
	r = f.run("run")
	if len(r.Commissioned) != 1 || f.workCount() != 2 {
		t.Fatal("archived work blocked recommissioning", r, f.workCount())
	}
	if find("download").Status != "underway" || len(find("download").Work) != 1 {
		t.Fatal("recommissioned finding", find("download"))
	}
}

// A restart on an already reviewed revision must not block later reviews:
// while the queue is busy, a new approved revision is still reviewed once,
// and the idle reason in the state file always names the current cause.
func TestGapReviewLoopReviewsNewRevisionAfterRestart(t *testing.T) {
	f := newGapFixture(t)
	// Review one revision, then restart on it (a fresh loop starts in
	// startup mode) while the queue is busy.
	r := f.run("run")
	if !r.Asked || f.gapCalls() != 1 {
		t.Fatal("first review", r)
	}
	for i := 0; i < 3; i++ {
		f.insertWork(fmt.Sprintf("Ready item %d", i), fmt.Sprintf("Requirement ready-%d: unrelated", i), "ready", 0)
	}
	r = f.run("startup")
	if r.Asked || !strings.Contains(r.Skipped, "already reviewed") {
		t.Fatal("restart asked again", r)
	}
	st, err := readGapState(f.stateFile)
	if err != nil || !strings.Contains(st.Idle, "already reviewed") {
		t.Fatal("idle reason", err, st)
	}
	// The restarted loop skips the reviewed revision while busy.
	stop, cancel := context.WithCancel(f.ctx)
	done := make(chan struct{})
	go func() { gapLoop(stop, f.s, f.p, 20*time.Millisecond); close(done) }()
	defer func() {
		cancel()
		<-done
	}()
	time.Sleep(120 * time.Millisecond)
	if f.gapCalls() != 1 {
		t.Fatal("loop asked on the reviewed revision", f.gapCalls())
	}
	// A new approved revision is reviewed despite the busy queue, once.
	f.commit(map[string]string{"src/app.js": "export const list = () => [7]\n"})
	deadline := time.Now().Add(3 * time.Second)
	for f.gapCalls() < 2 {
		if time.Now().After(deadline) {
			t.Fatal("new approved revision never reviewed")
		}
		time.Sleep(10 * time.Millisecond)
	}
	time.Sleep(80 * time.Millisecond)
	if f.gapCalls() != 2 {
		t.Fatal("new revision asked repeatedly", f.gapCalls())
	}
	// The idle reason now names the reviewed new revision, not the old one.
	st, err = readGapState(f.stateFile)
	if err != nil || strings.Contains(st.Idle, "ready work is high") || strings.Contains(st.Idle, "failed") {
		t.Fatal("stale idle reason", err, st)
	}
}

// The idle reason is overwritten when the cause changes: a stale reason from
// an earlier skip must not survive a skip with a different cause.
// A paused pass must not consume the startup mode: after unpause, the
// first-ever review still waits for low ready work before it runs.
func TestGapReviewPausedPassKeepsStartupMode(t *testing.T) {
	f := newGapFixture(t)
	for i := 0; i < 3; i++ {
		f.insertWork(fmt.Sprintf("Ready item %d", i), fmt.Sprintf("Requirement ready-%d: unrelated", i), "ready", 0)
	}
	if err := f.s.Pause(f.ctx, true); err != nil {
		t.Fatal(err)
	}
	stop, cancel := context.WithCancel(f.ctx)
	done := make(chan struct{})
	go func() { gapLoop(stop, f.s, f.p, 20*time.Millisecond); close(done) }()
	defer func() {
		cancel()
		<-done
	}()
	time.Sleep(100 * time.Millisecond)
	if f.gapCalls() != 0 {
		t.Fatal("loop asked while paused", f.gapCalls())
	}
	// Unpause with ready work still high: the startup review must keep
	// waiting, not bypass the low-ready-work rule.
	if err := f.s.Pause(f.ctx, false); err != nil {
		t.Fatal(err)
	}
	time.Sleep(120 * time.Millisecond)
	if f.gapCalls() != 0 {
		t.Fatal("startup review bypassed the low-ready-work rule after unpause", f.gapCalls())
	}
	// Drain the queue: the deferred startup review may now run.
	if err := f.setAllStages("live"); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(3 * time.Second)
	for f.gapCalls() == 0 {
		if time.Now().After(deadline) {
			t.Fatal("deferred startup review never ran")
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestGapReviewIdleReasonTracksCause(t *testing.T) {
	f := newGapFixture(t)
	r := f.run("run")
	if !r.Asked {
		t.Fatal("first review", r)
	}
	// Cause 1: already reviewed.
	r = f.run("startup")
	if !strings.Contains(r.Skipped, "already reviewed") {
		t.Fatal("reason 1", r)
	}
	// Cause 2 on a new revision: a failed Lead call backs off.
	f.setReply("{not json")
	f.commit(map[string]string{"src/app.js": "export const list = () => [8]\n"})
	if _, err := runGapReview(f.ctx, f.s, f.p, f.specFile, f.stateFile, "run"); err == nil {
		t.Fatal("bad reply accepted")
	}
	f.setReply(gapReplyGood)
	// Cause 3: the failed revision backs off in loop modes.
	r = f.run("startup")
	if r.Asked || !strings.Contains(r.Skipped, "backing off from failed revision") {
		t.Fatal("reason 3", r)
	}
	st, err := readGapState(f.stateFile)
	if err != nil || !strings.Contains(st.Idle, "backing off") || strings.Contains(st.Idle, "already reviewed") {
		t.Fatal("stale idle reason survived", err, st)
	}
}
