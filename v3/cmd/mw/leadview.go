package main

// The Lead view: a minimal project-scoped read-only snapshot of the factory
// that a sandboxed Lead chat reads as plain files. leadViewSetup wires the
// view directory as an operator-selected project setting. leadViewRead is the
// Lead-side reader: it opens no database and no network, and it rejects
// missing, corrupt, stale, wrong-project or foreign-format snapshots with a
// nonzero exit instead of silently returning success.

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"time"

	"mainworks.local/v3/internal/leadview"
	"mainworks.local/v3/internal/ledger"
	"mainworks.local/v3/internal/runner"
)

const leadViewUsage = `mw lead-view reads the sandboxed Lead view:
mw lead-view [-max-age SECONDS] status | events | item ID`

// leadViewSetup reports Lead view readiness, or wires the view directory as a
// project setting. The report opens no database. The write form validates the
// operator-selected directory before anything changes, never silently
// overwrites a configured value, keeps every unrelated setting and writes a
// rollback backup of the previous project file.
func leadViewSetup(w io.Writer, project, dir string) error {
	if dir == "" {
		return reportLeadView(w, project)
	}
	return wireLeadView(project, dir)
}

// reportLeadView prints the read-only readiness report and exits nonzero while
// the view is missing or unusable. Staleness uses the same DefaultMaxAge the
// Lead-side reader applies, so a snapshot the reader would reject as stale is
// reported as stale here, never as ready.
func reportLeadView(w io.Writer, project string) error {
	line := func(label, value string) { fmt.Fprintf(w, "%s: %s\n", label, value) }
	fmt.Fprintln(w, "Mainworks Lead view (read-only, nothing is started or changed)")
	var todo []string
	incomplete := false
	fail := func(detail, fix string) {
		incomplete = true
		fmt.Fprintln(w, detail)
		todo = append(todo, fix)
	}
	if project == "" {
		fail("Project: not configured. MW_PROJECT is unset.",
			"Set MW_PROJECT to the project JSON file and rerun mw lead-view-setup.")
	} else {
		line("Project", project)
		// LoadView accepts every project the running coordinator accepts,
		// including approved legacy isolated ones plain Load rejects.
		p, key, err := runner.LoadView(project)
		switch {
		case err != nil:
			fail("Project configuration rejected: "+err.Error(),
				"Fix the project file until it passes validation, then rerun mw lead-view-setup.")
		case p.LeadView == "":
			fail("LeadView: not configured. A sandboxed Lead has no view to read.",
				"Run mw lead-view-setup -dir DIR to wire a directory outside the repository.")
		default:
			line("LeadView", p.LeadView)
			if snap, err := leadview.Read(p.LeadView, time.Now(), leadview.DefaultMaxAge, key, p.Repo); err != nil {
				fail("Snapshot: "+err.Error(), "Run any mw command for this project to capture or recapture the snapshot.")
			} else {
				line("Snapshot", fmt.Sprintf("captured %s, %d work items, %d events",
					snap.CapturedAt.Format(time.RFC3339), len(snap.Work), len(snap.Events)))
			}
		}
	}
	if incomplete {
		line("Lead view", "not ready")
		fmt.Fprintln(w, "\nNext steps")
		for _, t := range todo {
			fmt.Fprintln(w, "- "+t)
		}
		return errors.New("Lead view setup is incomplete. Follow the steps above, then rerun mw lead-view-setup.")
	}
	line("Lead view", "ready")
	fmt.Fprintln(w, "\nThe Lead reads it without a database or network:")
	fmt.Fprintln(w, "  mw lead-view status")
	fmt.Fprintln(w, "  mw lead-view events")
	fmt.Fprintln(w, "  mw lead-view item ID")
	return nil
}

// wireLeadView installs the view directory in one idempotent step, with the
// same backup and preservation rules as lead-setup.
func wireLeadView(project, dir string) error {
	if project == "" {
		return errors.New("set MW_PROJECT to the project JSON file, then rerun mw lead-view-setup -dir DIR")
	}
	// LoadView accepts every project the running coordinator accepts,
	// including approved legacy isolated ones plain Load rejects.
	p, _, err := runner.LoadView(project)
	if err != nil {
		return fmt.Errorf("the current project file is rejected, fix it first: %w", err)
	}
	if !filepath.IsAbs(dir) || filepath.Clean(dir) != dir {
		return fmt.Errorf("LeadView must be a canonical absolute directory path, got %s", dir)
	}
	if rel, err := filepath.Rel(filepath.Clean(p.Repo), dir); err == nil && filepath.IsLocal(rel) {
		return fmt.Errorf("LeadView must be outside the repository %s", p.Repo)
	}
	if p.LeadView != "" && p.LeadView != dir {
		return fmt.Errorf("LeadView is already %s in the project file. This command never overwrites it; edit the project file explicitly", p.LeadView)
	}
	if p.LeadView == dir {
		fmt.Println("Lead view is already configured with the selected directory. Nothing was written.")
		return nil
	}
	// The Coordinator creates the directory with mode 0700 so other local
	// users see nothing; an operator-made directory keeps its own mode.
	if err = os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	// Read the raw JSON so unknown fields survive the rewrite unchanged.
	raw, err := os.ReadFile(project)
	if err != nil {
		return err
	}
	var config map[string]any
	if err = json.Unmarshal(raw, &config); err != nil {
		return fmt.Errorf("the project file is not a JSON object: %w", err)
	}
	info, err := os.Stat(project)
	if err != nil {
		return err
	}
	mode := info.Mode().Perm()
	config["LeadView"] = dir
	out, err := json.MarshalIndent(config, "", "  ")
	if err != nil {
		return err
	}
	out = append(out, '\n')
	// Rollback backup of the pre-change file, never clobbering an earlier one.
	backup := project + ".lead-view-setup.bak"
	wrote, err := backupProject(project, backup)
	if err != nil {
		return fmt.Errorf("could not create the rollback backup: %w", err)
	}
	tmp := project + ".lead-view-setup.tmp"
	if err = os.WriteFile(tmp, out, mode); err != nil {
		return err
	}
	if err = os.Chmod(tmp, mode); err != nil {
		os.Remove(tmp)
		return err
	}
	if err = os.Rename(tmp, project); err != nil {
		os.Remove(tmp)
		return err
	}
	if _, _, err := runner.LoadView(project); err != nil {
		return fmt.Errorf("wrote %s but it no longer validates: %w", project, err)
	}
	fmt.Printf("Wired the Lead view directory %s in %s.\n", dir, project)
	if wrote {
		fmt.Printf("Rollback backup of the previous project file: %s\n", backup)
	} else {
		fmt.Printf("An earlier rollback backup at %s was kept unchanged.\n", backup)
	}
	fmt.Println("The setting is a view location, not delivery policy. Run any mw command for this project to capture the first snapshot.")
	return nil
}

// leadViewRead is the Lead-side reader. It loads only the project file and the
// snapshot: no database, no Git and no network. Every rejection is a nonzero
// exit with one actionable line. Read validates format, capture timestamp,
// staleness and project identity; the project key is computed from the same
// project file the Coordinator uses.
func leadViewRead(w io.Writer, args []string) error {
	flags := flag.NewFlagSet("lead-view", flag.ContinueOnError)
	maxAge := flags.Int("max-age", int(leadview.DefaultMaxAge/time.Second), "reject snapshots older than this many seconds")
	if flags.Parse(args) != nil {
		return errors.New(leadViewUsage)
	}
	// A negative max age disables the staleness check inside leadview.Read
	// and would let a sandboxed Lead read arbitrarily old state as success.
	// The CLI rejects it; 0 stays allowed as the strictest limit (all data
	// must be from this instant or fresher), so the message says non-negative.
	if *maxAge < 0 {
		return fmt.Errorf("-max-age must be a non-negative number of seconds, got %d\n%s", *maxAge, leadViewUsage)
	}
	rest := flags.Args()
	if len(rest) < 1 || len(rest) > 2 {
		return errors.New(leadViewUsage)
	}
	what := rest[0]
	id := int64(0)
	switch what {
	case "status", "events":
		if len(rest) != 1 {
			return errors.New(leadViewUsage)
		}
	case "item":
		if len(rest) != 2 {
			return errors.New(leadViewUsage)
		}
		var err error
		if id, err = strconv.ParseInt(rest[1], 10, 64); err != nil || id <= 0 {
			return fmt.Errorf("mw lead-view item needs a numeric work ID, got %q", rest[1])
		}
	default:
		return errors.New(leadViewUsage)
	}
	project := os.Getenv("MW_PROJECT")
	p, key, err := runner.LoadView(project)
	if err != nil {
		return fmt.Errorf("set MW_PROJECT to the project JSON file: %w", err)
	}
	snap, err := leadview.Read(p.LeadView, time.Now(), time.Duration(*maxAge)*time.Second, key, p.Repo)
	if err != nil {
		return err
	}
	enc := json.NewEncoder(w)
	switch what {
	case "status":
		return enc.Encode(struct {
			CapturedAt time.Time     `json:"captured_at"`
			Paused     bool          `json:"paused"`
			Work       []ledger.Work `json:"work"`
		}{snap.CapturedAt, snap.Paused, snap.Work})
	case "events":
		return enc.Encode(struct {
			CapturedAt time.Time      `json:"captured_at"`
			Events     []ledger.Event `json:"events"`
		}{snap.CapturedAt, snap.Events})
	default:
		for _, wk := range snap.Work {
			if wk.ID == id {
				events := []ledger.Event{}
				for _, e := range snap.Events {
					if e.WorkID == id {
						events = append(events, e)
					}
				}
				return enc.Encode(struct {
					CapturedAt time.Time      `json:"captured_at"`
					Item       ledger.Work    `json:"item"`
					Events     []ledger.Event `json:"events"`
				}{snap.CapturedAt, wk, events})
			}
		}
		return fmt.Errorf("work %d is not in the snapshot; run any mw command for this project to recapture it", id)
	}
}
