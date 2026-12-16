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
