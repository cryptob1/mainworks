package ledger

import (
	"context"
	"crypto/rand"
	"errors"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
)

// StagingTarget names the deployed staging environment in every acceptance
// receipt key. One Coordinator serves one staging environment per project,
// so the target is a constant, not operator input, and it can never be
// chosen by work, a producer or a gate.
const StagingTarget = "staging"

// acceptanceDetailLimit bounds the recorded failure summary. Producer output
// stays in the work event history; only this bounded attention summary is
// kept on the receipt.
const acceptanceDetailLimit = 4000

// Acceptance is the recorded staging acceptance receipt for one exact
// deployed release. State running means an attempt owns the run; passed
// holds the bound evidence; failed holds a bounded summary of a genuine
// failed suite. It is private ledger state and never appears in shared
// dashboard views.
type Acceptance struct {
	State    string
	Attempts int
	Evidence *Evidence
	Detail   string
	// ObservedPre and ObservedPost record the served revisions the trusted
	// Coordinator observed before the suite and after the suite on this
	// exact deployment. A receipt that proves completion carries both, and
	// p24 receipt verification compares both with the release tag and the
	// observed revisions in the item's live event.
	ObservedPre  string
	ObservedPost string
	Updated      time.Time
	// Expires is the owner-bound lease expiry recorded with the database
	// clock when the claim was minted. Live reports, evaluated inside the
	// same database transaction, whether that expiry is still in the future
	// according to the database clock. Only Live decides a takeover; a
	// later contender's own budget never shortens an owner's lease.
	Expires time.Time
	Live    bool
}

// receiptValid reports whether a passed receipt still proves exactly this
// deployment, revision and every declared proof with a genuine verdict. A
// stale, wrong, partial or skipped receipt is never reused: it is rerun.
func receiptValid(a Acceptance, deployment, revision string, proofs []string) bool {
	if a.State != "passed" || a.Evidence == nil {
		return false
	}
	e := a.Evidence
	if e.Revision != revision || e.Environment != "live" || e.Deployment != deployment {
		return false
	}
	// A recorded observation that does not match the key's revision means
	// the deployment moved around the suite: the receipt proves nothing.
	if a.ObservedPre != "" && a.ObservedPre != revision || a.ObservedPost != "" && a.ObservedPost != revision {
		return false
	}
	for _, name := range proofs {
		if skippedObservation(e.Passed[name]) || strings.TrimSpace(e.Passed[name]) == "" {
			return false
		}
	}
	return true
}

// acceptanceDetail sanitizes a receipt detail before it is stored: Postgres
// text rejects NUL bytes and invalid UTF-8, so the raw byte truncation at
// the limit (and any NUL in untrusted producer or adapter output) must be
// cleaned first. The result is always valid, NUL-free UTF-8 of at most
// acceptanceDetailLimit bytes, cut on a rune boundary.
func acceptanceDetail(detail string) string {
	detail = strings.ToValidUTF8(strings.ReplaceAll(detail, "\x00", ""), "\uFFFD")
	if len(detail) > acceptanceDetailLimit {
		detail = detail[:acceptanceDetailLimit]
		for len(detail) > 0 && !utf8.ValidString(detail) {
			detail = detail[:len(detail)-1]
		}
	}
	return detail
}

// ClaimAcceptance reconciles concurrent and repeated requests for the
// declared staging acceptance of one exact deployed release and returns:
//
//   - a passed receipt (reuse: the suite already ran on this deployment),
//   - a failed receipt (a genuine failure is already recorded for this
//     deployment, so effects are never repeated blindly), or
//   - a fresh claim (lease) with state running, after taking over a
//     receipt that is stale, partial, wrong or whose owner-bound lease
//     expiry (recorded with the database clock at claim time) has passed.
//
// wait reports that another live attempt owns the run. The caller waits
// bounded, then asks again; once the stored expiry passes, a later call
// takes over and reruns the suite fresh instead of trusting a partial
// attempt. The ttl only sizes the expiry granted to a NEW claim; it never
// shortens the lease an earlier owner already holds.
func (s *Store) ClaimAcceptance(ctx context.Context, target, deployment, revision string, proofs []string, ttl time.Duration) (receipt Acceptance, lease string, wait bool, err error) {
	if deployment == "" || revision == "" {
		return Acceptance{}, "", false, errors.New("an acceptance claim needs a deployment and revision")
	}
	err = pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, "SELECT pg_advisory_xact_lock(hashtext('mw3-acceptance'),hashtext($1::text||'/'||$2::text||'/'||$3::text||'/'||$4::text))",
			s.project, target, deployment, revision); err != nil {
			return err
		}
		var a Acceptance
		var owner string
		err := tx.QueryRow(ctx, `SELECT state,attempts,owner,evidence,detail,observed_pre,observed_post,updated,expires,expires > clock_timestamp() FROM mw3_staging_acceptance
 WHERE project=$1 AND target=$2 AND deployment=$3 AND revision=$4 FOR UPDATE`,
			s.project, target, deployment, revision).Scan(&a.State, &a.Attempts, &owner, &a.Evidence, &a.Detail, &a.ObservedPre, &a.ObservedPost, &a.Updated, &a.Expires, &a.Live)
		switch {
		case errors.Is(err, pgx.ErrNoRows):
			lease = rand.Text()
			receipt = Acceptance{State: "running", Attempts: 1}
			_, err = tx.Exec(ctx, `INSERT INTO mw3_staging_acceptance(project,target,deployment,revision,state,owner,attempts,updated,expires)
 VALUES($1,$2,$3,$4,'running',$5,1,clock_timestamp(),clock_timestamp()+make_interval(secs=>$6))`, s.project, target, deployment, revision, lease, int(ttl.Seconds()))
			return err
		case err != nil:
			return err
		}
		a.Attempts = max(a.Attempts, 1)
		switch {
		case a.State == "passed" && receiptValid(a, deployment, revision, proofs):
			receipt = a
		case a.State == "failed":
			receipt = a
		case a.State == "running" && a.Live:
			// The owner's own expiry, read with the database clock, still
			// holds. A contender with a shorter remaining budget waits; it
			// never takes over a live run.
			receipt = a
			wait = true
		default:
			// No receipt, a receipt that no longer matches its key or proofs,
			// or an interrupted attempt. Take over and run fresh; the old
			// owner's finish is rejected by its lease token.
			lease = rand.Text()
			receipt = Acceptance{State: "running", Attempts: a.Attempts + 1}
			_, err = tx.Exec(ctx, `INSERT INTO mw3_staging_acceptance(project,target,deployment,revision,state,owner,attempts,updated,expires)
 VALUES($1,$2,$3,$4,'running',$5,$6,clock_timestamp(),clock_timestamp()+make_interval(secs=>$7))
 ON CONFLICT(project,target,deployment,revision) DO UPDATE
 SET state='running',owner=$5,attempts=$6,updated=clock_timestamp(),expires=clock_timestamp()+make_interval(secs=>$7)`,
				s.project, target, deployment, revision, lease, receipt.Attempts, int(ttl.Seconds()))
			if err != nil {
				return err
			}
		}
		return nil
	})
	return receipt, lease, wait, err
}

// FinishAcceptance settles a claimed run. Only the current lease holder can
// settle; a taken-over or released claim returns ErrStale so a late result
// from an interrupted attempt is never trusted. observedPre and observedPost
// are the served revisions the trusted Coordinator observed before and after
// the suite on this deployment; a passed receipt stores both so receipt
// verification can compare them with the release observations.
func (s *Store) FinishAcceptance(ctx context.Context, target, deployment, revision, lease, state, detail, observedPre, observedPost string, evidence *Evidence) error {
	if state != "passed" && state != "failed" {
		return errors.New("an acceptance receipt settles only as passed or failed")
	}
	if state == "passed" && evidence == nil {
		return errors.New("a passed acceptance receipt needs its bound evidence")
	}
	if state == "passed" && (observedPre == "" || observedPre != revision || observedPost == "" || observedPost != revision) {
		return errors.New("a passed acceptance receipt needs both served observations of the exact deployed revision")
	}
	if detail = acceptanceDetail(detail); detail == "" && state == "failed" {
		detail = "outcome class: failed suite"
	}
	tag, err := s.db.Exec(ctx, `UPDATE mw3_staging_acceptance SET state=$5,owner='',evidence=$6,detail=$7,observed_pre=$8,observed_post=$9,updated=clock_timestamp()
 WHERE project=$1 AND target=$2 AND deployment=$3 AND revision=$4 AND state='running' AND owner=$10`,
		s.project, target, deployment, revision, state, evidence, detail, observedPre, observedPost, lease)
	if err != nil {
		return err
	}
	if tag.RowsAffected() != 1 {
		return ErrStale
	}
	return nil
}

// ReleaseAcceptance drops a claim whose run reached no verdict, for example
// an infrastructure fault or an interrupted attempt, so the next request
// reruns the suite fresh instead of waiting for the lease to expire or
// trusting anything partial.
func (s *Store) ReleaseAcceptance(ctx context.Context, target, deployment, revision, lease string) error {
	_, err := s.db.Exec(ctx, `DELETE FROM mw3_staging_acceptance
 WHERE project=$1 AND target=$2 AND deployment=$3 AND revision=$4 AND state='running' AND owner=$5`,
		s.project, target, deployment, revision, lease)
	return err
}
