package ledger

import (
	"context"
	"errors"
	"github.com/jackc/pgx/v5"
	"path/filepath"
)

// Keep the original project key when the command set changes. A new
// policy cannot inherit in-flight verdicts, or hide the old work list.
func (s *Store) Bind(ctx context.Context, path string) error {
	repo, err := filepath.EvalSymlinks(path)
	if err != nil {
		return err
	}
	policy := s.project
	var project string
	err = pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, "INSERT INTO mw3_projects(repo,project,policy) VALUES($1,$2,$2) ON CONFLICT(repo) DO NOTHING", repo, policy); err != nil {
			return err
		}
		var current string
		if err := tx.QueryRow(ctx, "SELECT project,policy FROM mw3_projects WHERE repo=$1 FOR UPDATE", repo).Scan(&project, &current); err != nil {
			return err
		}
		if current == policy {
			return nil
		}
		var active bool
		if err := tx.QueryRow(ctx, "SELECT EXISTS(SELECT FROM mw3_work WHERE project=$1 AND body->>'stage'<>'live')", project).Scan(&active); err != nil {
			return err
		}
		if active {
			return errors.New("project has unfinished work under a different policy, restore its command configuration")
		}
		_, err := tx.Exec(ctx, "UPDATE mw3_projects SET policy=$2 WHERE repo=$1", repo, policy)
		return err
	})
	if err == nil {
		s.project, s.policy = project, policy
		s.repo = repo
	}
	return err
}

func (s *Store) checkPolicy(ctx context.Context, tx pgx.Tx) error {
	if s.policy == "" {
		return nil
	}
	var valid bool
	if err := tx.QueryRow(ctx, "SELECT policy=$2 FROM mw3_projects WHERE project=$1 FOR SHARE", s.project, s.policy).Scan(&valid); err != nil {
		return err
	}
	if !valid {
		return errors.New("policy changed, reload the project")
	}
	return nil
}

// BoundRepo returns the resolved repository used to select this ledger.
func (s *Store) BoundRepo() string { return s.repo }

// ExtendPolicy moves an unfinished project to a policy that the caller proved
// only appends Code Reviewer aliases. It compares and swaps the binding and
// records history. Work items, Builders, counters and gates stay untouched.
// Bind still rejects every other policy change while work is unfinished.
func (s *Store) ExtendPolicy(ctx context.Context, path, old, next, note string) error {
	if old == "" || next == "" || old == next {
		return errors.New("expected the bound policy and a different extended policy")
	}
	repo, err := filepath.EvalSymlinks(path)
	if err != nil {
		return err
	}
	var project string
	if err = s.db.QueryRow(ctx, "SELECT project FROM mw3_projects WHERE repo=$1", repo).Scan(&project); err != nil {
		return errors.New("repository is not bound in this ledger")
	}
	s.project, s.repo = project, repo
	err = pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error {
		// The same lock order as claims and pause.
		if err := s.lockDispatch(ctx, tx); err != nil {
			return err
		}
		var current string
		var paused, leased bool
		if err := tx.QueryRow(ctx, "SELECT policy FROM mw3_projects WHERE repo=$1 AND project=$2 FOR UPDATE", repo, project).Scan(&current); err != nil {
			return err
		}
		if current != old {
			return errors.New("the bound policy differs from MW_PROJECT, nothing changed")
		}
		if err := tx.QueryRow(ctx, pausedSQL, project).Scan(&paused); err != nil {
			return err
		}
		if !paused {
			return errors.New("run mw pause before extending reviewers")
		}
		if err := tx.QueryRow(ctx, "SELECT EXISTS(SELECT FROM mw3_work WHERE project=$1 AND expires>clock_timestamp())", project).Scan(&leased); err != nil {
			return err
		}
		if leased {
			return errors.New("wait until no assignment is active")
		}
		tag, err := tx.Exec(ctx, "UPDATE mw3_projects SET policy=$3 WHERE repo=$1 AND project=$2 AND policy=$4", repo, project, next, old)
		if err != nil {
			return err
		}
		if tag.RowsAffected() != 1 {
			return errors.New("the binding changed concurrently, nothing changed")
		}
		if _, err = tx.Exec(ctx, "INSERT INTO mw3_policy_history(project,repo,old_policy,new_policy,note) VALUES($1,$2,$3,$4,$5)", project, repo, old, next, note); err != nil {
			return err
		}
		return s.changed(ctx, tx)
	})
	if err == nil {
		s.policy = next
	}
	return err
}
