package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"mainworks.local/v3/internal/ledger"
	"mainworks.local/v3/internal/runner"
	"os"
	"os/signal"
	"sync"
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
	workers := flags.Int("workers", 1, "maximum simultaneous assignments")
	if err := flags.Parse(args[1:]); err != nil {
		return err
	}
	if *workers < 1 || flags.NArg() != 0 {
		return errors.New("expected a positive worker count")
	}
	var wg sync.WaitGroup
	errorsCh := make(chan error, *workers)
	// One refresher per loop process, independent of workers, so idle time
	// and long builds keep the shared registry current. Drain is unchanged.
	if args[0] == "loop" {
		wg.Add(1)
		go func() {
			defer wg.Done()
			refreshAccounts(stop, p, time.Minute)
		}()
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
	for i := range *workers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := worker(ctx, stop, s, p, args[0] == "drain", i == 0 && p.LeadFollowUp != ""); err != nil {
				errorsCh <- err
				cancel()
			}
		}()
	}
	wg.Wait()
	close(errorsCh)
	return <-errorsCh
}

func worker(ctx, stop context.Context, s *ledger.Store, p runner.Project, once, supervise bool) error {
	var nextReview time.Time
	var skipped []int64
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
		if once {
			return nil
		}
		wait := 5 * time.Second
		if len(skipped) > 0 {
			skipped = nil
			wait = time.Second
		}
		select {
		case <-stop.Done():
			return nil
		case <-time.After(wait):
		}
	}
	return nil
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
