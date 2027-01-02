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

// extendDocs accepts the proposed Guidance change that shares the four core
// project documents (AGENTS.md, the resolved Product document,
// docs/DESIGN.md and docs/SECURITY.md) with Builder and Code Reviewer
// briefings. MW_PROJECT names the bound project file; NEW_PROJECT.json is
// the reviewed copy with the paths appended to Guidance. Guidance is
// project policy, so the swap goes through the same transactional
// ledger.ExtendPolicy mechanism as the other extend commands, including an
// approved legacy isolated project, and requires the project to be paused
// with no active assignment. Nothing else may change.
func extendDocs(args []string) error {
	if len(args) != 1 {
		return errors.New("mw extend-docs NEW_PROJECT.json, with MW_PROJECT set to the bound project")
	}
	next, bound, extended, added, err := runner.GuidanceExtension(os.Getenv("MW_PROJECT"), args[0])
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
	if err = s.ExtendPolicy(ctx, next.Repo, bound, extended, "extend-docs +"+strings.Join(added, ",")); err != nil {
		return err
	}
	fmt.Printf("Added core project documents to Guidance: %s. Point MW_PROJECT at %s for every mw process, restart them, then run mw resume. Builder and Code Reviewer briefings now receive the documents through MW_GUIDANCE_DIR and MW_DOCS_INSTRUCTION.\n", strings.Join(added, ", "), args[0])
	return nil
}
