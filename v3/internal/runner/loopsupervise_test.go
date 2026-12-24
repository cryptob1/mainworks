package runner

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"mainworks.local/v3/internal/ledger"
)

// Offline coverage of the runner's reread-loop supervision (#6012).

func fastLoopPolls(t *testing.T) {
	t.Helper()
	old := loopPollInterval
	loopPollInterval = 10 * time.Millisecond
	t.Cleanup(func() { loopPollInterval = old })
}

func appendLoopEvents(t *testing.T, path, line string, n int) {
	t.Helper()
	f, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if _, err := f.WriteString(strings.Repeat(line+"\n", n)); err != nil {
		t.Fatal(err)
	}
}

func loopDoctorCalls(t *testing.T, path string) []string {
	t.Helper()
	b, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		t.Fatal(err)
	}
	var calls []string
	for _, line := range strings.Split(string(b), "\n") {
		if strings.TrimSpace(line) != "" {
			calls = append(calls, line)
		}
	}
	return calls
}

func waitLoop(t *testing.T, done func() bool) {
	t.Helper()
	deadline := time.Now().Add(15 * time.Second)
	for !done() {
		if time.Now().After(deadline) {
			t.Fatal("timed out waiting for the supervisor")
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// loopDoctorProject is a fixture project whose Doctor appends every request
// it receives on stdin as one line to the returned file.
func loopDoctorProject(t *testing.T) (Project, string) {
	t.Helper()
	p, _ := fixture(t)
	dir := t.TempDir()
	p.DoctorDir = filepath.Join(dir, "history")
	calls := filepath.Join(dir, "calls")
	probe := filepath.Join(dir, "doctor.sh")
	script := "#!/bin/sh\ncat >> " + shellQuote(calls) + "\necho >> " + shellQuote(calls) + "\n" +
		`echo '{"code":"reread-loop-noted","diagnosis":"the session rereads one source","action":"feedback"}'` + "\n"
	if err := os.WriteFile(probe, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	p.Doctor = probe
	return p, calls
}

func TestLoopSupervisorRecordedLoopAdvisesOnce(t *testing.T) {
	fastLoopPolls(t)
	p, calls := loopDoctorProject(t)
	a := ledger.Assignment{Work: ledger.Work{ID: 41, Epoch: 3, Stage: "building"}}
	progress := filepath.Join(t.TempDir(), "progress.jsonl")
	s := p.superviseLoop(t.Context(), a, "rev", progress)
	appendLoopEvents(t, progress, `{"read":"5f1d0c"}`, 280)
	waitLoop(t, func() bool { return len(loopDoctorCalls(t, calls)) == 1 })
	appendLoopEvents(t, progress, `{"read":"5f1d0c","evict":1}`, 50)
	time.Sleep(200 * time.Millisecond)
	notes := s.Stop()
	got := loopDoctorCalls(t, calls)
	if len(got) != 1 {
		t.Fatalf("one incident per task and epoch reaches the doctor, got %d", len(got))
	}
	var req map[string]any
	if err := json.Unmarshal([]byte(got[0]), &req); err != nil {
		t.Fatalf("the doctor request is one JSON object: %v", err)
	}
	if req["task"] != float64(41) || req["epoch"] != float64(3) || req["trigger"] != "reread-loop" || req["stage"] != "building" {
		t.Fatalf("unexpected doctor request: %v", req)
	}
	if strings.Contains(got[0], "5f1d0c") {
		t.Fatal("the doctor request never carries read identities")
	}
	if strings.Count(notes, "Reread-loop incident") != 1 || !strings.Contains(notes, "reread-loop-noted (feedback)") {
		t.Fatalf("the private log records one incident and the advice: %q", notes)
	}
}

func TestLoopSupervisorRestartStaleEpochAndRecovery(t *testing.T) {
	fastLoopPolls(t)
	p, calls := loopDoctorProject(t)
	a := ledger.Assignment{Work: ledger.Work{ID: 42, Epoch: 5, Stage: "review"}}
	read := `{"read":"aa"}`
	run := func(a ledger.Assignment, n int, want int) string {
		progress := filepath.Join(t.TempDir(), "progress.jsonl")
		s := p.superviseLoop(t.Context(), a, "rev", progress)
		appendLoopEvents(t, progress, read, n)
		waitLoop(t, func() bool { return len(loopDoctorCalls(t, calls)) >= want })
		time.Sleep(200 * time.Millisecond)
		return s.Stop()
	}
	run(a, 25, 1)
	if notes := run(a, 60, 1); strings.Contains(notes, "Reread-loop incident") {
		t.Fatalf("a restart re-notified the same epoch: %q", notes)
	}
	stale := a
	stale.Epoch = 4
	if notes := run(stale, 60, 1); !strings.Contains(notes, "older than the recorded epoch") {
		t.Fatalf("a stale epoch is never supervised: %q", notes)
	}
	if got := len(loopDoctorCalls(t, calls)); got != 1 {
		t.Fatalf("restart and stale epochs never reach the doctor again, got %d", got)
	}
	next := a
	next.Epoch = 6
	run(next, 25, 2)
	var req map[string]any
	if err := json.Unmarshal([]byte(loopDoctorCalls(t, calls)[1]), &req); err != nil || req["epoch"] != float64(6) {
		t.Fatalf("the new epoch reaches the doctor once: %v %v", req, err)
	}
}

func TestLoopSupervisorHealthyWorkNeverAsks(t *testing.T) {
	fastLoopPolls(t)
	p, calls := loopDoctorProject(t)
	a := ledger.Assignment{Work: ledger.Work{ID: 43, Epoch: 1, Stage: "building"}}
	progress := filepath.Join(t.TempDir(), "progress.jsonl")
	s := p.superviseLoop(t.Context(), a, "rev", progress)
	// A healthy large exploration: distinct reads forcing evictions, findings.
	for i := 0; i < 200; i++ {
		appendLoopEvents(t, progress, fmt.Sprintf(`{"read":"f%d","evict":2}`, i), 1)
		if i%10 == 0 {
			appendLoopEvents(t, progress, `{"findings":true}`, 1)
		}
	}
	// A normal long test: the command reports nothing for many polls.
	time.Sleep(300 * time.Millisecond)
	if notes := s.Stop(); notes != "" {
		t.Fatalf("healthy work records nothing: %q", notes)
	}
	if got := loopDoctorCalls(t, calls); len(got) != 0 {
		t.Fatalf("the doctor is never asked about healthy work: %v", got)
	}
}

func TestLoopSupervisorWithoutDoctorRecordsPrivately(t *testing.T) {
	fastLoopPolls(t)
	t.Setenv("MW_DOCTOR", "")
	p, _ := fixture(t)
	p.Doctor, p.DoctorDir = "", t.TempDir()
	a := ledger.Assignment{Work: ledger.Work{ID: 44, Epoch: 2, Stage: "building"}}
	progress := filepath.Join(t.TempDir(), "progress.jsonl")
	s := p.superviseLoop(t.Context(), a, "rev", progress)
	appendLoopEvents(t, progress, `{"read":"bb"}`, 25)
	waitLoop(t, func() bool { _, err := os.Stat(p.loopState(a.ID)); return err == nil })
	if notes := s.Stop(); !strings.Contains(notes, "No Factory Doctor is configured") {
		t.Fatalf("without a doctor the incident stays recorded privately: %q", notes)
	}
}

// The runner wires the supervision into every launcher it starts.
func TestRunnerSupervisesLauncherProgress(t *testing.T) {
	fastLoopPolls(t)
	p, calls := loopDoctorProject(t)
	p.TestRunner = `test "$MW_EPOCH" = 7; i=0; while [ "$i" -lt 25 ]; do printf '{"read":"x"}\n' >> "$MW_LOOP_PROGRESS"; i=$((i+1)); done; sleep 2`
	a := ledger.Assignment{Work: ledger.Work{ID: 45, Epoch: 7, Title: "Download", Criteria: "Deny Bob", Stage: "verifying", Reason: "waiting"}}
	base, err := p.Base(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	a.Head = base
	var r ledger.Result
	if err := p.execute(t.Context(), a, &r); err != nil {
		t.Log("execute:", err, "outcome:", r.Outcome)
	}
	if got := loopDoctorCalls(t, calls); len(got) != 1 {
		t.Fatalf("the launcher's loop reaches the doctor exactly once, got %d", len(got))
	}
	if !strings.Contains(r.Detail, "Reread-loop incident for work 45 epoch 7") {
		t.Fatalf("the incident is recorded in the private log: %q", r.Detail)
	}
}
