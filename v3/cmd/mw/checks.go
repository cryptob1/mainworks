package main

import (
	"context"
	"errors"
	"fmt"
	"mainworks.local/v3/internal/ledger"
	"mainworks.local/v3/internal/runner"
	"os"
)

// Only add checks to the bound policy. A broad suite may never be removed
// or replaced while unfinished work holds verdicts under that policy.
func extendPolicy(command string, args []string) error {
	if len(args) != 1 || os.Getenv("MW_DATABASE_URL") == "" {
		return fmt.Errorf("mw %s NEW_PROJECT.json requires MW_PROJECT and MW_DATABASE_URL", command)
	}
	if command == "extend-suites" {
		repo, old, next, err := runner.SuiteExtension(os.Getenv("MW_PROJECT"), args[0])
		if err != nil {
			return err
		}
		ctx := context.Background()
		s, err := ledger.Open(ctx, os.Getenv("MW_DATABASE_URL"), old)
		if err != nil {
			return err
		}
		defer s.Close()
		if err = s.ExtendSuites(ctx, repo, old, next); err != nil {
			return err
		}
		fmt.Println("Suite policy extended. The project stays paused. Switch every process to the new project file before resuming.")
		return nil
	}
	current, key, err := runner.Load(os.Getenv("MW_PROJECT"))
	if err != nil {
		return err
	}
	next, newKey, err := runner.Load(args[0])
	if err != nil {
		return err
	}
	if command == "repair-check-status" {
		if !current.RepairsCheckStatus(next) {
			return errors.New("only the reviewed snapshot-check status-handler transition may be applied")
		}
	} else if command == "extend-follow-up" {
		if !current.AddsFollowUp(next) {
			return errors.New("only a missing LeadFollowUp may be added")
		}
		if err := validLeadExecutable("LeadFollowUp", current.Repo, next.LeadFollowUp); err != nil {
			return err
		}
	} else if !current.AddsChecks(next) {
		return errors.New("only new Preflight or PostMerge checks may be added")
	}
	ctx := context.Background()
	s, err := ledger.Open(ctx, os.Getenv("MW_DATABASE_URL"), key)
	if err != nil {
		return err
	}
	defer s.Close()
	var swapErr error
	if command == "repair-check-status" {
		swapErr = s.RepairCheckStatus(ctx, next.Repo, key, newKey)
	} else {
		swapErr = s.ExtendPolicy(ctx, next.Repo, key, newKey, command)
	}
	if swapErr != nil {
		return swapErr
	}
	if command == "repair-check-status" {
		fmt.Println("Snapshot-check status handler migrated. The project stays paused. Switch every process to the new project file before resuming.")
		return nil
	}
	fmt.Println("Policy extended. Switch every process to the new project file before resuming.")
	return nil
}
