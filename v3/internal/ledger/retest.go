package ledger

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"
)

// Retest records one operator decision after a separate fix on main.
// Only an individual pre-merge test failure can take this path. Never turn
// a rejected review, failed deployment or interrupted Builder into a test.
func (s *Store) Retest(ctx context.Context, seen Work, repair, note string) error {
	if repair == "" || strings.TrimSpace(note) == "" {
		return errors.New("provide the fix on main and why it resolves this test failure")
	}
	return pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error {
		if err := s.lockDispatch(ctx, tx); err != nil {
			return err
		}
		if err := s.checkPolicy(ctx, tx); err != nil {
			return err
		}
		var w Work
		err := tx.QueryRow(ctx, `SELECT body FROM mw3_work WHERE project=$1 AND id=$2
 AND principal IS NULL AND expires IS NULL FOR UPDATE`, s.project, seen.ID).Scan(&w)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrStale
		}
		if err != nil {
			return err
		}
		if w.Stage != "rework" || w.Epoch != seen.Epoch || w.Head == "" || w.Head != seen.Head || w.Base == "" || w.Base != seen.Base ||
			w.Failures != 3 || max(w.Retries, w.Recoveries, w.Conflicts) >= 3 || w.Owner != "" || w.Waiting != "" || w.Attention != "" ||
			w.Group != "" || w.After != 0 || w.HoldRepair != 0 || w.LeadPlan != nil || w.PublishOrder != 0 || w.FailedRelease != "" ||
			w.Recheck || w.RehearsalBase != "" || len(w.Legacy) > 0 || w.ResumedFrom != "" {
			return ErrStale
		}
		// A Lead escalation fences the previous decision but preserves its
		// failure. Only this recorded transition can bridge an epoch.
		var failed bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT FROM mw3_events WHERE work_id=$1
 AND (epoch=$2 OR (epoch=$2::bigint-1 AND EXISTS (SELECT FROM mw3_events
     WHERE work_id=$1 AND epoch=$2 AND actor='Lead' AND action='escalated' AND stage='rework')))
 AND actor='Test Runner' AND action='failed' AND stage='rework' AND result->>'Head'=$3
 AND result->>'Base'=$4 AND result->>'Candidate'<>'')`, w.ID, w.Epoch, w.Head, w.Base).Scan(&failed); err != nil {
			return err
		}
		if !failed {
			return ErrStale
		}
		w.Epoch++
		grantLeadRetry(&w)
		w.Stage, w.Isolated, w.NeedsTestedBase = "queued", true, true
		w.Reason = fmt.Sprintf("Retest submission %s after repair %s on main. %s", w.Head, repair, note)
		if err := tx.QueryRow(ctx, "SELECT clock_timestamp()").Scan(&w.Updated); err != nil {
			return err
		}
		return s.save(ctx, tx, w, "Operator", "retest", w.Reason, "", nil)
	})
}
