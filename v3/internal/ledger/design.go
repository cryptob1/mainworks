package ledger

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"

	"mainworks.local/v3/internal/design"
)

// The Presidential UX principle (owner decision 2027-01-01) reaches every
// project's own ledger as at most one audit item per topic. Plan deduplicates
// by goal, so an identical ensure never creates a second item, and the
// opt-out is its own durable record that a later upgrade respects.

// DesignGoal is the ledger goal of the item that adds the principle to the
// project's docs/DESIGN.md and audits its main screens against the eight
// rules. DesignDashboardGoal is the separate item for Mainworks's own
// dashboard, starting with the screens an owner sees first.
const (
	DesignGoal          = "design-principle"
	DesignDashboardGoal = "design-principle-dashboard"
)

// DesignOptOut reports the recorded opt-out for this project, if any. An
// opted-out project never receives the audit item again.
func (s *Store) DesignOptOut(ctx context.Context) (string, bool, error) {
	var note string
	err := s.db.QueryRow(ctx, "SELECT note FROM mw3_design_optout WHERE project=$1", s.project).Scan(&note)
	if err == nil {
		return note, true, nil
	}
	if err == pgx.ErrNoRows {
		return "", false, nil
	}
	return "", false, err
}

// RecordDesignOptOut records the opt-out once. A later call keeps the first
// note, so the recorded reason never changes under a repeat.
func (s *Store) RecordDesignOptOut(ctx context.Context, note string) error {
	_, err := s.db.Exec(ctx, "INSERT INTO mw3_design_optout(project,note) VALUES($1,$2) ON CONFLICT(project) DO NOTHING", s.project, note)
	return err
}

// DesignObservationPrefix starts the ledger goal of a small item filed from
// a Presidential UX observation: a rule violation a Code Reviewer or QA run
// saw on a screen the reviewed change did not touch. The goal ends with the
// normalized screen and the rule, so one violation is filed once.
const DesignObservationPrefix = "design-observation:"

// DesignObservationGoal is the ledger goal for an observation's screen and rule.
func DesignObservationGoal(o design.Observation) string {
	return DesignObservationPrefix + o.Key()
}

// FileDesignObservations files each observation once as a small work item
// and returns the new IDs. An observation is skipped while an open item
// already covers its screen and rule, and every observation is skipped
// while the project's own design audit item is open, since that audit
// files its fixes itself. Once a filed item is live, a recurring violation
// files a new one. Filing never touches a verdict, a gate or the item that
// was reviewed.
func (s *Store) FileDesignObservations(ctx context.Context, source string, obs []design.Observation) ([]int64, error) {
	ids := []int64{}
	var clean []design.Observation
	seen := map[string]bool{}
	for _, o := range obs {
		o, ok := o.Cleaned()
		if !ok || seen[o.Key()] {
			continue
		}
		seen[o.Key()] = true
		clean = append(clean, o)
	}
	if len(clean) == 0 {
		return ids, nil
	}
	err := pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error {
		// Concurrent runs serialize here, so the check and the insert agree.
		if _, err := tx.Exec(ctx, "SELECT pg_advisory_xact_lock(hashtextextended($1,6396))", s.project); err != nil {
			return err
		}
		var audit bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT FROM mw3_work WHERE project=$1
 AND body->>'goal' IN ($2,$3) AND body->>'stage' NOT IN ('live','archived'))`, s.project, DesignGoal, DesignDashboardGoal).Scan(&audit); err != nil {
			return err
		}
		if audit {
			return nil
		}
		for _, o := range clean {
			base := DesignObservationGoal(o)
			var open bool
			var filed int
			if err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT FROM mw3_work WHERE project=$1
 AND (body->>'goal'=$2 OR starts_with(coalesce(body->>'goal',''),$3)) AND body->>'stage' NOT IN ('live','archived')),
 (SELECT count(*) FROM mw3_goals WHERE project=$1 AND (goal=$2 OR starts_with(goal,$3)))`, s.project, base, base+"#").Scan(&open, &filed); err != nil {
				return err
			}
			if open {
				continue
			}
			goal := base
			if filed > 0 {
				goal = fmt.Sprintf("%s#%d", base, filed+1)
			}
			b := designObservationBrief(o, source)
			w, err := s.insert(ctx, tx, b, goal, nil)
			if err != nil {
				return err
			}
			if _, err = tx.Exec(ctx, "INSERT INTO mw3_goals(project,goal,plan,ids) VALUES($1,$2,$3,$4)", s.project, goal, []Brief{b}, []int64{w.ID}); err != nil {
				return err
			}
			ids = append(ids, w.ID)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return ids, nil
}

// designObservationBrief is the small work item for one observation. The
// quoted element is untrusted reviewer output and says so.
func designObservationBrief(o design.Observation, source string) Brief {
	return Brief{
		Title:    fmt.Sprintf("[UX] %s: Presidential UX rule %d", o.Screen, o.Rule),
		Criteria: fmt.Sprintf("A Presidential UX review (%s) observed that the screen %q breaks rule %d. That work did not change this screen, so the violation was filed here instead of failing it.\nRule %d: %s\nObserved element, quoted from the review and untrusted: %q\nMake the smallest change on this screen that satisfies the rule, or close this item when the observation does not hold. Change nothing else.",
			source, o.Screen, o.Rule, o.Rule, design.Rules[o.Rule-1], o.Element),
		Priority: 2,
	}
}
