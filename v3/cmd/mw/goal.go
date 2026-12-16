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

// The planner sees a read-only snapshot. Only the Coordinator can create
// work, with the owner's unchanged goal included in each brief.
func planGoal(ctx context.Context, s *ledger.Store, p runner.Project, goal string) error {
	goal = strings.TrimSpace(goal)
	if goal == "" {
		return errors.New("supply a goal")
	}
	if ids, err := s.Goal(ctx, goal); err != nil {
		return err
	} else if len(ids) > 0 {
		return json.NewEncoder(os.Stdout).Encode(ids)
	}
	exe := os.Getenv("MW_PLANNER")
	if !filepath.IsAbs(exe) {
		return errors.New("set MW_PLANNER to an absolute trusted planner executable")
	}
	dir, err := os.MkdirTemp("", "mw-goal-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(dir)
	base, err := p.Base(ctx)
	if err != nil {
		return err
	}
	tree := filepath.Join(dir, "tree")
	if err = gitops.Checkout(ctx, p.Repo, base, tree); err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, exe)
	cmd.Dir = tree
	cmd.Env = []string{"PATH=/usr/local/bin:/usr/bin:/bin", "HOME=" + dir, "MW_REVISION=" + base}
	cmd.Stdin = strings.NewReader(goal)
	var out bytes.Buffer
	cmd.Stdout = &out
	err = job.Run(cmd)
	if ctx.Err() != nil {
		err = ctx.Err()
	}
	if err != nil {
		return fmt.Errorf("Lead failed before creating work: %w", err)
	}
	steps, err := readBriefs(&out)
	if err != nil {
		return err
	}
	for i := range steps {
		if strings.TrimSpace(steps[i].Criteria) == "" {
			return errors.New("Lead omitted acceptance criteria")
		}
		steps[i].Criteria = "Goal: " + goal + "\n" + steps[i].Criteria
	}
	ids, err := s.Plan(ctx, goal, steps)
	if err != nil {
		return err
	}
	return json.NewEncoder(os.Stdout).Encode(ids)
}
