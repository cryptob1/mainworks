package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"

	"mainworks.local/v3/internal/docsync"
	"mainworks.local/v3/internal/ledger"
	"mainworks.local/v3/internal/runner"
)

// The core documents check ships in the released engine and runs for every
// bound project of every installation: on the first Coordinator start of a
// fresh installation, after an upgrade or migration, and then at most once
// a day. It reads approved main through Git only, so it never starts a
// provider and never spends money. A missing document never blocks
// claiming, testing, review, merge or release: the only action is filing
// exactly one docs-only work item in this installation's own ledger, built
// by its own Builder and Code Reviewer accounts.

// docSyncState is the private, per-installation record of the check. It
// lives beside the project file, never inside the repository.
type docSyncState struct {
	Version   string   `json:"version,omitempty"`
	Day       string   `json:"day,omitempty"`
	Item      int64    `json:"item,omitempty"`
	Missing   []string `json:"missing,omitempty"`
	NotWanted bool     `json:"notWanted,omitempty"`
}

// docSyncFile is where the private state lives: MW_DOCS_SYNC_FILE or
// PROJECT.doctor/docsync.json beside the project file, never in the
// repository.
func docSyncFile() string {
	if file := os.Getenv("MW_DOCS_SYNC_FILE"); file != "" {
		abs, err := filepath.Abs(file)
		if err == nil {
			return abs
		}
	}
	dir := runner.DoctorHome(os.Getenv("MW_PROJECT"))
	if dir == "" {
		return ""
	}
	return filepath.Join(dir, "docsync.json")
}

func loadDocSyncState(file string) docSyncState {
	var st docSyncState
	if file == "" {
		return st
	}
	data, err := os.ReadFile(file)
	if err != nil || json.Unmarshal(data, &st) != nil {
		return docSyncState{}
	}
	return st
}

func saveDocSyncState(file string, st docSyncState) error {
	if file == "" {
		return errors.New("MW_DOCS_SYNC_FILE or MW_PROJECT is required for the core documents check")
	}
	if err := os.MkdirAll(filepath.Dir(file), 0o700); err != nil {
		return err
	}
	data, err := json.MarshalIndent(st, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(file, append(data, '\n'), 0o600)
}

// docSyncActiveStages are the work stages that mean a filed item is still
// unfinished. "released" is an active stage in the ledger: it waits for
// the live check, and a failed live check (RepairLive off) also leaves the
// item at released. Until the item reaches "live", the check may still
// need to act on it, so only "live" counts as delivered.
var docSyncActiveStages = []string{
	"ready", "building", "rework", "queued", "held",
	"verifying", "review", "validation", "approved", "merged",
	"released",
}

// docSyncDelivered reports whether a closed item delivered its documents.
// Every other closed stage means the operator does not want the core
// documents work for this project.
func docSyncDelivered(stage string) bool {
	return stage == "live"
}

// docSyncClosedAsNotWanted reports whether the recorded item was closed in
// the ledger without delivering the documents, which records the operator
// opt-out: the operator does not want this work for the project.
func docSyncClosedAsNotWanted(st docSyncState, work []ledger.Work, missing bool) bool {
	if st.Item == 0 || !missing {
		return false
	}
	for _, w := range work {
		if w.ID == st.Item {
			return !slices.Contains(docSyncActiveStages, w.Stage) && !docSyncDelivered(w.Stage)
		}
	}
	return false
}

// docSyncOpenItem returns the still-open core documents item in the ledger,
// matched by its title, or 0. The ledger is the source of truth, so a
// second item is never filed while one is unfinished even when the private
// state file was lost or an operator reset it with `mw docs opt-in`.
func docSyncOpenItem(work []ledger.Work, title string) int64 {
	if title == "" {
		return 0
	}
	for _, w := range work {
		if w.Title == title && slices.Contains(docSyncActiveStages, w.Stage) {
			return w.ID
		}
	}
	return 0
}

// docSyncLock takes an exclusive non-blocking lock on the check, so two
// Coordinator processes starting together cannot both pass the empty-state
// check and each file an item. The lock lives beside the private state,
// never in the repository. Closing the returned file releases it; a caller
// that lost the race skips this start and lets the winner file the item.
func docSyncLock(file string) (*os.File, error) {
	if file == "" {
		return nil, errors.New("MW_DOCS_SYNC_FILE or MW_PROJECT is required for the core documents check")
	}
	l, err := os.OpenFile(file+".lock", os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		if mkdirErr := os.MkdirAll(filepath.Dir(file), 0o700); mkdirErr != nil {
			return nil, mkdirErr
		}
		if l, err = os.OpenFile(file+".lock", os.O_CREATE|os.O_RDWR, 0o600); err != nil {
			return nil, err
		}
	}
	if err := syscall.Flock(int(l.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		l.Close()
		return nil, errors.New("another Coordinator start is running the core documents check")
	}
	return l, nil
}

// docSyncStart runs the core documents check at Coordinator startup. It is
// idempotent: no second item while one is unfinished (checked in the ledger
// itself, not only in the private state), and none after an operator
// recorded an opt-out. The check itself never gates anything.
func docSyncStart(ctx context.Context, s *ledger.Store, p runner.Project, out io.Writer) error {
	file := docSyncFile()
	lock, err := docSyncLock(file)
	if err != nil {
		fmt.Fprintln(out, "Core documents check: skipped,", err)
		return nil
	}
	defer lock.Close()
	st := loadDocSyncState(file)
	first := st.Version == "" && st.Day == "" && !st.NotWanted
	if st.NotWanted {
		return nil
	}
	// A new release (upgrade or migration path) always checks; otherwise at
	// most once a day.
	day := time.Now().UTC().Format(time.DateOnly)
	eng := currentVersion()["version"]
	if st.Version == eng && st.Day == day {
		return nil
	}
	rev, err := p.Base(ctx)
	if err != nil {
		// A repository with no main yet has nothing to check. The next
		// start retries, at most daily.
		fmt.Fprintln(out, "Core documents check: skipped,", err)
		return nil
	}
	report, err := docsync.Check(ctx, p.Repo, rev, p.Guidance)
	if err != nil {
		fmt.Fprintln(out, "Core documents check: failed,", err)
		return nil
	}
	// The ledger is the source of truth for the filed item: resolve a
	// closed recorded item and any still-open item, matched by title.
	state, err := s.State(ctx)
	if err != nil {
		return err
	}
	if docSyncClosedAsNotWanted(st, state.Work, len(report.Missing) > 0) {
		st.NotWanted = true
	}
	open := docSyncOpenItem(state.Work, docsync.Title(report))
	var line string
	switch {
	case st.NotWanted:
		line = "Core documents check: " + docSyncSummary(report) + " An operator closed the core documents work as not wanted for this project, so no item is filed. `mw docs opt-in` asks again."
	case len(report.Missing) == 0:
		// Delivered: the documents are all on main, so the filed item is no
		// longer outstanding and must not be reported as still needing work.
		st.Item = 0
		line = "Core documents check: all four present on main (" + rev[:8] + ")."
	case open != 0:
		st.Item = open
		line = fmt.Sprintf("Core documents check: %s Work #%d is still open for them.", docSyncSummary(report), open)
	default:
		w, err := s.Create(ctx, docsync.Title(report), docsync.Criteria(report), 0, 1)
		if err != nil {
			return err
		}
		st.Item = w.ID
		line = fmt.Sprintf("Core documents check: %s Filed work #%d to write them.", docSyncSummary(report), w.ID)
	}
	st.Version, st.Day, st.Missing = eng, day, report.Missing
	if err = saveDocSyncState(file, st); err != nil {
		return err
	}
	if first {
		fmt.Fprintln(out, "Core documents check: this installation checks AGENTS.md, the Product document, docs/DESIGN.md and docs/SECURITY.md on main at the first Coordinator start, after every upgrade or migration and then at most once a day. Nothing is gated and no provider runs.")
	}
	fmt.Fprintln(out, line)
	return nil
}

func docSyncSummary(report docsync.Report) string {
	if len(report.Missing) == 0 {
		return "all four core documents are present and within their limits."
	}
	return "missing: " + strings.Join(report.Missing, "; ") + "."
}

// docSyncStatus implements `mw docs` without arguments: what this
// installation knows about the four core documents, the filed item and the
// opt-out, without reading anything but Git and the private state.
func docSyncStatus(ctx context.Context, p runner.Project) error {
	file := docSyncFile()
	st := loadDocSyncState(file)
	rev, err := p.Base(ctx)
	if err != nil {
		return err
	}
	report, err := docsync.Check(ctx, p.Repo, rev, p.Guidance)
	if err != nil {
		return err
	}
	out := os.Stdout
	fmt.Fprintf(out, "Core documents on main %s:\n", rev)
	for _, d := range report.Docs {
		switch {
		case d.Reason == "":
			fmt.Fprintf(out, "  %-14s %-24s present, %d/%d lines\n", d.Title, d.Found, d.Lines, d.Limit)
		case d.Found != "":
			fmt.Fprintf(out, "  %-14s %-24s %s (%d lines read)\n", d.Title, d.Found, d.Reason, d.Lines)
		default:
			fmt.Fprintf(out, "  %-14s %-24s missing\n", d.Title, d.Path)
		}
	}
	if len(report.Missing) == 0 && len(st.Missing) > 0 && st.Item != 0 {
		fmt.Fprintf(out, "The core documents now exist. The previously filed item was work #%d.\n", st.Item)
	}
	proposed := report.ProposedGuidance(p.Guidance)
	if len(proposed) > 0 {
		// The proposal names the documents that already exist and are
		// within their limits, even while another one is still missing or
		// over its limit, so the operator command is shown as soon as
		// anything can be shared.
		fmt.Fprintf(out, "These core documents exist on main but are not yet shared with agents through Guidance: %v. Proposed Guidance change: add %v. Review it on the Product guide page, then accept with `mw extend-docs NEW_PROJECT.json`.\n", proposed, proposed)
	}
	switch {
	case st.NotWanted:
		fmt.Fprintf(out, "An operator closed the core documents work as not wanted for this project. No new item is filed. Reverse with `mw docs opt-in`.\n")
	case st.Item != 0 && len(report.Missing) > 0:
		fmt.Fprintf(out, "Work #%d is filed for the missing documents. To stop this installation from asking, close the item or run `mw docs opt-out`.\n", st.Item)
	case len(report.Missing) > 0:
		fmt.Fprintf(out, "No item is open yet; the next Coordinator start files one.\n")
	}
	return nil
}

// docSyncOptOut records that this installation does not want the core
// documents work, or reverses the record. Opting back in also clears the
// recorded item, so a closure-recorded opt-out (an operator closed the
// filed item as not wanted) is not re-applied from the stale ID at the
// next start. Idempotency is still decided against the ledger itself:
// docSyncOpenItem matches by title, so opting back in while an item is
// still open files no duplicate.
func docSyncOptOut(want bool) error {
	file := docSyncFile()
	st := loadDocSyncState(file)
	if st.NotWanted == want {
		if want {
			return errors.New("the core documents work is already opted out; `mw docs opt-in` reverses it")
		}
		return errors.New("the core documents work is not opted out; `mw docs opt-out` records it")
	}
	st.NotWanted = want
	if !want {
		// Opting in asks for a fresh check on the next start, even on the
		// same day, and cancels any closure-recorded opt-out: the recorded
		// closed item must not re-mark NotWanted at the next start.
		st.Day, st.Version, st.Item = "", "", 0
	}
	if err := saveDocSyncState(file, st); err != nil {
		return err
	}
	if want {
		fmt.Println("Recorded: this installation does not want the core documents work. The Coordinator files no item until you run `mw docs opt-in`.")
	} else {
		fmt.Println("Recorded: the Coordinator checks the core documents again at its next start, at most once a day.")
	}
	return nil
}
