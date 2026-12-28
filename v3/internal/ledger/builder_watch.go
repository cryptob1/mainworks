package ledger

import (
	"context"
	"errors"
	"github.com/jackc/pgx/v5"
)

// BuilderWatch is a short liveness lease. The hard deadline on mw3_work is
// never extended. The private principal is never given to the adapter.
type BuilderWatch struct {
	ID, Epoch           int64
	Account, Generation string
	principal           string
}

// RenewBuilder records only a current local Builder. A late heartbeat cannot
// overwrite a replacement's lease, shorten a deadline or revive a dead job.
func (s *Store) RenewBuilder(ctx context.Context, a Assignment, host, generation string) error {
	if a.Stage != "building" || a.principal == "" || host == "" || generation == "" {
		return ErrStale
	}
	tag, err := s.db.Exec(ctx, `INSERT INTO mw3_builder_watch(work_id,epoch,principal,host,generation,heartbeat_until)
 SELECT id,$3,principal,$5,$6,least(expires,clock_timestamp()+interval '60 seconds')
 FROM mw3_work WHERE project=$1 AND id=$2 AND (body->>'epoch')::bigint=$3 AND principal=$4
 AND body->>'stage'='building' AND expires>clock_timestamp() FOR UPDATE
 ON CONFLICT(work_id) DO UPDATE SET epoch=excluded.epoch,principal=excluded.principal,
 host=excluded.host,generation=excluded.generation,heartbeat_until=excluded.heartbeat_until
 WHERE mw3_builder_watch.epoch<excluded.epoch OR
 (mw3_builder_watch.epoch=excluded.epoch AND mw3_builder_watch.principal=excluded.principal
 AND mw3_builder_watch.host=excluded.host AND mw3_builder_watch.generation=excluded.generation)`,
		s.project, a.ID, a.Epoch, a.principal, host, generation)
	if err != nil {
		return err
	}
	if tag.RowsAffected() != 1 {
		return ErrStale
	}
	return nil
}

func (s *Store) SilentBuilders(ctx context.Context, host string) ([]BuilderWatch, error) {
	rows, err := s.db.Query(ctx, `SELECT w.id,b.epoch,coalesce(w.body->>'account',''),b.generation,b.principal
 FROM mw3_builder_watch b JOIN mw3_work w ON w.id=b.work_id
 WHERE w.project=$1 AND b.host=$2 AND w.principal=b.principal AND (w.body->>'epoch')::bigint=b.epoch
 AND w.body->>'stage'='building' AND w.expires>clock_timestamp() AND b.heartbeat_until<=clock_timestamp()`, s.project, host)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var list []BuilderWatch
	for rows.Next() {
		var b BuilderWatch
		if err := rows.Scan(&b.ID, &b.Epoch, &b.Account, &b.Generation, &b.principal); err != nil {
			return nil, err
		}
		list = append(list, b)
	}
	return list, rows.Err()
}

// ExpireStoppedBuilder is called under the runner's exclusive work lock,
// after it positively identifies a retired local execution generation.
// Normal Claim records and charges the recovery exactly once.
func (s *Store) ExpireStoppedBuilder(ctx context.Context, b BuilderWatch) error {
	return pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error {
		if err := s.lockDispatch(ctx, tx); err != nil {
			return err
		}
		if err := s.checkPolicy(ctx, tx); err != nil {
			return err
		}
		var w Work
		// Lock the assignment before checking heartbeat freshness, in renewal order.
		err := tx.QueryRow(ctx, `SELECT body FROM mw3_work w WHERE project=$1 AND id=$2 AND principal=$3
 AND expires>clock_timestamp() AND NOT (`+pausedSQL+`) FOR UPDATE`, s.project, b.ID, b.principal).Scan(&w)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrStale
		}
		if err != nil {
			return err
		}
		if w.Epoch != b.Epoch || w.Stage != "building" || w.Owner != "Builder" || w.Account != b.Account {
			return ErrStale
		}
		err = tx.QueryRow(ctx, `UPDATE mw3_work SET expires=clock_timestamp() WHERE id=$1 AND EXISTS(
 SELECT FROM mw3_builder_watch WHERE work_id=$1 AND epoch=$2 AND principal=$3 AND generation=$4 AND heartbeat_until<=clock_timestamp())
 RETURNING expires`, b.ID, b.Epoch, b.principal, b.Generation).Scan(&w.Updated)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrStale
		}
		if err != nil {
			return err
		}
		return s.save(ctx, tx, w, "Coordinator", "builder stopped", "Local execution generation retired. Awaiting normal recovery.", "", nil)
	})
}
