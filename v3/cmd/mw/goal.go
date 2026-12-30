package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"mainworks.local/v3/internal/gitops"
	"mainworks.local/v3/internal/job"
	"mainworks.local/v3/internal/ledger"
	"mainworks.local/v3/internal/runner"
)

func readBriefs(input io.Reader) ([]ledger.Brief, error) {
	var steps []ledger.Brief
	dec := json.NewDecoder(input)
	dec.DisallowUnknownFields()
	if err := dec.Decode(&steps); err != nil {
		return nil, err
	}
	if dec.Decode(new(any)) != io.EOF || len(steps) == 0 {
		return nil, errors.New("expected a single nonempty outcome array")
	}
	return steps, nil
}

// goalUsage is the help for mw goal. Standalone -h or --help prints it
// before any project file, database or planner is opened.
const goalUsage = `Usage: mw goal DESCRIPTION

Hand one explicit goal to the configured Lead planner, which plans it into
work through the usual gates. Repeating an existing goal returns its work
IDs without calling the planner. Quote a description that has spaces.
-h or --help alone prints this help and opens no project, database or
planner.
`

// goalHelp reports an exact standalone help request for mw goal. Any other
// argument, including a description that mentions -h, is a goal.
func goalHelp(args []string) bool {
	return len(args) == 2 && args[0] == "goal" && ledger.HelpFlag(args[1])
}

// The planner sees a read-only snapshot. Only the Coordinator can create
// work, with the owner's unchanged goal included in each brief.
func planGoal(ctx context.Context, s *ledger.Store, p runner.Project, goal string) error {
	ids, _, err := planGoalIDs(ctx, s, p, goal)
	if err != nil {
		return err
	}
	return json.NewEncoder(os.Stdout).Encode(ids)
}

// planGoalIDs plans one explicit goal and reports whether it already existed.
// A repeated goal returns its existing work and never calls the planner.
func planGoalIDs(ctx context.Context, s *ledger.Store, p runner.Project, goal string) ([]int64, bool, error) {
	goal = strings.TrimSpace(goal)
	if goal == "" {
		return nil, false, errors.New("supply a goal")
	}
	if ids, err := s.Goal(ctx, goal); err != nil {
		return nil, false, err
	} else if len(ids) > 0 {
		return ids, true, nil
	}
	// A standalone help flag is usage, never an owner's goal. mw goal
	// answers it before planning; this refuses it on every other path.
	if ledger.HelpFlag(goal) {
		return nil, false, errors.New("a standalone help flag is not a goal; describe the outcome instead (see mw goal -h)")
	}
	out, _, err := launchPlanner(ctx, p, "", strings.NewReader(goal))
	if err != nil {
		return nil, false, err
	}
	steps, err := readBriefs(out)
	if err != nil {
		return nil, false, err
	}
	for i := range steps {
		if strings.TrimSpace(steps[i].Criteria) == "" {
			return nil, false, errors.New("Lead omitted acceptance criteria")
		}
		steps[i].Criteria = "Goal: " + goal + "\n" + steps[i].Criteria
	}
	ids, err := s.Plan(ctx, goal, steps)
	return ids, false, err
}

// launchPlanner runs the configured Lead planner on a fresh disposable
// checkout of main. An empty base reads main first. It returns the planner's
// stdout and the revision it inspected. Nothing in the ledger changes here.
func launchPlanner(ctx context.Context, p runner.Project, base string, stdin io.Reader, env ...string) (*bytes.Buffer, string, error) {
	exe := p.PlannerPath(os.Getenv("MW_PLANNER"))
	if !filepath.IsAbs(exe) {
		return nil, "", errors.New("set MW_PLANNER to an absolute trusted planner executable or add Planner to the project file (see mw lead-setup)")
	}
	// Shared Lead decisions and handed goals, never the private conversation.
	return runAdapter(ctx, p, exe, base, stdin, "Lead failed before creating work", append(append([]string{}, env...), p.LeadContextEnv()...)...)
}

// runAdapter runs a trusted executable on a fresh disposable checkout of base
// with the guidance of that revision. It returns stdout and the revision.
func runAdapter(ctx context.Context, p runner.Project, exe, base string, stdin io.Reader, failure string, env ...string) (*bytes.Buffer, string, error) {
	dir, err := os.MkdirTemp("", "mw-goal-")
	if err != nil {
		return nil, "", err
	}
	defer os.RemoveAll(dir)
	if base == "" {
		if base, err = p.Base(ctx); err != nil {
			return nil, "", err
		}
	}
	tree := filepath.Join(dir, "tree")
	if err = gitops.Checkout(ctx, p.Repo, base, tree); err != nil {
		return nil, "", err
	}
	// The planner reads guidance from the same main revision it inspects.
	guide, summary, err := p.GuidanceContext(ctx, base, dir)
	if err != nil {
		return nil, "", err
	}
	if summary != "" {
		fmt.Fprintln(os.Stderr, summary)
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, exe)
	cmd.Dir = tree
	cmd.Env = append(append([]string{"PATH=/usr/local/bin:/usr/bin:/bin", "HOME=" + dir, "MW_REVISION=" + base}, guide...), env...)
	// A killed adapter cannot hold the run open through inherited pipes.
	cmd.WaitDelay = 10 * time.Second
	cmd.Stdin = stdin
	var out bytes.Buffer
	cmd.Stdout = &out
	err = job.Run(cmd)
	if ctx.Err() != nil {
		err = ctx.Err()
	}
	if err != nil {
		return nil, "", fmt.Errorf("%s: %w", failure, err)
	}
	return &out, base, nil
}
