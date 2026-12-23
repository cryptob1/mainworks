package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"

	"mainworks.local/v3/internal/ledger"
	"mainworks.local/v3/internal/runner"
)

// extendBuilders enrolls extra Builder capacity on a bound project with
// unfinished work through the same paused, drained extension as
// extend-reviewers. MW_PROJECT names the bound file. Nothing else may change.
func extendBuilders(args []string) error {
	if len(args) != 1 {
		return errors.New("mw extend-builders NEW_PROJECT.json, with MW_PROJECT set to the bound project")
	}
	next, bound, extended, added, err := runner.BuilderExtension(os.Getenv("MW_PROJECT"), args[0])
	if err != nil {
		return err
	}
	db := os.Getenv("MW_DATABASE_URL")
	if db == "" {
		return errors.New("set MW_DATABASE_URL")
	}
	ctx := context.Background()
	s, err := ledger.Open(ctx, db, bound)
	if err != nil {
		return err
	}
	defer s.Close()
	if err = s.ExtendPolicy(ctx, next.Repo, bound, extended, "extend-builders +"+strings.Join(added, ",")); err != nil {
		return err
	}
	fmt.Printf("Added Builder aliases %s. Point MW_PROJECT at %s for every mw process, restart them, then run mw resume.\n", strings.Join(added, ", "), args[0])
	return nil
}
