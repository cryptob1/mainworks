package ledger

import (
	"context"

	"github.com/jackc/pgx/v5"
)

// The Presidential UX principle (owner decision 2027-01-01) reaches every
// project's own ledger as at most one audit item per topic. Plan deduplicates
// by goal, so an identical ensure never creates a second item, and the
// opt-out is its own durable record that a later upgrade respects.

// DesignGoal is the ledger goal of the item that adds the principle to the
// project's docs/DESIGN.md and audits its main screens against the eight
// rules. DesignDashboardGoal is the separate item for Mainworks's own
// dashboard, starting with the screens an owner sees first.
const (
	DesignGoal          = "design-principle"
	DesignDashboardGoal = "design-principle-dashboard"
)

// DesignOptOut reports the recorded opt-out for this project, if any. An
// opted-out project never receives the audit item again.
func (s *Store) DesignOptOut(ctx context.Context) (string, bool, error) {
	var note string
	err := s.db.QueryRow(ctx, "SELECT note FROM mw3_design_optout WHERE project=$1", s.project).Scan(&note)
	if err == nil {
		return note, true, nil
	}
	if err == pgx.ErrNoRows {
		return "", false, nil
	}
	return "", false, err
}

// RecordDesignOptOut records the opt-out once. A later call keeps the first
// note, so the recorded reason never changes under a repeat.
func (s *Store) RecordDesignOptOut(ctx context.Context, note string) error {
	_, err := s.db.Exec(ctx, "INSERT INTO mw3_design_optout(project,note) VALUES($1,$2) ON CONFLICT(project) DO NOTHING", s.project, note)
	return err
}
