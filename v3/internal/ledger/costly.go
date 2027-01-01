package ledger

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"
)

// Follow the actual speculative chain, including cheap intervening lanes.
// Both waits use the same exact edges and strictly decreasing lane order.
const costWalk = `WITH RECURSIVE active AS MATERIALIZED (
 SELECT r.id, r.body->>'candidate' AS candidate, r.body->>'group' AS grp,
        coalesce((r.body->>'lane')::bigint,0) AS lane, r.body->>'stage' AS stage,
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
)`

// The original single-path option waits only on shared verification.
// A group can finish its members separately.
const costlyChain = costWalk + `, blocker AS (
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

// Include the named singleton or every active member of the exact group.
// A reviewed member can still name a pending sibling. Fingerprint the
// ordered walk, including reviewed gaps, so a changed link, stage or epoch
// causes a fresh integrated diff even if the nearest blocker stays the same.
const reviewCostChain = costWalk + `, members AS (
 SELECT v.* FROM chain c JOIN active v ON v.lane=c.lane AND v.candidate=c.candidate
  AND (v.id=c.id OR (c.grp<>'' AND v.grp=c.grp))
), blocker AS (
 SELECT id FROM members WHERE stage IN ('verifying','review')
 ORDER BY lane DESC,id DESC LIMIT 1
)
SELECT tip.id,tip.candidate,blocker.id,
 (SELECT md5(jsonb_agg(to_jsonb(m) ORDER BY m.lane,m.id)::text) FROM members m) AS identity
 FROM tip CROSS JOIN blocker`

func (s *Store) costScope() string {
	return fmt.Sprintf("%x:", sha256.Sum256([]byte(s.CostlyPath)))
}

func (s *Store) reviewCostScope() string {
	return fmt.Sprintf("review-%x:", sha256.Sum256([]byte(strings.Join(s.CostlyReviewPaths, "\x00"))))
}

func (s *Store) CostConfigured() bool {
	return s.CostlyPath != "" || len(s.CostlyReviewPaths) != 0
}

// No stored marker is authoritative on its own. A changed path setting,
// chain or assignment epoch makes it inert on the next poll. Keep the row
// in queuedReady so later queued work cannot jump the waiting submission.
func (s *Store) costGate() string {
	gate := s.sharedCostGate()
	if len(s.CostlyReviewPaths) != 0 && s.lanes > 1 {
		gate += costMarkerGate(s.reviewCostScope(), reviewCostChain)
	}
	return gate
}

func (s *Store) sharedCostGate() string {
	if s.CostlyPath == "" || s.lanes <= 1 {
		return ""
	}
	return costMarkerGate(s.costScope(), costlyChain)
}

func costMarkerGate(scope, query string) string {
	// Only fixed text and hexadecimal digests enter SQL, never paths.
	return ` AND (w.body->>'stage'<>'queued' OR w.body->>'cost_wait' IS NULL
 OR w.body->>'cost_wait' IS DISTINCT FROM (SELECT '` + scope + `' || identity FROM (` + query + `) pending))`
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
	if s.CostlyPath == "" {
		return false, nil
	}
	return s.holdCostly(ctx, all, base, candidate, costlyChain, s.costScope(), "shared verification")
}

// HoldCostlyReview is automatic only. An explicit recovery step still
// observes the original shared wait when its own literal path matches.
func (s *Store) HoldCostlyReview(ctx context.Context, all []Assignment, base, candidate string) (bool, error) {
	if len(s.CostlyReviewPaths) == 0 || len(all) == 0 || all[0].manual {
		return false, nil
	}
	return s.holdCostly(ctx, all, base, candidate, reviewCostChain, s.reviewCostScope(), "verification or independent review")
}

func (s *Store) holdCostly(ctx context.Context, all []Assignment, base, candidate, query, scope, reason string) (bool, error) {
	if s.lanes <= 1 || len(all) == 0 || all[0].QueueBase == "" || all[0].Candidate != "" {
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
		err = tx.QueryRow(ctx, query, s.project).Scan(&tip, &commit, &blocker, &key)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil || tip != all[0].QueueAfter || commit != base {
			return err
		}
		for _, w := range rows {
			w.CostWait, w.CostBlocker = scope+key, blocker
			detail := fmt.Sprintf("Costly test waiting for %s of work %d before launch.", reason, blocker)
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
