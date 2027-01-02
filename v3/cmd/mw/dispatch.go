package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"mainworks.local/v3/internal/ledger"
	"mainworks.local/v3/internal/runner"
	"os"
	"os/signal"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
)

func dispatch(ctx context.Context, s *ledger.Store, p runner.Project, args []string) error {
	switch args[0] {
	case "pause", "resume":
		return s.Pause(ctx, args[0] == "pause")
	case "goal":
		if len(args) != 2 {
			return errors.New("mw goal DESCRIPTION")
		}
		return planGoal(ctx, s, p, args[1])
	case "plan":
		if len(args) != 2 {
			return errors.New("mw plan 'goal' < outcomes.json")
		}
		steps, err := readBriefs(os.Stdin)
		if err != nil {
			return err
		}
		ids, err := s.Plan(ctx, args[1], steps)
		if err != nil {
			return err
		}
		return json.NewEncoder(os.Stdout).Encode(ids)
	}
	// Stop accepting assignments on shutdown. The active step can finish.
	stop, cancel := signal.NotifyContext(ctx, os.Interrupt, syscall.SIGTERM)
	defer cancel()
	flags := flag.NewFlagSet(args[0], flag.ContinueOnError)
	workers := flags.Int("workers", defaultWorkers(p), "maximum simultaneous assignments")
	if err := flags.Parse(args[1:]); err != nil {
		return err
	}
	if *workers < 1 || flags.NArg() != 0 {
		return errors.New("expected a positive worker count")
	}
	// Worker occupancy is process state for the Factory Doctor, not policy.
	p.Workers = *workers
	// The Presidential UX principle reaches every project on first start and
	// on the first start after an upgrade: exactly one idempotent audit item
	// in the project's own ledger, never a gate. A failure warns and the
	// loop continues; delivery is never blocked by the check itself.
	if args[0] == "loop" {
		if err := ensureDesignWork(ctx, p, s, io.Discard, true); err != nil {
			fmt.Fprintln(os.Stderr, "design principle check skipped:", err)
		}
	}
	var wg sync.WaitGroup
	errorsCh := make(chan error, *workers)
	// One backoff is shared by every worker of this loop process, so an
	// unavailable planner is not retried by the next idle worker.
	var backoff goalBackoff
	// One refresher per loop process, independent of workers, so idle time
	// and long builds keep the shared registry current. Drain is unchanged.
	if args[0] == "loop" {
		wg.Add(1)
		go func() {
			defer wg.Done()
			refreshAccounts(stop, p, time.Minute)
		}()
	}
	// The core documents check runs on the first loop iteration and then on
	// every later iteration of this same long-running Coordinator, so a
	// process that runs for days still re-checks main. How often it acts is
	// decided by the check's own once-per-day gate, so the tick is only a
	// reminder: at most one docs-only work item, never a gate, never a
	// provider. The interval defaults to one hour and can be shortened for
	// tests. Serve and operator never run it.
	if args[0] == "loop" {
		wg.Add(1)
		go func() {
			defer wg.Done()
			interval := time.Hour
			if v := os.Getenv("MW_DOCS_SYNC_INTERVAL"); v != "" {
				if d, err := time.ParseDuration(v); err == nil && d > 0 {
					interval = d
				}
			}
			docSyncStart(stop, s, p, os.Stderr)
			tick := time.NewTicker(interval)
			defer tick.Stop()
			for {
				select {
				case <-stop.Done():
					return
				case <-tick.C:
					docSyncStart(stop, s, p, os.Stderr)
				}
			}
		}()
	}
	if args[0] == "loop" && p.BuilderSnapshots && len(p.LocalBuilderAccounts) > 0 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			tick := time.NewTicker(20 * time.Second)
			defer tick.Stop()
			for {
				pass, end := context.WithTimeout(stop, 10*time.Second)
				if err := p.ReapLocalBuilders(pass, s); err != nil && stop.Err() == nil {
					fmt.Fprintln(os.Stderr, "Local Builder recovery unavailable:", err)
				}
				end()
				select {
				case <-stop.Done():
					return
				case <-tick.C:
				}
			}
		}()
	}
	// The approved goals list is operator-owned input for loops. A bad path
	// is configuration, refuse it before any loop starts.
	if args[0] == "loop" {
		if _, err := approvedGoalsPath(p); err != nil {
			return err
		}
	}
	// Feature discovery runs only when the map enables it. It asks the Lead at
	// most once per approved main revision and never publishes proposals.
	if args[0] == "loop" && os.Getenv("MW_FEATURE_MAP") != "" {
		wg.Add(1)
		go func() {
			defer wg.Done()
			discoverLoop(stop, s, p, time.Minute)
		}()
	}
	if args[0] == "loop" && os.Getenv("MW_DOCS_STATUS") != "" {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for stop.Err() == nil {
				pass, cancel := context.WithTimeout(stop, 30*time.Second)
				paused, err := s.Paused(pass)
				if err == nil && !paused {
					err = p.AuditDocs(pass, time.Now())
				}
				cancel()
				if err != nil && stop.Err() == nil && !errors.Is(err, syscall.EWOULDBLOCK) {
					fmt.Fprintln(os.Stderr, "Guide audit incomplete. Check private paths, project mappings and main history.")
				}
				select {
				case <-stop.Done():
					return
				case <-time.After(time.Minute):
				}
			}
		}()
	}
	// Daily 10 runs only with its dedicated adapter. It asks at most once a
	// day, beside the workers, and never blocks dispatch.
	if args[0] == "loop" && os.Getenv("MW_DAILY10_ADAPTER") != "" {
		wg.Add(1)
		go func() {
			defer wg.Done()
			daily10Loop(stop, s, p, time.Minute)
		}()
	}
	// Gap review runs only when the approved scope enables it. It reviews new
	// approved revisions and, at startup, the current revision when ready work
	// is low. Building from the scope stays off without gapReview.build.
	if args[0] == "loop" && os.Getenv("MW_PRODUCT_SPEC") != "" {
		wg.Add(1)
		go func() {
			defer wg.Done()
			gapLoop(stop, s, p, time.Minute)
		}()
	}
	// A drain is finished when all workers are idle at once. A single
	// empty poll can mean another worker is still preparing a candidate.
	var idle atomic.Int64
	var waitForPeers func()
	if args[0] == "drain" {
		waitForPeers = func() {
			if idle.Add(1) == int64(*workers) {
				cancel()
			}
			defer idle.Add(-1)
			select {
			case <-stop.Done():
			case <-s.Prepared:
			case <-time.After(250 * time.Millisecond):
			}
		}
	}
	// A long-running first assignment must not delay the Lead. Drain
	// retains its synchronous pass so it cannot exit before that decision.
	if args[0] == "loop" && p.LeadFollowUp != "" {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for stop.Err() == nil {
				if err := p.SuperviseParked(stop, s); err != nil && stop.Err() == nil {
					fmt.Fprintln(os.Stderr, "Lead follow-up:", err)
				}
				select {
				case <-stop.Done():
					return
				case <-time.After(time.Minute):
				}
			}
		}()
	}
	for i := range *workers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := worker(ctx, stop, s, p, waitForPeers, args[0] == "drain" && i == 0 && p.LeadFollowUp != "", args[0] == "loop" && i == 0, &backoff); err != nil {
				errorsCh <- err
				cancel()
			}
		}()
	}
	// Blocked QA holds go to the Lead on a dedicated loop beside the workers.
	// It stops when they finish, so drain still exits.
	// Early conflict checks run beside the workers too, like the account
	// refresher. The goroutine starts before superviseWhile blocks on
	// wg.Wait, so queued work is inspected while the workers still run, and
	// it is joined afterwards, so drain still exits. It observes queued work
	// only and never dispatches, so no second scheduler runs.
	scanDone := make(chan struct{})
	var stopScan context.CancelFunc
	if args[0] == "loop" || args[0] == "drain" {
		var scanCtx context.Context
		scanCtx, stopScan = context.WithCancel(stop)
		go func() {
			defer close(scanDone)
			scanConflicts(scanCtx, p, s, conflictEvery)
		}()
	}
	superviseWhile(stop, p, s, 10*time.Second, args[0] == "drain", wg.Wait)
	if stopScan != nil {
		stopScan()
		<-scanDone
	}
	close(errorsCh)
	return <-errorsCh
}

// conflictEvery bounds how often the dispatch loop checks queued
// submissions for merge conflicts with current main.
const conflictEvery = 30 * time.Second

// defaultWorkers is the parallel-by-default worker count: ten, or one per
// test lane when the project configures more than ten lanes, so loop and
// drain dispatch in parallel on fresh and upgraded installations without a
// flag. An explicit -workers value always overrides it.
func defaultWorkers(p runner.Project) int {
	return max(10, p.LaneLimit())
}

// scanConflicts runs the early conflict check now and then every interval
// until stop, beside the workers. It observes only and never dispatches, so
// it is not a second scheduler. Errors are infrastructure faults for the
// Coordinator's stderr and never reach a Builder.
func scanConflicts(stop context.Context, p runner.Project, s *ledger.Store, every time.Duration) {
	next := time.Time{}
	for stop.Err() == nil {
		if !next.IsZero() {
			if wait := time.Until(next); wait > 0 {
				select {
				case <-stop.Done():
					return
				case <-time.After(wait):
				}
			}
		}
		if err := p.ScanConflicts(stop, s); err != nil && stop.Err() == nil {
			fmt.Fprintln(os.Stderr, "Early conflict check:", err)
		}
		next = time.Now().Add(every)
	}
}

func worker(ctx, stop context.Context, s *ledger.Store, p runner.Project, waitForPeers func(), supervise, commission bool, backoff *goalBackoff) error {
	var nextReview time.Time
	var skipped []int64
	var lastReason string
	for stop.Err() == nil {
		if supervise && time.Now().After(nextReview) {
			if err := p.Supervise(stop, s); err != nil && stop.Err() == nil {
				fmt.Fprintln(os.Stderr, "Lead follow-up:", err)
			}
			nextReview = time.Now().Add(time.Minute)
		}
		id, err := s.Next(ctx, skipped...)
		if err != nil {
			return err
		}
		if id != 0 {
			r, err := p.Automatic(ctx, s, id)
			if err == nil {
				skipped = nil
				fmt.Printf("%d %s\n", id, r.Outcome)
				continue
			}
			if !errors.Is(err, ledger.ErrStale) && !errors.Is(err, ledger.ErrBusy) && !errors.Is(err, syscall.EWOULDBLOCK) {
				return err
			}
		}
		if id != 0 {
			skipped = append(skipped, id)
			continue
		}
		// Nothing else to dispatch: start an early review on a prepared
		// candidate whose Test Runner is still running, when the operator
		// enabled it. ErrBusy means nothing is eligible; treat it like the
		// idle poll below.
		if s.EarlyReview() {
			r, err := p.RunEarlyReview(ctx, s)
			if err == nil {
				fmt.Println("early-review", r.Outcome)
				continue
			}
			if !errors.Is(err, ledger.ErrBusy) && !errors.Is(err, ledger.ErrStale) && !errors.Is(err, ledger.ErrConflict) {
				// Early review is an optional idle-capacity feature: any
				// other error must never terminate the dispatch worker.
				// Log it and fall back to today's sequential order.
				fmt.Fprintln(os.Stderr, "early-review failed, keeping the review after the Test Runner:", err)
			}
		}
		// Only the first worker of an unbounded loop commissions approved
		// goals. Drain stays finite: it exits once the queue is empty and
		// never plans new work.
		if commission {
			event, reason, err := commissionApproved(ctx, s, p, backoff)
			if err != nil {
				return err
			}
			if event != "" {
				fmt.Fprintln(os.Stderr, "Factory: "+event)
				continue // planGoalIDs created work, dispatch it now
			}
			if reason != lastReason {
				if reason != "" {
					fmt.Fprintln(os.Stderr, "Factory idle: "+reason)
				}
				lastReason = reason
			}
		}
		wait := 5 * time.Second
		if waitForPeers != nil {
			waitForPeers()
			skipped = nil
			continue
		}
		if len(skipped) > 0 {
			skipped = nil
			wait = time.Second
		}
		select {
		case <-stop.Done():
			return nil
		case <-s.Prepared:
		case <-time.After(wait):
		}
	}
	return nil
}

// superviseHolds asks the Lead QA adapter about blocked QA holds every
// interval until stop, independent of the workers. Claim, epoch and candidate
// checks make restarts and concurrent loops ask about one hold only once.
func superviseHolds(stop context.Context, p runner.Project, s *ledger.Store, every time.Duration) {
	for stop.Err() == nil {
		if err := p.InvestigateHolds(stop, s); err != nil && stop.Err() == nil {
			fmt.Fprintln(os.Stderr, "Lead QA investigation:", err)
		}
		select {
		case <-stop.Done():
			return
		case <-time.After(every):
		}
	}
}

// superviseWhile runs the hold loop and the Factory Doctor loop while run
// executes and stops both once run returns, so mw drain still exits. The
// doctor loop probes independently of the Lead configuration. With final
// set, one last pass covers holds and incidents the workers created.
func superviseWhile(stop context.Context, p runner.Project, s *ledger.Store, every time.Duration, final bool, run func()) {
	if p.LeadQA == "" && p.Doctor == "" {
		run()
		return
	}
	bg, cancel := context.WithCancel(stop)
	var loops sync.WaitGroup
	if p.LeadQA != "" {
		loops.Add(1)
		go func() {
			defer loops.Done()
			superviseHolds(bg, p, s, every)
		}()
	}
	if p.Doctor != "" {
		loops.Add(1)
		go func() {
			defer loops.Done()
			superviseDoctor(bg, p, s, time.Minute)
		}()
	}
	run()
	cancel()
	loops.Wait()
	if final && stop.Err() == nil {
		if p.LeadQA != "" {
			if err := p.InvestigateHolds(stop, s); err != nil && stop.Err() == nil {
				fmt.Fprintln(os.Stderr, "Lead QA investigation:", err)
			}
		}
		if p.Doctor != "" {
			if err := p.SuperviseIncidents(stop, s); err != nil && stop.Err() == nil {
				fmt.Fprintln(os.Stderr, "Factory Doctor:", err)
			}
		}
	}
}

// superviseDoctor runs one Factory Doctor pass every interval until stop.
// The shared history lock and the ledger marker deduplicate across loops.
func superviseDoctor(stop context.Context, p runner.Project, s *ledger.Store, every time.Duration) {
	for stop.Err() == nil {
		if err := p.SuperviseIncidents(stop, s); err != nil && stop.Err() == nil {
			fmt.Fprintln(os.Stderr, "Factory Doctor:", err)
		}
		select {
		case <-stop.Done():
			return
		case <-time.After(every):
		}
	}
}

// refreshAccounts runs the AccountProbe refresh at start and then every
// interval until stop. Each run is bounded by the probe timeout and keeps the
// previous registry on failure, so readings still expire on schedule.
func refreshAccounts(stop context.Context, p runner.Project, every time.Duration) {
	if p.AccountProbe == "" {
		return
	}
	for stop.Err() == nil {
		if err := p.RefreshAccounts(stop); err != nil && stop.Err() == nil {
			fmt.Fprintln(os.Stderr, "Account refresh failed, using unexpired observations only")
		}
		select {
		case <-stop.Done():
			return
		case <-time.After(every):
		}
	}
}
