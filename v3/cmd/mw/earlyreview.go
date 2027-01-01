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
	from, to, err := runner.EarlyReviewExtension(os.Getenv("MW_PROJECT"), nextPath)
	if err != nil {
		return err
	}
	next, _, err := runner.Load(nextPath)
	if err != nil {
		return err
	}
	state := "off"
	if next.EarlyReview {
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
	if err = s.ExtendEarlyReview(ctx, next.Repo, from, to, "extend-early-review "+state); err != nil {
		return err
	}
	fmt.Printf("Turned early review %s. Point MW_PROJECT at %s for every mw process and restart them. The project stays paused; run mw resume only when you are ready for the queue to claim work again. Turning the option back off uses the same command with EarlyReview set to false in the new project: items keep their recorded state, and candidates with a pending early approval complete through the ordinary review stage.\n", state, nextPath)
	return nil
}
