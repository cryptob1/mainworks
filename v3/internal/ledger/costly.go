package ledger

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
)

// Follow the actual speculative chain, including cheap intervening lanes.
// A group can finish its members separately. Count the combined candidate
// once and keep waiting while any of its members is still verifying.
// The key binds the wait to this tip and this exact verifying attempt.
const costlyChain = `WITH RECURSIVE active AS MATERIALIZED (
 SELECT r.id, r.body->>'candidate' AS candidate, r.body->>'group' AS grp,
        (r.body->>'lane')::bigint AS lane, r.body->>'stage' AS stage,
        (r.body->>'epoch')::bigint AS epoch,
        (r.body->>'queue_after')::bigint AS parent, r.body->>'queue_base' AS base
 FROM mw3_work r WHERE r.project=$1` + inFlight + published + `
), tip AS (
 SELECT * FROM active ORDER BY lane DESC NULLS LAST,id DESC LIMIT 1
), chain AS (
 SELECT * FROM tip
 UNION ALL
 SELECT p.* FROM chain c JOIN active p ON p.id=c.parent
  AND p.candidate=c.base AND p.lane<c.lane
), blocker AS (
 SELECT v.id, v.epoch, v.grp, v.lane, v.candidate
 FROM chain c JOIN active v ON v.grp=c.grp AND v.lane=c.lane
  AND v.candidate=c.candidate AND v.stage='verifying'
 WHERE c.grp<>'' AND EXISTS (SELECT FROM active sibling
  WHERE sibling.grp=c.grp AND sibling.lane=c.lane
    AND sibling.candidate=c.candidate AND sibling.id<>v.id)
 ORDER BY v.lane DESC,v.id DESC LIMIT 1
)
SELECT tip.id AS tip_id,tip.candidate AS tip_candidate,blocker.id AS blocker_id,
 concat_ws(':',tip.id,tip.candidate,blocker.id,blocker.epoch,
           blocker.grp,blocker.lane,blocker.candidate) AS identity
 FROM tip CROSS JOIN blocker`

func (s *Store) costScope() string {
	return fmt.Sprintf("%x:", sha256.Sum256([]byte(s.CostlyPath)))
}

// No stored marker is authoritative on its own. A changed path setting,
// chain or verifying epoch makes it inert on the next poll. Keep the row
// in queuedReady so later queued work cannot jump the waiting submission.
func (s *Store) costGate() string {
	if s.CostlyPath == "" || s.lanes <= 1 {
		return ""
	}
	// Only the hexadecimal digest enters SQL, never the configured path.
	return ` AND (w.body->>'stage'<>'queued' OR w.body->>'cost_wait' IS NULL
 OR w.body->>'cost_wait' IS DISTINCT FROM (SELECT '` + s.costScope() + `' || identity FROM (` + costlyChain + `) pending))`
}

// verificationRows fences every included member, including a replacement
// lead after conflict exclusion. A prepared row must still name the exact
// candidate about to execute. No Git or command work runs under these locks.
func (s *Store) verificationRows(ctx context.Context, tx pgx.Tx, all []Assignment, base, candidate string, prepared bool) ([]Work, error) {
	if len(all) == 0 || base == "" || candidate == "" {
		return nil, ErrStale
	}
	rows := make([]Work, 0, len(all))
	for _, a := range all {
		var w Work
		err := tx.QueryRow(ctx, `SELECT body FROM mw3_work WHERE project=$1 AND id=$2
 AND principal=$3 AND expires>clock_timestamp() FOR UPDATE`, s.project, a.ID, a.principal).Scan(&w)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, ErrStale
		}
		if err != nil {
			return nil, err
		}
		if a.principal == "" || w.Stage != "verifying" || w.Owner != a.Owner || w.Epoch != a.Epoch ||
			w.Head != a.Head || w.Group != a.Group || w.Group != all[0].Group || w.Lane != a.Lane ||
			w.QueueAfter != a.QueueAfter || w.QueueBase != base || a.QueueBase != base ||
			w.Base != a.Base || w.Candidate != a.Candidate || prepared && (w.Base != base || w.Candidate != candidate) {
			return nil, ErrStale
		}
		rows = append(rows, w)
	}
	return rows, nil
}

// HoldCostly releases the assignment before publishing a speculative tip.
// A held group ends uncounted. Re-entry recomputes Git changes and runs all
// checks from scratch. No lease, worker, command deadline or slot is held.
func (s *Store) HoldCostly(ctx context.Context, all []Assignment, base, candidate string) (bool, error) {
	if s.CostlyPath == "" || s.lanes <= 1 || len(all) == 0 || all[0].QueueBase == "" {
		return false, nil
	}
	held := false
	err := pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error {
		if err := s.lockDispatch(ctx, tx); err != nil {
			return err
		}
		if err := s.checkPolicy(ctx, tx); err != nil {
			return err
		}
		rows, err := s.verificationRows(ctx, tx, all, base, candidate, false)
		if err != nil {
			return err
		}
		var tip, blocker int64
		var commit, key string
		err = tx.QueryRow(ctx, costlyChain, s.project).Scan(&tip, &commit, &blocker, &key)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil || tip != all[0].QueueAfter || commit != base {
			return err
		}
		for _, w := range rows {
			w.CostWait, w.CostBlocker = s.costScope()+key, blocker
			detail := fmt.Sprintf("Costly test waiting for shared verification of work %d before launch.", blocker)
			if err := s.requeueCandidate(ctx, tx, w, detail); err != nil {
				return err
			}
		}
		held = true
		return nil
	})
	return held && err == nil, err
}

func (s *Store) CheckVerification(ctx context.Context, all []Assignment, base, candidate string) error {
	return pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error {
		_, err := s.verificationRows(ctx, tx, all, base, candidate, true)
		return err
	})
}
