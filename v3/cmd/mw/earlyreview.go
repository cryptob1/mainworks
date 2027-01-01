package main

import (
	"context"
	"errors"
	"fmt"
	"os"

	"mainworks.local/v3/internal/ledger"
	"mainworks.local/v3/internal/runner"
)

// extendEarlyReview toggles only EarlyReview on a bound project with
// unfinished work, through the same transactional ledger.ExtendEarlyReview
// mechanism as extend-reviewers. MW_PROJECT names the bound file. The
// project must be paused with no active assignment. Nothing else may change,
// and the engine must bind EarlyReview into the policy, or the running
// workers could never see the change.
func extendEarlyReview(args []string) error {
	if len(args) != 1 {
		return errors.New("mw extend-early-review NEW_PROJECT.json, with MW_PROJECT set to the bound project")
	}
	nextPath := args[0]
	// EarlyReviewExtension already validated both files and returns the
	// bound repo and the proposed EarlyReview state; reloading the proposed
	// file through ordinary loading would reject a legacy proposal whose
	// digest is only approved for this swap.
	repo, early, from, to, err := runner.EarlyReviewExtension(os.Getenv("MW_PROJECT"), nextPath)
	if err != nil {
		return err
	}
	state := "off"
	if early {
		state = "on"
	}
	db := os.Getenv("MW_DATABASE_URL")
	if db == "" {
		return errors.New("set MW_DATABASE_URL")
	}
	ctx := context.Background()
	s, err := ledger.Open(ctx, db, from)
	if err != nil {
		return err
	}
	defer s.Close()
	if err = s.ExtendEarlyReview(ctx, repo, from, to, "extend-early-review "+state); err != nil {
		return err
	}
	fmt.Printf("Turned early review %s. Before restarting, point MW_PROJECT at %s for every mw process and set MW_LEGACY_ISOLATED_POLICY to the new policy digest %s; if MW_LEGACY_ISOLATED_NEXT_POLICY or MW_LEGACY_TEST_PROGRESS_POLICY is set in the shared environment, remove the next-policy pin and move the progress pin to %s too, then restart the Coordinator, dashboard and operator CLI. The project stays paused; run mw resume only when you are ready for the queue to claim work again. Turning the option back off uses the same command with EarlyReview set to false in the new project: items keep their recorded state, and candidates with a pending early approval complete through the ordinary review stage.\n", state, nextPath, to, to)
	return nil
}
