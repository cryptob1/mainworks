package ledger

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
)

// ProductionState is the production record of one target, loaded and saved
// in one transaction under a per-target lock. Staging work is only read to
// tell whether Revision passed staging Live. It is never changed here, and a
// staging verdict is never production history.
type ProductionState struct {
	Target      string
	Revision    string
	StagingLive bool
	Approvals   []PromotionApproval
	Promotions  []Promotion
	Events      []PromotionEvent
}

// PromotionApproval is one authenticated owner decision. DecidedBy and
// RelayedBy stay separate. The database also records the session user.
// Used marks a decision a production record consumed. It never reopens.
type PromotionApproval struct {
	ID        int64     `json:"id"`
	Kind      string    `json:"kind"`
	Revision  string    `json:"revision"`
	DecidedBy string    `json:"decided_by"`
	RelayedBy string    `json:"relayed_by"`
	Words     string    `json:"words"`
	Nonce     string    `json:"nonce"`
	DecidedAt time.Time `json:"decided_at"`
	Used      bool      `json:"used"`
	At        time.Time `json:"recorded_at"`
}

// Promotion is one production record of one exact revision. Retries keep
// the row and the revision. Confirmed means the deploy adapter returned an
// exact receipt for this revision.
type Promotion struct {
	ID        int64     `json:"id"`
	Kind      string    `json:"kind"`
	Revision  string    `json:"revision"`
	Prior     string    `json:"prior,omitempty"`
	State     string    `json:"state"`
	Approval  int64     `json:"approval"`
	Attempts  int       `json:"attempts"`
	Confirmed bool      `json:"deploy_confirmed"`
	Updated   time.Time `json:"updated_at"`
}

// PromotionEvent is one audit entry for a production target.
type PromotionEvent struct {
	ID       int64     `json:"id"`
	Revision string    `json:"revision"`
	Actor    string    `json:"actor"`
	Action   string    `json:"action"`
	Detail   string    `json:"detail"`
	At       time.Time `json:"at"`
}

// Production runs fn on the production record of target, then saves new
// approvals, consumed approvals, new or changed promotions and new events
// atomically. An error from fn changes nothing.
func (s *Store) Production(ctx context.Context, target, revision string, fn func(*ProductionState) error) error {
	if target == "" {
		return errors.New("a production target is required")
	}
	return pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, "SELECT pg_advisory_xact_lock(hashtext('mw3-production'),hashtext($1::text||'/'||$2::text))", s.project, target); err != nil {
			return err
		}
		st := ProductionState{Target: target, Revision: revision}
		if revision != "" {
			if err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT FROM mw3_work WHERE project=$1 AND body->>'stage'='live' AND body->>'candidate'=$2)`, s.project, revision).Scan(&st.StagingLive); err != nil {
				return err
			}
		}
		rows, err := tx.Query(ctx, `SELECT id,kind,revision,decided_by,relayed_by,words,nonce,decided_at,used,at FROM mw3_promotion_approvals WHERE project=$1 AND target=$2 ORDER BY id`, s.project, target)
		if err != nil {
			return err
		}
		if st.Approvals, err = pgx.CollectRows(rows, func(row pgx.CollectableRow) (PromotionApproval, error) {
			var a PromotionApproval
			err := row.Scan(&a.ID, &a.Kind, &a.Revision, &a.DecidedBy, &a.RelayedBy, &a.Words, &a.Nonce, &a.DecidedAt, &a.Used, &a.At)
			return a, err
		}); err != nil {
			return err
		}
		rows, err = tx.Query(ctx, `SELECT id,kind,revision,prior,state,approval_id,attempts,confirmed,updated FROM mw3_promotions WHERE project=$1 AND target=$2 ORDER BY id`, s.project, target)
		if err != nil {
			return err
		}
		if st.Promotions, err = pgx.CollectRows(rows, func(row pgx.CollectableRow) (Promotion, error) {
			var p Promotion
			err := row.Scan(&p.ID, &p.Kind, &p.Revision, &p.Prior, &p.State, &p.Approval, &p.Attempts, &p.Confirmed, &p.Updated)
			return p, err
		}); err != nil {
			return err
		}
		rows, err = tx.Query(ctx, `SELECT id,revision,actor,action,detail,at FROM (SELECT * FROM mw3_promotion_events WHERE project=$1 AND target=$2 ORDER BY id DESC LIMIT 200) e ORDER BY id`, s.project, target)
		if err != nil {
			return err
		}
		if st.Events, err = pgx.CollectRows(rows, func(row pgx.CollectableRow) (PromotionEvent, error) {
			var e PromotionEvent
			err := row.Scan(&e.ID, &e.Revision, &e.Actor, &e.Action, &e.Detail, &e.At)
			return e, err
		}); err != nil {
			return err
		}
		used := map[int64]bool{}
		for _, a := range st.Approvals {
			used[a.ID] = a.Used
		}
		loaded := map[int64]Promotion{}
		for _, p := range st.Promotions {
			loaded[p.ID] = p
		}
		if err = fn(&st); err != nil {
			return err
		}
		dirty := false
		for i := range st.Approvals {
			a := &st.Approvals[i]
			if a.ID == 0 {
				dirty = true
				if err = tx.QueryRow(ctx, `INSERT INTO mw3_promotion_approvals(project,target,kind,revision,decided_by,relayed_by,words,nonce,decided_at,used)
 VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,$10) RETURNING id,at`, s.project, target, a.Kind, a.Revision, a.DecidedBy, a.RelayedBy, a.Words, a.Nonce, a.DecidedAt, a.Used).Scan(&a.ID, &a.At); err != nil {
					return err
				}
				continue
			}
			before, ok := used[a.ID]
			if !ok || before && !a.Used {
				return errors.New("a recorded decision cannot be changed or reopened")
			}
			if before == a.Used {
				continue
			}
			dirty = true
			tag, err := tx.Exec(ctx, `UPDATE mw3_promotion_approvals SET used=true WHERE id=$1 AND project=$2 AND target=$3 AND NOT used`, a.ID, s.project, target)
			if err != nil {
				return err
			}
			if tag.RowsAffected() != 1 {
				return errors.New("the decision was already consumed")
			}
		}
		for i := range st.Promotions {
			p := &st.Promotions[i]
			if p.ID == 0 {
				dirty = true
				if err = tx.QueryRow(ctx, `INSERT INTO mw3_promotions(project,target,kind,revision,prior,state,approval_id,attempts,confirmed)
 VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9) RETURNING id,updated`, s.project, target, p.Kind, p.Revision, p.Prior, p.State, p.Approval, p.Attempts, p.Confirmed).Scan(&p.ID, &p.Updated); err != nil {
					return err
				}
				continue
			}
			old, ok := loaded[p.ID]
			if !ok || old.Revision != p.Revision || old.Kind != p.Kind {
				return errors.New("unknown production record")
			}
			if old.State == p.State && old.Attempts == p.Attempts && old.Prior == p.Prior && old.Approval == p.Approval && old.Confirmed == p.Confirmed {
				continue
			}
			dirty = true
			if err = tx.QueryRow(ctx, `UPDATE mw3_promotions SET state=$3,attempts=$4,prior=$5,approval_id=$6,confirmed=$7,updated=clock_timestamp()
 WHERE id=$1 AND project=$2 RETURNING updated`, p.ID, s.project, p.State, p.Attempts, p.Prior, p.Approval, p.Confirmed).Scan(&p.Updated); err != nil {
				return err
			}
		}
		for i := range st.Events {
			e := &st.Events[i]
			if e.ID != 0 {
				continue
			}
			dirty = true
			if err = tx.QueryRow(ctx, `INSERT INTO mw3_promotion_events(project,target,revision,actor,action,detail)
 VALUES($1,$2,$3,$4,$5,$6) RETURNING id,at`, s.project, target, e.Revision, e.Actor, e.Action, e.Detail).Scan(&e.ID, &e.At); err != nil {
				return err
			}
		}
		if !dirty {
			return nil
		}
		return s.changed(ctx, tx)
	})
}
