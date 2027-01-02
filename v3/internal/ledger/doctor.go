package ledger

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

// DoctorFeedbackSource follows the immutable single-outcome plan created by
// Doctor. Both ends must belong to this project. The source may have moved
// to another submission since the plan was committed.
func (s *Store) DoctorFeedbackSource(ctx context.Context, id int64) (int64, error) {
	var source int64
	err := s.db.QueryRow(ctx, `SELECT parent.id
 FROM mw3_work child
 JOIN mw3_goals g ON g.project=child.project AND g.goal=child.body->>'goal'
 AND g.ids=ARRAY[child.id]
 JOIN mw3_work parent ON parent.project=g.project AND parent.id::text=split_part(g.goal,' ',5)
 WHERE child.project=$1 AND child.id=$2 AND parent.id<>child.id
 AND g.goal ~ '^Doctor feedback for work [1-9][0-9]* failure [0-9a-f]{16}$'`, s.project, id).Scan(&source)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, nil
	}
	return source, err
}

// DoctorMarker is the safe cross-host Factory Doctor dedup record: a hash of
// the private incident key, the work item and epoch it binds to, the linked
// repair, the repair state already verified and the time until which the
// incident is waited on. It never carries a reason, summary or verdict text.
// A marker only speaks for the work item it was recorded on: a sibling's
// marker never suppresses another item or another epoch.
type DoctorMarker struct {
	Until   time.Time
	Task    int64
	Repair  int64
	Epoch   int64
	Checked string
	Found   bool
}

// Binds reports whether the marker was recorded for this exact work item
// and epoch. It stays true after Until expires: a stale bound marker still
// tells a competing loop what was already decided, so an unchanged
// escalation never buys a second paid call.
func (m DoctorMarker) Binds(task, epoch int64) bool {
	return m.Found && m.Task == task && m.Epoch == epoch
}

// DoctorSeen records the marker for one incident on its primary work item.
// It is supervision bookkeeping: the work record never changes. The newest
// marker for an incident replaces an older one at the same epoch.
func (s *Store) DoctorSeen(ctx context.Context, work int64, code string, m DoctorMarker) error {
	if code == "" || work == 0 || strings.ContainsAny(code+m.Checked, " \t\n") {
		return errors.New("invalid doctor marker")
	}
	detail := fmt.Sprintf("incident %s epoch %d", code, m.Epoch)
	if m.Repair != 0 {
		detail += fmt.Sprintf(" repair %d", m.Repair)
	}
	if m.Checked != "" {
		detail += " checked " + m.Checked
	}
	detail += fmt.Sprintf(" until %d", m.Until.Unix())
	_, err := s.db.Exec(ctx, `INSERT INTO mw3_events(work_id,at,actor,action,stage,detail,epoch)
 SELECT id,clock_timestamp(),'Factory Doctor','doctor '||$3::text,body->>'stage',$4::text,$5::bigint
 FROM mw3_work WHERE project=$1 AND id=$2
 ON CONFLICT (work_id,epoch,action) DO UPDATE SET at=excluded.at,detail=excluded.detail`, s.project, work, code, detail, m.Epoch)

	return err
}

// DoctorEscalate is the authorized escalation path for incidents the
// other verdict paths cannot serve: it records one visible 'escalated'
// event from the Factory Doctor on the work item at its exact epoch, so
// the Lead and the operator are told and every UI view sees the signal.
// It never mutates the work record, its lease, its stage or any gate, and
// the detail carries only the safe incident code and stage, never private
// evidence. A changed epoch refuses; an existing escalation is kept.
func (s *Store) DoctorEscalate(ctx context.Context, seen Work, code string) error {
	if code == "" || strings.ContainsAny(code, " \t\n") {
		return errors.New("invalid doctor incident code")
	}
	return pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error {
		var w Work
		err := tx.QueryRow(ctx, "SELECT body FROM mw3_work WHERE project=$1 AND id=$2 FOR UPDATE", s.project, seen.ID).Scan(&w)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrBusy
		}
		if err != nil {
			return err
		}
		if w.Epoch != seen.Epoch {
			return ErrStale
		}
		detail := fmt.Sprintf("Factory Doctor incident %s asks for operator review at %s.", code, w.Stage)
		_, err = tx.Exec(ctx, `INSERT INTO mw3_events(work_id,at,actor,action,stage,detail,epoch)
 SELECT $1,clock_timestamp(),'Factory Doctor','escalated',$2,$3,$4 ON CONFLICT (work_id,epoch,action) DO NOTHING`, seen.ID, w.Stage, detail, w.Epoch)
		return err
	})
}

// DoctorLast returns the newest marker recorded for an incident code,
// with the work item it was recorded on.
func (s *Store) DoctorLast(ctx context.Context, code string) (DoctorMarker, error) {
	var m DoctorMarker
	var detail string
	var task int64
	err := s.db.QueryRow(ctx, `SELECT e.work_id,e.detail FROM mw3_events e JOIN mw3_work w ON w.id=e.work_id
 WHERE w.project=$1 AND e.action='doctor '||$2::text ORDER BY e.at DESC,e.id DESC LIMIT 1`, s.project, code).Scan(&task, &detail)
	if errors.Is(err, pgx.ErrNoRows) {
		return m, nil
	}
	if err != nil {
		return m, err
	}
	f := strings.Fields(detail)
	for i := 0; i+1 < len(f); i += 2 {
		var n int64
		switch f[i] {
		case "epoch":
			n, err = strconv.ParseInt(f[i+1], 10, 64)
			m.Epoch = n
		case "repair":
			n, err = strconv.ParseInt(f[i+1], 10, 64)
			m.Repair = n
		case "checked":
			m.Checked = f[i+1]
		case "until":
			n, err = strconv.ParseInt(f[i+1], 10, 64)
			m.Until = time.Unix(n, 0)
		}
		if err != nil {
			return DoctorMarker{}, err
		}
	}
	m.Task = task
	m.Found = !m.Until.IsZero()
	return m, nil
}

// DoctorResumes counts the verified resumes recorded for an incident code
// across every work item and epoch. A resume consumes its remediation, so
// this bounds park, resume and fail loops on any host.
func (s *Store) DoctorResumes(ctx context.Context, code string) (int, error) {
	var n int
	err := s.db.QueryRow(ctx, `SELECT count(*) FROM mw3_events e JOIN mw3_work w ON w.id=e.work_id
 WHERE w.project=$1 AND e.action='doctor '||$2::text AND e.detail LIKE '% checked used-%'`, s.project, code).Scan(&n)
	return n, err
}

// DoctorCandidateFailure returns the latest recorded Test Runner failure of
// one work item at its current or immediately preceding epoch: the recorded
// output detail and the base and candidate revisions that failed. It reads
// recorded results only and never runs anything.
func (s *Store) DoctorCandidateFailure(ctx context.Context, id, epoch int64) (detail, base, candidate string, at time.Time, ok bool, err error) {
	err = s.db.QueryRow(ctx, `SELECT coalesce(e.detail,''),coalesce(e.result->>'Base',''),coalesce(e.result->>'Candidate',''),e.at
 FROM mw3_events e
 WHERE e.work_id=$1 AND e.actor='Test Runner' AND e.action='failed' AND coalesce(e.result->>'Candidate','')<>''
   AND e.epoch IN ($2::bigint,$2::bigint-1)
 ORDER BY e.id DESC LIMIT 1`, id, epoch).Scan(&detail, &base, &candidate, &at)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", "", "", time.Time{}, false, nil
	}
	if err != nil {
		return "", "", "", time.Time{}, false, err
	}
	return detail, base, candidate, at, true, nil
}

// DoctorBaseResult reports the recorded Test Runner outcomes on one exact
// revision: when that revision last passed a full Test Runner run as its own
// candidate (a pass explicitly recorded as a full run with no test
// selection; a selection-scoped pass proves nothing about a check it never
// ran), and the recorded output of every Test Runner failure recorded on
// it, so the caller can tie a base failure to the exact failing check. Both
// facts come from recorded results only; nothing runs here.
func (s *Store) DoctorBaseResult(ctx context.Context, revision string) (passedAt time.Time, passed bool, failedDetails []string, err error) {
	if revision == "" {
		return time.Time{}, false, nil, nil
	}
	var unix int64
	err = s.db.QueryRow(ctx, `SELECT
 coalesce((SELECT extract(epoch FROM e.at)::bigint FROM mw3_events e JOIN mw3_work w ON w.id=e.work_id
   WHERE w.project=$1 AND e.actor='Test Runner' AND e.action='passed' AND e.result->>'Candidate'=$2
     AND e.result->>'full_run'='true'
   ORDER BY e.at DESC, e.id DESC LIMIT 1), 0)`,
		s.project, revision).Scan(&unix)
	if err != nil {
		return time.Time{}, false, nil, err
	}
	if unix != 0 {
		passedAt, passed = time.Unix(unix, 0), true
	}
	rows, err := s.db.Query(ctx, `SELECT coalesce(e.detail,'') FROM mw3_events e JOIN mw3_work w ON w.id=e.work_id
   WHERE w.project=$1 AND e.actor='Test Runner' AND e.action='failed' AND e.result->>'Candidate'=$2
   ORDER BY e.id`, s.project, revision)
	if err != nil {
		return passedAt, passed, nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var d string
		if err = rows.Scan(&d); err != nil {
			return passedAt, passed, nil, err
		}
		failedDetails = append(failedDetails, d)
	}
	return passedAt, passed, failedDetails, rows.Err()
}

// DoctorRework returns a failed item in Builder rework to its own Builder
// as a normal rework: one note lands beside the recorded failure through
// the private reason the next rework assignment reads, and one 'rework'
// event is recorded at the exact epoch. The stage, the epoch, every gate
// and every held or parked state stay untouched, so the item goes back
// through the ordinary rework path its own Builder already serves. One
// note is recorded per epoch: a repeat keeps the first and buys nothing.
// A moved, held or non-rework item refuses.
func (s *Store) DoctorRework(ctx context.Context, seen Work, note string) error {
	if strings.TrimSpace(note) == "" {
		return errors.New("empty doctor rework note")
	}
	return pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error {
		var w Work
		err := tx.QueryRow(ctx, "SELECT body FROM mw3_work WHERE project=$1 AND id=$2 FOR UPDATE", s.project, seen.ID).Scan(&w)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrBusy
		}
		if err != nil {
			return err
		}
		if w.Epoch != seen.Epoch {
			return ErrStale
		}
		if w.Stage != "rework" || w.Held() {
			return errors.New("work is not in Builder rework")
		}
		var n int
		if err = tx.QueryRow(ctx, `SELECT count(*) FROM mw3_events
   WHERE work_id=$1 AND epoch=$2 AND actor='Factory Doctor' AND action='rework'`, w.ID, w.Epoch).Scan(&n); err != nil {
			return err
		}
		if n > 0 {
			return nil
		}
		w.Reason = strings.TrimSpace(w.Reason + "\n" + note)
		if _, err = tx.Exec(ctx, "UPDATE mw3_work SET body=$1 WHERE id=$2", w, w.ID); err != nil {
			return err
		}
		if _, err = tx.Exec(ctx, `INSERT INTO mw3_events(work_id,at,actor,action,stage,detail,epoch)
 SELECT $1,clock_timestamp(),'Factory Doctor','rework',$2,$3,$4`, w.ID, w.Stage, note, w.Epoch); err != nil {
			return err
		}
		return s.changed(ctx, tx)
	})
}
