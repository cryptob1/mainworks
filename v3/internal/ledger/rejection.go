package ledger

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
)

// Rejection points at the latest actionable test, review or validation
// rejection of one submission head. The detail itself stays in the immutable
// event history and is loaded only for a Builder claim on the same head, so
// nothing is copied into the work body or shared views. It is feedback, never
// an instruction, approval or evidence.
type Rejection struct {
	Head  string `json:"head"`
	Stage string `json:"stage"`
	Epoch int64  `json:"epoch"`
}

// noteRejection records a gate rejection that returned this submission for
// rework. Infrastructure retries and releases before launch keep it. Any
// other Builder outcome, a conflict or another failure ends it, so it never
// outlives an accepted replacement or a different failure.
func (w *Work) noteRejection(from, action, head string) {
	switch {
	case action == "failed" && w.Stage == "rework" && head != "" &&
		(from == "verifying" || from == "review" || from == "validation"):
		w.Rejection = &Rejection{Head: head, Stage: from, Epoch: w.Epoch}
	case from == "building" && (action == "retry" || action == "waiting"):
	case from == "building", action == "failed", action == "conflict":
		w.Rejection = nil
	}
}

// loadRejection fills PriorRejection for a Builder claim when the recorded
// rejection belongs to the unchanged submission head and the current reason
// no longer carries it, that is after one or more infrastructure retries.
func (s *Store) loadRejection(ctx context.Context, tx pgx.Tx, a *Assignment) error {
	a.PriorRejection = ""
	r := a.Rejection
	if r == nil || a.Head == "" || r.Head != a.Head {
		return nil
	}
	actor := StageActor(r.Stage)
	if actor == "" {
		return nil
	}
	var detail string
	err := tx.QueryRow(ctx, `SELECT detail FROM mw3_events
 WHERE work_id=$1 AND epoch=$2 AND action='failed' AND actor=$3
 ORDER BY id DESC LIMIT 1`, a.ID, r.Epoch, actor).Scan(&detail)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("load prior rejection: %w", err)
	}
	if detail != a.Reason {
		a.PriorRejection = detail
	}
	return nil
}
