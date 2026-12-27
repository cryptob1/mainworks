package ledger

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"
)

// TargetSamples returns read-only, ordered by id, every event of each project
// item with an event at or after since, however old its other events are, so
// delivery targets see claims and failures recorded before their windows like
// the dashboard definitions. Verdict is "blocked" for an event carrying a
// blocked shared or interactive QA verdict. Event details are never read.
func (s *Store) TargetSamples(ctx context.Context, since time.Time) ([]Event, error) {
	var out []Event
	err := pgx.BeginTxFunc(ctx, s.db, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `SELECT e.id,e.work_id,e.at,e.actor,e.action,e.stage,
 CASE WHEN e.result->'qa'->>'qa_verdict'='blocked' OR e.result->'qa_interactive'->>'qa_verdict'='blocked' THEN 'blocked' ELSE '' END
 FROM mw3_events e JOIN mw3_work w ON w.id=e.work_id
 WHERE w.project=$1 AND EXISTS (SELECT 1 FROM mw3_events x WHERE x.work_id=e.work_id AND x.at>=$2)
 ORDER BY e.id`, s.project, since)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var e Event
			if err := rows.Scan(&e.ID, &e.WorkID, &e.At, &e.Actor, &e.Action, &e.Stage, &e.Verdict); err != nil {
				return err
			}
			out = append(out, e)
		}
		return rows.Err()
	})
	return out, err
}
