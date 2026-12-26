package runner

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"mainworks.local/v3/internal/ledger"
	"mainworks.local/v3/internal/pgtest"
)

// TestOrderedQueueIsolatedRetry drives the real dispatcher with ten lanes:
// an older verifier still testing the base, a submission whose check fails
// on that speculative base and is requeued once as an isolated retest, a
// follower of the discarded chain, a dependency chain and continuous
// arrivals. Nothing starts a test on top of the unproven retest, nothing is
// charged a defect, the configured capacity is never exceeded and the whole
// train drains.
func TestOrderedQueueIsolatedRetry(t *testing.T) {
	runOrderedQueueIsolatedRetry(t, false)
}

// TestOrderedQueueIsolatedRetryFailing exercises the real dispatcher when
// the isolated retest fails for real on the tested base: nothing starts on
// top of it, no follower or arrival is requeued or charged, the retest
// moves to rework and recovers, and normal parallelism resumes at once.
func TestOrderedQueueIsolatedRetryFailing(t *testing.T) {
	runOrderedQueueIsolatedRetry(t, true)
}

func runOrderedQueueIsolatedRetry(t *testing.T, failRetest bool) {
	t.Helper()
	url := pgtest.URL(t)
	ctx := context.Background()
	root := filepath.Join(t.TempDir(), "isolated-retry")
	logs := queueLogs{root}
	// Every run logs its tested base before anything exits.
	failSecond := ""
	if failRetest {
		failSecond = `
if [ "$MW_TITLE" = "defer" ] && [ ! -e ` + filepath.Join(root, "defer-retest-fail") + ` ]; then
  touch ` + filepath.Join(root, "defer-retest-fail") + `
  sleep 1.5
  echo "testfail $MW_ID end $(date +%s%N)" >> ` + logs.write() + `
  exit 1
fi`
	}
	testScript := `echo "test $MW_ID start $(date +%s%N)" >> ` + logs.write() + `
echo "baselog $MW_ID $MW_BASE start $(date +%s%N)" >> ` + logs.write() + `
if [ "$MW_TITLE" = "older" ]; then sleep 3; fi
if [ "$MW_TITLE" = "defer" ] && [ ! -e ` + filepath.Join(root, "defer-done") + ` ]; then
  touch ` + filepath.Join(root, "defer-done") + `
  sleep 1.5
  exit 1
fi` + failSecond + `
sleep 2
echo "test $MW_ID end $(date +%s%N)" >> ` + logs.write() + ``
	stage := func(name, sleep string) string {
		return `
echo "` + name + ` $MW_ID start $(date +%s%N)" >> ` + logs.write() + `
sleep ` + sleep + `
echo "` + name + ` $MW_ID end $(date +%s%N)" >> ` + logs.write() + ``
	}
	config := map[string]any{
		"Repo":      filepath.Join(root, "origin.git"),
		"TestLanes": 10,
		"Seconds":   30,
		"Builder": `echo "build $MW_ID" >> ` + logs.write() + `
echo "change $MW_ID $(date +%s%N)" >> "change-$MW_ID.txt"
git add -A
git -c user.email=b@l -c user.name=B commit -qm "work $MW_ID"`,
		"TestRunner": testScript,
		"Review":     stage("review", "0.3"),
		"Validate":   stage("validate", "0.3"),
		"Deploy": `echo "deploy $MW_ID $MW_REVISION" >> ` + logs.write() + `
mkdir -p "` + filepath.Join(root, "deployed") + `/$MW_REVISION"
git rev-parse HEAD > "` + filepath.Join(root, "deployed") + `/$MW_REVISION/rev"
echo "$MW_REVISION" > "$MW_OBSERVED_REVISION"`,
		"Live": stage("live", "0.1") + `
echo "$MW_REVISION" > "$MW_OBSERVED_REVISION"`,
	}
	seed := filepath.Join(root, "seed")
	if err := os.MkdirAll(seed, 0o700); err != nil {
		t.Fatal(err)
	}
	git := func(args ...string) {
		t.Helper()
		out, err := exec.Command("git", append([]string{"-C", seed}, args...)...).CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %s", args, out)
		}
	}
	git("init", "-q", "-b", "main")
	if err := os.WriteFile(filepath.Join(seed, "README"), []byte("queue fixture\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	git("add", "README")
	git("-c", "user.email=d@l", "-c", "user.name=D", "commit", "-qm", "seed")
	git("clone", "-q", "--bare", seed, filepath.Join(root, "origin.git"))
	path := filepath.Join(root, "project.json")
	data, err := json.Marshal(config)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	p, key, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	s, err := ledger.Open(ctx, url, key)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	s.SetLanes(p.LaneLimit())
	ids := laneItems(t, s, 3, "older", "defer", "follower")
	step := func(id int64) {
		t.Helper()
		if r, err := p.Automatic(ctx, s, id); err != nil || r.Outcome != "passed" {
			t.Fatalf("work %d: %v %+v", id, err, r)
		}
	}
	waitFor := func(what string, ok func() bool) {
		t.Helper()
		deadline := time.Now().Add(20 * time.Second)
		for !ok() {
			if time.Now().After(deadline) {
				t.Fatalf("timed out waiting for %s", what)
			}
			time.Sleep(20 * time.Millisecond)
		}
	}
	preview := func(id int64) ledger.Work {
		t.Helper()
		w, err := s.Preview(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		return w
	}
	started := func(id int64) func() bool {
		return func() bool {
			data, err := os.ReadFile(logs.write())
			return err == nil && strings.Contains(string(data), "baselog "+fmt.Sprint(id)+" ")
		}
	}
	step(ids[0]) // older builds
	olderDone := make(chan error, 1)
	go func() {
		_, err := p.Automatic(ctx, s, ids[0]) // older tests for three seconds
		olderDone <- err
	}()
	waitFor("older test start", started(ids[0]))
	step(ids[1]) // defer builds
	deferDone := make(chan error, 1)
	go func() {
		_, err := p.Automatic(ctx, s, ids[1]) // fails on the speculative base
		deferDone <- err
	}()
	waitFor("defer test start", started(ids[1]))
	step(ids[2]) // follower builds
	// The follower's run is invalidated mid-run when defer fails; its late
	// Finish is refused, so its error carries no evidence.
	go func() { _, _ = p.Automatic(ctx, s, ids[2]) }()
	waitFor("follower test start", started(ids[2]))
	follower := preview(ids[2])
	if follower.QueueAfter != ids[1] || follower.QueueBase == "" {
		t.Fatalf("follower must descend the speculative chain: after %d base %q", follower.QueueAfter, follower.QueueBase)
	}
	discarded := follower.QueueBase
	if err := <-deferDone; err != nil {
		t.Fatalf("defer speculative run: %v", err)
	}
	waitFor("defer requeue", func() bool { return preview(ids[1]).Stage == "queued" })
	waitFor("follower requeue", func() bool { return preview(ids[2]).Stage == "queued" })
	retestQueued := time.Now()
	deferWork := preview(ids[1])
	if !deferWork.NeedsTestedBase || !deferWork.Isolated || deferWork.Failures != 0 || deferWork.Retries != 0 || deferWork.Recoveries != 0 {
		t.Fatalf("defer is not a clean isolated retest: %+v", deferWork)
	}
	follower = preview(ids[2])
	if follower.Failures != 0 || follower.Retries != 0 || follower.Recoveries != 0 {
		t.Fatalf("follower charged: %+v", follower)
	}
	// The ledger records the actual attempts: the discarded base is the
	// candidate defer itself prepared, and the Coordinator requeued the
	// follower for that discarded chain.
	evState, err := s.State(ctx)
	if err != nil {
		t.Fatal(err)
	}
	prepared, requeued := false, 0
	for _, e := range evState.Events {
		switch {
		case e.WorkID == ids[1] && e.Action == "prepared" && strings.Contains(e.Detail, discarded):
			prepared = true
		case e.WorkID == ids[2] && e.Action == "requeued" && e.Actor == "Coordinator":
			requeued++
		}
	}
	if !prepared || requeued == 0 {
		for _, ev := range evState.Events {
			t.Logf("ev %d %s %s: %s", ev.WorkID, ev.Actor, ev.Action, firstLine(ev.Detail))
		}
		t.Fatalf("missing evidence: defer prepared discarded base %v, follower requeues %d", prepared, requeued)
	}
	// Continuous arrivals join while the retest waits and verifies.
	var arrivals []int64
	arrived := make(chan struct{})
	newArrival := func(i int) int64 {
		w, err := s.CreateBrief(ctx, ledger.Brief{Title: fmt.Sprintf("arrival %d", i), Criteria: "independent"})
		if err != nil {
			t.Error(err)
		}
		return w.ID
	}
	for i := 0; i < 4; i++ {
		arrivals = append(arrivals, newArrival(i))
	}
	// A dependency chain arrives too: its follower waits for its head to go
	// live and never holds or jumps the isolated retest.
	planned, err := s.Plan(ctx, "isolated retry dependents", []ledger.Brief{
		{Title: "dependent head", Criteria: "independent"},
		{Title: "dependent follower", Criteria: "independent"},
	})
	if err != nil {
		t.Fatal(err)
	}
	arrivals = append(arrivals, planned...)
	more := make([]int64, 6)
	go func() {
		defer close(arrived)
		for i := range more {
			time.Sleep(300 * time.Millisecond)
			more[i] = newArrival(4 + i)
		}
	}()
	runToLive(t, ctx, s, p)
	<-arrived
	runToLive(t, ctx, s, p)
	if err := <-olderDone; err != nil {
		t.Fatalf("older test: %v", err)
	}
	arrivals = append(arrivals, more...)
	type run struct {
		base  string
		start time.Time
	}
	runs := map[int64][]run{}
	baseFields, _ := line(t, logs, "baselog")
	for _, f := range baseFields {
		parts := strings.Fields(f)
		if len(parts) < 5 {
			continue
		}
		var id, ns int64
		fmt.Sscanf(parts[1], "%d", &id)
		fmt.Sscanf(parts[4], "%d", &ns)
		runs[id] = append(runs[id], run{parts[2], time.Unix(0, ns)})
	}
	logEnd := func(prefix string, id int64) []time.Time {
		fields, _ := line(t, logs, prefix)
		var ends []time.Time
		for _, f := range fields {
			parts := strings.Fields(f)
			if len(parts) == 4 && parts[1] == fmt.Sprint(id) && parts[2] == "end" {
				var ns int64
				fmt.Sscanf(parts[3], "%d", &ns)
				ends = append(ends, time.Unix(0, ns))
			}
		}
		return ends
	}
	// defer ran the failed speculative run and then one fresh isolated
	// retest on the older verifier's proven candidate (plus a reworked
	// pass when the isolated retest fails for real).
	deferRuns, deferEnds := runs[ids[1]], logEnd("test", ids[1])
	var retestEnd time.Time
	if failRetest {
		deferFails := logEnd("testfail", ids[1])
		if len(deferRuns) != 3 || len(deferFails) != 1 || len(deferEnds) != 1 {
			t.Fatalf("failing defer tested %v with %d retest fails and %d passes, want speculative fail, isolated retest fail, and reworked pass", deferRuns, len(deferFails), len(deferEnds))
		}
		retestEnd = deferFails[0]
	} else {
		if len(deferRuns) != 2 || len(deferEnds) != 1 {
			t.Fatalf("defer tested %v with %d completions, want one failed speculative run and one isolated retest", deferRuns, len(deferEnds))
		}
		retestEnd = deferEnds[0]
	}
	olderWork, deferFinal := preview(ids[0]), preview(ids[1])
	if !deferRuns[1].start.After(retestQueued) || deferRuns[1].start.After(retestEnd) {
		t.Fatalf("isolated retest was not a fresh attempt after the requeue: %v, queued %v, end %v", deferRuns[1].start, retestQueued, retestEnd)
	}
	if olderWork.Candidate == "" || deferRuns[1].base != olderWork.Candidate {
		t.Fatalf("isolated retest ran on %s, want the older verifier's proven candidate %s", deferRuns[1].base, olderWork.Candidate)
	}
	if deferFinal.Stage != "live" || deferFinal.Candidate == "" {
		t.Fatalf("isolated retest did not deliver: stage %s candidate %q", deferFinal.Stage, deferFinal.Candidate)
	}
	// While the retest waited and verified, no other test started: no new
	// chain of guesses grew on top of it and no descendant retried alone.
	for id, rs := range runs {
		for _, r := range rs {
			if id != ids[1] && r.start.After(retestQueued) && r.start.Before(retestEnd) {
				t.Fatalf("work %d started a test behind the unproven isolated retest at %v (window %v..%v)", id, r.start, retestQueued, retestEnd)
			}
		}
	}
	// The follower ran once on the discarded speculative base before the
	// failure, never during the retest window, and resumed afterwards.
	doomed, healed := 0, 0
	for _, r := range runs[ids[2]] {
		if r.base == discarded && r.start.Before(retestQueued) {
			doomed++
		}
		if r.start.After(retestEnd) {
			healed++
			if r.base == discarded && (failRetest || deferFinal.Candidate != discarded) {
				t.Fatalf("follower retested on the discarded base %s after the retest finished", discarded)
			}
		}
	}
	if doomed != 1 || healed == 0 {
		t.Fatalf("follower runs %v: %d on the discarded base before the failure, %d after the retest", runs[ids[2]], doomed, healed)
	}
	// No global lane reduction: while the isolated retest verified, the
	// older change kept moving through review or validation beside it, so
	// in-flight work overlapped the retest instead of the whole pipeline
	// pausing for it.
	retestStart := deferRuns[1].start
	overlap := false
	var beside []string
	for _, name := range []string{"review", "validate"} {
		begin, end := stageInterval(t, logs, name, ids[0])
		beside = append(beside, fmt.Sprintf("%s %v..%v", name, begin, end))
		if begin.Before(retestEnd) && end.After(retestStart) {
			overlap = true
		}
	}
	if !overlap {
		t.Fatalf("older change did not progress beside the isolated retest %v..%v: %v", retestStart, retestEnd, beside)
	}
	// Every arrival tested only after the retest finished.
	for _, id := range arrivals {
		for _, r := range runs[id] {
			if r.start.Before(retestEnd) {
				t.Fatalf("arrival %d tested on top of the unproven isolated retest at %v, before %v", id, r.start, retestEnd)
			}
		}
	}
	st, err := s.State(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, w := range st.Work {
		wantFailures := 0
		if failRetest && w.ID == ids[1] {
			wantFailures = 1
		}
		if w.Stage != "live" || w.Failures != wantFailures || w.Retries != 0 || w.Recoveries != 0 {
			t.Fatalf("work %d (%s) stage %s failures %d (want %d) retries %d recoveries %d", w.ID, w.Title, w.Stage, w.Failures, wantFailures, w.Retries, w.Recoveries)
		}
	}
	// Configured capacity: never more than ten pipeline stages at once, and
	// the recovery after the retest runs work in parallel.
	type stageSpan struct{ start, end time.Time }
	spans := []stageSpan{}
	for _, name := range []string{"test", "review", "validate"} {
		fields, _ := line(t, logs, name)
		open := map[string]time.Time{}
		for _, f := range fields {
			parts := strings.Fields(f)
			if len(parts) != 4 {
				continue
			}
			var ns int64
			fmt.Sscanf(parts[3], "%d", &ns)
			if parts[2] == "start" {
				open[parts[1]] = time.Unix(0, ns)
			} else if begin, ok := open[parts[1]]; ok {
				spans = append(spans, stageSpan{begin, time.Unix(0, ns)})
				delete(open, parts[1])
			}
		}
	}
	peak, recovery := 0, 0
	for _, a := range spans {
		n := 0
		for _, b := range spans {
			if !a.start.Before(b.start) && a.start.Before(b.end) {
				n++
			}
		}
		peak = max(peak, n)
		if a.start.After(retestEnd) {
			recovery = max(recovery, n)
		}
	}
	if peak > 10 {
		t.Fatalf("pipeline concurrency %d exceeded the configured ten lanes", peak)
	}
	if recovery < 2 {
		t.Fatalf("recovery after the isolated retest ran serially: peak %d", recovery)
	}
}
