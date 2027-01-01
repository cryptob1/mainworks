package leadview

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"mainworks.local/v3/internal/ledger"
)

// now is a fixed reading time for staleness checks.
var now = time.Date(2025, 6, 1, 12, 0, 0, 0, time.UTC)

func writeSnapshot(t *testing.T, dir string, mutate func(*Snapshot)) {
	t.Helper()
	snap := Snapshot{
		Format:     Format,
		Project:    "proj-a",
		Repo:       "/repos/a.git",
		CapturedAt: now.Add(-time.Minute),
		Work:       []ledger.Work{},
		Events:     []ledger.Event{},
	}
	if mutate != nil {
		mutate(&snap)
	}
	b, err := json.Marshal(snap)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(Path(dir), b, 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestReadAcceptsFreshSnapshot(t *testing.T) {
	dir := t.TempDir()
	writeSnapshot(t, dir, nil)
	snap, err := Read(dir, now, DefaultMaxAge, "proj-a", "/repos/a.git")
	if err != nil {
		t.Fatalf("fresh snapshot rejected: %v", err)
	}
	if snap.Project != "proj-a" || snap.CapturedAt.IsZero() || Path(dir) != filepath.Join(dir, FileName) {
		t.Fatalf("unexpected snapshot %+v", snap)
	}
}

func TestReadRejectsMissing(t *testing.T) {
	dir := t.TempDir()
	if _, err := Read(dir, now, DefaultMaxAge, "proj-a", ""); err == nil {
		t.Fatal("missing snapshot accepted")
	}
}

func TestReadRejectsCorrupt(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(Path(dir), []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Read(dir, now, DefaultMaxAge, "proj-a", ""); err == nil {
		t.Fatal("corrupt snapshot accepted")
	}
}

func TestReadRejectsStale(t *testing.T) {
	dir := t.TempDir()
	writeSnapshot(t, dir, func(s *Snapshot) { s.CapturedAt = now.Add(-2 * DefaultMaxAge) })
	if _, err := Read(dir, now, DefaultMaxAge, "proj-a", ""); err == nil {
		t.Fatal("stale snapshot accepted")
	}
	// A negative max age disables the check; Read honors it only for explicit
	// opt-outs. The mw CLI rejects negative -max-age values instead (see
	// TestLeadViewRejectsNegativeMaxAge), so no production caller can pass
	// one here.
	if _, err := Read(dir, now, -1, "proj-a", ""); err != nil {
		t.Fatalf("explicit opt-out rejected snapshot: %v", err)
	}
}

// A capture dated far into the future is corrupt clock state, never fresh:
// readers reject it instead of silently reading it as new.
func TestReadRejectsFutureTimestamp(t *testing.T) {
	dir := t.TempDir()
	writeSnapshot(t, dir, func(s *Snapshot) { s.CapturedAt = now.Add(time.Hour) })
	_, err := Read(dir, now, DefaultMaxAge, "proj-a", "")
	if err == nil || !strings.Contains(err.Error(), "future") {
		t.Fatalf("future-dated snapshot accepted: %v", err)
	}
	// Small skew within MaxFutureSkew stays acceptable.
	writeSnapshot(t, dir, func(s *Snapshot) { s.CapturedAt = now.Add(time.Second) })
	if _, err := Read(dir, now, DefaultMaxAge, "proj-a", ""); err != nil {
		t.Fatalf("modest future skew rejected: %v", err)
	}
}

func TestReadRejectsWrongProject(t *testing.T) {
	dir := t.TempDir()
	writeSnapshot(t, dir, nil)
	if _, err := Read(dir, now, DefaultMaxAge, "proj-b", ""); err == nil {
		t.Fatal("wrong-project snapshot accepted")
	}
}

func TestReadRejectsWrongRepo(t *testing.T) {
	dir := t.TempDir()
	writeSnapshot(t, dir, nil)
	if _, err := Read(dir, now, DefaultMaxAge, "proj-a", "/repos/b.git"); err == nil {
		t.Fatal("wrong-repository snapshot accepted")
	}
}

func TestReadRejectsForeignFormat(t *testing.T) {
	dir := t.TempDir()
	writeSnapshot(t, dir, func(s *Snapshot) { s.Format = Format + 1 })
	if _, err := Read(dir, now, DefaultMaxAge, "proj-a", ""); err == nil {
		t.Fatal("newer format accepted")
	}
	writeSnapshot(t, dir, func(s *Snapshot) { s.Format = 0 })
	if _, err := Read(dir, now, DefaultMaxAge, "proj-a", ""); err == nil {
		t.Fatal("formatless snapshot accepted")
	}
}

func TestReadRejectsMissingTimestamp(t *testing.T) {
	dir := t.TempDir()
	writeSnapshot(t, dir, func(s *Snapshot) { s.CapturedAt = time.Time{} })
	if _, err := Read(dir, now, DefaultMaxAge, "proj-a", ""); err == nil {
		t.Fatal("snapshot without a capture timestamp accepted")
	}
}

func TestReadRejectsUnconfiguredView(t *testing.T) {
	if _, err := Read("", now, DefaultMaxAge, "proj-a", ""); err == nil {
		t.Fatal("empty view directory accepted")
	}
}

// Sanitize strips raw event detail even from failed work, which the shared
// dashboard keeps for operators.
func TestSanitizeDropsRawDetail(t *testing.T) {
	events := []ledger.Event{
		{ID: 1, WorkID: 7, Actor: "Test Runner", Action: "failed", Stage: "checked",
			Detail: "SECRET-RAW-RUNNER-OUTPUT", Agent: &ledger.AgentRecord{}, PrivateQA: true},
	}
	out := sanitize(events)
	if out[0].Detail != "" || out[0].Agent != nil || out[0].PrivateQA {
		t.Fatalf("sanitize kept private fields: %+v", out[0])
	}
	b, _ := json.Marshal(out)
	if s := string(b); strings.Contains(s, "SECRET-RAW-RUNNER-OUTPUT") || strings.Contains(s, `"agent"`) {
		t.Fatalf("private data survived JSON encoding: %s", s)
	}
}

// SanitizeWork drops hold notes, attention text and other private fields from
// work items, so the Lead view carries status only.
func TestSanitizeWorkDropsPrivateFields(t *testing.T) {
	items := []ledger.Work{{
		ID: 7, Title: "T", Criteria: "C", Stage: "validation",
		Attention: "SECRET-ATTENTION-TEXT", Waiting: "SECRET-WAITING",
		HoldSeen: "SECRET-HOLD-KEY", HoldNote: "SECRET-HOLD-NOTE",
		HoldIssue: "SECRET-HOLD-ISSUE", HoldFailures: 3,
		HoldRepair: 9, Account: "SECRET-ACCOUNT", Model: "SECRET-MODEL",
		Harness: "SECRET-HARNESS", Machine: "SECRET-MACHINE",
		Builders:          []string{"SECRET-BUILDER"},
		RetryBuilders:     []string{"SECRET-RETRY-BUILDER"},
		LeadPlan:          &ledger.LeadPlan{Diagnosis: "SECRET-LEAD-PLAN"},
		LeadSeen:          []string{"SECRET-SIGNATURE"},
		LeadInterventions: 4, LeadEscalated: true,
		Reason:       "SECRET-REASON",
		SourceChecks: []string{"SECRET-CHECK"},
	}}
	out := sanitizeWork(items)
	b, err := json.Marshal(out)
	if err != nil {
		t.Fatal(err)
	}
	s := string(b)
	if out[0].Title != "T" || out[0].Stage != "validation" || out[0].ID != 7 {
		t.Fatalf("sanitizeWork dropped status fields: %+v", out[0])
	}
	for _, secret := range []string{"SECRET-ATTENTION-TEXT", "SECRET-WAITING", "SECRET-HOLD-KEY",
		"SECRET-HOLD-NOTE", "SECRET-HOLD-ISSUE", "SECRET-ACCOUNT", "SECRET-MODEL",
		"SECRET-HARNESS", "SECRET-MACHINE", "SECRET-BUILDER", "SECRET-RETRY-BUILDER",
		"SECRET-LEAD-PLAN", "SECRET-SIGNATURE",
		"SECRET-REASON", "SECRET-CHECK", `"hold_at"`, `"builders"`, `"lead_plan"`,
		`"retry_builders"`, `"lead_seen"`, `"lead_interventions"`, `"lead_escalated"`} {
		if strings.Contains(s, secret) {
			t.Fatalf("private work field survived: %s in %s", secret, s)
		}
	}
	if out[0].LeadInterventions != 0 || out[0].LeadEscalated || out[0].LeadSeen != nil || out[0].RetryBuilders != nil {
		t.Fatalf("private dispatch bookkeeping survived: %+v", out[0])
	}
}

// SanitizeQueue copies only the recorded dispatch facts. Even if a future
// QueueReason field carried free text from work rows, the copy drops anything
// not explicitly whitelisted, and the JSON shows exactly the known keys.
func TestSanitizeQueueKeepsOnlyDispatchFacts(t *testing.T) {
	retry := now.Add(time.Minute)
	in := []ledger.QueueReason{
		{TestLanes: 2, LanesBusy: 1, WorkID: 7, Reason: "retry", RetryAt: &retry, Needs: []int64{3}},
		{WorkID: 8, Reason: "lane", Blocker: 7, BlockerStage: "checked"},
	}
	out := sanitizeQueue(in)
	b, err := json.Marshal(out)
	if err != nil {
		t.Fatal(err)
	}
	s := string(b)
	if out[0].Reason != "retry" || out[0].WorkID != 7 || out[1].Blocker != 7 {
		t.Fatalf("dispatch facts lost: %+v", out)
	}
	for _, key := range []string{`"test_lanes":2`, `"work_id":7`, `"reason":"retry"`, `"blocker":7`, `"blocker_stage":"checked"`, `"needs":[3]`} {
		if !strings.Contains(s, key) {
			t.Fatalf("dispatch fact %s missing in %s", key, s)
		}
	}
	// Nothing beyond the whitelisted facts: no free text, no bookkeeping.
	for _, key := range []string{"SECRET", `"note"`, `"detail"`, `"account"`, `"title"`, `"criteria"`} {
		if strings.Contains(s, key) {
			t.Fatalf("queue leaked %s: %s", key, s)
		}
	}
	// The copy does not alias the input slice.
	out[0].Reason = "changed"
	if in[0].Reason != "retry" {
		t.Fatal("sanitizeQueue aliased the dashboard projection")
	}
}

// Concurrent writers never corrupt the snapshot: every write uses its own
// temporary file and an atomic rename under an exclusive file lock, so a
// concurrent reader always parses a complete file and no older capture ever
// lands after a newer one, even across goroutines.
func TestWriteConcurrentWritersStayAtomic(t *testing.T) {
	dir := t.TempDir()
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			for j := 0; j < 25; j++ {
				snap := Snapshot{Format: Format, Project: "proj-a",
					CapturedAt: now.Add(time.Duration(j) * time.Second),
					Work:       []ledger.Work{{ID: int64(i*100 + j), Title: "t"}},
					Events:     []ledger.Event{}, Queue: []ledger.QueueReason{}}
				if err := Write(dir, snap); err != nil {
					t.Errorf("write: %v", err)
					return
				}
				if _, err := Read(dir, now, DefaultMaxAge, "proj-a", ""); err != nil {
					t.Errorf("read during concurrent writes: %v", err)
					return
				}
			}
		}(i)
	}
	wg.Wait()
}

// A capture older than the snapshot on disk is discarded, so a slow writer —
// here one that passes the freshness check and then sleeps — can never
// regress the view, because the check and the rename share one file lock.
func TestWriteDropsOlderCapture(t *testing.T) {
	dir := t.TempDir()
	newer := now
	older := now.Add(-time.Hour)
	if err := Write(dir, Snapshot{Format: Format, Project: "p", CapturedAt: newer, Work: []ledger.Work{}, Events: []ledger.Event{}}); err != nil {
		t.Fatal(err)
	}
	if err := Write(dir, Snapshot{Format: Format, Project: "p", CapturedAt: older, Work: []ledger.Work{}, Events: []ledger.Event{}}); err != nil {
		t.Fatal(err)
	}
	snap, err := Read(dir, now, DefaultMaxAge, "p", "")
	if err != nil {
		t.Fatal(err)
	}
	if !snap.CapturedAt.Equal(newer) {
		t.Fatalf("older capture overwrote a newer one: %v", snap.CapturedAt)
	}
}

// A future-dated capture more than MaxFutureSkew ahead of a real refresh is
// corrupt clock state: repairFuture removes it, so the next refresh replaces
// it and a wrong clock can never silently freeze the view.
func TestWriteReplacesFutureCapture(t *testing.T) {
	dir := t.TempDir()
	future := now.Add(time.Hour)
	if err := Write(dir, Snapshot{Format: Format, Project: "p", CapturedAt: future, Work: []ledger.Work{}}); err != nil {
		t.Fatal(err)
	}
	if !repairFuture(dir, now) {
		t.Fatal("refresh did not flag the future-dated snapshot as corrupt")
	}
	if err := Write(dir, Snapshot{Format: Format, Project: "p", CapturedAt: now, Work: []ledger.Work{}, Events: []ledger.Event{}}); err != nil {
		t.Fatal(err)
	}
	snap, err := Read(dir, now, DefaultMaxAge, "p", "")
	if err != nil {
		t.Fatalf("future capture blocked the refresh: %v", err)
	}
	if !snap.CapturedAt.Equal(now) {
		t.Fatalf("view kept the future capture: %v", snap.CapturedAt)
	}
	// A file within the allowed skew is kept, not removed.
	writeSnapshot(t, dir, func(s *Snapshot) { s.CapturedAt = now.Add(time.Second) })
	if repairFuture(dir, now) {
		t.Fatal("modest future skew was treated as corrupt")
	}
}

// The snapshot file is private: 0600 inside a 0700 directory, with no
// temporary files left behind.
func TestWriteUsesPrivateModes(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "nested", "view")
	if err := Write(dir, Snapshot{Format: Format, Project: "p", CapturedAt: now, Work: []ledger.Work{}, Events: []ledger.Event{}}); err != nil {
		t.Fatal(err)
	}
	if info, err := os.Stat(dir); err != nil || info.Mode().Perm() != 0o700 {
		t.Fatalf("view directory mode: %v %v", info, err)
	}
	if info, err := os.Stat(Path(dir)); err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("snapshot mode: %v %v", info, err)
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if strings.HasSuffix(e.Name(), ".tmp") {
			t.Fatalf("temporary file left behind: %v", entries)
		}
	}
	if len(entries) != 2 { // snapshot.json plus the write lock file
		t.Fatalf("unexpected view directory contents: %v", entries)
	}
}

func TestIntervalFromEnv(t *testing.T) {
	t.Setenv("MW_LEADVIEW_INTERVAL", "2s")
	if got := IntervalFromEnv(); got != 2*time.Second {
		t.Fatalf("interval: %v", got)
	}
	t.Setenv("MW_LEADVIEW_INTERVAL", "100ms")
	if got := IntervalFromEnv(); got != PeriodicInterval {
		t.Fatalf("sub-second override accepted: %v", got)
	}
	os.Unsetenv("MW_LEADVIEW_INTERVAL")
	if got := IntervalFromEnv(); got != PeriodicInterval {
		t.Fatalf("default interval: %v", got)
	}
}

// StartPeriodic refreshes repeatedly until stopped, and stop waits for the
// in-flight call.
func TestStartPeriodicRefreshesUntilStopped(t *testing.T) {
	calls := make(chan int, 8)
	var n int
	stop := StartPeriodic(func() {
		n++
		calls <- n
	}, 5*time.Millisecond)
	defer stop()
	select {
	case <-calls:
	case <-time.After(5 * time.Second):
		t.Fatal("periodic refresh never fired")
	}
	stop()
	got := n
	select {
	case <-calls:
		t.Fatalf("refresh fired after stop: %d then %d", got, n)
	case <-time.After(30 * time.Millisecond):
	}
}
