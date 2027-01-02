package main

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"time"

	"mainworks.local/v3/internal/dashboard"
	"mainworks.local/v3/internal/fleet"
	"mainworks.local/v3/internal/gitops"
	"mainworks.local/v3/internal/guide"
	"mainworks.local/v3/internal/leadview"
	"mainworks.local/v3/internal/ledger"
	"mainworks.local/v3/internal/migrate"
	"mainworks.local/v3/internal/runner"
)

func main() {
	// Project-bound remote MigrationSandbox worker. The forced SSH command
	// alone names the project binding, see docs/migration-checks.md.
	if len(os.Args) == 4 && os.Args[1] == "snapshot-worker" && os.Args[2] == "sandbox" {
		ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM, syscall.SIGHUP)
		defer stop()
		if err := runner.SandboxWorker(ctx, os.Args[3], os.Stdin, os.Stdout); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(75)
		}
		return
	}
	if len(os.Args) == 2 && os.Args[1] == "snapshot-worker" {
		ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM, syscall.SIGHUP)
		defer stop()
		if err := runner.SnapshotWorker(ctx, os.Stdin, os.Stdout); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(75)
		}
		return
	}
	// Trusted npm integrity check with its own exit codes: 0 clean, 1 test
	// failure, 75 infrastructure. It opens no project, database or network.
	if len(os.Args) > 1 && os.Args[1] == "npm-integrity-check" {
		os.Exit(npmIntegrityCommand(os.Stdout, os.Args[2:]))
	}
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
func run(args []string) error {
	usage := errors.New("mw archive import|import-new|inspect|rollback ARG | archive export DIGEST NEW_FILE | adopt import|status|show|rollback DIGEST [KEY] | inspect DIGEST | add -title TITLE -criteria CRITERIA [-feature N -priority N] | goal DESCRIPTION | plan GOAL | flow-audit [-apply] | coverage [-apply] | gaps [run|show] | pause | resume | drain | loop | step ID | retest ID EPOCH HEAD MAIN_FIX NOTE | revalidate ID EPOCH NOTE | run ID | agents | attention | doctor [-workers N] [inspect] | doctor [-workers N] request ID | doctor resolve INCIDENT | state | serve|operator [-port N] | reconcile DIGEST | continuity DIGEST BARE_REPO | handoff check | handoff compare | handoff switch DIGEST BARE_REPO [PROJECT.json] | handoff rollback DIGEST BARE_REPO | handoff revalidate DIGEST BARE_REPO OLD_POLICY | cutover DIGEST BARE_REPO [PLAN.json] | rehearsal-mirror SOURCE NEW_DIRECTORY | rehearse-item DIGEST PLAN.json KEY | resume-item DIGEST PLAN.json KEY|--all | migrate BACKUP NEW_DIR | extend-testlanes NEW_PROJECT.json | extend-follow-up NEW_PROJECT.json | extend-checks NEW_PROJECT.json | extend-suites NEW_PROJECT.json | repair-check-status NEW_PROJECT.json | extend-reviewers NEW_PROJECT.json | extend-builders NEW_PROJECT.json | extend-docs NEW_PROJECT.json | extend-early-review NEW_PROJECT.json | release-launchers | release-launchers apply | release-launchers rollback | qa-setup | lead-setup [-planner PLANNER -follow-up FOLLOWUP] | lead-view [-max-age SECONDS] status|events|item ID | lead-view-setup [-dir DIR] | targets [-window HOURS] [-config FILE] [-observations FILE] [-prev-observations FILE] | guidance | guide-apply DRAFT CHECKOUT [BASE_BLOB|-] | docs [plan -out DIR | opt-out | opt-in] | design-principle [-opt-out NOTE] | release-drift [-commission] VERIFIED_VERSION VERIFIED_REVISION PUBLISHED_VERSION PUBLISHED_REVISION | version")
	if len(args) == 0 {
		return usage
	}
	switch args[0] {
	case "rehearsal-mirror":
		if len(args) != 3 {
			return usage
		}
		return runner.NewMirror(args[1], args[2])
	case "promote-relay":
		// Relay-side production decision signer. No project, database or network.
		return promoteRelay(os.Stdin, os.Stdout, args[1:])
	case "guide-apply":
		// Packaged consumer for an approved guide proposal. Copies the
		// operator's private digest-named draft over AGENTS.md in the
		// checkout after checking the digest and, when given, the base blob.
		if len(args) < 3 || len(args) > 4 {
			return usage
		}
		base := ""
		if len(args) == 4 {
			base = args[3]
		}
		return gitops.ApplyGuide(args[1], args[2], base)
	case "reconcile":
		return reconcile(args[1:])
	case "handoff":
		return handoff(args[1:])
	case "extend-testlanes":
		return extendTestlanes(args[1:])
	case "extend-checks", "extend-follow-up", "extend-suites", "repair-check-status":
		return extendPolicy(args[0], args[1:])
	case "extend-reviewers":
		return extendReviewers(args[1:])
	case "extend-docs":
		return extendDocs(args[1:])
	case "extend-early-review":
		return extendEarlyReview(args[1:])
	case "extend-builders":
		return extendBuilders(args[1:])
	case "release-launchers":
		// Read-only preview, or the transactional switch onto the launchers
		// this engine releases (or back to the recorded previous commands).
		// Opens the ledger itself only for apply and rollback, so it stays
		// before the MW_PROJECT binding block below.
		return releaseLaunchers(args[1:])
	case "cutover":
		return cutover(args[1:])
	case "continuity":
		return continuity(args[1:])
	case "inspect":
		return inspect(args[1:])
	case "adopt":
		return adopt(args[1:])
	case "archive":
		return archive(args[1:])
	case "version":
		return writeVersion(os.Stdout, args[1:])
	case "goal":
		// Standalone help is usage, answered before any project file,
		// database or planner is touched. Anything else plans below.
		if goalHelp(args) {
			_, err := fmt.Fprint(os.Stdout, goalUsage)
			return err
		}
	case "qa-setup":
		// Read-only readiness report. No database, wrapper or model is started.
		if len(args) != 1 {
			return usage
		}
		return qaSetup(os.Stdout, os.Getenv("MW_PROJECT"), os.Getenv("MW_SHARE_QA"))
	case "lead-setup":
		// Read-only report, or wire both Lead roles together. The report form
		// opens no database and starts no planner or follow-up. The write form
		// talks to the ledger only to verify the binding: on a bound project it
		// then extends the binding transactionally, following extend-reviewers.
		planner, followUp, err := leadSetupFlags(args[1:])
		if err != nil {
			return err
		}
		return leadSetup(os.Stdout, os.Getenv("MW_PROJECT"), planner, followUp)
	case "lead-view":
		// Sandboxed Lead reader. It opens no database, no Git and no network,
		// so it must stay before the MW_DATABASE_URL block below.
		return leadViewRead(os.Stdout, args[1:])
	case "lead-view-setup":
		// Read-only report, or wire the view directory. No database is opened.
		if len(args) > 3 {
			return usage
		}
		dir := ""
		if len(args) == 3 && args[1] == "-dir" {
			dir = args[2]
		} else if len(args) != 1 {
			return usage
		}
		return leadViewSetup(os.Stdout, os.Getenv("MW_PROJECT"), dir)
	case "guidance":
		// Manifest of what main shares with model-backed roles, never contents. Reading main refreshes the mirror like every command. Nothing else changes.
		if len(args) != 1 {
			return usage
		}
		p, _, err := runner.LoadView(os.Getenv("MW_PROJECT"))
		if err != nil {
			return err
		}
		ctx := context.Background()
		base, err := p.Base(ctx)
		if err != nil {
			return err
		}
		m, err := p.GuidanceManifest(ctx, base)
		if err != nil {
			return err
		}
		return json.NewEncoder(os.Stdout).Encode(m)
	case "docs":
		// Private view of the four core project documents, their opt-out and
		// the plan command for foundational documents from committed files on
		// approved main. No provider, ledger or policy change.
		if len(args) == 1 {
			// LoadView, like the Lead view: `mw docs` is a read-only status
			// view and must work on every project the running Coordinator
			// accepts, including an approved legacy isolated one that plain
			// Load rejects by design. It grants no runtime capability.
			p, _, err := runner.LoadView(os.Getenv("MW_PROJECT"))
			if err != nil {
				return err
			}
			return docSyncStatus(context.Background(), p)
		}
		switch args[1] {
		case "opt-out":
			return docSyncOptOut(true)
		case "opt-in":
			return docSyncOptOut(false)
		}
		return docsCommand(os.Stdout, args[1:])
	case "migrate":
		if len(args) != 3 {
			return usage
		}
		return migrate.Rehearse(args[1], args[2])
	}
	ctx := context.Background()
	db := os.Getenv("MW_DATABASE_URL")
	switch args[0] {
	case "loop", "serve", "operator":
		// Wait for PostgreSQL readiness on cold starts before dispatch or
		// serving, see docs/operations.md, Startup readiness. One-shot
		// commands keep their immediate behavior.
		if err := waitForDatabase(ctx, db); err != nil {
			return err
		}
	}
	p, s, err := runner.OpenBound(ctx, os.Getenv("MW_PROJECT"), db)
	if err != nil {
		return err
	}
	// The core documents check runs inside the loop command's own loop (see
	// dispatch): on the first iteration of a new release (first start,
	// upgrade or migration) and then at most once a day while the
	// Coordinator keeps running. It reads approved main through Git only and
	// files at most one docs-only work item. It never gates anything and
	// starts no provider. The serve and operator listeners never file ledger
	// work from it.
	// The private Lead conversation lives beside the project file. Its shared
	// decisions reach the planner and the follow-up. It is not project policy.
	p.LeadDir = leadHome(os.Getenv("MW_PROJECT"))
	p.DoctorDir = runner.DoctorHome(os.Getenv("MW_PROJECT"))
	defer s.Close()
	s.RequiredProofs = p.RequiredProofs
	s.RepairLive = p.RepairLive
	// The trusted current setup decides who investigates a QA hold; shared
	// views read it from here instead of guessing from hold text.
	s.LeadQA = p.LeadQA != ""
	s.Doctor = p.Doctor != ""
	s.PostMerge = p.PostMerge != ""
	s.SetLanes(p.LaneLimit())
	// Early review is off by default; the project setting opts in and out.
	s.SetEarlyReview(p.EarlyReview)
	// 1 keeps the original limit. gaps is the reversible pilot that counts
	// through reviewed candidates. Anything else leaves both off.
	limit := os.Getenv("MW_LIMIT_UNREVIEWED")
	s.LimitUnreviewed = limit == "1" || limit == "gaps"
	s.LimitThroughReviewed = limit == "gaps"
	s.HoldSharedReview = os.Getenv("MW_HOLD_SHARED_REVIEW") == "1"
	// Set before anything that can read the store concurrently (the periodic
	// Lead view refresher below reads it through s.Dashboard).
	s.ShareQA = os.Getenv("MW_SHARE_QA") == "1"
	// The sandboxed Lead view. Registered after defer s.Close so the deferred
	// refresh runs while the pool is still open. The snapshot is captured
	// before the command runs, so the view exists and is fresh while it works,
	// and captured again after it finishes, so it carries the command's own
	// change (mw add, mw step, mw run, mw resume and every other ledger
	// command). The long-running commands loop, serve and operator also
	// recapture periodically while they work. A failed refresh warns here; the
	// Lead-side reader rejects stale or missing data with a nonzero exit, so
	// nothing silently claims success. LoadView is used so the view works on
	// every project the coordinator itself accepted, including approved
	// legacy isolated ones plain Load rejects. If the project still cannot be
	// keyed here, the view is left alone rather than rewritten unkeyed: an
	// unkeyed snapshot would not be project-scoped and wrong-project
	// rejection could no longer apply. The hook starts only after s.lanes
	// (SetLanes) and s.ShareQA above are written, so no refresher can race
	// those stores.
	if p.LeadView != "" {
		_, viewKey, keyErr := runner.LoadView(os.Getenv("MW_PROJECT"))
		if keyErr != nil {
			fmt.Fprintln(os.Stderr, "lead view refresh skipped, project file rejected:", keyErr)
		} else {
			refreshView := func() {
				if err := leadview.Refresh(ctx, s, viewKey, p.Repo, p.LeadView); err != nil {
					fmt.Fprintln(os.Stderr, "lead view refresh failed:", err)
				}
			}
			refreshView()
			defer refreshView()
			if args[0] == "loop" || args[0] == "serve" || args[0] == "operator" {
				// StartPeriodic is evaluated now so the ticker runs during the
				// command; the deferred call stops it and waits for the last
				// refresh before run returns (defers run before s.Close). The
				// interval defaults to 30s and can be shortened with
				// MW_LEADVIEW_INTERVAL for tests and tight operator loops.
				defer leadview.StartPeriodic(refreshView, leadview.IntervalFromEnv())()
			}
		}
	}
	switch args[0] {
	case "resume-item":
		if len(args) != 4 || len(p.MigrationChecks) == 0 {
			return errors.New("mw resume-item DIGEST PLAN.json KEY|--all requires a MigrationChecks project")
		}
		return intakeItem(ctx, db, s, p.MigrationChecks, args[1:], true)
	case "rehearse-item":
		if len(args) != 4 || len(p.RehearsalChecks) == 0 {
			return errors.New("mw rehearse-item DIGEST PLAN.json KEY requires an isolated RehearsalChecks project")
		}
		return intakeItem(ctx, db, s, p.RehearsalChecks, args[1:], false)
	case "supersede", "retest":
		if len(args) != 6 || len(args[4]) != 40 {
			return fmt.Errorf("mw %s ID EPOCH HEAD MAIN_REVISION NOTE", args[0])
		}
		if _, err := hex.DecodeString(args[4]); err != nil {
			return err
		}
		id, err := strconv.ParseInt(args[1], 10, 64)
		if err != nil {
			return err
		}
		epoch, err := strconv.ParseInt(args[2], 10, 64)
		if err != nil {
			return err
		}
		tip, err := p.Base(ctx)
		if err != nil {
			return err
		}
		ok, err := gitops.Ancestor(ctx, p.Repo, args[4], tip)
		if err != nil {
			return err
		}
		if !ok {
			return errors.New("replacement must already be on main")
		}
		if args[0] == "retest" {
			w, err := s.Preview(ctx, id)
			if err != nil {
				return err
			}
			if w.Epoch != epoch {
				return fmt.Errorf("epoch mismatch: got %d, current epoch is %d: %w", epoch, w.Epoch, ledger.ErrStale)
			}
			if w.Head == "" {
				return fmt.Errorf("work has no submitted head: %w", ledger.ErrStale)
			}
			if w.Head != args[3] {
				return fmt.Errorf("head mismatch: got %s, current head is %s: %w", args[3], w.Head, ledger.ErrStale)
			}
			if w.Base == "" {
				return fmt.Errorf("work has no recorded base: %w", ledger.ErrStale)
			}
			for _, rev := range []string{w.Base, w.Head} {
				present, err := gitops.Ancestor(ctx, p.Repo, args[4], rev)
				if err != nil {
					return err
				}
				if present {
					return errors.New("repair already present in the failed candidate")
				}
			}
			return s.Retest(ctx, w, args[4], args[5])
		}
		return s.Supersede(ctx, id, epoch, args[3], args[4], args[5])
	case "revalidate":
		if len(args) != 4 {
			return errors.New("mw revalidate ID EPOCH NOTE")
		}
		id, err := strconv.ParseInt(args[1], 10, 64)
		if err != nil {
			return err
		}
		epoch, err := strconv.ParseInt(args[2], 10, 64)
		if err != nil {
			return err
		}
		w, err := s.Preview(ctx, id)
		if err != nil {
			return err
		}
		if w.Epoch != epoch {
			return fmt.Errorf("epoch mismatch: got %d, current epoch is %d: %w", epoch, w.Epoch, ledger.ErrStale)
		}
		revisionMatches := func(ctx context.Context, expected, base string) (bool, error) {
			tip, err := p.Base(ctx)
			if err != nil {
				return false, err
			}
			if expected == base {
				return tip == base, nil
			}
			// Post-review check failure (merged/released): candidate is already
			// merged on main. Require that candidate is an ancestor of main and
			// has not been reverted (i.e. changed paths between base and
			// candidate still match candidate vs tip).
			ok, err := gitops.Ancestor(ctx, p.Repo, expected, tip)
			if err != nil || !ok {
				return false, err
			}
			if tip == expected {
				return true, nil
			}
			// Main has advanced past expected; verify expected has not been reverted
			// by checking that candidate's changes relative to base are still present
			// when comparing tip to candidate's parent or base.
			paths, err := gitops.ChangedPaths(ctx, p.Repo, base, expected)
			if err != nil {
				return false, err
			}
			if len(paths) == 0 {
				return true, nil
			}
			for _, path := range paths {
				candBlob, errCand := gitBlobHash(ctx, p.Repo, expected, path)
				tipBlob, errTip := gitBlobHash(ctx, p.Repo, tip, path)
				if errCand != nil && errTip != nil {
					// Both deleted the path.
					continue
				}
				if errCand != nil || errTip != nil || candBlob != tipBlob {
					return false, nil
				}
			}
			return true, nil
		}
		return s.Revalidate(ctx, w, revisionMatches, args[3])
	case "retire-candidate":
		// Paused operator retirement of one held ordinary candidate obsoleted
		// by verified Live replacement work on current main. It archives the
		// submission only and never approves or retries it. See docs/recovery.md.
		r, err := retireCandidateArgs(args[1:])
		if err != nil {
			return err
		}
		descends := func(ctx context.Context, older, newer string) (bool, error) {
			return gitops.Ancestor(ctx, p.Repo, older, newer)
		}
		if err = s.RetireHeldCandidate(ctx, r, p.Base, descends); err != nil {
			return err
		}
		fmt.Printf("Work %d is archived as superseded by verified Live replacement work. Its hold and history stay recorded. Run mw resume when ready.\n", r.Held)
		return nil
	case "retire-feedback":
		// Paused operator retirement of an obsolete Doctor feedback item held
		// in candidate validation after its source verified live. It archives
		// the submission only. See docs/recovery.md.
		r, err := retireFeedbackArgs(args[1:])
		if err != nil {
			return err
		}
		descends := func(ctx context.Context, older, newer string) (bool, error) {
			return gitops.Ancestor(ctx, p.Repo, older, newer)
		}
		if err = s.RetireObsoleteFeedback(ctx, r, p.Base, descends); err != nil {
			return err
		}
		fmt.Printf("Work %d is archived as obsolete feedback for source work %d. Its hold and history stay recorded. Run mw resume when ready.\n", r.Feedback, r.Source)
		return nil
	case "retire-covered":
		// Paused operator retirement of ordinary parked rework without a
		// current submission that recorded live work on main covers. It
		// archives the item with the replacement and never delivers, retries
		// or passes it. See docs/recovery.md.
		r, err := retireCoveredArgs(args[1:])
		if err != nil {
			return err
		}
		descends := func(ctx context.Context, older, newer string) (bool, error) {
			return gitops.Ancestor(ctx, p.Repo, older, newer)
		}
		if err = s.RetireCoveredRework(ctx, r, p.Base, descends); err != nil {
			return err
		}
		fmt.Printf("Work %d is archived as covered by live work %d. Its history, evidence and failure counts stay recorded; nothing was delivered, retried or passed. Run mw resume when ready.\n", r.Work, r.Replacement)
		return nil
	case "retire-help":
		// Paused operator retirement of one work item an older engine planned
		// from an exact standalone help flag. See docs/recovery.md.
		h, err := retireHelpArgs(args[1:])
		if err != nil {
			return err
		}
		if err = s.RetireAccidentalHelp(ctx, h); err != nil {
			return err
		}
		fmt.Printf("Work %d is archived as an accidental %s help request. Its goal record and history stay; nothing was credited. Run mw resume when ready.\n", h.Work, h.Flag)
		return nil
	case "recover-deploy":
		// Paused operator recovery of a deployment refused before a later
		// merged repair could ship. See docs/recovery.md.
		if len(args) != 8 {
			return errors.New("mw recover-deploy PARKED_ID EPOCH CANDIDATE PRIOR_LIVE REPAIR_ID REPAIR_TIP NOTE")
		}
		var ids [3]int64
		for i, arg := range []string{args[1], args[2], args[5]} {
			if ids[i], err = strconv.ParseInt(arg, 10, 64); err != nil {
				return err
			}
		}
		r := ledger.DeployRecovery{Parked: ids[0], Epoch: ids[1], Candidate: args[3], PriorLive: args[4], Repair: ids[2], Tip: args[6], Note: args[7]}
		descends := func(ctx context.Context, older, newer string) (bool, error) {
			return gitops.Ancestor(ctx, p.Repo, older, newer)
		}
		if err = s.RecoverDeploy(ctx, r, p.Base, descends); err != nil {
			return err
		}
		fmt.Printf("Work %d and every later waiting merge now deploy with %s in the repair group of work %d. Post-merge checks rerun first. Run mw resume when ready.\n", r.Parked, r.Tip, r.Repair)
		return nil
	case "qa-retry":
		// Private recovery after human attention. It reruns the held checks and never approves.
		if len(args) != 4 {
			return errors.New("mw qa-retry ID EPOCH NOTE")
		}
		id, err := strconv.ParseInt(args[1], 10, 64)
		if err != nil {
			return err
		}
		epoch, err := strconv.ParseInt(args[2], 10, 64)
		if err != nil {
			return err
		}
		if err = s.ResolveAttention(ctx, id, epoch, args[3]); err == nil {
			fmt.Println("Work", id, "will rerun its held checks after any required fresh verification and review")
		}
		return err
	case "hold-owner-request":
		// Records a genuine owner request for a decision on one hold. It never
		// resolves or approves: the hold stays blocked until a normal resolution.
		if len(args) != 4 {
			return errors.New("mw hold-owner-request ID EPOCH NOTE")
		}
		id, err := strconv.ParseInt(args[1], 10, 64)
		if err != nil {
			return err
		}
		epoch, err := strconv.ParseInt(args[2], 10, 64)
		if err != nil {
			return err
		}
		if err = s.RequestHoldOwner(ctx, id, epoch, args[3]); err == nil {
			fmt.Println("Work", id, "stays held; the owner reviews the recorded evidence and decides")
		}
		return err
	case "findings":
		// Private late review findings for the next Builder and Code Reviewer requests.
		return findingsCommand(ctx, s, os.Stdout, os.Stdin, args[1:])
	case "goal", "pause", "resume", "plan", "loop", "drain":
		return dispatch(ctx, s, p, args)
	case "lead":
		// Private interactive Lead. It starts no loop and creates work only from
		// an explicit goal, through the same path as mw goal.
		return leadCommand(ctx, s, p, args[1:], os.Stdin, os.Stdout)
	case "promote":
		// Coordinator-owned production promotion. See docs/promotion.md.
		return promoteCommand(ctx, s, p, os.Stdin, os.Stdout, args[1:])
	case "release-drift":
		return releaseDrift(ctx, s, os.Stdout, args[1:])
	case "flow-audit":
		return flowAuditCommand(ctx, s, p, os.Stdout, args[1:])
	case "targets":
		// Read-only on the ledger. Writes only the private targets register.
		opts, err := parseTargetsArgs(args[1:])
		if err != nil {
			return err
		}
		return targetsCommand(ctx, s, p, os.Stdout, opts)
	case "discover":
		// Private Lead proposals for the feature map. Accepting edits only MW_FEATURE_MAP.
		return discoverCommand(ctx, s, p, os.Stdout, args[1:])
	case "daily10":
		// Daily 10 questions from the dedicated adapter. Never touches delivery.
		return daily10Command(ctx, s, p, os.Stdout, args[1:])
	case "gaps":
		// Gap review compares the operator-selected approved product scope
		// with delivered behavior. It creates work only through the usual
		// planning path and only when gapReview.build is set.
		return gapCommand(ctx, s, p, os.Stdout, args[1:])
	case "add":
		flags := flag.NewFlagSet("add", flag.ContinueOnError)
		title := flags.String("title", "", "one outcome")
		criteria := flags.String("criteria", "", "required evidence")
		feature := flags.Int("feature", 0, "spec number")
		priority := flags.Int("priority", 1, "0 first")
		solo := flags.Bool("solo", false, "never share a combined candidate")
		if err = flags.Parse(args[1:]); err != nil {
			return err
		}
		w, err := s.CreateBrief(ctx, ledger.Brief{Title: *title, Criteria: *criteria, Feature: *feature, Priority: *priority, Solo: *solo})
		if err == nil {
			fmt.Println(w.ID)
		}
		return err
	case "agents", "attention":
		work, err := s.FollowUp(ctx)
		if err != nil {
			return err
		}
		if args[0] == "attention" {
			pending := []ledger.Work{}
			for _, w := range work {
				if w.Waiting != "" || w.Parked() || w.Attention != "" {
					// Where a QA hold stands and what acts next. Private output.
					switch {
					case w.Attention == "":
					case p.LeadQA == "" && p.Doctor == "":
						w.HoldNote = fmt.Sprintf("Automatic Lead investigation is not configured. Missing setup: set LeadQA in the project file to an absolute Lead QA adapter path, see docs/qa.md, and restart mw loop. Next: fix the cause and run mw qa-retry %d %d 'what changed'.", w.ID, w.Epoch)
					case p.LeadQA == "":
						w.HoldNote = fmt.Sprintf("The Factory Doctor investigates this hold on the next mw loop pass; the reported block stays private and visible with mw doctor inspect. Next: run mw doctor request %d for an explicit diagnosis, or fix the cause and run mw qa-retry %d %d 'what changed'.", w.ID, w.ID, w.Epoch)
					default:
						w.HoldNote = s.NoteHold(ctx, w)
					}
					if w.HoldNote == "" {
						w.HoldNote = ledger.DeployRecoveryNote(w)
					}
					pending = append(pending, w)
				}
			}
			return json.NewEncoder(os.Stdout).Encode(pending)
		}
		pool, err := p.AgentPool(work, time.Now())
		if err != nil {
			return err
		}
		return json.NewEncoder(os.Stdout).Encode(pool)
	case "design-principle":
		return designPrincipleCommand(ctx, s, p, args[1:])
	case "coverage":
		// Read-only JSON by default. -apply plans test-writing work for missing files.
		return runCoverage(ctx, s, args[1:])
	case "state":
		st, err := s.State(ctx)
		if err != nil {
			return err
		}
		running, err := p.RunningValidations()
		if err != nil {
			return err
		}
		out, err := stateWithValidations(st, running)
		if err != nil {
			return err
		}
		return json.NewEncoder(os.Stdout).Encode(out)
	case "doctor":
		return doctorCommand(ctx, s, p, args[1:])
	case "step", "run":
		if len(args) != 2 {
			return usage
		}
		id, err := strconv.ParseInt(args[1], 10, 64)
		if err != nil {
			return err
		}
		// Like dispatch: stop accepting progress on SIGTERM or interrupt. The
		// runner stops and reaps the assignment's process group, saves Builder
		// edits and releases the interrupted pre-publication assignment through
		// the normal Finish path instead of leaving the epoch owned until expiry.
		runCtx, stopSignals := signal.NotifyContext(ctx, os.Interrupt, syscall.SIGTERM)
		defer stopSignals()
		for i := 0; i < 12; i++ {
			r, err := p.Step(runCtx, s, id)
			if err != nil {
				return err
			}
			fmt.Println(r.Outcome, r.Detail)
			if r.Outcome == "base-moved" && args[0] == "run" {
				continue
			}
			if r.Outcome != "passed" && r.Outcome != "checked" {
				return errors.New("stopped at " + r.Outcome)
			}
			if args[0] == "step" {
				return nil
			}
			st, err := s.State(ctx)
			if err != nil {
				return err
			}
			for _, w := range st.Work {
				if w.ID == id && w.Stage == "live" {
					return nil
				}
			}
		}
		return errors.New("step budget reached")
	case "serve", "operator":
		flags := flag.NewFlagSet("serve", flag.ContinueOnError)
		defaultPort := uint(18749)
		if args[0] == "operator" {
			defaultPort = 18752
		}
		port := flags.Uint("port", defaultPort, "loopback TCP port")
		if err = flags.Parse(args[1:]); err != nil {
			return err
		}
		if *port == 0 || *port > 65535 {
			return usage
		}
		notes, stamp, err := dashboard.ReadActivity(os.Getenv("MW_ACTIVITY_FILE"))
		if err != nil {
			return err
		}
		public := strings.Fields(os.Getenv("MW_SHARED_OBSERVATIONS"))
		if stamp != "" {
			public = append(public, stamp)
		}
		shots := dashboard.Screenshots("")
		if args[0] == "serve" {
			shots = dashboard.Screenshots(os.Getenv("MW_PUBLIC_SCREENSHOTS"))
		}
		m := http.NewServeMux()
		if shots != "" {
			m.HandleFunc("GET /screenshots/{name}", shots.Handler(func(ctx context.Context) ([]ledger.Event, error) {
				st, _, err := s.Dashboard(ctx, false, "", public...)
				return st.Events, err
			}))
		}
		if p.QAArchive != "" && (args[0] == "operator" || s.ShareQA) {
			m.HandleFunc("GET /api/qa/{event}/{file}", qaFile(s, p.QAArchive))
		}
		// Read install metadata once at startup. The header shows what this process runs.
		engine := currentVersion()
		m.HandleFunc("GET /factory", dashboard.Factory)
		m.HandleFunc("GET /api/version", func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			w.Header().Set("Cache-Control", "no-store")
			_ = writeVersionInfo(w, []string{"--json"}, engine)
		})
		m.HandleFunc("GET /api/fleet", fleet.Handler(fleet.Targets(os.LookupEnv)))
		m.HandleFunc("GET /", dashboard.Page)
		if err := dashboard.RegisterProject(m, os.Getenv("MW_FEATURE_MAP"), os.Getenv("MW_CASE_ARCHIVE"), os.Getenv("MW_ARCHITECTURE_MAP"), s.BoundRepo()); err != nil {
			return err
		}
		// Both listeners discover documents in the same bound repository.
		projectGuide := dashboard.GuideService{
			Repo: s.BoundRepo(), Guidance: p.Guidance, StatusFile: os.Getenv("MW_DOCS_STATUS"),
			Shared: strings.Fields(os.Getenv("MW_SHARED_GUIDE")), SyncFile: docSyncFile(),
		}
		if args[0] == "operator" {
			projectGuide.Operator, projectGuide.Drafts = true, os.Getenv("MW_GUIDE_DRAFTS")
			projectGuide.Create = func(ctx context.Context, title, criteria string) (int64, error) {
				w, err := s.Create(ctx, title, criteria, 0, 1)
				return w.ID, err
			}
		}
		dashboard.RegisterGuide(m, projectGuide)
		// Public header label and configured pool sizes only. Aliases and registry data stay in mw agents.
		dashboard.RegisterAgents(m, dashboard.Agents{Name: dashboard.ProjectLabel(os.Getenv("MW_PROJECT_NAME"), p.Repo), Builders: len(p.BuilderAccounts), Reviewers: len(p.ReviewAccounts), Registry: p.Registry != ""})
		// Daily 10 reads the private cache on the operator listener, and on the
		// shared dashboard only with MW_SHARE_DAILY10=1. No model runs here.
		daily10File := ""
		if args[0] == "operator" || os.Getenv("MW_SHARE_DAILY10") == "1" {
			daily10File = os.Getenv("MW_DAILY10_FILE")
		}
		dashboard.RegisterDaily10(m, daily10File, time.Now, projectGuide)
		// Agents tab: the mw agents aggregation reduced to sanitized rows for configured aliases.
		// Both listeners reread the project file per request, so mw serve and
		// mw operator always list the same configured aliases and pools.
		project := func() runner.Project { return liveProject(os.Getenv("MW_PROJECT"), p) }
		dashboard.RegisterAgentList(m, func(ctx context.Context) (dashboard.AgentSnapshot, error) {
			work, err := s.FollowUp(ctx)
			if err != nil {
				return dashboard.AgentSnapshot{}, err
			}
			// Build and Review switches come from the ledger. Only the
			// operator listener offers them as editable.
			roles, err := s.Roles(ctx)
			if err != nil {
				return dashboard.AgentSnapshot{}, err
			}
			return agentSnapshotWith(project(), work, roles, args[0] == "operator", time.Now()), nil
		})
		// Build and Review switches: POST only on the private operator listener.
		registerRoleSwitch(m, args[0] == "operator", s, project)
		registerHerdr(m, os.Getenv("MW_HERDR_CONFIG"), s.BoundRepo(), args[0] == "operator")
		// Settings tab: effective delivery limits from the trusted project file,
		// with the adapted batch size read from the ledger per request.
		dashboard.RegisterLiveSettings(m, func(ctx context.Context) dashboard.Settings {
			st := projectSettings(p)
			if configured := p.BatchLimit(); configured > 1 {
				if size, reason, err := s.BatchLimit(ctx, configured); err == nil {
					st.EffectiveBatchSize, st.BatchReason = size, reason
				}
			}
			return st
		})
		m.HandleFunc("GET /help", guide.Page)
		m.HandleFunc("GET /help/deck/", guide.Deck)
		m.HandleFunc("GET /map", guide.Page)
		m.HandleFunc("GET /architecture", guide.Page)
		m.HandleFunc("GET /api/state", func(w http.ResponseWriter, r *http.Request) {
			var st ledger.State
			var err error
			if args[0] == "operator" {
				st, err = s.State(r.Context())
				w.Header().Set("Cache-Control", "no-store")
			} else {
				known := r.Header.Get("If-None-Match")
				var tag string
				st, tag, err = s.Dashboard(r.Context(), r.URL.Query().Has("overview"), known, shots.Shared(public)...)
				if err == nil {
					w.Header().Set("Cache-Control", "private, no-cache")
					w.Header().Set("ETag", tag)
					if known == tag {
						w.WriteHeader(http.StatusNotModified)
						return
					}
				}
			}
			if err != nil {
				http.Error(w, "ledger unavailable", 503)
				return
			}
			w.Header().Set("Content-Type", "application/json")

			st.QAEnabled = p.QAAgent != "" || p.InteractiveQA != ""
			notes.Attach(st.Events)
			shots.Attach(st.Events)
			json.NewEncoder(w).Encode(st)
		})
		if args[0] == "operator" {

			m.HandleFunc("GET /api/operator", func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				fmt.Fprint(w, `{"enabled":true}`)
			})
			m.HandleFunc("POST /api/operator", operatorAction(s))
			// Private Lead conversation. Never registered on the shared mw serve.
			m.HandleFunc("GET /lead/conversation", dashboard.WithDaily10(leadPageHandler))
			m.HandleFunc("GET /api/lead", leadState(s, p))
			m.HandleFunc("POST /api/lead", leadAction(s, p))
			return servePrivate(fmt.Sprintf("127.0.0.1:%d", *port), m)
		}
		server := http.Server{Addr: fmt.Sprintf("127.0.0.1:%d", *port), Handler: m, ReadHeaderTimeout: 5 * time.Second}
		return server.ListenAndServe()
	}
	return usage
}

// gitBlobHash returns the git object hash for path at rev, or an error if the
// path does not exist in rev.
func gitBlobHash(ctx context.Context, repo, rev, path string) (string, error) {
	cmd := exec.CommandContext(ctx, "git", "--git-dir", repo, "rev-parse", "--verify", rev+":"+path)
	out, err := cmd.Output()
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(string(out)), nil
}
