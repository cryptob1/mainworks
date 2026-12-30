package ledger

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"
)

// Retiring covered parked rework. A Builder can return no submission until
// ordinary rework parks with an empty head, base and candidate. When live
// work on main has since integrated what the item asked for, nothing moves
// it: mw supersede needs a real submission and mw retire-feedback covers
// Doctor feedback held in candidate QA only. A paused operator names the
// exact item, its epoch and the recorded in-project Live replacement,
// confirms the scope in words and explains the coverage. The item is
// archived with the replacement recorded. It is never delivered, retried or
// passed, and its history, evidence and failure counts stay. Nothing matches
// automatically and nothing changes in bulk.

// CoveredRework names exactly what the operator verified.
type CoveredRework struct {
	Work        int64  // the parked rework item without a submission
	Epoch       int64  // its current epoch
	Replacement int64  // the live work in this project that covers it
	Revision    string // current main, which carries the replacement
	Scope       string // the operator's confirmation, see CoveredScope
	Note        string // the operator's rationale
}

// CoveredScope is the exact confirmation the operator types, so one
// retirement never reaches another item, epoch or replacement.
func CoveredScope(work, epoch, replacement int64) string {
	return fmt.Sprintf("retire work %d epoch %d as covered by work %d", work, epoch, replacement)
}

// RetireCoveredRework archives one covered parked rework item in one
// transaction under the dispatch lock, or changes nothing. mainTip reads
// trusted main and descends reports Git ancestry; any error from either
// refuses. The project stays paused.
func (s *Store) RetireCoveredRework(ctx context.Context, r CoveredRework, mainTip func(context.Context) (string, error), descends func(context.Context, string, string) (bool, error)) error {
	note := strings.TrimSpace(r.Note)
	scope := CoveredScope(r.Work, r.Epoch, r.Replacement)
	switch {
	case r.Work <= 0 || r.Replacement <= 0 || r.Work == r.Replacement:
		return errors.New("name the parked rework and a different live replacement work; nothing changed")
	case !deployRevision.MatchString(r.Revision):
		return errors.New("a full main revision is required; nothing changed")
	case r.Scope != scope:
		return fmt.Errorf("confirm the scope with exactly %q; nothing changed", scope)
	case note == "" || len(note) > 2000 || strings.ContainsRune(note, 0):
		return errors.New("explain in a short rationale how the replacement covers the request; nothing changed")
	}
	return pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error {
		if err := s.lockDispatch(ctx, tx); err != nil {
			return err
		}
		if err := s.checkPolicy(ctx, tx); err != nil {
			return err
		}
		var paused, busy bool
		if err := tx.QueryRow(ctx, pausedSQL, s.project).Scan(&paused); err != nil {
			return err
		}
		if !paused {
			return errors.New("pause the project first (mw pause) and wait until mw state shows nothing assigned; nothing changed")
		}
		if err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT FROM mw3_work WHERE project=$1 AND
 (principal IS NOT NULL OR expires IS NOT NULL OR (body->>'stage' NOT IN ('live','archived') AND
 (body->'needs' @> jsonb_build_array($2::bigint) OR $2::bigint IN ((body->>'after')::bigint,(body->>'hold_repair')::bigint,(body->>'queue_after')::bigint)))))`, s.project, r.Work).Scan(&busy); err != nil {
			return err
		}
		if busy {
			return fmt.Errorf("an assignment is active or another item depends on work %d: wait until mw state shows nothing assigned; nothing changed", r.Work)
		}
		var w Work
		var principal string
		err := tx.QueryRow(ctx, "SELECT body,coalesce(principal,'') FROM mw3_work WHERE project=$1 AND id=$2 FOR UPDATE", s.project, r.Work).Scan(&w, &principal)
		if errors.Is(err, pgx.ErrNoRows) {
			return fmt.Errorf("%w: work %d is missing; nothing changed", ErrStale, r.Work)
		}
		if err != nil {
			return err
		}
		switch {
		case w.Epoch != r.Epoch:
			return fmt.Errorf("%w: work %d is at epoch %d, not %d; nothing changed", ErrStale, w.ID, w.Epoch, r.Epoch)
		case w.Owner != "" || principal != "":
			return fmt.Errorf("work %d is actively owned by %s; wait until mw state shows nothing assigned; nothing changed", w.ID, w.Owner)
		case w.Stage != "rework" || !w.Parked():
			return fmt.Errorf("work %d is %s, not ordinary rework parked by its limits; nothing changed", w.ID, w.Stage)
		case w.Head != "" || w.Base != "" || w.Candidate != "":
			return fmt.Errorf("work %d has a current submission, base or candidate; use mw supersede for a real submission; nothing changed", w.ID)
		case w.Attention != "" || w.HoldAt != nil || w.Waiting != "":
			return fmt.Errorf("work %d has an attention hold, an investigation or an account wait; resolve it on its own path; nothing changed", w.ID)
		case w.HoldRepair != 0 || w.LeadPlan != nil:
			return fmt.Errorf("work %d has a pending repair or Lead repair plan; let it finish or resolve it on its own path; nothing changed", w.ID)
		case w.Group != "":
			return fmt.Errorf("work %d belongs to the shared group %s; nothing changed", w.ID, w.Group)
		case len(w.Legacy) > 0:
			return fmt.Errorf("work %d carries a legacy record; nothing changed", w.ID)
		case w.After != 0 || w.QueueAfter != 0 || w.QueueBase != "" || w.Recheck || w.FailedRelease != "" || w.PublishOrder != 0 || w.IncludedRevision != "" || w.RehearsalBase != "":
			return fmt.Errorf("work %d belongs to a queue binding, a rollback, a recheck, a rehearsal or a publication; nothing changed", w.ID)
		}
		var commissioned int64
		var submitted bool
		if err = tx.QueryRow(ctx, `SELECT coalesce((SELECT min(id) FROM mw3_events WHERE work_id=$1),0),
 EXISTS(SELECT FROM mw3_events WHERE work_id=$1 AND actor='Builder' AND action IN ('passed','conflict') AND coalesce(result->>'Head','')<>'')`, w.ID).Scan(&commissioned, &submitted); err != nil {
			return err
		}
		switch {
		case commissioned == 0:
			return fmt.Errorf("work %d has no recorded history; nothing changed", w.ID)
		case submitted:
			return fmt.Errorf("work %d recorded a Builder submission it no longer carries, so its state is ambiguous; inspect it with mw state; nothing changed", w.ID)
		}
		var goals []string
		if err = tx.QueryRow(ctx, `SELECT coalesce(array_agg(goal ORDER BY goal),'{}') FROM mw3_goals WHERE project=$1 AND $2::bigint=ANY(ids)`, s.project, w.ID).Scan(&goals); err != nil {
			return err
		}
		for _, goal := range goals {
			if feedbackGoal.MatchString(goal) {
				return fmt.Errorf("work %d is Doctor feedback under %q; use its own path; nothing changed", w.ID, goal)
			}
		}
		var rep Work
		var repPrincipal string
		err = tx.QueryRow(ctx, "SELECT body,coalesce(principal,'') FROM mw3_work WHERE project=$1 AND id=$2 FOR UPDATE", s.project, r.Replacement).Scan(&rep, &repPrincipal)
		if errors.Is(err, pgx.ErrNoRows) {
			return fmt.Errorf("replacement work %d is missing from this project; nothing changed", r.Replacement)
		}
		if err != nil {
			return err
		}
		if rep.Stage != "live" || rep.Candidate == "" || rep.Attention != "" || rep.FailedRelease != "" || rep.Recheck || rep.Owner != "" || repPrincipal != "" {
			return fmt.Errorf("replacement work %d is at %s, not cleanly live; nothing changed", rep.ID, rep.Stage)
		}
		var live int64
		var shared bool
		if err = tx.QueryRow(ctx, `SELECT
 coalesce((SELECT max(id) FROM mw3_events WHERE work_id=$1 AND actor='Validator' AND action='passed' AND stage='live' AND result->>'Candidate'=$2),0),
 EXISTS(SELECT FROM mw3_work WHERE project=$3 AND id<>$1 AND body->>'candidate'=$2 AND body->>'stage' NOT IN ('live','archived'))`, rep.ID, rep.Candidate, s.project).Scan(&live, &shared); err != nil {
			return err
		}
		switch {
		case live == 0 || live < commissioned:
			return fmt.Errorf("replacement work %d has no Live check passed on %s after work %d was commissioned; nothing changed", rep.ID, rep.Candidate, w.ID)
		case shared:
			return fmt.Errorf("the Live revision %s of work %d is shared with unfinished work, so the replacement is ambiguous; nothing changed", rep.Candidate, rep.ID)
		}
		tip, err := mainTip(ctx)
		if err != nil {
			return fmt.Errorf("main is unreadable, so drift is unknown; nothing changed: %w", err)
		}
		if tip != r.Revision {
			return fmt.Errorf("drift: main is %s, not %s; nothing changed", tip, r.Revision)
		}
		ok, err := descends(ctx, rep.Candidate, r.Revision)
		if err != nil {
			return fmt.Errorf("the ancestry of %s and %s is unknown; nothing changed: %w", rep.Candidate, r.Revision, err)
		}
		if !ok {
			return fmt.Errorf("the Live revision %s of replacement work %d is not on main %s; nothing changed", rep.Candidate, rep.ID, r.Revision)
		}
		prior := w.Reason
		w.Epoch++
		w.Stage = "archived"
		detail := fmt.Sprintf("Covered parked rework retired by the operator. It carried no submission. Replacement: work %d, verified live as %s, which is on main %s. Nothing was merged, delivered, retried or passed; its history, evidence and failure counts stay recorded.\nScope confirmed: %s\n%s", rep.ID, rep.Candidate, r.Revision, scope, note)
		w.Reason = detail
		if prior != "" {
			w.Reason += "\nPrevious reason: " + prior
		}
		if err = tx.QueryRow(ctx, "SELECT clock_timestamp()").Scan(&w.Updated); err != nil {
			return err
		}
		return s.save(ctx, tx, w, "Operator", "retired-covered", detail, "", nil)
	})
}
