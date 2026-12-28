package main

// TestApprovedGoalFactory is the isolated approved-goals end-to-end test. A
// disposable Git repository and PostgreSQL database, a fake planner as the
// model provider and fast local shell commands: no model, account or network
// is used. Run it with
//   MW_REQUIRE_DATABASE_TESTS=1 go test -count=1 -run 'TestApprovedGoal|TestCommissionBackoff' -v ./cmd/mw

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"mainworks.local/v3/internal/ledger"
	"mainworks.local/v3/internal/pgtest"
	"mainworks.local/v3/internal/runner"
)

func approvedWrite(t *testing.T, path, body string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

func approvedLines(t *testing.T, path string) []string {
	t.Helper()
	data, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		t.Fatal(err)
	}
	text := strings.TrimRight(string(data), "\n")
	if text == "" {
		return nil
	}
	return strings.Split(text, "\n")
}

// approvedProject builds a disposable project with a fake planner and fast
// delivery commands, like the scripted pilot but without any model.
func approvedProject(t *testing.T) (p runner.Project, s *ledger.Store, root, calls, key, dbURL string) {
	t.Helper()
	root = filepath.Join(t.TempDir(), "pilot")
	if out, err := exec.Command("python3", "../../demo/setup.py", root).CombinedOutput(); err != nil {
		t.Fatalf("%s: %v", out, err)
	}
	calls = filepath.Join(root, "calls")
	plan := filepath.Join(root, "plan")
	approvedWrite(t, plan, `#!/bin/sh
set -eu
input=$(cat)
printf '%s\n' "$input" >> '`+calls+`'
case "$input" in
  'First goal') printf '[{"title":"First work","criteria":"The first outcome exists"}]';;
  'Second goal') printf '[{"title":"Second work","criteria":"The second outcome exists"}]';;
  'Third goal') printf '[{"title":"Third work","criteria":"The third outcome exists"}]';;
  'Stuck goal') printf '[{"title":"Stuck work","criteria":"The stuck outcome exists"}]';;
  *) exit 7;;
esac
`)
	if err := os.Chmod(plan, 0o700); err != nil {
		t.Fatal(err)
	}
	var err error
	p, key, err = runner.Load(filepath.Join(root, "project.json"))
	if err != nil {
		t.Fatal(err)
	}
	dbURL = pgtest.URL(t)
	s, err = ledger.Open(t.Context(), dbURL, key)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Close)
	if err = s.Bind(t.Context(), p.Repo); err != nil {
		t.Fatal(err)
	}
	p.Builder = `test -z "$MW_DATABASE_URL"
printf x > "item-$MW_ID"
git add "item-$MW_ID"
git -c user.email=builder@localhost -c user.name=Builder commit -qm "$MW_TITLE"`
	p.TestRunner = "true"
	p.Review = `test -n "$MW_SUBMISSION"`
	p.Validate = "true"
	p.Deploy = `echo "$MW_REVISION" > "$MW_OBSERVED_REVISION"`
	p.Live = `echo "$MW_REVISION" > "$MW_OBSERVED_REVISION"`
	p.Planner = plan
	p.LeadFollowUp = ""
	return p, s, root, calls, key, dbURL
}

// approvedDrain dispatches like mw drain with one worker.
func approvedDrain(t *testing.T, p runner.Project, s *ledger.Store) {
	t.Helper()
	var skipped []int64
	for range 200 {
		id, err := s.Next(t.Context(), skipped...)
		if err != nil {
			t.Fatal(err)
		}
		if id == 0 {
			return
		}
		if _, err = p.Automatic(t.Context(), s, id); err != nil {
			if !errors.Is(err, ledger.ErrBusy) && !errors.Is(err, ledger.ErrStale) && !errors.Is(err, syscall.EWOULDBLOCK) {
				t.Fatal(id, err)
			}
			skipped = append(skipped, id)
			continue
		}
		skipped = nil
	}
	t.Fatal("dispatch did not settle")
}

// approvedDelivered reports whether every goal in the list is fully live.
// The goal IDs are checked first: a dispatcher racing with this helper can
// commit work for a later goal, and a FollowUp snapshot taken before that
// commit would count the new goal's work as delivered. Once the IDs are
// known to exist, a fresh FollowUp read necessarily contains any open work
// for them, so the confirmation below cannot miss a concurrent creator.
func approvedDelivered(t *testing.T, s *ledger.Store, goals []string) bool {
	t.Helper()
	ctx := t.Context()
	for _, goal := range goals {
		ids, err := s.Goal(ctx, goal)
		if err != nil {
			t.Fatal(err)
		}
		if len(ids) == 0 {
			return false
		}
	}
	open, err := s.FollowUp(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, goal := range goals {
		ids, err := s.Goal(ctx, goal)
		if err != nil {
			t.Fatal(err)
		}
		for _, id := range ids {
			for _, w := range open {
				if w.ID == id {
					return false
				}
			}
		}
	}
	return true
}

func TestApprovedGoalFactory(t *testing.T) {
	p, s, root, calls, _, _ := approvedProject(t)
	ctx := t.Context()
	list := filepath.Join(root, "goals.json")
	t.Setenv("MW_APPROVED_GOALS", list)
	t.Setenv("MW_PLANNER", "")
	set := func(goals ...string) {
		t.Helper()
		data, err := json.Marshal(goals)
		if err != nil {
			t.Fatal(err)
		}
		approvedWrite(t, list, string(data))
	}
	commission := func(p runner.Project) (event, reason string) {
		t.Helper()
		var bo goalBackoff
		e, r, err := commissionApproved(ctx, s, p, &bo)
		if err != nil {
			t.Fatal(err)
		}
		return e, r
	}

	// An empty list plans nothing and never reaches the planner.
	set()
	if event, reason := commission(p); event != "" || reason != "" {
		t.Fatalf("empty list: %q %q", event, reason)
	}
	if n := len(approvedLines(t, calls)); n != 0 {
		t.Fatal("the planner ran for an empty list", n)
	}

	// A paused queue with an empty list has no next goal to wait for.
	if err := s.Pause(ctx, true); err != nil {
		t.Fatal(err)
	}
	if event, reason := commission(p); event != "" || reason != "" {
		t.Fatalf("paused empty list: %q %q", event, reason)
	}
	// A paused queue commissions nothing.
	set("First goal")
	if _, reason := commission(p); !strings.Contains(reason, "paused") {
		t.Fatal("missing pause reason:", reason)
	}
	if n := len(approvedLines(t, calls)); n != 0 {
		t.Fatal("the planner ran while paused", n)
	}
	if err := s.Pause(ctx, false); err != nil {
		t.Fatal(err)
	}

	// Two loops race for the same list. Each approved goal is commissioned
	// once, planned once by the fake Lead, and delivered through the usual
	// gates to live.
	set("First goal", "Second goal")
	stop, cancel := context.WithCancel(ctx)
	done := make(chan error, 2)
	for range 2 {
		go func() { done <- dispatch(stop, s, p, []string{"loop", "-workers", "1"}) }()
	}
	deadline := time.Now().Add(60 * time.Second)
	for !approvedDelivered(t, s, []string{"First goal", "Second goal"}) {
		if time.Now().After(deadline) {
			cancel()
			t.Fatal("the approved goals were not delivered in time")
		}
		time.Sleep(20 * time.Millisecond)
	}
	cancel()
	<-done
	<-done
	for _, goal := range []string{"First goal", "Second goal"} {
		ids, err := s.Goal(ctx, goal)
		if err != nil || len(ids) != 1 {
			t.Fatal(goal, "must exist exactly once", ids, err)
		}
	}
	planned := approvedLines(t, calls)
	if len(planned) != 2 || planned[0] != "First goal" || planned[1] != "Second goal" {
		t.Fatal("the planner was not called once per goal in list order", planned)
	}
	// Delivered goals stay delivered: a further idle pass plans nothing.
	if event, reason := commission(p); event != "" || reason != "" {
		t.Fatalf("delivered list commissioned again: %q %q", event, reason)
	}

	// A restart does not replan existing work and picks the next approved goal.
	set("Third goal")
	var bo goalBackoff
	if event, _, err := commissionApproved(ctx, s, p, &bo); err != nil || event == "" {
		t.Fatal("restart did not commission the next goal", event, err)
	}
	if n := len(approvedLines(t, calls)); n != 3 {
		t.Fatal("unexpected planner calls", approvedLines(t, calls))
	}
	if _, reason := commission(p); !strings.Contains(reason, "unresolved") || !strings.Contains(reason, "in progress") {
		t.Fatal("planned work is reported in progress:", reason)
	}
	if n := len(approvedLines(t, calls)); n != 3 {
		t.Fatal("a restart replanned existing work", approvedLines(t, calls))
	}
	// Ordinary in-progress work is not parked or blocked in the Lead status.
	l := &leadSession{ctx: ctx, s: s, p: p}
	var out strings.Builder
	if err := l.Report(&out); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(out.String(), "parked or blocked") {
		t.Fatal("in-progress approved work reported as parked:\n" + out.String())
	}
	if !strings.Contains(out.String(), "Approved goals: 1 (0 delivered, 1 in progress, 0 unplanned)") {
		t.Fatalf("missing in-progress accounting in\n%s", out.String())
	}
	approvedDrain(t, p, s)
	if !approvedDelivered(t, s, []string{"Third goal"}) {
		t.Fatal("the third goal was not delivered")
	}

	// An unavailable planner backs off instead of calling on every idle tick.
	set("Broken goal")
	bo = goalBackoff{}
	if event, reason, err := commissionApproved(ctx, s, p, &bo); err != nil || event != "" || !strings.Contains(reason, "failed") {
		t.Fatal("missing failure reason", event, reason, err)
	}
	if n := len(approvedLines(t, calls)); n != 4 {
		t.Fatal("the planner ran more than once for a failure", approvedLines(t, calls))
	}
	// Within the backoff the planner is not called again.
	if _, reason, err := commissionApproved(ctx, s, p, &bo); err != nil || !strings.Contains(reason, "backoff") {
		t.Fatal("missing backoff reason", reason, err)
	}
	if n := len(approvedLines(t, calls)); n != 4 {
		t.Fatal("the backoff did not hold", approvedLines(t, calls))
	}
	// Replacing the list with a different unplanned goal starts a fresh
	// backoff: a seasoned worker does not keep the old goal's wait.
	set("Another goal")
	if _, reason, err := commissionApproved(ctx, s, p, &bo); err != nil || !strings.Contains(reason, "failed") {
		t.Fatal("a replaced list stayed in the old backoff", reason, err)
	}
	if n := len(approvedLines(t, calls)); n != 5 {
		t.Fatal("the replaced goal did not reach the planner", approvedLines(t, calls))
	}
	set("Broken goal")
	if _, reason, err := commissionApproved(ctx, s, p, &bo); err != nil || !strings.Contains(reason, "failed") {
		t.Fatal("the new goal did not start a fresh backoff", reason, err)
	}
	if n := len(approvedLines(t, calls)); n != 6 {
		t.Fatal("unexpected planner calls after replacing the list", approvedLines(t, calls))
	}

	// Parked work stays unresolved: the reason explains it and later goals
	// wait instead of being masked.
	stuck := p
	stuck.Builder = "exit 1"
	set("Stuck goal", "Fourth goal")
	bo.fails, bo.until, bo.goal = 0, time.Time{}, ""
	if event, _, err := commissionApproved(ctx, s, p, &bo); err != nil || event == "" {
		t.Fatal("the stuck goal was not planned", event, err)
	}
	var stuckID int64
	for i := range 3 {
		ids, err := s.Goal(ctx, "Stuck goal")
		if err != nil || len(ids) != 1 {
			t.Fatal("missing stuck work", err)
		}
		stuckID = ids[0]
		if r, err := stuck.Automatic(ctx, s, stuckID); err != nil || r.Outcome != "failed" {
			t.Fatalf("attempt %d: %v %+v", i+1, err, r)
		}
	}
	w, err := s.Preview(ctx, stuckID)
	if err != nil || !w.Parked() {
		t.Fatal("the work did not park", w, err)
	}
	if _, reason := commission(p); !strings.Contains(reason, "parked") || !strings.Contains(reason, "Stuck goal") {
		t.Fatal("missing parked reason:", reason)
	}
	if ids, _ := s.Goal(ctx, "Fourth goal"); len(ids) != 0 {
		t.Fatal("a later goal was planned behind unresolved work")
	}
	if n := len(approvedLines(t, calls)); n != 7 {
		t.Fatal("the planner skipped past unresolved work", approvedLines(t, calls))
	}

	// Parked project work whose goal is not on the list holds the factory
	// the same way; it is not masked by replacing the list.
	set("Fourth goal")
	if event, reason := commission(p); event != "" || !strings.Contains(reason, "parked") || !strings.Contains(reason, "Stuck goal") {
		t.Fatal("parked work outside the list did not hold commissioning:", event, reason)
	}
	if ids, _ := s.Goal(ctx, "Fourth goal"); len(ids) != 0 {
		t.Fatal("a goal was planned while project work is parked")
	}

	// The Lead status shows the list and the idle reason with the work.
	l = &leadSession{ctx: ctx, s: s, p: p}
	out.Reset()
	if err = l.Report(&out); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"Approved goals: 1", "Idle reason:", "parked", "Stuck goal"} {
		if !strings.Contains(out.String(), want) {
			t.Fatalf("missing %q in\n%s", want, out.String())
		}
	}

	// Drain stays finite: with the same list it exits on the empty queue
	// instead of planning new work.
	finite, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	if err = dispatch(finite, s, p, []string{"drain", "-workers", "1"}); err != nil {
		t.Fatal("drain did not stay finite:", err)
	}
	if ids, _ := s.Goal(ctx, "Fourth goal"); len(ids) != 0 {
		t.Fatal("drain planned new work")
	}
	if n := len(approvedLines(t, calls)); n != 7 {
		t.Fatal("drain called the planner", approvedLines(t, calls))
	}
}

// TestApprovedGoalExclusive pins the fix for the stale-snapshot race between
// two commissioning loops: the ledger commissioning lock covers the reads,
// not only planning. While loop A holds it inside its planner call, loop B
// must neither reach the planner nor see the goal as delivered, and after A
// commits, B reports the goal in progress instead of commissioning again.
// With the reads outside the lock, B counted A's freshly committed goal as
// delivered and commissioned the next goal while the first was in progress.
func TestApprovedGoalExclusive(t *testing.T) {
	p, s, root, _, key, dbURL := approvedProject(t)
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	list := filepath.Join(root, "goals.json")
	t.Setenv("MW_APPROVED_GOALS", list)
	t.Setenv("MW_PLANNER", "")
	if err := os.WriteFile(list, []byte(`["First goal"]`), 0o600); err != nil {
		t.Fatal(err)
	}
	// A second ledger store for the same project, like a second loop process.
	sA, err := ledger.Open(ctx, dbURL, key)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(sA.Close)
	if err = sA.Bind(ctx, p.Repo); err != nil {
		t.Fatal(err)
	}
	// Loop A's planner records its own calls and blocks inside the plan,
	// so A holds the commissioning lock until the test releases it.
	callsA := filepath.Join(root, "callsA")
	release := filepath.Join(root, "release")
	planA := filepath.Join(root, "planA")
	approvedWrite(t, planA, `#!/bin/sh
set -eu
input=$(cat)
printf '%s\n' "$input" >> '`+callsA+`'
if [ "$input" = "First goal" ]; then
  while [ ! -f '`+release+`' ]; do sleep 0.05; done
  printf '[{"title":"First work","criteria":"The first outcome exists"}]'
else
  exit 7
fi
`)
	if err = os.Chmod(planA, 0o700); err != nil {
		t.Fatal(err)
	}
	pA := p
	pA.Planner = planA

	inWindow := make(chan struct{})
	attemptDone := make(chan struct{})
	gate := func() {
		close(inWindow)
		<-attemptDone
	}

	// Loop B enters the commissioning critical section and waits there.
	type call struct {
		event, reason string
		err           error
	}
	bDone := make(chan call, 1)
	go func() {
		var bo goalBackoff
		e, r, err := commissionApprovedGate(ctx, s, p, &bo, gate)
		bDone <- call{e, r, err}
	}()
	<-inWindow

	// Loop A attempts to commission while B holds the lock.
	var boA goalBackoff
	eventA, reasonA, errA := commissionApproved(ctx, sA, pA, &boA)
	close(attemptDone)

	b := <-bDone
	if b.err != nil {
		t.Fatal("loop B failed:", b.err)
	}
	if errA != nil {
		t.Fatal("loop A failed:", errA)
	}
	// A was excluded before reaching its planner.
	if eventA != "" || !strings.Contains(reasonA, "another loop") {
		t.Fatal("loop A commissioned while loop B holds the lock:", eventA, reasonA)
	}
	if seen := approvedLines(t, callsA); len(seen) != 0 {
		t.Fatal("loop A's planner ran while loop B holds the lock", seen)
	}
	// B commissioned the goal exactly once.
	if !strings.Contains(b.event, "commissioned") {
		t.Fatal("loop B did not commission the goal:", b.event, b.reason)
	}
	ids, err := s.Goal(ctx, "First goal")
	if err != nil || len(ids) != 1 {
		t.Fatal("the goal must exist exactly once", ids, err)
	}
	// After A's attempt, B still reports the goal in progress and never
	// plans it again, although A is a separate store and process view.
	var boB goalBackoff
	if event, reason, err := commissionApproved(ctx, s, p, &boB); err != nil || event != "" || !strings.Contains(reason, "in progress") {
		t.Fatal("planned work is not reported in progress:", event, reason, err)
	}
	approvedDrain(t, p, s)
	if !approvedDelivered(t, s, []string{"First goal"}) {
		t.Fatal("the goal was not delivered")
	}
	// Delivered goals stay delivered: no further planner call anywhere.
	if event, reason, err := commissionApproved(ctx, sA, pA, &boA); err != nil || event != "" || reason != "" {
		t.Fatal("a delivered goal was commissioned again:", event, reason, err)
	}
	if seen := approvedLines(t, callsA); len(seen) != 0 {
		t.Fatal("loop A planned for a delivered goal", seen)
	}
}

// TestApprovedGoalStaleSnapshot pins the fix for creators that do not take
// the commissioning lock: `mw goal` and the Lead hand-over commit work
// through planGoalIDs without the lock. A commissioning loop that read the
// open-work snapshot before each goal's IDs counted work committed in between
// as delivered and planned the next goal while the previous one was in
// progress. Now the goal IDs are read first and the snapshot afterwards, so
// the concurrent commit is seen as open work and holds the list.
func TestApprovedGoalStaleSnapshot(t *testing.T) {
	p, s, root, calls, key, dbURL := approvedProject(t)
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	list := filepath.Join(root, "goals.json")
	t.Setenv("MW_APPROVED_GOALS", list)
	t.Setenv("MW_PLANNER", "")
	if err := os.WriteFile(list, []byte(`["First goal","Second goal"]`), 0o600); err != nil {
		t.Fatal(err)
	}
	// A second ledger store for the same project, like an `mw goal` process.
	sA, err := ledger.Open(ctx, dbURL, key)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(sA.Close)
	if err = sA.Bind(ctx, p.Repo); err != nil {
		t.Fatal(err)
	}

	inWindow := make(chan struct{})
	attemptDone := make(chan struct{})
	gate := func() {
		close(inWindow)
		<-attemptDone
	}

	// Loop B enters the commissioning critical section with an empty ledger
	// and waits there, between what used to be the two reads.
	type call struct {
		event, reason string
		err           error
	}
	bDone := make(chan call, 1)
	go func() {
		var bo goalBackoff
		e, r, err := commissionApprovedGate(ctx, s, p, &bo, gate)
		bDone <- call{e, r, err}
	}()
	<-inWindow

	// A creator outside the commissioning lock plans First goal now, exactly
	// like `mw goal` through planGoalIDs.
	if _, _, err = planGoalIDs(ctx, sA, p, "First goal"); err != nil {
		t.Fatal(err)
	}
	close(attemptDone)

	b := <-bDone
	if b.err != nil {
		t.Fatal("loop B failed:", b.err)
	}
	// B must not treat First goal as delivered and plan Second goal behind
	// it: the concurrent commit is open work and holds the ordered list.
	if b.event != "" || !strings.Contains(b.reason, "in progress") || !strings.Contains(b.reason, "First goal") {
		t.Fatalf("the concurrent commit was masked: event %q reason %q", b.event, b.reason)
	}
	// The planner ran exactly once, for the creator, never for Second goal.
	planned := approvedLines(t, calls)
	if len(planned) != 1 || planned[0] != "First goal" {
		t.Fatal("the loop planned behind concurrent work:", planned)
	}
	if ids, err := s.Goal(ctx, "Second goal"); err != nil || len(ids) != 0 {
		t.Fatal("Second goal was planned while First goal is in progress", ids, err)
	}
	ids, err := s.Goal(ctx, "First goal")
	if err != nil || len(ids) != 1 {
		t.Fatal("the goal must exist exactly once", ids, err)
	}
	// After the creator's work is delivered, the loop picks up Second goal.
	approvedDrain(t, p, s)
	if !approvedDelivered(t, s, []string{"First goal"}) {
		t.Fatal("First goal was not delivered")
	}
	var bo goalBackoff
	if event, _, err := commissionApproved(ctx, s, p, &bo); err != nil || !strings.Contains(event, "commissioned") {
		t.Fatal("the next approved goal was not commissioned after delivery:", event, err)
	}
	if n := len(approvedLines(t, calls)); n != 2 {
		t.Fatal("unexpected planner calls", approvedLines(t, calls))
	}
}

// TestApprovedGoalWorkers pins the multi-worker regressions: only the first
// worker of a loop process commissions approved goals, and one backoff is
// shared per process, so an unavailable planner is not retried by other
// workers of the same loop.
func TestApprovedGoalWorkers(t *testing.T) {
	p, s, root, calls, _, _ := approvedProject(t)
	ctx := t.Context()
	list := filepath.Join(root, "goals.json")
	t.Setenv("MW_APPROVED_GOALS", list)
	t.Setenv("MW_PLANNER", "")
	if err := os.WriteFile(list, []byte(`["Broken goal"]`), 0o600); err != nil {
		t.Fatal(err)
	}
	stop, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- dispatch(stop, s, p, []string{"loop", "-workers", "5"}) }()
	// Give the loop more than two idle ticks. With per-worker backoff the
	// five workers would call the planner back to back within this window.
	time.Sleep(7 * time.Second)
	cancel()
	if err := <-done; err != nil && !errors.Is(err, context.DeadlineExceeded) {
		t.Fatal(err)
	}
	callsSeen := approvedLines(t, calls)
	if len(callsSeen) != 1 {
		t.Fatal("the backoff did not hold across five workers:", callsSeen)
	}
}

func TestApprovedGoalsConfiguration(t *testing.T) {
	repo := filepath.Join(t.TempDir(), "repo.git")
	if out, err := exec.Command("git", "init", "-q", "--bare", "-b", "main", repo).CombinedOutput(); err != nil {
		t.Fatalf("%s: %v", out, err)
	}
	p := runner.Project{Repo: repo}
	t.Setenv("MW_APPROVED_GOALS", "")
	if path, err := approvedGoalsPath(p); err != nil || path != "" {
		t.Fatal("an unset variable must disable the feature", path, err)
	}
	dir := t.TempDir()
	outside := filepath.Join(dir, "goals.json")
	for _, bad := range []string{"goals.json", filepath.Join(repo, "goals.json")} {
		t.Setenv("MW_APPROVED_GOALS", bad)
		if _, err := approvedGoalsPath(p); err == nil {
			t.Fatal("accepted", bad)
		}
	}
	t.Setenv("MW_APPROVED_GOALS", outside)
	if _, err := approvedGoalsPath(p); err != nil {
		t.Fatal(err)
	}
	// A path outside the repository but pointing at a directory is refused
	// when it is read, never at planning time.
	t.Setenv("MW_APPROVED_GOALS", dir)
	if _, err := approvedGoalsPath(p); err != nil {
		t.Fatal(err)
	}
	t.Setenv("MW_APPROVED_GOALS", outside)

	// The list is one JSON array of nonempty goal strings, read in order.
	approvedWrite(t, outside, `["Second goal","First goal", "  Third goal  "]`)
	goals, err := readApprovedGoals(outside)
	if err != nil || len(goals) != 3 || goals[0] != "Second goal" || goals[2] != "Third goal" {
		t.Fatal("unexpected list", goals, err)
	}
	for _, bad := range []string{`{}`, `[""]`, `["a",7]`, `"goal"`, `[null]`, `["a",{}`, ``} {
		approvedWrite(t, outside, bad)
		if _, err = readApprovedGoals(outside); err == nil && bad != `` {
			t.Fatal("accepted", bad)
		}
	}
	// A missing or empty file is an empty list, never a planner call.
	if err = os.Remove(outside); err != nil {
		t.Fatal(err)
	}
	if goals, err = readApprovedGoals(outside); err != nil || goals != nil {
		t.Fatal("a missing list must be empty", goals, err)
	}
	approvedWrite(t, outside, "[]")
	if goals, err = readApprovedGoals(outside); err != nil || len(goals) != 0 {
		t.Fatal("an empty list must stay empty", goals, err)
	}
}

func TestCommissionBackoff(t *testing.T) {
	want := []time.Duration{time.Minute, 2 * time.Minute, 4 * time.Minute, 8 * time.Minute, 16 * time.Minute, 30 * time.Minute, 30 * time.Minute}
	for i, d := range want {
		if got := commissionBackoff(i + 1); got != d {
			t.Fatalf("backoff %d: got %s, want %s", i+1, got, d)
		}
	}
	if commissionBackoff(0) != time.Minute {
		t.Fatal("a first failure needs the base backoff")
	}
}
