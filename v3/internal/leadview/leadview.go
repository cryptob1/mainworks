// Package leadview maintains the minimal project-scoped read-only view of the
// factory that a sandboxed Lead chat can read. The trusted Coordinator writes
// one sanitized snapshot around every command that opens the ledger; the Lead
// only reads files, so it needs no database, network or credentials. The
// snapshot carries a capture timestamp, the project identity and a format
// version, and reading rejects missing, corrupt, stale, wrong-project or
// foreign-format data with an error.
package leadview

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"syscall"
	"time"

	"mainworks.local/v3/internal/ledger"
)

// Format is the snapshot layout version. A reader rejects any other value so
// an upgraded mw never misreads an older or newer file; any mw command for the
// project rewrites the snapshot in the current format. The upgrade tests build
// a genuinely newer binary with -tags leadviewformat2, which raises Format to
// 2 through formatnext.go (an int cannot be overridden with -ldflags -X,
// which only sets string variables).
var Format = 1

// FileName is the single file inside the view directory.
const FileName = "snapshot.json"

// DefaultMaxAge is how old a snapshot may be before a reader calls it stale.
// Every mw command for the project refreshes the snapshot before and after it
// runs, so an operator who wants a fresher view runs any mw command again.
const DefaultMaxAge = 5 * time.Minute

// MaxFutureSkew bounds clock skew. A capture dated further ahead than this is
// corrupt (a wrong clock or tampering), never fresh: readers reject it and
// writers replace it, so a future-dated file can never freeze the view.
const MaxFutureSkew = 2 * time.Minute

// PeriodicInterval is how often a long-running coordinator command (loop,
// serve, operator) recaptures the snapshot while it works. An operator or a
// test can shorten it with MW_LEADVIEW_INTERVAL (minimum one second).
const PeriodicInterval = 30 * time.Second

// IntervalFromEnv returns the periodic refresh interval. MW_LEADVIEW_INTERVAL
// accepts a Go duration; values below one second are raised to one second.
func IntervalFromEnv() time.Duration {
	if v := os.Getenv("MW_LEADVIEW_INTERVAL"); v != "" {
		if d, err := time.ParseDuration(v); err == nil && d >= time.Second {
			return d
		}
	}
	return PeriodicInterval
}

// EventLimit keeps the view minimal: the most recent events only, never the
// full audit trail with its raw runner output.
const EventLimit = 100

// Snapshot is the whole view. Work and events come from the shared dashboard
// projection, and Refresh strips every raw field the projection still keeps
// for failed work: no runner output, no QA bookkeeping, no agent records, no
// hold notes or attention text. No credential ever enters the ledger.
type Snapshot struct {
	Format     int                  `json:"format"`
	Project    string               `json:"project"`
	Repo       string               `json:"repo"`
	CapturedAt time.Time            `json:"captured_at"`
	Paused     bool                 `json:"paused"`
	Work       []ledger.Work        `json:"work"`
	Events     []ledger.Event       `json:"events"`
	Queue      []ledger.QueueReason `json:"queue"`
}

// Path is the snapshot file inside the view directory.
func Path(dir string) string { return filepath.Join(dir, FileName) }

// sanitize drops raw event detail. The shared projection keeps the failure
// detail of failed and retried work for operator dashboards; the Lead view
// never carries it, so private logs and raw output stay out even then.
func sanitize(events []ledger.Event) []ledger.Event {
	out := make([]ledger.Event, 0, len(events))
	for _, e := range events {
		e.Detail = ""
		e.QARecord = ledger.QARecord{}
		e.Summary, e.Tests = "", 0
		e.Screenshot, e.Observed, e.Environment, e.Revision = "", "", "", ""
		e.Evidence, e.Interactive, e.Agent = nil, nil, nil
		e.TestTiming = nil
		e.PrivateQA = false
		out = append(out, e)
	}
	return out
}

// sanitizeWork drops every private field a work item can carry. The shared
// projection already strips the hold fields, the reason, the account and the
// builders; this is the second line of defense, and it also removes attention
// text, the private Lead plan and dispatch bookkeeping the Lead never needs.
// What remains is status: identity, title, criteria, stage, revision and
// attempt counters.
func sanitizeWork(items []ledger.Work) []ledger.Work {
	out := make([]ledger.Work, 0, len(items))
	for _, w := range items {
		w.Attention, w.Waiting, w.HoldNote, w.HoldIssue = "", "", "", ""
		w.HoldSeen, w.HoldRepair, w.HoldFailures = "", 0, 0
		w.HoldAt, w.HoldRetryAt, w.Expires = nil, nil, nil
		w.LeadPlan = nil
		w.LeadInterventions, w.LeadSeen, w.LeadEscalated = 0, nil, false
		w.RetryBuilders = nil
		w.Account, w.Harness, w.Model, w.Machine, w.Builders = "", "", "", "", nil
		w.Group, w.ResumedFrom, w.SourceChecks = "", "", nil
		w.CheckedRevision, w.IncludedRevision, w.FailedRelease = "", "", ""
		w.ConflictSeen, w.QueueBase, w.StalePredecessor = "", "", ""
		w.Reason = ""
		w.Legacy, w.Proofs = nil, nil
		out = append(out, w)
	}
	return out
}

// sanitizeQueue copies the queue reasons into fresh structs, so the snapshot
// never aliases the dashboard projection and can only carry the recorded
// dispatch facts: lane counts, the work ID, the fixed reason word, the
// blocking item and stage, a retry time and dependency IDs. Free text from
// work rows never reaches this list, and any field added to QueueReason later
// is dropped here until it is explicitly allowed.
func sanitizeQueue(reasons []ledger.QueueReason) []ledger.QueueReason {
	out := make([]ledger.QueueReason, 0, len(reasons))
	for _, r := range reasons {
		out = append(out, ledger.QueueReason{
			TestLanes:    r.TestLanes,
			LanesBusy:    r.LanesBusy,
			WorkID:       r.WorkID,
			Reason:       r.Reason,
			Blocker:      r.Blocker,
			BlockerStage: r.BlockerStage,
			RetryAt:      r.RetryAt,
			Needs:        r.Needs,
		})
	}
	return out
}

// repairFuture removes a snapshot whose capture is more than MaxFutureSkew
// ahead of now. Such a file is corrupt clock state, and the older-capture
// guard in Write would otherwise silently drop every later refresh forever,
// freezing the view. Refresh calls this before Write so a real capture always
// repairs it. It reports whether it removed a file.
func repairFuture(dir string, now time.Time) bool {
	cur, err := readRaw(dir)
	if err != nil || cur.CapturedAt.Sub(now) <= MaxFutureSkew {
		return false
	}
	os.Remove(Path(dir))
	return true
}

// Refresh rewrites the snapshot from the ledger's shared dashboard projection.
// The Coordinator calls it before and after every command that opens the
// ledger, and periodically while a long-running command works, so the view
// moves with the factory without any Lead-side trigger. It writes atomically
// with private modes (directory 0700, file 0600) so a reader never sees a
// half-written file and other local users see nothing at all. A capture that
// is older than the snapshot already on disk is discarded, so concurrent
// writers can never regress the view.
func Refresh(ctx context.Context, s *ledger.Store, project, repo, dir string) error {
	state, _, err := s.Dashboard(ctx, false, "")
	if err != nil {
		return err
	}
	if len(state.Events) > EventLimit {
		state.Events = state.Events[len(state.Events)-EventLimit:]
	}
	snap := Snapshot{
		Format:     Format,
		Project:    project,
		Repo:       repo,
		CapturedAt: time.Now().UTC(),
		Paused:     state.Paused,
		Work:       sanitizeWork(state.Work),
		Events:     sanitize(state.Events),
		Queue:      sanitizeQueue(state.Queue),
	}
	if snap.Work == nil {
		snap.Work = []ledger.Work{}
	}
	if snap.Events == nil {
		snap.Events = []ledger.Event{}
	}
	if snap.Queue == nil {
		snap.Queue = []ledger.QueueReason{}
	}
	// A future-dated file is corrupt clock state: replace it, never freeze.
	repairFuture(dir, snap.CapturedAt)
	return Write(dir, snap)
}

// lockView takes an exclusive advisory lock (flock) on a lock file inside
// dir and releases it again. The older-capture check and the final rename in
// Write both happen under this lock, so writers in different processes (for
// example the periodic tick of a running mw loop and the deferred refresh of
// another mw command) can never rename an older capture over a newer one.
func lockView(dir string) (*os.File, error) {
	f, err := os.OpenFile(filepath.Join(dir, ".snapshot.lock"), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	if err = syscall.Flock(int(f.Fd()), syscall.LOCK_EX); err != nil {
		f.Close()
		return nil, err
	}
	return f, nil
}

func unlockView(f *os.File) {
	syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
	f.Close()
}

// Write stores the snapshot atomically. The temporary file is unique per call
// (os.CreateTemp), so concurrent refresh processes never interleave writes on
// a shared inode; the rename is atomic, so a reader sees either the whole old
// or the whole new file. An older capture than the one already on disk is
// dropped, keeping the newest view in place: the check and the rename happen
// under an exclusive file lock, so concurrent writers — including writers in
// separate mw processes — can never regress the view. A capture dated more
// than MaxFutureSkew ahead of the new one is treated as corrupt clock state
// and replaced, so a future-dated file can never silently freeze the view.
// The directory is created 0700 and the snapshot is written 0600.
func Write(dir string, snap Snapshot) error {
	b, err := json.MarshalIndent(snap, "", "  ")
	if err != nil {
		return err
	}
	b = append(b, '\n')
	if err = os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	lock, err := lockView(dir)
	if err != nil {
		return err
	}
	defer unlockView(lock)
	// Never let an older capture overwrite a newer one.
	if cur, err := readRaw(dir); err == nil && cur.CapturedAt.After(snap.CapturedAt) {
		return nil
	}
	f, err := os.CreateTemp(dir, ".snapshot-*.tmp")
	if err != nil {
		return err
	}
	tmp := f.Name()
	defer os.Remove(tmp)
	if err = f.Chmod(0o600); err != nil {
		f.Close()
		return err
	}
	if _, err = f.Write(b); err != nil {
		f.Close()
		return err
	}
	if err = f.Close(); err != nil {
		return err
	}
	return os.Rename(tmp, Path(dir))
}

// readRaw loads the snapshot file without validation, for write ordering.
func readRaw(dir string) (Snapshot, error) {
	var snap Snapshot
	b, err := os.ReadFile(Path(dir))
	if err != nil {
		return snap, err
	}
	err = json.Unmarshal(b, &snap)
	return snap, err
}

// StartPeriodic calls refresh once per interval in the background until the
// returned stop function is called. The stop function waits for an in-flight
// call, so deferred stops leave no refresh racing the process exit.
func StartPeriodic(refresh func(), interval time.Duration) (stop func()) {
	ticker := time.NewTicker(interval)
	stopped := make(chan struct{})
	finished := make(chan struct{})
	go func() {
		defer close(finished)
		for {
			select {
			case <-ticker.C:
				refresh()
			case <-stopped:
				return
			}
		}
	}()
	var once sync.Once
	return func() {
		once.Do(func() {
			ticker.Stop()
			close(stopped)
			<-finished
		})
	}
}

// Read loads and validates the snapshot for one project. project identifies
// the expected ledger project and repo the expected repository; a snapshot
// from another project is rejected. now and maxAge decide staleness. A
// capture dated more than MaxFutureSkew into the future is rejected as
// corrupt clock state instead of silently reading as fresh.
func Read(dir string, now time.Time, maxAge time.Duration, project, repo string) (Snapshot, error) {
	var snap Snapshot
	if dir == "" {
		return snap, errors.New("no Lead view is configured for this project; run mw lead-view-setup -dir DIR as the operator, then run any mw command to capture the first snapshot")
	}
	b, err := os.ReadFile(Path(dir))
	if err != nil {
		if os.IsNotExist(err) {
			return snap, fmt.Errorf("no Lead view snapshot exists in %s yet; run any mw command for this project to capture it", dir)
		}
		return snap, err
	}
	if err = json.Unmarshal(b, &snap); err != nil {
		return snap, fmt.Errorf("the Lead view snapshot in %s is corrupt (%v); run any mw command for this project to rewrite it", dir, err)
	}
	if snap.Format != Format {
		return snap, fmt.Errorf("the Lead view snapshot in %s has format %d, this mw reads format %d; run any mw command for this project to rewrite it in the current format", dir, snap.Format, Format)
	}
	if snap.CapturedAt.IsZero() {
		return snap, fmt.Errorf("the Lead view snapshot in %s has no capture timestamp; run any mw command for this project to rewrite it", dir)
	}
	if ahead := snap.CapturedAt.Sub(now); ahead > MaxFutureSkew {
		return snap, fmt.Errorf("the Lead view snapshot in %s claims a capture %s in the future (limit %s); its clock state is corrupt — run any mw command for this project to rewrite it", dir, ahead.Round(time.Second), MaxFutureSkew)
	}
	if project != "" && snap.Project != project {
		return snap, fmt.Errorf("the Lead view snapshot in %s belongs to another project; point MW_PROJECT at the project that owns this view", dir)
	}
	if repo != "" && snap.Repo != repo {
		return snap, fmt.Errorf("the Lead view snapshot in %s was captured for repository %s, not %s; run any mw command for this project to recapture it", dir, snap.Repo, repo)
	}
	if maxAge >= 0 && now.Sub(snap.CapturedAt) > maxAge {
		return snap, fmt.Errorf("the Lead view snapshot in %s was captured %s ago and is stale (limit %s); run any mw command for this project to refresh it", dir,
			now.Sub(snap.CapturedAt).Round(time.Second), maxAge)
	}
	return snap, nil
}
