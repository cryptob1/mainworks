package ledger

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

// Items that may share one Test Runner candidate. Solo work, isolated
// items, audited or resumed intake, source-check work and live repairs
// always run individually.
const batchable = ` AND body->>'stage'='queued'
 AND NOT coalesce((body->>'solo')::boolean,false)
 AND NOT coalesce((body->>'isolated')::boolean,false)
 AND coalesce(body->>'rehearsal_base','')='' AND coalesce(body->>'resumed_from','')=''
 AND coalesce((body->>'repairs')::int,0)=0
 AND coalesce(jsonb_array_length(body->'source_checks'),0)=0
 AND coalesce((body->>'failures')::int,0)<3 AND coalesce((body->>'retries')::int,0)<3
 AND coalesce((body->>'recoveries')::int,0)<3
 AND coalesce((body->>'retry_at')::timestamptz,'-infinity')<=clock_timestamp()`

// CreateBrief adds one outcome, including the solo choice.
func (s *Store) CreateBrief(ctx context.Context, b Brief) (Work, error) {
	var w Work
	err := pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error {
		var err error
		w, err = s.insert(ctx, tx, b, "", nil)
		return err
	})
	return w, err
}

// JoinBatch adds queued items that are ready now, in priority order, to a
// claimed Test Runner assignment. It never waits to fill the group.
// Membership and leases commit together. No members means the lead runs alone.
func (s *Store) JoinBatch(ctx context.Context, lead Assignment, ttl time.Duration, limit int) ([]Assignment, error) {
	if limit < 2 || ttl <= 0 || lead.principal == "" || lead.Stage != "verifying" || lead.Group != "" ||
		lead.Solo || lead.Isolated || lead.RehearsalBase != "" || lead.ResumedFrom != "" ||
		lead.Repairs > 0 || len(lead.SourceChecks) > 0 {
		return nil, nil
	}
	var members []Assignment
	err := pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error {
		members = nil
		if err := s.lockDispatch(ctx, tx); err != nil {
			return err
		}
		if err := s.checkPolicy(ctx, tx); err != nil {
			return err
		}
		var leader Work
		var principal string
		err := tx.QueryRow(ctx, `SELECT body,coalesce(principal,'') FROM mw3_work WHERE id=$1 AND project=$2 AND expires>clock_timestamp() FOR UPDATE`, lead.ID, s.project).Scan(&leader, &principal)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrStale
		} else if err != nil {
			return err
		}
		if principal != lead.principal || leader.Epoch != lead.Epoch || leader.Stage != "verifying" {
			return ErrStale
		}
		if leader.Group != "" {
			return nil
		}
		// Each member's reviewer must be independent of every Builder in the
		// combination. Only items with the same Builder history share one.
		builders, err := json.Marshal(append([]string{}, leader.Builders...))
		if err != nil {
			return err
		}
		rows, err := tx.Query(ctx, `SELECT body`+eligible+batchable+` AND id<>$2 AND coalesce(body->'builders','[]'::jsonb)=$4::text::jsonb
 ORDER BY (body->>'priority')::int,id LIMIT $3 FOR UPDATE OF w SKIP LOCKED`, s.project, lead.ID, limit-1, string(builders))
		if err != nil {
			return err
		}
		found, err := pgx.CollectRows(rows, pgx.RowTo[Work])
		if err != nil || len(found) == 0 {
			return err
		}
		group := fmt.Sprintf("%d-%s", lead.ID, rand.Text()[:10])
		ids := []string{fmt.Sprint(lead.ID)}
		for _, w := range found {
			a := Assignment{Work: w, principal: rand.Text()}
			a.Group, a.Owner, a.Stage = group, steps["queued"].actor, "verifying"
			a.Epoch++
			if err = tx.QueryRow(ctx, `UPDATE mw3_work SET principal=$2,expires=clock_timestamp()+$3::interval WHERE id=$1 RETURNING clock_timestamp()`, w.ID, a.principal, ttl).Scan(&a.Updated); err != nil {
				return err
			}
			if err = s.save(ctx, tx, a.Work, a.Owner, "assigned", fmt.Sprintf("Assignment %d, shared candidate with work %d", a.Epoch, lead.ID), a.principal, nil); err != nil {
				return err
			}
			members = append(members, a)
			ids = append(ids, fmt.Sprint(w.ID))
		}
		leader.Group = group
		if err = tx.QueryRow(ctx, "SELECT clock_timestamp()").Scan(&leader.Updated); err != nil {
			return err
		}
		return s.save(ctx, tx, leader, "Coordinator", "grouped", "Shared Test Runner candidate for work "+strings.Join(ids, ", "), "", nil)
	})
	if err != nil {
		return nil, err
	}
	return members, nil
}

// Holds reports whether an assignment still owns its row: the same lease
// capability and epoch. It is one plain read with no transaction, so a
// runner can poll it while external work runs. It never changes state.
func (s *Store) Holds(ctx context.Context, a Assignment) (bool, error) {
	if a.principal == "" {
		return false, ErrStale
	}
	var held bool
	err := s.db.QueryRow(ctx, `SELECT coalesce(principal,'')=$3 AND (body->>'epoch')::bigint=$4 FROM mw3_work WHERE id=$1 AND project=$2`, a.ID, s.project, a.principal, a.Epoch).Scan(&held)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return held, nil
}

// groupAt returns the other members at a stage with the same candidate.
// A member held by another assignment is never moved on its behalf.
func (s *Store) groupAt(ctx context.Context, tx pgx.Tx, w Work, stage string) ([]Work, error) {
	rows, err := tx.Query(ctx, `SELECT body FROM mw3_work WHERE project=$1 AND body->>'group'=$2 AND id<>$3
 AND body->>'stage'=$4 AND body->>'candidate'=$5 AND principal IS NULL ORDER BY id FOR UPDATE`, s.project, w.Group, w.ID, stage, w.Candidate)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[Work])
}

// moveGroup updates other members and records their own history.
func (s *Store) moveGroup(ctx context.Context, tx pgx.Tx, w Work, members []Work, change func(*Work), actor, action, detail string, r *Result) error {
	for _, m := range members {
		m.Owner, m.Account, m.Machine, m.Harness, m.Model, m.Waiting, m.RetryAt = "", "", "", "", "", "", nil
		change(&m)
		m.Epoch++
		m.Updated = w.Updated
		if _, err := tx.Exec(ctx, "UPDATE mw3_work SET principal=NULL,expires=NULL WHERE id=$1", m.ID); err != nil {
			return err
		}
		if err := s.save(ctx, tx, m, actor, action, detail, "", r); err != nil {
			return err
		}
	}
	return nil
}

// advanceGroup records one shared publication or deployment for each member.
func (s *Store) advanceGroup(ctx context.Context, tx pgx.Tx, w Work, from, actor string, r Result) error {
	members, err := s.groupAt(ctx, tx, w, from)
	if err != nil {
		return err
	}
	r.Detail = fmt.Sprintf("Shared step with work %d\n%s", w.ID, r.Detail)
	return s.moveGroup(ctx, tx, w, members, func(m *Work) { m.Stage, m.Reason, m.Retries = steps[from].next, "", 0 }, actor, "passed", r.Detail, &r)
}

// dissolve requeues the other unmerged members, ending their leases and
// shared approvals. Isolated members run alone until a new submission.
// Without stages it covers every member that has not merged.
func (s *Store) dissolve(ctx context.Context, tx pgx.Tx, w Work, isolate bool, reason string, stages ...string) (int, error) {
	if w.Group == "" {
		return 0, nil
	}
	if len(stages) == 0 {
		stages = []string{"verifying", "review", "validation", "approved"}
	}
	rows, err := tx.Query(ctx, `SELECT body FROM mw3_work WHERE project=$1 AND body->>'group'=$2 AND id<>$3
 AND body->>'stage'=ANY($4) ORDER BY id FOR UPDATE`, s.project, w.Group, w.ID, stages)
	if err != nil {
		return 0, err
	}
	members, err := pgx.CollectRows(rows, pgx.RowTo[Work])
	if err != nil {
		return 0, err
	}
	action := "requeued"
	if isolate {
		action = "isolated"
	}
	return len(members), s.moveGroup(ctx, tx, w, members, func(m *Work) {
		m.Stage, m.Candidate, m.Group, m.Reason = "queued", "", "", reason
		m.Isolated = m.Isolated || isolate
	}, "Coordinator", action, reason, nil)
}

// rollBackShared takes every other item off a revision the deployment no
// longer runs, whether it passed live or had not checked yet. Each keeps its
// history and evidence, waits for the failed item's repair, then rechecks.
func (s *Store) rollBackShared(ctx context.Context, tx pgx.Tx, w Work) error {
	rows, err := tx.Query(ctx, `SELECT body FROM mw3_work WHERE project=$1 AND id<>$2 AND body->>'candidate'=$3
 AND body->>'stage' IN ('released','live') ORDER BY id FOR UPDATE`, s.project, w.ID, w.Candidate)
	if err != nil {
		return err
	}
	members, err := pgx.CollectRows(rows, pgx.RowTo[Work])
	if err != nil {
		return err
	}
	detail := fmt.Sprintf("Work %d failed its live check on shared revision %s and the deployment was rolled back. Waiting for its repair, then rechecking live.", w.ID, w.Candidate)
	return s.moveGroup(ctx, tx, w, members, func(m *Work) {
		m.Stage, m.Group, m.After, m.Recheck, m.Reason = "released", "", w.ID, true, detail
	}, "Coordinator", "rolled-back", detail, nil)
}

// recheck binds items rolled back with a repaired release to its revision,
// which contains their merged changes. Each then runs its own live check.
func (s *Store) recheck(ctx context.Context, tx pgx.Tx, w Work) error {
	rows, err := tx.Query(ctx, `SELECT body FROM mw3_work WHERE project=$1 AND body->>'stage'='released'
 AND coalesce((body->>'recheck')::boolean,false) AND body->>'after'=$2 ORDER BY id FOR UPDATE`, s.project, fmt.Sprint(w.ID))
	if err != nil {
		return err
	}
	members, err := pgx.CollectRows(rows, pgx.RowTo[Work])
	if err != nil {
		return err
	}
	if len(members) == 0 {
		return nil
	}
	detail := fmt.Sprintf("Work %d repaired the rolled-back release. Recheck live on %s", w.ID, w.Candidate)
	return s.moveGroup(ctx, tx, w, members, func(m *Work) {
		m.Candidate, m.Base, m.Recheck, m.Reason = w.Candidate, w.Base, false, detail
	}, "Coordinator", "recheck", detail, nil)
}
