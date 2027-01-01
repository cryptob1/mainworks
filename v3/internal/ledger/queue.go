package ledger

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

// Ordered merge queue.
//
// Independent candidates progress through the Test Runner, independent code
// review and candidate validation concurrently. Each candidate after the
// first verifies on the exact expected predecessor commit, so a landed
// predecessor retains the approvals of its descendants and the chain
// publishes with no redundant test, review or validation run.
//
// Keep an unchanged candidate in the chain during a short review or
// validation backoff. Parked items release their lane and descendants.
const inFlight = ` AND r.body->>'stage' IN ('verifying','review','validation','approved')
 AND (coalesce(r.body->>'waiting','')='' OR r.body->>'hold_review_lane'='true')
 AND coalesce(r.body->>'attention','')=''
 AND coalesce((r.body->>'failures')::int,0)<3
 AND coalesce((r.body->>'retries')::int,0)<3
 AND coalesce((r.body->>'recoveries')::int,0)<3
 AND coalesce((r.body->>'conflicts')::int,0)<3`

// stalledReview bounds a reviewer wait. Until then a review waiting for a
// reviewer keeps its unchanged candidate, its lane and every descendant
// bound to that candidate, so a wait that ends on the identical revision
// repeats no check. Descendants never publish past it, see laneWriter. Then
// the lane is freed and the descendants are requeued once, so unrelated
// work cannot starve behind a stalled reviewer.
const stalledReview = 10 * time.Minute

// retainsWait reports whether a waiting review still holds its lane.
func (s *Store) retainsWait(w Work, now time.Time) bool {
	return s.lanes > 1 && w.Stage == "review" && w.Candidate != "" && w.Attention == "" && !w.Parked() &&
		w.WaitingSince != nil && now.Sub(*w.WaitingSince) < stalledReview
}

func waitDetail(id int64) string {
	return fmt.Sprintf("Predecessor work %d is still waiting for a reviewer. Requeued for verification on the new base; not a defect.", id)
}

// dropsDescendants is the one place that separates an actual candidate
// loss from a temporary retained review wait. A loss, failure, conflict,
// base change, isolation, attention hold or withdrawn slot requeues every
// descendant. A reviewer wait does so only once it no longer holds its lane.
func dropsDescendants(from string, r Result, w Work) bool {
	switch from {
	case "verifying", "review", "validation", "approved":
	default:
		// Deployment and live checks run after publication. A failure
		// there does not change the commit already on main.
		return false
	}
	switch r.Outcome {
	case "failed", "conflict", "base-moved", "isolate", "attention", "slot", "execution-timeout":
		return true
	case "retry":
		return from == "verifying" || w.Retries >= 3
	case "waiting":
		return !w.HoldReviewLane
	}
	return false
}

// Rehearsals, migration checks and live repairs must use actual main.
const requiresMain = `(coalesce(body->>'rehearsal_base','')<>'' OR coalesce(body->>'resumed_from','')<>''
 OR coalesce((body->>'repairs')::int,0)>0 OR coalesce(jsonb_array_length(body->'source_checks'),0)>0)`

// queueRank is the fairness key of queued work at one operator priority:
// reviewed retests first, then the longest waiting current submission,
// then ID. A row without queued_since predates the key and ranks oldest.
// queueAge and the ahead comparison in queueReasons mirror it.
func queueRank(alias string) string {
	return `(coalesce((` + alias + `.body->>'priority')::int,0), NOT coalesce((` + alias + `.body->>'retest_first')::boolean,false), coalesce((` + alias + `.body->>'queued_since')::timestamptz,'-infinity'), ` + alias + `.id)`
}

// queueAge returns the queue age key of w. The zero time ranks a legacy
// row without it first, exactly as '-infinity' does in queueRank.
func queueAge(w Work) time.Time {
	if w.QueuedSince == nil {
		return time.Time{}
	}
	return *w.QueuedSince
}

// queueOrder is queueRank as a column list for ORDER BY and row comparisons.
func queueOrder(alias string) string {
	r := queueRank(alias)
	return r[1 : len(r)-1]
}

// queuedReady matches a queued item that could enter the pipeline now. It is
// the fairness test for priority, reviewed retests, queue age, then ID.
const queuedReady = ` AND e.body->>'stage'='queued'
 AND coalesce(e.body->>'attention','')=''
 AND (e.expires IS NULL OR e.expires<=clock_timestamp())
 AND coalesce((e.body->>'failures')::int,0)<3
 AND coalesce((e.body->>'retries')::int,0)<3
 AND coalesce((e.body->>'recoveries')::int,0)<3
 AND coalesce((e.body->>'conflicts')::int,0)<3
 AND coalesce((e.body->>'retry_at')::timestamptz,'-infinity')<=clock_timestamp()
 AND (coalesce((e.body->>'after')::bigint,0)=0 OR EXISTS
 (SELECT FROM mw3_work q WHERE q.id=(e.body->>'after')::bigint AND q.project=e.project AND q.body->>'stage'='live'))
 AND NOT EXISTS (SELECT FROM jsonb_array_elements_text(e.body->'needs') required(id)
 WHERE NOT EXISTS (SELECT FROM mw3_work q WHERE q.id=required.id::bigint AND q.project=e.project AND q.body->>'stage'='live'))`

// A conflict with a speculative revision may disappear before it lands.
// Skip only that submission while the conflicting revision is in flight.
// The first two disjuncts concern the entrant named by alias: a queued item
// still bound to a candidate that has not landed, or an isolated
// NeedsTestedBase retest that waits for zero verifying jobs. The third
// disjunct concerns the in-flight row r: while an isolated NeedsTestedBase
// retest r verifies its unproven candidate, no queued entrant (alias) may
// enter and start a new speculative chain on top of it. inFlight excludes
// parked, waiting and held rows, so stalled work never matches.
func conflictResolved(alias string) string {
	return ` AND NOT EXISTS (SELECT FROM mw3_work r WHERE r.project=` + alias + `.project
 AND (r.body->>'candidate'=nullif(` + alias + `.body->>'queue_base','')
 OR (r.body->>'stage'='verifying' AND ` + alias + `.body->>'needs_tested_base'='true')
 OR (r.body->>'stage'='verifying' AND r.body->>'needs_tested_base'='true' AND ` + alias + `.body->>'stage'='queued'))` + inFlight + `)`
}

// orderedGate admits a queued item only while the pipeline has spare
// capacity, no earlier queued item waits ahead of it, and the latest
// in-flight member has already proven its candidate commit on the expected
// predecessor. That candidate becomes the entrant's speculative base.
// An eligible isolated NeedsTestedBase retest keeps its fair turn: a queued
// item ranked behind it by priority, reviewed retests, queue age, then ID may not
// enter while the retest waits, so ordinary later work cannot rebuild the
// discarded speculative chain again and again. Ready submissions are not
// gated: a Builder claim starts no speculative chain.
// unadmittedHold blocks a queued entrant while the latest in-flight member
// with a published candidate has not been admitted into a real test attempt
// yet: the entrant would bind a speculative successor to a candidate the
// test host may never take, and a no-slot outcome would discard it with no
// defect. Once that member starts executing (or leaves the pipeline, or an
// admitted later member takes the newest candidate), the hold lifts and the
// ordinary overlap resumes. Only queued entry is held; Builders, reviews,
// publications and every other stage pass unchanged. Adapters without a
// trusted signal leave test_admitted absent, coalesce reads true, and no
// entrant is ever held on their account.
func unadmittedHold() string {
	// inFlight and published reference the r alias; the inner check needs the
	// same predicates against r2 so the later row itself is proven eligible.
	inFlightR2 := strings.ReplaceAll(inFlight, "r.body", "r2.body")
	const publishedR2 = ` AND coalesce(r2.body->>'candidate','')<>''`
	return ` AND NOT EXISTS (SELECT FROM mw3_work r WHERE r.project=w.project AND r.id<>w.id` + inFlight + published + `
   AND coalesce((r.body->>'test_admitted')::boolean,true)=false
   AND NOT EXISTS (SELECT FROM mw3_work r2 WHERE r2.project=w.project AND r2.id<>r.id` + inFlightR2 + publishedR2 + `
     AND (coalesce((r2.body->>'lane')::bigint,0),r2.id) > (coalesce((r.body->>'lane')::bigint,0),r.id)))`
}

func orderedGate(lanes int) string {
	if lanes < 1 {
		lanes = 1
	}
	return ` AND (w.body->>'stage'<>'queued' OR (
   (SELECT count(DISTINCT coalesce(nullif(r.body->>'group',''),r.id::text)) FROM mw3_work r WHERE r.project=w.project AND r.id<>w.id` + inFlight + `) < ` + fmt.Sprint(lanes) + conflictResolved("w") + unadmittedHold() + `
   AND NOT EXISTS (SELECT FROM mw3_work r JOIN mw3_work stale
     ON stale.project=r.project AND stale.body->>'stage'='queued'
       AND stale.body->>'stale_predecessor'=r.body->>'candidate'
     WHERE r.project=w.project` + inFlight + `)
   AND NOT EXISTS (SELECT FROM mw3_work e WHERE e.project=w.project AND e.id<>w.id` + queuedReady + `
     AND (e.body->>'needs_tested_base'='true' OR (` + strings.TrimPrefix(conflictResolved("e"), " AND") + `))
     AND (` + queueRank("e") + ` < ` + queueRank("w") + `))
   AND (NOT EXISTS (SELECT FROM mw3_work r WHERE r.project=w.project AND r.id<>w.id` + inFlight + `)
     OR (NOT ` + strings.ReplaceAll(requiresMain, "body", "w.body") + `
       AND NOT EXISTS (SELECT FROM mw3_work r WHERE r.project=w.project AND r.id<>w.id` + inFlight + `
          AND (` + strings.ReplaceAll(requiresMain, "body", "r.body") + ` OR coalesce(r.body->>'candidate','')=''))))
 ))`
}

// Even an unclaimed approval ahead of us owns the next publication.
const laneWriter = ` AND (w.body->>'stage'<>'approved' OR NOT EXISTS
 (SELECT FROM mw3_work r WHERE r.project=w.project AND r.id<>w.id` + inFlight + `
  AND coalesce((r.body->>'lane')::bigint,0) < coalesce((w.body->>'lane')::bigint,0)))`

// automaticFilter returns the automatic dispatch gate for a lane count.
// One lane is the historical serial test lane of dispatch.go.
func (s *Store) automaticFilter() string {
	if s.lanes <= 1 {
		return automatic
	}
	filter := automaticBase + orderedGate(s.lanes) + suspectClear + unstableClear + laneWriter
	if s.LimitUnreviewed && s.lanes > 3 {
		filter += ` AND (w.body->>'stage'<>'queued' OR NOT EXISTS (` + s.unreviewedQuery() + `))`
	}
	return filter + s.costGate()
}

// Start at the exact tip bindQueue would select, including reviewed rows.
// Follow just two recorded edges. A missing or changed parent, or a group
// that has cleared review, breaks the consecutive run. Keep every member
// addressable by ID even when the member named by queue_after has passed
// review before its siblings. The oldest pending group explains the wait.
const unreviewedBlocker = `WITH active AS MATERIALIZED (
 SELECT r.id, r.body->>'candidate' AS candidate,
        coalesce((r.body->>'lane')::bigint,0) AS lane,
        (r.body->>'queue_after')::bigint AS parent, r.body->>'queue_base' AS base,
        r.body->>'stage' AS stage,
        min(r.id) FILTER (WHERE r.body->>'stage' IN ('verifying','review')) OVER (
          PARTITION BY coalesce(nullif(r.body->>'group',''),r.id::text),
                       r.body->>'candidate',r.body->>'lane') AS pending
 FROM mw3_work r WHERE r.project=$1` + inFlight + `
 AND coalesce(r.body->>'candidate','')<>''
), tip AS (
 SELECT * FROM active ORDER BY lane DESC,id DESC LIMIT 1
)
SELECT blocker.id,blocker.stage FROM tip
 JOIN active middle ON middle.id=tip.parent AND middle.candidate=tip.base
   AND middle.lane<tip.lane
 JOIN active oldest ON oldest.id=middle.parent AND oldest.candidate=middle.base
   AND oldest.lane<middle.lane
 JOIN active blocker ON blocker.id=oldest.pending
 WHERE tip.pending IS NOT NULL AND middle.pending IS NOT NULL`

// unreviewedChainBlocker is the reversible pilot of unreviewedBlocker. From
// the same tip it follows every exact parent and candidate link to a strictly
// lower lane, through reviewed and approved candidates. A missing, changed,
// parked or out-of-order link ends the walk. An ancestor still verifying or in
// review that already has two descendant candidates in the walk holds new
// automatic verification. A shared candidate stays pending until every active
// member clears review. The oldest such ancestor explains the wait.
const unreviewedChainBlocker = `WITH RECURSIVE active AS MATERIALIZED (
 SELECT r.id, r.body->>'candidate' AS candidate,
        coalesce((r.body->>'lane')::bigint,0) AS lane,
        (r.body->>'queue_after')::bigint AS parent, r.body->>'queue_base' AS base,
        r.body->>'stage' AS stage,
        min(r.id) FILTER (WHERE r.body->>'stage' IN ('verifying','review')) OVER (
          PARTITION BY coalesce(nullif(r.body->>'group',''),r.id::text),
                       r.body->>'candidate',r.body->>'lane') AS pending
 FROM mw3_work r WHERE r.project=$1` + inFlight + `
 AND coalesce(r.body->>'candidate','')<>''
), chain AS (
 SELECT tip.id, tip.candidate, tip.lane, tip.parent, tip.base, tip.pending, 0 AS depth
 FROM (SELECT * FROM active ORDER BY lane DESC,id DESC LIMIT 1) tip
 UNION ALL
 SELECT up.id, up.candidate, up.lane, up.parent, up.base, up.pending, chain.depth+1
 FROM chain JOIN active up ON up.id=chain.parent AND up.candidate=chain.base
   AND up.lane<chain.lane
)
SELECT blocker.id,blocker.stage FROM chain
 JOIN active blocker ON blocker.id=chain.pending
 WHERE chain.depth>=2
 ORDER BY chain.lane,chain.id LIMIT 1`

// unreviewedQuery selects the optional admission bound. MW_LIMIT_UNREVIEWED=gaps
// keeps counting through reviewed candidates, see unreviewedChainBlocker.
func (s *Store) unreviewedQuery() string {
	if s.LimitThroughReviewed {
		return unreviewedChainBlocker
	}
	return unreviewedBlocker
}

// suspectClear holds automatic entry of a queued item while a suspect, a
// member isolated from a failed shared test, is still verifying: the entrant
// would build on that suspect's candidate and fall with a culprit. Suspects
// themselves still enter and retest side by side within the lane count.
// Parked, waiting and held suspects never hold the queue.
const suspectClear = ` AND (w.body->>'stage'<>'queued' OR coalesce(w.body->>'suspect','')<>'' OR NOT EXISTS
 (SELECT FROM mw3_work r WHERE r.project=w.project AND r.id<>w.id AND r.body->>'stage'='verifying'
  AND coalesce(r.body->>'suspect','')<>''` + inFlight + `))`

// unstableClear holds automatic entry of queued work behind a failed
// review, failed validation or failed verification that cost followers
// their candidates. Descendants of a repeating failure are dropped at
// most once per failure streak. The hold lifts once it passes its furthest
// failed gate, or leaves the pipeline: parked, held, waiting without its
// lane, requeued or merged. Work already in flight, Builders, other gates,
// retest order and explicit steps are unaffected.
const unstableClear = ` AND (w.body->>'stage'<>'queued' OR NOT EXISTS
 (SELECT FROM mw3_work r WHERE r.project=w.project AND r.id<>w.id
  AND r.body->>'stage' IN ('verifying','review','validation') AND coalesce(r.body->>'failed_gate','')<>''` + inFlight + `))`

// automaticBase carries the defect bounds shared by both gates. The lane
// count never changes how failures, retries or backoff park work.
const automaticBase = ` AND coalesce((body->>'failures')::int,0)<3
 AND coalesce((body->>'retries')::int,0)<3
 AND coalesce((body->>'recoveries')::int,0)<3
 AND coalesce((body->>'conflicts')::int,0)<3
 AND coalesce((body->>'retry_at')::timestamptz,'-infinity')<=clock_timestamp()
`

// bindQueue assigns the entry order and speculative base to a queued item
// entering the pipeline. The predecessor is the latest in-flight member with
// a proven candidate; without one the item verifies on today's main. A
// candidate that no trusted test attempt has admitted yet never binds
// followers, see TestAdmission. Adapters without a trusted signal leave the
// field absent, and coalesce keeps their candidates binding as before.
const published = ` AND coalesce(r.body->>'candidate','')<>''`

const admittedBase = ` AND coalesce((r.body->>'test_admitted')::boolean,true)`

func (s *Store) bindQueue(ctx context.Context, tx pgx.Tx, a *Assignment) error {
	err := tx.QueryRow(ctx, `SELECT coalesce(max(coalesce((body->>'lane')::bigint,0)),0)+1 FROM mw3_work WHERE project=$1`, s.project).Scan(&a.Lane)
	if err != nil {
		return err
	}
	var id int64
	var base string
	err = tx.QueryRow(ctx, `SELECT r.id,(r.body->>'candidate') FROM mw3_work r WHERE r.project=$1
`+inFlight+published+admittedBase+`
 ORDER BY coalesce((r.body->>'lane')::bigint,0) DESC, r.id DESC LIMIT 1`, s.project).Scan(&id, &base)

	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return err
	}
	a.QueueAfter, a.QueueBase, a.StalePredecessor = id, base, ""
	return nil
}

// unbind clears a descendant's speculative binding without charging a
// defect. It is applied in rounds so the loss of a middle candidate
// invalidates the whole chain behind it. discarded is the predecessor's
// candidate commit as it was before the outcome was applied. Every requeued
// row gets a fresh transactional timestamp so the recorded requeue events
// keep the causal order behind the outcome that caused them.
func (s *Store) invalidateDescendants(ctx context.Context, tx pgx.Tx, w Work, discarded, detail string) error {
	ids := []int64{w.ID}
	cands := []string{}
	if discarded != "" {
		cands = append(cands, discarded)
	}
	for {
		rows, err := tx.Query(ctx, `SELECT body FROM mw3_work WHERE project=$1
 AND NOT (id=ANY($2)) AND coalesce(body->>'queue_base','')<>''
 AND ((body->>'queue_after')::bigint=ANY($2) OR body->>'queue_base'=ANY($3))
 AND body->>'stage' IN ('verifying','review','validation','approved','queued')
 ORDER BY id LIMIT 50 FOR UPDATE`, s.project, ids, cands)

		if err != nil {
			return err
		}
		found, err := pgx.CollectRows(rows, pgx.RowTo[Work])
		if err != nil {
			return err
		}
		if len(found) == 0 {
			return nil
		}
		for _, d := range found {
			ids = append(ids, d.ID)
			if d.Candidate != "" {
				cands = append(cands, d.Candidate)
			}
			if err := s.requeueCandidate(ctx, tx, d, detail); err != nil {
				return err
			}
		}
	}
}

// PrepareCandidates publishes the shared base only after checking every lease.
func (s *Store) PrepareCandidates(ctx context.Context, all []Assignment, base, candidate string) error {
	if len(all) == 0 {
		return ErrStale
	}
	return pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error {
		if err := s.lockDispatch(ctx, tx); err != nil {
			return err
		}
		if err := s.checkPolicy(ctx, tx); err != nil {
			return err
		}
		for _, a := range all {
			var w Work
			err := tx.QueryRow(ctx, `SELECT body FROM mw3_work WHERE project=$1 AND id=$2 AND principal=$3 AND expires>clock_timestamp() FOR UPDATE`, s.project, a.ID, a.principal).Scan(&w)
			// A predecessor can disappear while Git prepares this candidate.
			// Losing the lease is ordinary contention, not a dispatcher failure.
			if errors.Is(err, pgx.ErrNoRows) {
				return ErrStale
			}
			if err != nil {
				return err
			}
			if a.principal == "" || w.Stage != "verifying" || a.Epoch != w.Epoch || w.Head != a.Head || w.Group != a.Group || w.Group != all[0].Group || candidate == "" || base == "" || (w.QueueBase != "" && w.QueueBase != base) {
				return ErrStale
			}
			w.Base, w.Candidate = base, candidate
			if (w.EarlyCandidate != "" && w.EarlyCandidate != candidate) ||
				(w.EarlyReview != "" && w.EarlyCandidate == "") {
				// The candidate was re-prepared (new base or rebuilt commit),
				// or the item carries a closed early review verdict for an
				// earlier candidate (rejected, consumed or skipped). Any early
				// review state is bound to its candidate and is never reused
				// across candidates; a pending approval for the same candidate
				// survives.
				// EarlyClaims stays: the assignment epoch does not change on a
				// re-prepare, and events are unique per (work, epoch, action),
				// so the claim counter must never restart within one epoch.
				claims := w.EarlyClaims
				clearEarlyReview(&w, false)
				w.EarlyClaims = claims
			}
			if err = tx.QueryRow(ctx, "SELECT clock_timestamp()").Scan(&w.Updated); err != nil {
				return err
			}
			// A re-prepared candidate within one verifying epoch (rebuilt
			// commit) needs a fresh event key: events are unique per
			// (work, epoch, action), so a repeat preparation is recorded as
			// prepared-2, prepared-3, ... after the first plain prepared.
			var prepared int
			if err = tx.QueryRow(ctx, `SELECT count(*) FROM mw3_events
   WHERE work_id=$1 AND epoch=$2 AND action LIKE 'prepared%'`, w.ID, w.Epoch).Scan(&prepared); err != nil {
				return err
			}
			action := "prepared"
			if prepared > 0 {
				action = fmt.Sprintf("prepared-%d", prepared+1)
			}
			if err = s.save(ctx, tx, w, "Coordinator", action, candidate, a.principal, nil); err != nil {
				return err
			}
		}
		return nil
	})
}

func (s *Store) requeueCandidate(ctx context.Context, tx pgx.Tx, d Work, detail string) error {
	var err error
	// Rebuild reviewed work ahead of unproven peers. Do not tie its
	// next attempt to a fresh batch or reuse any prior verdict.
	if d.Stage == "validation" || d.Stage == "approved" {
		d.RetestFirst, d.Isolated = true, true
	}
	// A requeue behind a predecessor that did not land ends the shared
	// attempt uncounted, so no inert attempt stays open.
	if err = s.endBatchAttempt(ctx, tx, d.Group); err != nil {
		return err
	}
	d.Group, d.HoldReviewLane = "", false
	d.Account, d.Machine, d.Harness, d.Model, d.Waiting = "", "", "", "", ""
	d.WaitingSince = nil
	d.TestWaitMS = 0
	d.TestAdmitted = nil
	d.Stage, d.Candidate, d.QueueAfter, d.QueueBase, d.Lane, d.Reason, d.Owner = "queued", "", 0, "", 0, detail, ""
	// The claim counter survives the requeue: if the epoch does not change
	// before the next early claim, its event action must stay unique.
	claims := d.EarlyClaims
	clearEarlyReview(&d, false)
	d.EarlyClaims = claims
	if err = tx.QueryRow(ctx, "SELECT clock_timestamp()").Scan(&d.Updated); err != nil {
		return err
	}
	if _, err = tx.Exec(ctx, "UPDATE mw3_work SET principal=NULL,expires=NULL WHERE id=$1", d.ID); err != nil {
		return err
	}
	if err = s.save(ctx, tx, d, "Coordinator", "requeued", detail, "", nil); err != nil {
		return err
	}
	return nil
}

// Inspect only the first lane. A later candidate normally has a different
// base while the changes ahead of it are still being tested.
const firstLane = `SELECT r.body,coalesce(r.principal,'') FROM mw3_work r WHERE r.project=$1 AND NOT (` + pausedSQL + `)` + inFlight + `
 ORDER BY (r.body->>'lane')::bigint,r.id LIMIT 1`

func (s *Store) FirstCandidate(ctx context.Context) (Work, error) {
	var w Work
	err := s.db.QueryRow(ctx, firstLane, s.project).Scan(&w, &w.scanPrincipal)
	if errors.Is(err, pgx.ErrNoRows) {
		return Work{}, nil
	}
	return w, err
}

// RequeueDiverged only discards pre-publication checks. Never interrupt
// a merge writer or apply a scan to a replacement assignment.
func (s *Store) RequeueDiverged(ctx context.Context, seen Work, main string) error {
	return pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error {
		if err := s.lockDispatch(ctx, tx); err != nil {
			return err
		}
		if err := s.checkPolicy(ctx, tx); err != nil {
			return err
		}
		var w Work
		var principal string
		err := tx.QueryRow(ctx, firstLane+" FOR UPDATE", s.project).Scan(&w, &principal)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		if main == "" || w.Candidate == "" || w.Base == "" || w.Base == main || w.Candidate == main ||
			w.ID != seen.ID || w.Epoch != seen.Epoch || w.Candidate != seen.Candidate || w.Base != seen.Base ||
			w.Head != seen.Head || w.Stage != seen.Stage || w.Group != seen.Group || w.Owner != seen.Owner ||
			principal != seen.scanPrincipal || w.Stage == "approved" || w.RehearsalBase != "" {
			return nil
		}
		var blocking bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT FROM mw3_work r WHERE r.project=$1
          AND ((r.body->>'queue_base'=$2 `+inFlight+`)
           OR (r.body->>'stage'='queued' AND r.body->>'stale_predecessor'=$2)))`, s.project, w.Candidate).Scan(&blocking); err != nil {
			return err
		}
		// unstableClear prevents a repair from acquiring a follower in the
		// first place. Count ready submissions behind that hold, even if the
		// conflict scanner already inspected them. A recovered verifier can
		// still carry the previous lease's candidate until it prepares its own.
		if !blocking && s.lanes > 1 && w.Stage == "verifying" && w.FailedGate != "" &&
			w.FailedGate == seen.FailedGate && w.Group == "" && principal != "" {
			err = tx.QueryRow(ctx, `SELECT EXISTS (
 SELECT FROM mw3_work e WHERE e.project=$1 AND e.id<>$2`+queuedReady+`
 AND e.principal IS NULL AND coalesce(e.body->>'head','')<>''
 AND coalesce(e.body->>'group','')='' AND coalesce(e.body->>'rehearsal_base','')='')
 AND EXISTS (SELECT FROM mw3_work v JOIN mw3_events p ON p.work_id=v.id
 WHERE v.id=$2 AND v.project=$1 AND v.expires>clock_timestamp()
 AND p.epoch=$3 AND p.principal=v.principal AND p.action LIKE 'prepared%' AND p.detail=$4)`,
				s.project, w.ID, w.Epoch, w.Candidate).Scan(&blocking)
			if err != nil {
				return err
			}
		}
		if !blocking {
			return nil
		}
		if w.Group != "" {
			var publishing bool
			if err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT FROM mw3_work WHERE project=$1 AND body->>'group'=$2 AND body->>'stage'='approved' AND principal IS NOT NULL)`, s.project, w.Group).Scan(&publishing); err != nil {
				return err
			}
			if publishing {
				return nil
			}
		}
		reason := fmt.Sprintf("Main changed to %s outside the queue. Rechecking the saved submissions on the new base.", main)
		if _, err := s.dissolve(ctx, tx, w, false, reason); err != nil {
			return err
		}
		if err := s.requeueCandidate(ctx, tx, w, reason); err != nil {
			return err
		}
		return s.invalidateDescendants(ctx, tx, w, w.Candidate, reason)
	})
}
