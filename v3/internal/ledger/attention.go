package ledger

import (
	"context"
	"errors"
	"strings"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
)

// ResolveAttention records a person's intervention after inconclusive
// interactive QA. It never advances or approves work. A displaced candidate
// starts again at verification. The epoch rejects a decision made on an
// item that changed since the person read it.
func (s *Store) ResolveAttention(ctx context.Context, id, epoch int64, note string) error {
	note = strings.TrimSpace(note)
	if note == "" || len(note) > 2000 || !utf8.ValidString(note) || strings.ContainsRune(note, 0) {
		return errors.New("describe the human intervention in a short note")
	}
	return pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error {
		w, principal, err := s.lockHeld(ctx, tx, id)
		if err != nil {
			return err
		}
		if !w.Held() || w.Epoch != epoch || principal != "" {
			return ErrStale
		}
		return s.recoverAttention(ctx, tx, w, "Operator", "attention-resolved", note)
	})
}

// recoverAttention runs under the dispatch and held-row locks after the
// caller has checked its decision. Keep the private audit and requeue atomic.
func (s *Store) recoverAttention(ctx context.Context, tx pgx.Tx, w Work, actor, action, note string) error {
	w.Attention, w.RetryAt, w.Retries = "", nil, 0
	w.HoldSeen, w.HoldAt, w.HoldRepair, w.HoldIssue = "", nil, 0, ""
	w.HoldFailures, w.HoldRetryAt = 0, nil
	w.Epoch++
	if err := tx.QueryRow(ctx, "SELECT clock_timestamp()").Scan(&w.Updated); err != nil {
		return err
	}
	if err := s.save(ctx, tx, w, actor, action, note, "", nil); err != nil {
		return err
	}
	if s.lanes <= 1 || w.Stage != "validation" || w.Group != "" || w.RehearsalBase != "" || w.Lane == 0 {
		return nil
	}

	// Attention already invalidated the old descendants. Any later lane
	// admitted while this candidate was out of flight owns its place, even
	// before preparation. Earlier lanes can still be valid predecessors.
	var displaced bool
	err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT FROM mw3_work r WHERE r.project=$1
 AND (r.body->>'lane')::bigint>$2`+inFlight+`)`, s.project, w.Lane).Scan(&displaced)
	if err != nil || !displaced {
		return err
	}
	w.StalePredecessor = ""
	return s.requeueCandidate(ctx, tx, w, "Newer work entered the merge queue during the QA hold. Requeued for fresh verification behind it; not a defect.")
}
