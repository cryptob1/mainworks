package ledger

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5"
)

// Retiring a held ordinary candidate obsoleted by Live replacement work. An
// ordinary feature held in candidate validation can otherwise stay there
// forever after explicit replacement work ships and verifies live: mw
// supersede refuses holds and validation, and mw qa-retry would rerun the
// obsolete submission. This is a narrow, supported operator decision for
// exactly that case. It never approves, merges or retries the old
// submission and never infers a replacement from a title or a moved base.

// RetireHeldCandidate archives one held ordinary candidate in one
// transaction under the dispatch lock, or changes nothing. Every proof is
// checked here: a paused drained project, an original unowned candidate-only
// QA hold at exactly the given epoch, head and candidate, the current main
// revision, and every named replacement cleanly live with a Live check on
// current main recorded after the hold began. The project stays paused.
func (s *Store) RetireHeldCandidate(ctx context.Context, r RetiredCandidate, mainTip func(context.Context) (string, error), descends func(context.Context, string, string) (bool, error)) error {
	note := strings.TrimSpace(r.Note)
	reps := slices.Compact(slices.Sorted(slices.Values(r.Replacements)))
	switch {
	case r.Held <= 0:
		return errors.New("name the held work item; nothing changed")
	case strings.TrimSpace(r.Head) == "" || strings.TrimSpace(r.Candidate) == "" || !deployRevision.MatchString(r.Revision):
		return errors.New("the held submission, its candidate and a full main revision are required; nothing changed")
	case len(r.Replacements) == 0 || len(reps) != len(r.Replacements) || slices.Contains(r.Replacements, r.Held) || slices.Contains(r.Replacements, 0):
		return errors.New("name at least one distinct replacement work besides the held item; nothing changed")
	case note == "" || len(note) > 2000 || strings.ContainsRune(note, 0):
		return errors.New("explain and confirm the scope of the retirement in a short note; nothing changed")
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
 (body->'needs' @> jsonb_build_array($2::bigint) OR $2::bigint IN ((body->>'after')::bigint,(body->>'hold_repair')::bigint,(body->>'queue_after')::bigint)))))`, s.project, r.Held).Scan(&busy); err != nil {
			return err
		}
		if busy {
			return fmt.Errorf("an assignment is active or another item depends on work %d: wait until mw state shows nothing assigned; nothing changed", r.Held)
		}
		var w Work
		var principal string
		err := tx.QueryRow(ctx, "SELECT body,coalesce(principal,'') FROM mw3_work WHERE project=$1 AND id=$2 FOR UPDATE", s.project, r.Held).Scan(&w, &principal)
		if errors.Is(err, pgx.ErrNoRows) {
			return fmt.Errorf("%w: work %d is missing; nothing changed", ErrStale, r.Held)
		}
		if err != nil {
			return err
		}
		switch {
		case w.Epoch != r.Epoch || w.Head != r.Head || w.Candidate != r.Candidate:
			return fmt.Errorf("%w: work %d is at epoch %d with %s (candidate %s), not epoch %d with %s (candidate %s); nothing changed", ErrStale, w.ID, w.Epoch, w.Head, w.Candidate, r.Epoch, r.Head, r.Candidate)
		case w.Stage != "validation" || w.Attention == "" || w.Owner != "" || principal != "":
			return fmt.Errorf("work %d is not an unowned QA hold in candidate validation; a queued hold rechecks on its own and mw supersede covers queued work; nothing changed", w.ID)
		case w.HoldAt != nil:
			return fmt.Errorf("the hold of work %d is being investigated; let that finish first; nothing changed", w.ID)
		case w.HoldRepair != 0:
			return fmt.Errorf("work %d has a pending repair #%d for its hold; let it finish or resolve it on its own path; nothing changed", w.ID, w.HoldRepair)
		case w.Group != "" || w.After != 0 || w.QueueAfter != 0 || w.StalePredecessor != "" || w.Waiting != "" || len(w.Legacy) > 0 || w.Recheck || w.FailedRelease != "" || w.PublishOrder != 0 || w.RehearsalBase != "":
			return fmt.Errorf("work %d belongs to a group, a rollback, a recheck, an active queue binding or a publication; nothing changed", w.ID)
		}
		var goals []string
		if err = tx.QueryRow(ctx, `SELECT coalesce(array_agg(goal ORDER BY goal),'{}') FROM mw3_goals WHERE project=$1 AND $2::bigint=ANY(ids)`, s.project, w.ID).Scan(&goals); err != nil {
			return err
		}
		for _, goal := range goals {
			if feedbackGoal.MatchString(goal) {
				return fmt.Errorf("work %d is Doctor feedback, not an ordinary candidate; retire it with mw retire-feedback; nothing changed", w.ID)
			}
		}
		// The hold began when the Validator recorded the unresolved QA
		// attention at this item's current epoch; that transition keeps the
		// historical lane number but is the one true hold marker. Compare
		// against that event, not the item's creation: a replacement that
		// verified live before the hold began proves nothing about it.
		var held int64
		if err = tx.QueryRow(ctx, `SELECT coalesce(max(id),0) FROM mw3_events WHERE work_id=$1 AND action='attention' AND stage='validation' AND epoch=$2`, w.ID, w.Epoch).Scan(&held); err != nil {
			return err
		}
		if held == 0 {
			return fmt.Errorf("work %d has no recorded QA hold at epoch %d; nothing changed", w.ID, w.Epoch)
		}
		replaced := make([]Work, 0, len(r.Replacements))
		for _, id := range r.Replacements {
			var rep Work
			var repPrincipal string
			err := tx.QueryRow(ctx, "SELECT body,coalesce(principal,'') FROM mw3_work WHERE project=$1 AND id=$2 FOR UPDATE", s.project, id).Scan(&rep, &repPrincipal)
			if errors.Is(err, pgx.ErrNoRows) {
				return fmt.Errorf("replacement work %d is missing; nothing changed", id)
			}
			if err != nil {
				return err
			}
			if rep.Stage != "live" || rep.Candidate == "" || rep.Attention != "" || rep.FailedRelease != "" || rep.Owner != "" || repPrincipal != "" {
				return fmt.Errorf("replacement work %d is at %s, not cleanly live; it does not yet cover work %d; nothing changed", rep.ID, rep.Stage, w.ID)
			}
			var failed, reviewed, live int64
			if err = tx.QueryRow(ctx, `SELECT
 coalesce((SELECT max(id) FROM mw3_events WHERE work_id=$1 AND action IN ('failed','conflict')),0),
 coalesce((SELECT max(id) FROM mw3_events WHERE work_id=$1 AND actor='Code Reviewer' AND (action='passed' OR (action='early-approved' AND result->>'Candidate'=$2))),0),
 coalesce((SELECT max(id) FROM mw3_events WHERE work_id=$1 AND actor='Validator' AND action='passed' AND stage='live' AND result->>'Candidate'=$2),0)`, rep.ID, rep.Candidate).Scan(&failed, &reviewed, &live); err != nil {
				return err
			}
			switch {
			case reviewed == 0 || reviewed < failed:
				return fmt.Errorf("replacement work %d has no passed code review after its latest failure; nothing changed", rep.ID)
			case live == 0 || live < failed || live < reviewed || live < held:
				return fmt.Errorf("replacement work %d has no Live check passed on %s after its latest failure, its review and the hold of work %d; nothing changed", rep.ID, rep.Candidate, w.ID)
			}
			replaced = append(replaced, rep)
		}
		tip, err := mainTip(ctx)
		if err != nil {
			return fmt.Errorf("main is unreadable, so drift is unknown; nothing changed: %w", err)
		}
		if tip != r.Revision {
			return fmt.Errorf("drift: main is %s, not %s; nothing changed", tip, r.Revision)
		}
		for _, rep := range replaced {
			ok, err := descends(ctx, rep.Candidate, r.Revision)
			if err != nil {
				return fmt.Errorf("the ancestry of %s and %s is unknown; nothing changed: %w", rep.Candidate, r.Revision, err)
			}
			if !ok {
				return fmt.Errorf("the Live revision %s of replacement work %d is not on main %s; nothing changed", rep.Candidate, rep.ID, r.Revision)
			}
		}
		names := make([]string, len(replaced))
		for i, rep := range replaced {
			names[i] = fmt.Sprintf("work %d as %s", rep.ID, rep.Candidate)
		}
		prior := w.Reason
		w.Epoch++
		w.Stage = "archived"
		detail := fmt.Sprintf("Held candidate retired as superseded by the operator. Verified Live replacement work covers it on main %s: %s. Submission %s (candidate %s) was never merged, approved, credited or retried; its QA hold stays recorded as history.\n%s", r.Revision, strings.Join(names, ", "), w.Head, w.Candidate, note)
		w.Reason = detail
		if prior != "" {
			w.Reason += "\nPrevious reason: " + prior
		}
		if err = tx.QueryRow(ctx, "SELECT clock_timestamp()").Scan(&w.Updated); err != nil {
			return err
		}
		return s.save(ctx, tx, w, "Operator", "retired-superseded", detail, "", nil)
	})
}

// Retiring obsolete Doctor feedback. The Factory Doctor commissions one
// Builder feedback brief per failing source work under the ledger goal
// "Doctor feedback for work N failure X". When the source work later fixes
// the failure on its own, passes code review and verifies live, a feedback
// item still held in candidate validation is obsolete: nothing resolves its
// hold any more. A paused operator archives that submission only. The hold,
// the candidate and every event stay as historical evidence. Nothing is
// merged, approved, credited or cleared, and no source is ever inferred from
// a title.

// RetiredCandidate names exactly what the operator verified: one ordinary
// feature held in candidate validation, its exact identity and one or more
// verified Live replacement works that cover it on current main.
type RetiredCandidate struct {
	Held         int64   // the held ordinary work item
	Epoch        int64   // its current epoch
	Head         string  // its held submission
	Candidate    string  // its held candidate
	Replacements []int64 // one or more verified Live replacements, named explicitly
	Revision     string  // current main, which carries every replacement's Live revision
	Note         string  // the operator's explanation and scope verification
}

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
 coalesce((SELECT max(id) FROM mw3_events WHERE work_id=$1 AND actor='Code Reviewer' AND (action='passed' OR (action='early-approved' AND result->>'Candidate'=$3))),0),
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

// Retiring an accidental help request. Older engines planned mw goal -h as
// an exact goal, so the Lead turned a help flag into work that only asks
// for a clarification nobody requested. A paused operator archives that one
// item. The goal record, every event and the earlier reason stay as
// history. Nothing is deleted, merged, approved or credited, nothing closes
// automatically and no goal is ever inferred from a title or criteria.

// AccidentalHelp names exactly what the operator verified.
type AccidentalHelp struct {
	Work  int64  // the work item planned from the flag
	Epoch int64  // its current epoch
	Flag  string // the exact recorded goal, -h or --help
	Note  string // the operator's explanation
}

// HelpFlag reports whether s is exactly a standalone help flag.
func HelpFlag(s string) bool { return s == "-h" || s == "--help" }

// RetireAccidentalHelp archives one work item planned from an exact help
// flag in one transaction under the dispatch lock, or changes nothing. The
// project stays paused.
func (s *Store) RetireAccidentalHelp(ctx context.Context, r AccidentalHelp) error {
	note := strings.TrimSpace(r.Note)
	switch {
	case r.Work <= 0 || r.Epoch < 0:
		return errors.New("name the work item and its current epoch; nothing changed")
	case !HelpFlag(r.Flag):
		return errors.New("name the exact recorded goal, -h or --help; nothing changed")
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
		if err := tx.QueryRow(ctx, retireBusySQL, s.project, r.Work).Scan(&busy); err != nil {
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
		var submitted bool
		if err = tx.QueryRow(ctx, `SELECT EXISTS(SELECT FROM mw3_events WHERE work_id=$1 AND actor='Builder' AND action IN ('passed','conflict'))`, w.ID).Scan(&submitted); err != nil {
			return err
		}
		switch {
		case w.Epoch != r.Epoch:
			return fmt.Errorf("%w: work %d is at epoch %d, not epoch %d; nothing changed", ErrStale, w.ID, w.Epoch, r.Epoch)
		case w.Owner != "" || principal != "":
			return fmt.Errorf("work %d has an owner; only unowned work can be retired; nothing changed", w.ID)
		case (w.Stage != "rework" && w.Stage != "ready") || !w.Parked():
			return fmt.Errorf("work %d is at %s and not auto-parked before a submission; nothing changed", w.ID, w.Stage)
		case w.Head != "" || w.Candidate != "" || submitted:
			return fmt.Errorf("work %d has a recorded submission; real work resolves on its own path; nothing changed", w.ID)
		case w.Attention != "" || w.HoldAt != nil || w.Waiting != "":
			return fmt.Errorf("work %d carries a hold or a wait; resolve it first; nothing changed", w.ID)
		case w.HoldRepair != 0 || w.LeadPlan != nil:
			return fmt.Errorf("work %d has a pending repair; let it finish or resolve it on its own path; nothing changed", w.ID)
		case w.Group != "" || w.After != 0 || w.QueueAfter != 0 || len(w.Legacy) > 0 || w.Recheck || w.FailedRelease != "" || w.PublishOrder != 0 || w.RehearsalBase != "":
			return fmt.Errorf("work %d belongs to a group, a rollback, a recheck or a publication; nothing changed", w.ID)
		case w.Goal != "" && w.Goal != r.Flag:
			return fmt.Errorf("work %d records the goal %q, not %q; nothing changed", w.ID, w.Goal, r.Flag)
		}
		var goals []string
		if err = tx.QueryRow(ctx, `SELECT coalesce(array_agg(goal ORDER BY goal),'{}') FROM mw3_goals WHERE project=$1 AND $2::bigint=ANY(ids)`, s.project, w.ID).Scan(&goals); err != nil {
			return err
		}
		if len(goals) != 1 || goals[0] != r.Flag {
			return fmt.Errorf("work %d is not recorded under exactly one goal %q; a title or criteria is never evidence; nothing changed", w.ID, r.Flag)
		}
		var ids []int64
		if err = tx.QueryRow(ctx, "SELECT coalesce(ids,'{}') FROM mw3_goals WHERE project=$1 AND goal=$2", s.project, r.Flag).Scan(&ids); err != nil {
			return err
		}
		if len(ids) != 1 || ids[0] != w.ID {
			return fmt.Errorf("the goal %q lists other work, not only work %d; nothing changed", r.Flag, w.ID)
		}
		prior := w.Reason
		w.Epoch++
		w.Stage = "archived"
		detail := fmt.Sprintf("Accidental help request retired by the operator. The exact goal %q is a command-line help flag, not an owner request, so no clarification is owed. Nothing was submitted, merged, approved or credited; the goal record and history stay.\n%s", r.Flag, note)
		w.Reason = detail
		if prior != "" {
			w.Reason += "\nPrevious reason: " + prior
		}
		if err = tx.QueryRow(ctx, "SELECT clock_timestamp()").Scan(&w.Updated); err != nil {
			return err
		}
		return s.save(ctx, tx, w, "Operator", "retired-accidental-help", detail, "", nil)
	})
}

// retireBusySQL reports an active assignment anywhere in the project or an
// unfinished item that depends on, queues behind or repairs the given work.
const retireBusySQL = `SELECT EXISTS(SELECT FROM mw3_work WHERE project=$1 AND
 (principal IS NOT NULL OR expires IS NOT NULL OR (body->>'stage' NOT IN ('live','archived') AND
 (body->'needs' @> jsonb_build_array($2::bigint) OR $2::bigint IN ((body->>'after')::bigint,(body->>'hold_repair')::bigint,(body->>'queue_after')::bigint)))))`
