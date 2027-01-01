package ledger

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"mainworks.local/v3/internal/diagnose"
)

// Early review starts the independent Code Reviewer on the exact prepared
// candidate at the same time as the Test Runner, instead of after it. It is
// a reversible Coordinator option, off by default, set with SetEarlyReview
// from the project's EarlyReview policy setting.
//
// The review stays an independent assignment with its own account rules:
//
//   - A rejection that names a source defect returns the item to its Builder
//     with the finding at once, clears the candidate and releases the test
//     run's lease, so the running test is cancelled and the lane frees.
//   - An approval is bound to that exact candidate and base. It counts only
//     once the required Test Runner result for the same candidate has
//     passed; the ledger then records the verdict and advances the item
//     straight to candidate validation. A reviewer that asks for the test
//     evidence keeps today's order for that candidate.
//   - No evidence is reused across candidates: a re-prepared candidate
//     invalidates any pending approval and any skip.
//   - Failure counting, slot rules and manual recovery are unchanged; the
//     early review adds no approval authority. It records the same events a
//     review stage run would, keyed by the same candidate.
//
// See docs/early-review.md.

// earlyReviewAttempts bounds reviewer attempts per candidate, so a faulting
// reviewer cannot loop forever; after the bound the candidate keeps today's
// order.
const earlyReviewAttempts = 3

// activeAssignmentSQL reports whether an assignment is active on the
// project: the ordinary row lease, or a live early review lease. The early
// lease lives only in the work body (early_lease/early_expires), not in
// mw3_work.expires, so PausedIdle and extendPolicy could otherwise swap the
// policy while an early Code Reviewer process is still running on the
// exact candidate the swap would re-bind. Used by PausedIdle and
// extendPolicy.
const activeAssignmentSQL = `SELECT EXISTS(SELECT FROM mw3_work WHERE project=$1
 AND (expires>clock_timestamp()
  OR (coalesce(body->>'early_lease','')<>'' AND (body->>'early_expires')::timestamptz>clock_timestamp())))`

// Early review state values stored on the work row for the current
// candidate.
const (
	earlyApproved = "approved" // pending; consumed only by a passed test of the same candidate
	earlyRejected = "rejected" // item already returned to its Builder
	earlyDeferred = "deferred" // reviewer asked for the test evidence: today's order
	earlySkipped  = "skipped"  // attempt bound reached: today's order
	earlyConsumed = "consumed" // approval counted after the test passed
)

// SetEarlyReview enables or disables early review dispatch. It must be set
// right after Open, before dispatch. The default is off, which keeps the
// original order: review starts only after the Test Runner passed.
func (s *Store) SetEarlyReview(on bool) { s.earlyReview = on }

// EarlyReview reports whether early review dispatch is enabled.
func (s *Store) EarlyReview() bool { return s.earlyReview }

// earlyReviewBackoff is how long an inconclusive early dispatch (no eligible
// reviewer account, role lookup failure) defers the next attempt, so a busy
// reviewer pool is not polled on every idle tick.
const defaultEarlyBackoff = 30 * time.Second

// SetEarlyReviewBackoff overrides the deferral applied after an
// inconclusive early dispatch. Tests use it to keep the backoff short.
func (s *Store) SetEarlyReviewBackoff(d time.Duration) {
	s.earlyMu.Lock()
	s.earlyBackoff = d
	s.earlyMu.Unlock()
}

// earlyDispatchReady reports whether the backoff after an inconclusive
// early dispatch has elapsed.
func (s *Store) earlyDispatchReady() bool {
	s.earlyMu.Lock()
	defer s.earlyMu.Unlock()
	return !time.Now().Before(s.earlyNotBefore)
}

// ReleaseEarlyReview cancels a claimed early review without recording a
// verdict and without consuming an attempt: the reviewer pool was busy (the
// reservation returned a wait) or the reviewer role lookup failed. It
// refunds the claim's attempt, clears the lease so the next dispatch can
// claim again, and defers the next dispatch by the backoff, so idle polls
// do not spin on a busy pool.
func (s *Store) ReleaseEarlyReview(ctx context.Context, a Assignment, detail string) error {
	s.earlyMu.Lock()
	backoff := s.earlyBackoff
	if backoff <= 0 {
		backoff = defaultEarlyBackoff
	}
	s.earlyNotBefore = time.Now().Add(backoff)
	s.earlyMu.Unlock()
	return pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error {
		if err := s.lockDispatch(ctx, tx); err != nil {
			return err
		}
		var w Work
		err := tx.QueryRow(ctx, `SELECT body FROM mw3_work WHERE project=$1 AND id=$2 FOR UPDATE`, s.project, a.ID).Scan(&w)
		if err != nil {
			return err
		}
		// The release must come from the live early review lease, like a
		// verdict.
		if a.principal == "" || w.EarlyLease == "" || w.EarlyLease != a.principal || w.Epoch != a.Epoch {
			return ErrStale
		}
		var now time.Time
		if err := tx.QueryRow(ctx, "SELECT clock_timestamp()").Scan(&now); err != nil {
			return err
		}
		w.Updated = now
		principal := w.EarlyLease
		if w.EarlyAttempts > 0 {
			// A wait or a role lookup failure consumed no attempt: a busy
			// reviewer pool must never exhaust the bound and silently
			// degrade the candidate to today's order.
			w.EarlyAttempts--
		}
		w.EarlyLease, w.EarlyOwner = "", ""
		w.EarlyExpires, w.EarlyStarted = nil, nil
		// One event per distinct wait reason, like the claim's "waiting"
		// path: repeated polls record nothing until the reason changes. The
		// action carries the claim count, because a wait reason can change
		// within one epoch (a reserve wait, then a role-lookup failure) and
		// events are unique per (work, epoch, action); EarlyClaims is never
		// refunded, so the key stays unique for every wait of this epoch.
		var last string
		if err := tx.QueryRow(ctx, `SELECT coalesce((SELECT detail FROM mw3_events
   WHERE work_id=$1 AND epoch=$2 AND action LIKE 'early-review-wait-%' ORDER BY id DESC LIMIT 1),'')`, w.ID, w.Epoch).Scan(&last); err != nil {
			return err
		}
		if last != detail {
			action := fmt.Sprintf("early-review-wait-%d", w.EarlyClaims)
			if err := s.recordEarlyEvent(ctx, tx, &w, principal, "Coordinator", action, detail, nil); err != nil {
				return err
			}
		}
		return s.saveQuiet(ctx, tx, w)
	})
}

// earlyBusy reports whether the row's early review lease is still held by a
// live reviewer assignment.
func earlyBusy(w Work, now time.Time) bool {
	return w.EarlyLease != "" && w.EarlyExpires != nil && now.Before(*w.EarlyExpires)
}

// clearEarlyReview resets the per-candidate early review state. failed
// moves the review minutes recorded for the discarded candidate into the
// item's wasted total when the candidate's own test then failed. A rejected
// candidate's test never failed, so its rejection clears with failed=false
// and records saved test minutes instead (FinishEarlyReview).
func clearEarlyReview(w *Work, failed bool) {
	if failed && w.EarlySeconds > 0 {
		w.EarlyWastedSeconds += w.EarlySeconds
	}
	w.EarlyReview, w.EarlyCandidate, w.EarlyBase = "", "", ""
	w.EarlyLease, w.EarlyOwner = "", ""
	w.EarlyExpires, w.EarlyStarted = nil, nil
	w.EarlySeconds, w.EarlyAttempts, w.EarlyClaims = 0, 0, 0
}

// earlyReviewMinutes formats recorded review seconds as plain minutes for
// event details.
func earlyReviewMinutes(seconds float64) string {
	return fmt.Sprintf("%.1f min", seconds/60)
}

// recentTestSeconds estimates a typical Test Runner runtime for the
// project from the recently recorded per-item durations (the
// last_test_seconds Finish stores for completed verifying attempts). It is
// the fallback for an early rejection of an item on its first test run,
// which has no recorded duration of its own. Returns 0 when the project
// has no recorded test duration yet.
func recentTestSeconds(ctx context.Context, tx pgx.Tx, project string) (float64, error) {
	var avg float64
	err := tx.QueryRow(ctx, `SELECT coalesce(avg(d),0) FROM (
   SELECT (body->>'last_test_seconds')::float8 AS d FROM mw3_work
   WHERE project=$1 AND (body->>'last_test_seconds') IS NOT NULL
     AND (body->>'last_test_seconds')::float8 > 0
   ORDER BY id DESC LIMIT 10) t`, project).Scan(&avg)
	return avg, err
}

// ClaimEarlyReview selects one prepared candidate whose Test Runner run is
// live and hands it to an independent Code Reviewer without waiting for the
// test verdict. account may be empty; a mapped reviewer account must never
// be one of the item's Builders, like a review stage claim. The claim holds
// a separate bounded lease in the work body, so it never touches the test
// run's own lease, epoch or slot. Returns ErrBusy when nothing is eligible.
func (s *Store) ClaimEarlyReview(ctx context.Context, ttl time.Duration, account string) (Assignment, error) {
	if ttl <= 0 || !s.earlyReview {
		return Assignment{}, ErrBusy
	}
	// An inconclusive dispatch deferred the next attempt: stay idle until
	// the backoff elapses instead of polling a busy reviewer pool.
	if !s.earlyDispatchReady() {
		return Assignment{}, ErrBusy
	}
	var a Assignment
	err := pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error {
		if err := s.lockDispatch(ctx, tx); err != nil {
			return err
		}
		if err := s.checkPolicy(ctx, tx); err != nil {
			return err
		}
		// An operator pause stops every new assignment, early review
		// included: the ordinary claim paths enforce it through
		// availableWork `AND NOT (pausedSQL)`, and this path must not
		// dispatch a Code Reviewer (or record its rejection) while the
		// project is paused. Evaluated inside the claim transaction under
		// lockDispatch, so a concurrent pause can never slip past it.
		var paused bool
		if err := tx.QueryRow(ctx, pausedSQL, s.project).Scan(&paused); err != nil {
			return err
		}
		if paused {
			return ErrBusy
		}
		var now time.Time
		if err := tx.QueryRow(ctx, "SELECT clock_timestamp()").Scan(&now); err != nil {
			return err
		}
		err := tx.QueryRow(ctx, `SELECT body FROM mw3_work WHERE project=$1
 AND body->>'stage'='verifying'
 AND coalesce(body->>'group','')=''
 AND coalesce(body->>'attention','')=''
 AND coalesce(body->>'candidate','')<>''
 AND coalesce(body->>'base','')<>''
 AND coalesce(body->>'early_review','')=''
 AND (coalesce(body->>'early_lease','')='' OR
      (body->>'early_expires')::timestamptz < $2::timestamptz)
 AND coalesce((body->>'early_attempts')::int,0) < $4
 AND principal IS NOT NULL AND expires>clock_timestamp()
 AND NOT (coalesce($3,'')<>'' AND body->'builders' ? $3)
 ORDER BY id LIMIT 1 FOR UPDATE SKIP LOCKED`, s.project, now, account, earlyReviewAttempts).Scan(&a.Work)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrBusy
		}
		if err != nil {
			return err
		}
		a.Work.EarlyLease = rand.Text()
		a.Work.EarlyOwner = account
		expires := now.Add(ttl)
		a.Work.EarlyExpires = &expires
		// The attempt timer restarts per reviewer attempt, so a faulted
		// attempt never re-counts the minutes of the attempts before it.
		started := now
		a.Work.EarlyStarted = &started
		a.Work.EarlyAttempts++
		// Claims are never refunded (a released wait refunds only the
		// attempt), so the claim event action stays unique per epoch.
		a.Work.EarlyClaims++
		a.Work.EarlyCandidate = a.Work.Candidate
		a.Work.EarlyBase = a.Work.Base
		// Claim context parity with the ordinary review claim in ledger.go:
		// the latest Code Reviewer rejection, the accepted Builder preflight
		// handoff, and the late findings this reviewer has not confirmed yet.
		// Without these, a consumed approval would advance the item past a
		// review that never saw its prior rejection or the handed-off
		// findings, changing the reviewer evidence and delivery rules.
		if err = tx.QueryRow(ctx, `SELECT coalesce((SELECT detail FROM mw3_events
   WHERE work_id=$1 AND actor='Code Reviewer' AND action='failed'
   ORDER BY epoch DESC, id DESC LIMIT 1),'')`, a.Work.ID).Scan(&a.PreviousReview); err != nil {
			return err
		}
		var preflight []byte
		if err = tx.QueryRow(ctx, `SELECT b.result->'successful_preflight' FROM mw3_events b
   WHERE b.work_id=$1 AND b.actor='Builder' AND b.action='passed' AND b.stage='queued'
     AND b.result->'successful_preflight' IS NOT NULL
   ORDER BY b.epoch DESC, b.id DESC LIMIT 1`, a.Work.ID).Scan(&preflight); errors.Is(err, pgx.ErrNoRows) {
			err = nil
		} else if err == nil {
			// The same identity and bounds checks as the ordinary claim: the
			// handoff must name this exact base, revision and policy.
			var success PreflightSuccess
			if json.Unmarshal(preflight, &success) == nil && success.Policy == s.policyForReport() &&
				success.Base == a.Work.Base && success.Revision == a.Work.Head &&
				len(success.Summary) <= 2048 && len(success.Excerpt) <= 1536 {
				a.ReviewPreflight = &success
			}
		}
		if err != nil {
			return err
		}
		a.project = s.project
		if a.LateFindings, err = s.pendingFindings(ctx, tx, a.Work.ID, "Code Reviewer"); err != nil {
			return err
		}
		if err := tx.QueryRow(ctx, "SELECT clock_timestamp()").Scan(&a.Updated); err != nil {
			return err
		}
		if err := s.save(ctx, tx, a.Work, "Coordinator", fmt.Sprintf("early-review-%d", a.Work.EarlyClaims),
			fmt.Sprintf("Early review of candidate %s starts while the Test Runner runs", a.Work.Candidate), "", nil); err != nil {
			return err
		}
		// The reviewer executes with the review stage contract on the exact
		// prepared candidate. The row itself stays in verifying under the
		// Test Runner's lease.
		a.Stage = "review"
		a.Owner = "Code Reviewer"
		a.principal = a.Work.EarlyLease
		a.project = s.project
		a.TestReport = ""
		a.Early = true
		return nil
	})
	if err != nil {
		return Assignment{}, err
	}
	return a, nil
}

// FinishEarlyReview records an early review verdict. The work row stays
// under the Test Runner's lease the whole time; only a rejection that names
// a source defect changes it, ending the item's test run at once and
// freeing the lane. An approval is recorded as the review evidence for that
// exact candidate and consumed only by a later passed Test Runner result for
// the same candidate. Everything else clears the lease and lets another
// reviewer attempt run, or today's order after the attempt bound.
func (s *Store) FinishEarlyReview(ctx context.Context, a Assignment, r Result) error {
	return pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error {
		if err := s.lockDispatch(ctx, tx); err != nil {
			return err
		}
		var w Work
		var testExpires *time.Time
		err := tx.QueryRow(ctx, `SELECT body, expires FROM mw3_work WHERE project=$1 AND id=$2 FOR UPDATE`, s.project, a.ID).Scan(&w, &testExpires)
		if err != nil {
			return err
		}
		var now time.Time
		if err := tx.QueryRow(ctx, "SELECT clock_timestamp()").Scan(&now); err != nil {
			return err
		}
		// The verdict must come from the live early review lease for this
		// exact candidate, on the row's current epoch. An epoch change, a
		// re-prepared candidate or an expired lease makes the verdict stale.
		if a.principal == "" || w.EarlyLease == "" || w.EarlyLease != a.principal ||
			w.Epoch != a.Epoch || w.Stage != "verifying" || w.Candidate == "" ||
			r.Candidate != w.Candidate || r.Base != w.Base || r.Head != w.Head {
			return ErrStale
		}
		if !earlyBusy(w, now) {
			return ErrStale
		}
		// Verdict events and the row carry the verdict time, never the
		// claim time.
		w.Updated = now
		spent := 0.0
		if w.EarlyStarted != nil {
			spent = now.Sub(*w.EarlyStarted).Seconds()
		}
		actor := "Code Reviewer"
		// The lease principal that produced this verdict: snapshot it before
		// any branch clears the lease, so the event stays bound to the
		// reviewer assignment.
		principal := a.principal
		// A launched early request records what it did with the late findings
		// it was offered, exactly like Finish does for any launched outcome:
		// only an acknowledgement of the exact receipt confirms delivery.
		if err := s.storeDelivery(ctx, tx, a, "Code Reviewer", r.Findings); err != nil {
			return err
		}
		switch r.Outcome {
		case "passed":
			detail := strings.TrimSpace(r.Detail)
			if r.WantsTestEvidence {
				// The reviewer asks for the Test Runner result of this
				// candidate: keep today's order, no approval is recorded.
				w.EarlyReview = earlyDeferred
				w.EarlySeconds += spent
				w.EarlyLease, w.EarlyOwner = "", ""
				w.EarlyExpires = nil
				w.Launches, w.LaunchNote = nil, ""
				if err := s.recordEarlyEvent(ctx, tx, &w, principal, actor, "early-deferred",
					"Early review asked for the test evidence; keeping the review after the Test Runner for this candidate", &r); err != nil {
					return err
				}
				return s.saveQuiet(ctx, tx, w)
			}
			// Record the approval with the review verdict it is: one review
			// event, bound to this exact candidate, counted only after the
			// required Test Runner result for the same candidate passed.
			w.EarlyReview = earlyApproved
			w.EarlySeconds += spent
			w.EarlyLease, w.EarlyOwner = "", ""
			w.EarlyExpires = nil
			w.Launches, w.LaunchNote = nil, ""
			if detail != "" {
				r.Detail = detail
			}
			if err := s.recordEarlyEvent(ctx, tx, &w, principal, actor, "early-approved",
				fmt.Sprintf("Approved candidate %s; it counts once the Test Runner passes the same candidate (%s of review)", w.Candidate, earlyReviewMinutes(spent)), &r); err != nil {
				return err
			}
			return s.saveQuiet(ctx, tx, w)
		case "failed":
			// A rejection must name a concrete source finding; it does not
			// depend on the test result. Return the item to its Builder with
			// the finding now, on the same terms as a review stage failure:
			// one charged failure, the review gate hold, the rejection
			// record, and the test run cancelled by releasing its lease.
			detail := strings.TrimSpace(r.Detail)
			if detail == "" {
				return errors.New("early review rejection without a finding")
			}
			from := "review"
			w.record("failed")
			// The saved test minutes: the remaining Test Runner runtime the
			// rejection avoids, estimated from a test duration minus the
			// seconds already spent in this run, and bounded above by the
			// unexpired test lease — the run cannot be avoided for longer
			// than it could still run. The duration estimate uses the item's
			// recorded last test duration when it has one; on a first test
			// run it falls back to the recent recorded Test Runner durations
			// of the project (recentTestSeconds). With no recorded duration
			// anywhere the unexpired lease remainder is stored as the value,
			// an explicit upper bound; the rejection event records which
			// source produced the estimate. See docs/early-review.md.
			elapsed := 0.0
			if w.TestStarted != nil {
				elapsed = now.Sub(*w.TestStarted).Seconds()
			}
			var duration float64
			var sourceName string
			if w.LastTestSeconds > 0 {
				duration, sourceName = w.LastTestSeconds, "the item's recorded last test duration"
			} else if avg, err := recentTestSeconds(ctx, tx, s.project); err != nil {
				return err
			} else if avg > 0 {
				duration, sourceName = avg, "recent recorded test durations of the project"
			}
			var saved float64
			if duration > 0 {
				saved = duration - elapsed
				if saved < 0 {
					saved = 0
				}
				if testExpires != nil && testExpires.After(now) {
					if ceiling := testExpires.Sub(now).Seconds(); saved > ceiling {
						saved = ceiling
					}
				}
			} else if testExpires != nil && testExpires.After(now) {
				// No recorded duration anywhere: the unexpired lease remainder
				// is an explicit upper bound on the avoided runtime, stored
				// and reported as such.
				saved = testExpires.Sub(now).Seconds()
				sourceName = "the unexpired test lease, an explicit upper bound (no recorded test duration)"
			}
			w.EarlySavedSeconds += saved
			if sourceName != "" {
				detail += fmt.Sprintf("\nSaved Test Runner estimate: %.0fs from %s", saved, sourceName)
			}
			w.Launches, w.LaunchNote = nil, ""
			clearEarlyReview(&w, false)
			w.EarlyReview = earlyRejected
			w.Stage, w.Candidate, w.Group = "rework", "", ""
			// Like the ordinary review stage failure, a rejection clears any
			// suspect mark recorded for the discarded candidate.
			w.Suspect = ""
			// Same terms as a review stage failure: the Test Runner's lease
			// is released and the row is unowned, so the Builder's next
			// claim is a normal assignment, never a charged recovery.
			w.Owner = ""
			w.Reason = "The Code Reviewer rejected the candidate while the Test Runner ran.\n" + detail
			w.QueueBase, w.QueueAfter, w.Lane, w.StalePredecessor = "", 0, 0, ""
			if w.FailedGate != "validation" {
				w.FailedGate = from
			}
			if w.Head != "" {
				w.LastFailure = &FailureProvenance{Stage: from, Actor: actor, Head: w.Head}
			}
			w.noteRejection(from, "failed", w.Head)
			if _, err := tx.Exec(ctx, "UPDATE mw3_work SET principal=NULL,expires=NULL WHERE id=$1", w.ID); err != nil {
				return err
			}
			if err := s.recordEarlyEvent(ctx, tx, &w, principal, actor, "failed", detail, &r); err != nil {
				return err
			}
			if err := s.saveQuiet(ctx, tx, w); err != nil {
				return err
			}
			// The rejected candidate never lands: every follower bound to it
			// is requeued once on the new base, like the ordinary review
			// stage failure, so no lane keeps testing a discarded commit.
			return s.invalidateDescendants(ctx, tx, w, r.Candidate,
				fmt.Sprintf("Expected predecessor work %d was rejected during its early review. Requeued for verification on the new base; not a defect.", w.ID))
		case "retry", "slot", "base-moved", "waiting", "attention":
			// Infrastructure or inconclusive: no verdict, no blame. Release
			// the lease so another reviewer attempt can start; after the
			// attempt bound the candidate keeps today's order. The minutes
			// spent stay recorded on the candidate, so a later test failure
			// still reports the review time it consumed.
			w.EarlySeconds += spent
			w.EarlyLease, w.EarlyOwner = "", ""
			w.EarlyExpires = nil
			// Launch bookkeeping parity with the review stage in Finish: only a
			// validated launch code classifies a retry, with one of the fixed
			// notes, and a faulting alias joins the launch memory so the next
			// attempt prefers other accounts.
			if !diagnose.ValidLaunchCode(r.Launch) {
				r.Launch = ""
			}
			if r.Launch == "" || (r.LaunchNote != AlternateNote && r.LaunchNote != NoAlternateNote) {
				r.LaunchNote = ""
			}
			w.LaunchNote = r.LaunchNote
			if a.Account != "" {
				w.Launches = slices.DeleteFunc(w.Launches, func(alias string) bool { return alias == a.Account })
				if r.Launch != "" {
					w.Launches = append(w.Launches, a.Account)
					if len(w.Launches) > 8 {
						w.Launches = w.Launches[len(w.Launches)-8:]
					}
				}
			}
			if w.EarlyAttempts >= earlyReviewAttempts {
				// Keep the review seconds already spent on the faulted attempts:
				// if this candidate's test then fails, the ordinary Finish
				// failure path (clearEarlyReview with failed=true) moves them
				// into EarlyWastedSeconds. Dropping them here would under-report
				// the waste for that candidate.
				claims := w.EarlyClaims
				kept := w.EarlySeconds
				candidate := w.EarlyCandidate
				base := w.EarlyBase
				clearEarlyReview(&w, false)
				w.EarlyClaims, w.EarlySeconds = claims, kept
				w.EarlyCandidate, w.EarlyBase = candidate, base
				w.EarlyReview = earlySkipped
				if err := s.recordEarlyEvent(ctx, tx, &w, principal, "Coordinator", "early-skipped",
					"Early review gave up after repeated faults; keeping the review after the Test Runner for this candidate", nil); err != nil {
					return err
				}
				return s.saveQuiet(ctx, tx, w)
			}
			if err := s.recordEarlyEvent(ctx, tx, &w, principal, actor, fmt.Sprintf("early-review-%d-fault", w.EarlyClaims), r.Detail, &r); err != nil {
				return err
			}
			return s.saveQuiet(ctx, tx, w)
		default:
			return fmt.Errorf("unexpected early review outcome %q", r.Outcome)
		}
	})
}

// RecordEarlyReviewAccount appends the reserved reviewer alias to the early
// claim's assigned event and records the agent record (harness, model), the
// audit an ordinary review claim writes at claim time. The early path
// reserves its alias after the claim, so this runs between reservation and
// execution, only from the live early review lease; a lost lease records
// nothing.
func (s *Store) RecordEarlyReviewAccount(ctx context.Context, a Assignment, alias, harness, model string) error {
	if alias == "" {
		return nil
	}
	return pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error {
		var w Work
		err := tx.QueryRow(ctx, `SELECT body FROM mw3_work WHERE project=$1 AND id=$2 FOR UPDATE`, s.project, a.ID).Scan(&w)
		if err != nil {
			return err
		}
		if w.EarlyLease == "" || w.EarlyLease != a.principal || w.Epoch != a.Epoch {
			return nil
		}
		_, err = tx.Exec(ctx, `UPDATE mw3_events SET detail=detail||$3, agent=$4
   WHERE work_id=$1 AND epoch=$2 AND action=$5`, a.ID, a.Epoch,
			fmt.Sprintf("\n· Reserved alias %s", alias),
			AgentRecord{Harness: AgentLabel(harness), Model: AgentLabel(model)},
			fmt.Sprintf("early-review-%d", a.Work.EarlyClaims))
		return err
	})
}

// recordEarlyEvent inserts the review event with the review stage key, so
// the history shows the verdict on the review gate for this candidate.
func (s *Store) recordEarlyEvent(ctx context.Context, tx pgx.Tx, w *Work, principal, actor, action, detail string, r *Result) error {
	_, err := tx.Exec(ctx, `INSERT INTO mw3_events(work_id,at,actor,action,stage,detail,epoch,principal,result)
 VALUES ($1,$2,$3,$4,'review',$5,$6,$7,$8)`, w.ID, w.Updated, actor, action, detail, w.Epoch, principal, r)
	return err
}

// saveQuiet updates the work body without recording an event; the early
// review event for the same change is inserted by recordEarlyEvent. The
// dashboard stamp moves in the same transaction, so shared views see the
// visible stage change immediately.
func (s *Store) saveQuiet(ctx context.Context, tx pgx.Tx, w Work) error {
	if _, err := tx.Exec(ctx, "UPDATE mw3_work SET body=$1 WHERE id=$2", w, w.ID); err != nil {
		return err
	}
	return s.changed(ctx, tx)
}
