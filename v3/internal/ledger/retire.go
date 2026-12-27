package ledger

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5"
)

// Retiring obsolete Doctor feedback. The Factory Doctor commissions one
// Builder feedback brief per failing source work under the ledger goal
// "Doctor feedback for work N failure X". When the source work later fixes
// the failure on its own, passes code review and verifies live, a feedback
// item still held in candidate validation is obsolete: nothing resolves its
// hold any more. A paused operator archives that submission only. The hold,
// the candidate and every event stay as historical evidence. Nothing is
// merged, approved, credited or cleared, and no source is ever inferred from
// a title.

// ObsoleteFeedback names exactly what the operator verified.
type ObsoleteFeedback struct {
	Feedback int64  // the held Doctor feedback work item
	Epoch    int64  // its current epoch
	Head     string // its held submission
	Source   int64  // the source work the feedback was commissioned for
	Revision string // current main, which carries the source's Live revision
	Note     string // the operator's explanation
}

// feedbackGoal matches the durable ledger goal of a Doctor feedback brief,
// see doctorFeedbackGoal in the runner. Titles and criteria never count.
var feedbackGoal = regexp.MustCompile(`^Doctor feedback for work ([0-9]+) failure [0-9a-f]{16}$`)

// RetireObsoleteFeedback archives one obsolete Doctor feedback item in one
// transaction under the dispatch lock, or changes nothing. mainTip reads
// trusted main and descends reports Git ancestry; any error from either
// refuses. The project stays paused.
func (s *Store) RetireObsoleteFeedback(ctx context.Context, r ObsoleteFeedback, mainTip func(context.Context) (string, error), descends func(context.Context, string, string) (bool, error)) error {
	note := strings.TrimSpace(r.Note)
	switch {
	case r.Feedback <= 0 || r.Source <= 0 || r.Feedback == r.Source:
		return errors.New("name the held feedback item and a different source work; nothing changed")
	case strings.TrimSpace(r.Head) == "" || !deployRevision.MatchString(r.Revision):
		return errors.New("the held submission and a full main revision are required; nothing changed")
	case note == "" || len(note) > 2000 || strings.ContainsRune(note, 0):
		return errors.New("explain the retirement in a short note; nothing changed")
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
 (body->'needs' @> jsonb_build_array($2::bigint) OR $2::bigint IN ((body->>'after')::bigint,(body->>'hold_repair')::bigint,(body->>'queue_after')::bigint)))))`, s.project, r.Feedback).Scan(&busy); err != nil {
			return err
		}
		if busy {
			return fmt.Errorf("an assignment is active or another item depends on work %d: wait until mw state shows nothing assigned; nothing changed", r.Feedback)
		}
		var w Work
		var principal string
		err := tx.QueryRow(ctx, "SELECT body,coalesce(principal,'') FROM mw3_work WHERE project=$1 AND id=$2 FOR UPDATE", s.project, r.Feedback).Scan(&w, &principal)
		if errors.Is(err, pgx.ErrNoRows) {
			return fmt.Errorf("%w: work %d is missing; nothing changed", ErrStale, r.Feedback)
		}
		if err != nil {
			return err
		}
		switch {
		case w.Epoch != r.Epoch || w.Head != r.Head:
			return fmt.Errorf("%w: work %d is at epoch %d with %s, not epoch %d with %s; nothing changed", ErrStale, w.ID, w.Epoch, w.Head, r.Epoch, r.Head)
		case w.Stage != "validation" || w.Attention == "" || w.Owner != "" || principal != "":
			return fmt.Errorf("work %d is not an unowned QA hold in candidate validation; nothing changed", w.ID)
		case w.HoldAt != nil:
			return fmt.Errorf("the hold of work %d is being investigated; let that finish first; nothing changed", w.ID)
		case w.HoldRepair != 0:
			return fmt.Errorf("work %d has a pending repair #%d for its hold; let it finish or resolve it on its own path; nothing changed", w.ID, w.HoldRepair)
		case w.Group != "" || w.After != 0 || len(w.Legacy) > 0 || w.Recheck || w.FailedRelease != "" || w.PublishOrder != 0 || w.RehearsalBase != "":
			return fmt.Errorf("work %d belongs to a group, a rollback, a recheck or a publication; nothing changed", w.ID)
		}
		var goals []string
		if err = tx.QueryRow(ctx, `SELECT coalesce(array_agg(goal ORDER BY goal),'{}') FROM mw3_goals WHERE project=$1 AND $2::bigint=ANY(ids)`, s.project, w.ID).Scan(&goals); err != nil {
			return err
		}
		var match []string
		if len(goals) == 1 {
			match = feedbackGoal.FindStringSubmatch(goals[0])
		}
		if match == nil {
			return fmt.Errorf("work %d has no durable Doctor feedback link; an ordinary QA hold resolves through mw qa-retry and a title is never evidence; nothing changed", w.ID)
		}
		if linked, err := strconv.ParseInt(match[1], 10, 64); err != nil || linked != r.Source {
			return fmt.Errorf("the Doctor feedback link of work %d names source work %s, not %d; nothing changed", w.ID, match[1], r.Source)
		}
		var ids []int64
		if err = tx.QueryRow(ctx, "SELECT coalesce(ids,'{}') FROM mw3_goals WHERE project=$1 AND goal=$2", s.project, goals[0]).Scan(&ids); err != nil {
			return err
		}
		if len(ids) != 1 || ids[0] != w.ID {
			return fmt.Errorf("the Doctor feedback link of work %d does not name it as its one brief; nothing changed", w.ID)
		}
		var src Work
		var srcPrincipal string
		err = tx.QueryRow(ctx, "SELECT body,coalesce(principal,'') FROM mw3_work WHERE project=$1 AND id=$2 FOR UPDATE", s.project, r.Source).Scan(&src, &srcPrincipal)
		if errors.Is(err, pgx.ErrNoRows) {
			return fmt.Errorf("source work %d is missing; nothing changed", r.Source)
		}
		if err != nil {
			return err
		}
		if src.Stage != "live" || src.Candidate == "" || src.Attention != "" || src.FailedRelease != "" || src.Owner != "" || srcPrincipal != "" {
			return fmt.Errorf("source work %d is at %s, not cleanly live; it may still be failing; nothing changed", src.ID, src.Stage)
		}
		var failed, commissioned, reviewed, live int64
		if err = tx.QueryRow(ctx, `SELECT
 coalesce((SELECT max(id) FROM mw3_events WHERE work_id=$1 AND action IN ('failed','conflict')),0),
 coalesce((SELECT min(id) FROM mw3_events WHERE work_id=$2),0),
 coalesce((SELECT max(id) FROM mw3_events WHERE work_id=$1 AND actor='Code Reviewer' AND action='passed'),0),
 coalesce((SELECT max(id) FROM mw3_events WHERE work_id=$1 AND actor='Validator' AND action='passed' AND stage='live' AND result->>'Candidate'=$3),0)`, src.ID, w.ID, src.Candidate).Scan(&failed, &commissioned, &reviewed, &live); err != nil {
			return err
		}
		switch {
		case commissioned == 0:
			return fmt.Errorf("work %d has no recorded history; nothing changed", w.ID)
		case reviewed == 0 || reviewed < failed:
			return fmt.Errorf("source work %d has no passed code review after its latest failure; nothing changed", src.ID)
		case live == 0 || live < failed || live < reviewed || live < commissioned:
			return fmt.Errorf("source work %d has no Live check passed on %s after its latest failure, its review and the commission of work %d; nothing changed", src.ID, src.Candidate, w.ID)
		}
		tip, err := mainTip(ctx)
		if err != nil {
			return fmt.Errorf("main is unreadable, so drift is unknown; nothing changed: %w", err)
		}
		if tip != r.Revision {
			return fmt.Errorf("drift: main is %s, not %s; nothing changed", tip, r.Revision)
		}
		ok, err := descends(ctx, src.Candidate, r.Revision)
		if err != nil {
			return fmt.Errorf("the ancestry of %s and %s is unknown; nothing changed: %w", src.Candidate, r.Revision, err)
		}
		if !ok {
			return fmt.Errorf("the Live revision %s of source work %d is not on main %s; nothing changed", src.Candidate, src.ID, r.Revision)
		}
		prior := w.Reason
		w.Epoch++
		w.Stage = "archived"
		detail := fmt.Sprintf("Obsolete Doctor feedback retired by the operator. Source work %d independently fixed the failure, passed code review and verified live as %s, which is on main %s. Submission %s (candidate %s) was never merged, approved or credited; its QA hold stays recorded as history.\n%s", src.ID, src.Candidate, r.Revision, w.Head, w.Candidate, note)
		w.Reason = detail
		if prior != "" {
			w.Reason += "\nPrevious reason: " + prior
		}
		if err = tx.QueryRow(ctx, "SELECT clock_timestamp()").Scan(&w.Updated); err != nil {
			return err
		}
		return s.save(ctx, tx, w, "Operator", "retired-obsolete", detail, "", nil)
	})
}
