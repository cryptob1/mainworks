package ledger

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"
)

// IntermittentFailure describes a validation or post-review failure attributed
// to a test that the candidate did not touch.
type IntermittentFailure struct {
	WorkID    int64
	Stage     string
	Base      string
	Candidate string
	Test      string
	Output    string
	Note      string
}

// IntermittentTestGoal returns the durable ledger goal key for one
// intermittent test name.
func IntermittentTestGoal(testName string) string {
	return "intermittent-test: " + strings.TrimSpace(testName)
}

// UpsertIntermittentTest files one intermittent-test work item naming the test
// with the failing output, or updates the existing open item for that test.
// It never reruns any check.
func (s *Store) UpsertIntermittentTest(ctx context.Context, f IntermittentFailure) (int64, bool, error) {
	testName := strings.TrimSpace(f.Test)
	if testName == "" {
		return 0, false, errors.New("intermittent test name is required")
	}
	goal := IntermittentTestGoal(testName)
	title := fmt.Sprintf("Intermittent test: %s", testName)
	criteria := formatIntermittentCriteria(testName, nil, f)
	created := false
	var id int64
	err := pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error {
		if err := s.lockDispatch(ctx, tx); err != nil {
			return err
		}
		if err := s.checkPolicy(ctx, tx); err != nil {
			return err
		}
		var existing Work
		err := tx.QueryRow(ctx, `SELECT body
 FROM mw3_work
 WHERE project=$1 AND body->>'goal'=$2 AND principal IS NULL AND expires IS NULL
 AND body->>'stage' NOT IN ('live','archived')
 ORDER BY id DESC LIMIT 1 FOR UPDATE`, s.project, goal).Scan(&existing)
		if err == nil {
			existing.Criteria = formatIntermittentCriteria(testName, &existing, f)
			if err := tx.QueryRow(ctx, "SELECT clock_timestamp()").Scan(&existing.Updated); err != nil {
				return err
			}
			detail := fmt.Sprintf("Recorded intermittent failure of %s on work %d (%s, candidate %s).", testName, f.WorkID, f.Stage, f.Candidate)
			action := fmt.Sprintf("intermittent-test-%d", f.WorkID)
			if f.Candidate != "" {
				short := f.Candidate
				if len(short) > 12 {
					short = short[:12]
				}
				action = fmt.Sprintf("intermittent-test-%d-%s", f.WorkID, short)
			}
			if err := s.save(ctx, tx, existing, "Coordinator", action, detail, "", nil); err != nil {
				return err
			}
			id = existing.ID
			return nil
		}
		if !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
		var feature int
		if f.WorkID > 0 {
			_ = tx.QueryRow(ctx, `SELECT coalesce((body->>'feature')::int, 0) FROM mw3_work WHERE project=$1 AND id=$2`, s.project, f.WorkID).Scan(&feature)
		}
		w, err := s.insert(ctx, tx, Brief{
			Title:    title,
			Criteria: criteria,
			Feature:  feature,
			Priority: 2,
		}, goal, nil)
		if err != nil {
			return err
		}
		id = w.ID
		created = true
		return nil
	})
	return id, created, err
}

func formatIntermittentCriteria(testName string, existing *Work, f IntermittentFailure) string {
	entry := fmt.Sprintf("Work #%d (%s, base %s, candidate %s):\n%s",
		f.WorkID, f.Stage, f.Base, f.Candidate, strings.TrimSpace(f.Output))
	if strings.TrimSpace(f.Note) != "" {
		entry += "\nNote: " + strings.TrimSpace(f.Note)
	}
	header := fmt.Sprintf("Intermittent test failure in %s. Investigate and fix the flakiness without automatic reruns.", testName)
	if existing != nil && strings.TrimSpace(existing.Criteria) != "" {
		text := strings.TrimSpace(existing.Criteria)
		if strings.Contains(text, fmt.Sprintf("Work #%d (%s, base %s, candidate %s):", f.WorkID, f.Stage, f.Base, f.Candidate)) {
			return text
		}
		return text + "\n\n" + entry
	}
	return header + "\n\n" + entry
}
