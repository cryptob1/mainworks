package ledger

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"
)

// Deploy recovery for a self-hosting deadlock. A merged revision passed its
// post-merge checks, but its deployment kept refusing (exit 75) until the
// item parked, and publication order keeps every later merge, including the
// merged repair, waiting behind it. A paused operator folds the parked merge
// and every later merge into the newest merge's deployment with the repair
// group semantics of recordPublication: each item keeps its history, its
// original revision and its failure counts, the combined revision reruns the
// full post-merge checks, deploys once, and each item then passes its own
// Live check. Nothing is approved, forced, observed or retried here.

// DeployRecovery names exactly what the operator verified.
type DeployRecovery struct {
	Parked    int64  // the parked merged work item
	Epoch     int64  // its current epoch
	Candidate string // its merged revision
	PriorLive string // the verified Live revision production still serves
	Repair    int64  // the newest merged work item, which carries the repair
	Tip       string // its revision, which must be main
	Note      string // the operator's explanation
}

var deployRevision = regexp.MustCompile(`^[0-9a-f]{40}([0-9a-f]{24})?$`)

// lastLiveQuery is the newest revision whose every item verified live: the
// MW_LEDGER_LIVE of a deployment of $2. Claims and deploy recovery share it.
const lastLiveQuery = `SELECT coalesce((SELECT body->>'candidate' FROM mw3_work w WHERE project=$1 AND body->>'stage'='live' AND body->>'candidate'<>$2
 AND NOT EXISTS (SELECT FROM mw3_work o WHERE o.project=w.project AND o.body->>'candidate'=w.body->>'candidate' AND o.body->>'stage' NOT IN ('live','archived'))
 ORDER BY (body->>'updated_at')::timestamptz DESC LIMIT 1),'')`

// deployAttempts are the outcomes of one assignment. Lead and operator notes
// are not attempts and never hide an unknown outcome.
var deployAttempts = []string{"assigned", "recovered", "retry", "passed", "failed", "checked", "deferred", "slot"}

// RecoverDeploy records the recovery in one transaction under the dispatch
// lock, or changes nothing. mainTip reads trusted main and descends reports
// Git ancestry; any error from either refuses. The project stays paused.
func (s *Store) RecoverDeploy(ctx context.Context, r DeployRecovery, mainTip func(context.Context) (string, error), descends func(context.Context, string, string) (bool, error)) error {
	note := strings.TrimSpace(r.Note)
	switch {
	case r.Parked <= 0 || r.Repair <= 0 || r.Parked == r.Repair:
		return errors.New("name the parked merge and a different, newer repair merge")
	case !deployRevision.MatchString(r.Candidate) || !deployRevision.MatchString(r.PriorLive) || !deployRevision.MatchString(r.Tip):
		return errors.New("the candidate, prior Live and repair tip must be full revisions")
	case note == "" || len(note) > 2000 || strings.ContainsRune(note, 0):
		return errors.New("explain the recovery in a short note")
	case s.lanes < 2 || !s.PostMerge || !s.RepairLive:
		return errors.New("deploy recovery needs parallel test lanes, a PostMerge check and RepairLive")
	}
	return pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error {
		if err := s.lockDispatch(ctx, tx); err != nil {
			return err
		}
		if err := s.checkPolicy(ctx, tx); err != nil {
			return err
		}
		var paused, leased, held, pending bool
		if err := tx.QueryRow(ctx, pausedSQL, s.project).Scan(&paused); err != nil {
			return err
		}
		if !paused {
			return errors.New("pause the project first (mw pause) and wait until mw state shows nothing assigned; nothing changed")
		}
		if err := tx.QueryRow(ctx, `SELECT
 EXISTS(SELECT FROM mw3_work WHERE project=$1 AND (principal IS NOT NULL OR expires IS NOT NULL
   OR (coalesce(body->>'owner','')<>'' AND body->>'stage' NOT IN ('live','archived','held')))),
 EXISTS(SELECT FROM mw3_work WHERE project=$1 AND body->>'stage' NOT IN ('live','archived','held')
   AND (coalesce(body->>'attention','')<>'' OR coalesce(body->>'failed_release','')<>'')),
 EXISTS(SELECT FROM mw3_work WHERE project=$1 AND body->>'stage'='released')`, s.project).Scan(&leased, &held, &pending); err != nil {
			return err
		}
		switch {
		case leased:
			return errors.New("an assignment is active or was interrupted: wait until mw state shows nothing assigned; nothing changed")
		case held:
			return errors.New("an attention hold or an unfinished failed release is outstanding: resolve that hold on its own path first; nothing changed")
		case pending:
			return errors.New("a pending live check is outstanding: let it finish first; nothing changed")
		}
		rows, err := tx.Query(ctx, `SELECT body FROM mw3_work WHERE project=$1 AND body->>'stage'='merged'
 ORDER BY coalesce((body->>'publish_order')::bigint,0),id FOR UPDATE`, s.project)
		if err != nil {
			return err
		}
		merged, err := pgx.CollectRows(rows, pgx.RowTo[Work])
		if err != nil {
			return err
		}
		var parked, lead *Work
		for i := range merged {
			switch merged[i].ID {
			case r.Parked:
				parked = &merged[i]
			case r.Repair:
				lead = &merged[i]
			}
		}
		if parked == nil || lead == nil {
			return fmt.Errorf("%w: work %d and work %d must both be merged and waiting to deploy; nothing changed", ErrStale, r.Parked, r.Repair)
		}
		p, l := *parked, *lead
		first, last := merged[0].PublishOrder, merged[len(merged)-1].PublishOrder
		switch {
		case p.Epoch != r.Epoch || p.Candidate != r.Candidate:
			return fmt.Errorf("%w: work %d is at epoch %d with %s, not epoch %d with %s; nothing changed", ErrStale, p.ID, p.Epoch, p.Candidate, r.Epoch, r.Candidate)
		case p.Retries < 3 || max(p.Failures, p.Recoveries, p.Conflicts) >= 3:
			return fmt.Errorf("work %d is not parked by deployment retries alone; nothing changed", p.ID)
		case p.CheckedRevision != p.Candidate:
			return fmt.Errorf("work %d has not passed its post-merge checks on %s; nothing changed", p.ID, p.Candidate)
		case p.PublishOrder == 0 || p.PublishOrder != first:
			return fmt.Errorf("work %d is not the oldest publication waiting to deploy; nothing changed", p.ID)
		case l.Candidate != r.Tip:
			return fmt.Errorf("%w: work %d is merged as %s, not the repair tip %s; nothing changed", ErrStale, l.ID, l.Candidate, r.Tip)
		case l.PublishOrder != last || l.PublishOrder == first || l.Candidate == p.Candidate:
			return fmt.Errorf("work %d is not the newest merge, so it is not the repair tip; nothing changed", l.ID)
		}
		var groups []string
		for _, m := range merged {
			switch {
			case m.ID != p.ID && m.Parked():
				return fmt.Errorf("work %d is parked too; recover one deployment at a time; nothing changed", m.ID)
			case m.PublishOrder == 0 || m.IncludedRevision != "" || strings.HasPrefix(m.Group, "repair-"):
				return fmt.Errorf("work %d already belongs to a repair or has no publication order; nothing changed", m.ID)
			case m.Group != "" && !slices.Contains(groups, m.Group):
				groups = append(groups, m.Group)
			}
		}
		if len(groups) > 0 {
			var partial bool
			if err = tx.QueryRow(ctx, `SELECT EXISTS(SELECT FROM mw3_work WHERE project=$1 AND body->>'group'=ANY($2) AND body->>'stage'<>'merged')`, s.project, groups).Scan(&partial); err != nil {
				return err
			}
			if partial {
				return errors.New("a partial group is outstanding: every member of a shared deployment must be merged and waiting; nothing changed")
			}
		}
		var actor, action string
		err = tx.QueryRow(ctx, `SELECT actor,action FROM mw3_events WHERE work_id=$1 AND action=ANY($2) ORDER BY id DESC LIMIT 1`, p.ID, deployAttempts).Scan(&actor, &action)
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
		if actor != "Deployer" || action != "retry" {
			return fmt.Errorf("the latest attempt of work %d is not a recorded deploy refusal (exit 75); observe its outcome first; nothing changed", p.ID)
		}
		var prior string
		if err = tx.QueryRow(ctx, lastLiveQuery, s.project, l.Candidate).Scan(&prior); err != nil {
			return err
		}
		if prior == "" || prior != r.PriorLive {
			return fmt.Errorf("the recorded prior Live is %q, not %s; verify what production serves; nothing changed", prior, r.PriorLive)
		}
		tip, err := mainTip(ctx)
		if err != nil {
			return fmt.Errorf("main is unreadable, so drift is unknown; nothing changed: %w", err)
		}
		if tip != r.Tip {
			return fmt.Errorf("drift: main is %s, not the repair tip %s; nothing changed", tip, r.Tip)
		}
		check := func(older, newer string) error {
			ok, err := descends(ctx, older, newer)
			if err != nil {
				return fmt.Errorf("the ancestry of %s and %s is unknown; nothing changed: %w", older, newer, err)
			}
			if !ok {
				return fmt.Errorf("%s does not descend from %s; nothing changed", newer, older)
			}
			return nil
		}
		if err = check(prior, p.Candidate); err != nil {
			return err
		}
		for i := 1; i < len(merged); i++ {
			if err = check(merged[i-1].Candidate, merged[i].Candidate); err != nil {
				return err
			}
		}
		l.Epoch++
		if err = tx.QueryRow(ctx, "SELECT clock_timestamp()").Scan(&l.Updated); err != nil {
			return err
		}
		group := fmt.Sprintf("repair-%d-%d", l.ID, l.Epoch)
		members := make([]Work, 0, len(merged)-1)
		for _, m := range merged {
			if m.ID != l.ID {
				members = append(members, m)
			}
		}
		detail := fmt.Sprintf("Deploy recovery by the operator: work %d (epoch %d, %s, %d deploy retries) and %d other waiting merge(s) deploy with the repair tip %s of work %d. Prior Live %s is unchanged and every included merge descends from it. Full post-merge checks run on the combined revision first, then each item verifies live.\n%s",
			p.ID, p.Epoch, p.Candidate, p.Retries, len(members)-1, l.Candidate, l.ID, prior, note)
		if err = s.moveGroup(ctx, tx, l, members, func(m *Work) {
			m.Reason = fmt.Sprintf("Merged as %s (publication %d) before repair tip #%d. Waiting to deploy %s and verify this change live.", m.Candidate, m.PublishOrder, l.ID, l.Candidate)
			m.IncludedRevision, m.Candidate, m.Group, m.PublishOrder = m.Candidate, l.Candidate, group, l.PublishOrder
			// Every member reruns the full post-merge checks on the combined
			// revision, including a batch sibling already checked on the tip.
			m.CheckedRevision = ""
			// The parked attempts stay in its history. The combined deployment
			// is a new attempt, as after a manual claim of a parked item, with
			// no leftover retry backoff or slot wait.
			m.Retries, m.RetryAt, m.Slot = 0, nil, false
		}, "Operator", "deploy-recovery", detail, nil); err != nil {
			return err
		}
		l.Group, l.CheckedRevision = group, ""
		l.Reason = fmt.Sprintf("Deploys %s for %d earlier merge(s) after work %d parked. Post-merge checks rerun on the combined revision first.", l.Candidate, len(members), p.ID)
		return s.save(ctx, tx, l, "Operator", "deploy-recovery", detail, "", nil)
	})
}

// DeployRecoveryNote is the Lead guidance mw attention shows for a parked
// deployment of a checked merge. Private operator output.
func DeployRecoveryNote(w Work) string {
	if w.Stage != "merged" || w.Retries < 3 || max(w.Failures, w.Recoveries, w.Conflicts) >= 3 || w.Attention != "" || w.Candidate == "" || w.CheckedRevision != w.Candidate {
		return ""
	}
	return fmt.Sprintf("The deployment of %s parked after %d infrastructure retries, so later merges wait behind it in publication order. Never retry an unknown outcome blindly: confirm the refusal and what production serves. When a later merged change repairs the refusal, pause, wait until nothing is assigned, then run mw recover-deploy %d %d %s PRIOR_LIVE REPAIR_ID REPAIR_TIP 'why' with the CLI built from that merged tip (docs/recovery.md, Recover a refused deployment). Otherwise fix the cause and run mw step %d.", w.Candidate, w.Retries, w.ID, w.Epoch, w.Candidate, w.ID)
}
