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
			return fmt.Errorf("work %d not found or already archived: %w", seen.ID, ErrStale)
		}
		if err != nil {
			return err
		}
		if msg := retestRefusal(w, seen); msg != "" {
			return fmt.Errorf("%s: %w", msg, ErrStale)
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
			return fmt.Errorf("latest failure on epoch %d is not a Test Runner failure for head %s on base %s: %w", w.Epoch, w.Head, w.Base, ErrStale)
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

func retestRefusal(w, seen Work) string {
	switch {
	case w.Stage != "rework":
		return fmt.Sprintf("work %d is in stage %s, not rework", w.ID, w.Stage)
	case w.Epoch != seen.Epoch:
		return fmt.Sprintf("epoch mismatch: got %d, current epoch is %d", seen.Epoch, w.Epoch)
	case w.Head == "" || w.Base == "":
		return "work has no submitted head or base"
	case w.Head != seen.Head:
		return fmt.Sprintf("head mismatch: got %s, current head is %s", seen.Head, w.Head)
	case w.Base != seen.Base:
		return fmt.Sprintf("base mismatch: got %s, current base is %s", seen.Base, w.Base)
	case w.Failures != 3:
		return fmt.Sprintf("failure count is %d, want 3", w.Failures)
	case max(w.Retries, w.Recoveries, w.Conflicts) >= 3:
		return "work is parked for retries, recoveries or conflicts rather than test failures"
	case w.Owner != "":
		return fmt.Sprintf("work is currently owned by %s", w.Owner)
	case w.Waiting != "":
		return "work is waiting for an account or workspace"
	case w.Attention != "":
		return "work has an unresolved QA attention hold"
	case w.Group != "":
		return "work belongs to a shared batch group"
	case w.After != 0:
		return fmt.Sprintf("work is queued behind work %d", w.After)
	case w.HoldRepair != 0:
		return fmt.Sprintf("work has a linked hold repair %d", w.HoldRepair)
	case w.LeadPlan != nil:
		return "work has an active Lead repair plan"
	case w.PublishOrder != 0:
		return "work is part of a combined publication"
	case w.FailedRelease != "":
		return "work has a failed release pending repair"
	case w.Recheck:
		return "work is pending a live recheck"
	case w.RehearsalBase != "":
		return "work belongs to a rehearsal"
	case len(w.Legacy) > 0:
		return "work is a legacy archive item"
	case w.ResumedFrom != "":
		return "work is a resumed intake item"
	default:
		return ""
	}
}

// Revalidate re-runs validation on an unchanged candidate after a validation
// or post-review check failure. It works for parked or escalated items at any
// failure count, with or without a Lead plan or Doctor incident. It never
// approves by itself and refuses when the candidate or base no longer matches
// the recorded failure or current main.
// revisionMatches checks whether the required revision still matches current
// main: for validation failures it is called with (w.Base, w.Base); for
// post-review failures (merged/released) it is called with (failCandidate, w.Base).
func (s *Store) Revalidate(ctx context.Context, seen Work, revisionMatches func(ctx context.Context, expected, base string) (bool, error), note string) error {
	note = strings.TrimSpace(note)
	if note == "" {
		return errors.New("provide an operator note explaining why validation is being re-run")
	}
	if revisionMatches == nil {
		return errors.New("base check is required")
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
			return fmt.Errorf("work %d not found or already archived: %w", seen.ID, ErrStale)
		}
		if err != nil {
			return err
		}
		if w.Stage != "rework" && w.Stage != "validation" && w.Stage != "merged" && w.Stage != "released" {
			return fmt.Errorf("work %d is in stage %s, not rework or a post-review check stage: %w", w.ID, w.Stage, ErrStale)
		}
		if w.Epoch != seen.Epoch {
			return fmt.Errorf("epoch mismatch: got %d, current epoch is %d: %w", seen.Epoch, w.Epoch, ErrStale)
		}
		if w.Owner != "" {
			return fmt.Errorf("work %d is currently owned by %s: %w", w.ID, w.Owner, ErrStale)
		}
		if w.Group != "" {
			return fmt.Errorf("work %d belongs to a shared batch group: %w", w.ID, ErrStale)
		}
		if w.Attention != "" {
			return fmt.Errorf("work %d has an unresolved QA attention hold: %w", w.ID, ErrStale)
		}
		if w.Head == "" || w.Base == "" {
			return fmt.Errorf("work %d has no recorded head or base: %w", w.ID, ErrStale)
		}
		if seen.Head != "" && seen.Head != w.Head {
			return fmt.Errorf("head mismatch: got %s, current head is %s: %w", seen.Head, w.Head, ErrStale)
		}
		if seen.Base != "" && seen.Base != w.Base {
			return fmt.Errorf("base mismatch: got %s, current base is %s: %w", seen.Base, w.Base, ErrStale)
		}
		if seen.Candidate != "" && w.Candidate != "" && seen.Candidate != w.Candidate {
			return fmt.Errorf("candidate mismatch: got %s, current candidate is %s: %w", seen.Candidate, w.Candidate, ErrStale)
		}
		// Find the latest failed event at validation or a post-review check
		// (validation, merged post-merge check, or released live check).
		// Intervening decision-only epochs (Lead escalation, Lead plan
		// retry-authorized, plain retry, or Factory Doctor incident markers)
		// advance the epoch without running new work or changing the candidate.
		var failActor, failStage, failBase, failCandidate, failHead string
		err = tx.QueryRow(ctx, `WITH decision_events AS (
   SELECT work_id, epoch, max(id) AS max_id
   FROM mw3_events
   WHERE work_id=$1 AND (
     action IN ('escalated','retry-authorized','retry')
     OR (actor='Factory Doctor' AND action LIKE 'doctor %')
   )
   GROUP BY work_id, epoch
 ), latest_work_epoch AS (
   SELECT coalesce(max(epoch), $2::bigint) AS epoch
   FROM mw3_events
   WHERE work_id=$1 AND epoch <= $2
     AND NOT (
       action IN ('escalated','retry-authorized','retry')
       OR (actor='Factory Doctor' AND action LIKE 'doctor %')
     )
 )
 SELECT e.actor, e.stage,
 coalesce(e.result->>'Base',''), coalesce(e.result->>'Candidate',''), coalesce(e.result->>'Head','')
 FROM mw3_events e
 CROSS JOIN latest_work_epoch lwe
 WHERE e.work_id=$1 AND e.action='failed'
 AND e.epoch <= lwe.epoch
 AND NOT EXISTS (
   SELECT 1 FROM mw3_events newer
   WHERE newer.work_id=$1 AND newer.action <> 'failed'
     AND (newer.epoch > e.epoch OR (newer.epoch = e.epoch AND newer.id > e.id))
     AND newer.epoch <= $2
     AND NOT (
       newer.action IN ('escalated','retry-authorized','retry')
       OR (newer.actor='Factory Doctor' AND newer.action LIKE 'doctor %')
       OR EXISTS (
         SELECT 1 FROM decision_events de
         WHERE de.work_id=newer.work_id AND de.epoch=newer.epoch AND de.max_id=newer.id
       )
     )
 )
 ORDER BY e.epoch DESC, e.id DESC LIMIT 1`, w.ID, w.Epoch).Scan(&failActor, &failStage, &failBase, &failCandidate, &failHead)
		if errors.Is(err, pgx.ErrNoRows) {
			return fmt.Errorf("work %d has no recorded failure at epoch %d: %w", w.ID, w.Epoch, ErrStale)
		}
		if err != nil {
			return err
		}
		resolvedStage := failStage
		if fp, ok := w.SubmissionFailure(); ok && fp.Actor == failActor && (fp.Head == "" || fp.Head == w.Head) {
			resolvedStage = fp.Stage
		}
		if resolvedStage != "validation" && resolvedStage != "merged" && resolvedStage != "released" {
			return fmt.Errorf("latest failure was at %s (%s), not validation or post-review checks: %w", resolvedStage, failActor, ErrStale)
		}
		if failBase == "" || failCandidate == "" {
			return fmt.Errorf("recorded %s failure is missing base or candidate revision: %w", failStage, ErrStale)
		}
		if failBase != w.Base {
			return fmt.Errorf("recorded base %s no longer matches work base %s: %w", failBase, w.Base, ErrStale)
		}
		if failHead != "" && failHead != w.Head {
			return fmt.Errorf("recorded head %s no longer matches work head %s: %w", failHead, w.Head, ErrStale)
		}
		if w.Candidate != "" && w.Candidate != failCandidate {
			return fmt.Errorf("candidate changed from %s to %s: %w", failCandidate, w.Candidate, ErrStale)
		}
		expectedRev := w.Base
		if resolvedStage == "merged" || resolvedStage == "released" {
			expectedRev = failCandidate
		}
		ok, err := revisionMatches(ctx, expectedRev, w.Base)
		if err != nil {
			return err
		}
		if !ok {
			if resolvedStage == "merged" || resolvedStage == "released" {
				return fmt.Errorf("candidate %s is no longer the merged revision on main: %w", failCandidate, ErrStale)
			}
			return fmt.Errorf("base %s no longer matches current main: %w", w.Base, ErrStale)
		}
		w.Epoch++
		if w.Stage == "rework" {
			if w.Failures >= 3 {
				grantLeadRetry(&w)
			}
			switch resolvedStage {
			case "merged":
				w.Stage = "merged"
				w.Candidate = failCandidate
				w.FailedRelease = ""
				w.Recheck = false
			case "released":
				w.Stage = "released"
				w.Candidate = failCandidate
				w.FailedRelease = ""
				w.Recheck = true
			default:
				w.Stage = "validation"
				w.Candidate = failCandidate
			}
		}
		w.CheckedRevision = ""
		w.Reason = fmt.Sprintf("Revalidate unchanged candidate %s on base %s. %s", failCandidate, w.Base, note)
		if err := tx.QueryRow(ctx, "SELECT clock_timestamp()").Scan(&w.Updated); err != nil {
			return err
		}
		return s.save(ctx, tx, w, "Operator", "revalidate", w.Reason, "", nil)
	})
}
