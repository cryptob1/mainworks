package runner

import (
	"context"
	"errors"
	"fmt"
	"os/exec"
	"time"

	"mainworks.local/v3/internal/ledger"
)

// The declared staging acceptance contract: for every project that declares
// RequiredProofs with a ScenarioProducer, the suite runs once per exact
// deployed staging revision in a release — including combined releases,
// where every member shares the deployment identity minted when the release
// advanced from merged to released — after the Live adapter confirmed the
// served revision and before any item records Live. Concurrent and repeated
// requests for the same deployment reconcile through the ledger receipt
// instead of duplicating the per-deployment suite run. See
// docs/operations.md, "Staging acceptance on the deployed release".

const (
	// acceptancePoll bounds how often a member waits on another live
	// attempt's receipt.
	acceptancePoll = 2 * time.Second
	// acceptanceMaxWait bounds a duplicate request's wait when the
	// assignment carries no lease expiry to inherit.
	acceptanceMaxWait = 30 * time.Minute
	// acceptanceLeaseFloor keeps a takeover from racing a slow start.
	acceptanceLeaseFloor = time.Minute
)

// acceptanceLease is the expiry granted to a NEW claim, stored with the
// database clock when the claim is minted. It inherits the assignment's own
// lease so an interrupted Coordinator is taken over no later than the work
// lease itself. It never influences an existing owner's lease: takeover is
// decided against the stored expiry, never a contender's remaining budget.
func acceptanceLease(a ledger.Assignment) time.Duration {
	if a.Expires != nil {
		if d := time.Until(*a.Expires); d > acceptanceLeaseFloor {
			return d
		}
	}
	return acceptanceLeaseFloor + acceptanceMaxWait
}

// acceptanceBudget bounds the wait of a duplicate request on the same
// deployment.
func acceptanceBudget(a ledger.Assignment) time.Duration {
	if a.Expires != nil {
		if d := time.Until(*a.Expires); d > 0 && d < acceptanceMaxWait {
			return d
		}
	}
	return acceptanceMaxWait
}

// acceptanceExitClass names why a producer run did not prove the release.
// Genuine assertion failures (exit 1) settle a failed receipt for the
// deployment; every other class is a no-verdict outcome whose claim is
// released so a later attempt reruns fresh. Exit 75 stays the documented
// inconclusive signal; 77 reports a missing prerequisite or setup fault;
// 78 reports unavailable credentials or an external dependency.
func acceptanceExitClass(err error) string {
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		switch exit.ExitCode() {
		case 1:
			return "assertion"
		case 75:
			return "no-verdict"
		case 77:
			return "missing-prerequisite"
		case 78:
			return "unavailable-credentials"
		}
	}
	return "setup"
}

// confirmDrift marks a post-acceptance served observation that genuinely
// observed a different revision: the deployment moved during the suite.
type confirmDrift struct{ err error }

func (e confirmDrift) Error() string { return e.err.Error() }
func (e confirmDrift) Unwrap() error { return e.err }

// confirmNoVerdict marks a post-acceptance served observation that reached
// no verdict: the check was interrupted, unavailable, or exited without
// producing a valid receipt. It is never a failed assertion and never drift.
type confirmNoVerdict struct{ err error }

func (e confirmNoVerdict) Error() string { return e.err.Error() }
func (e confirmNoVerdict) Unwrap() error { return e.err }

// confirmClass names a confirmation error: "drift" only for a genuinely
// observed other revision, "no-verdict" for an inconclusive or unavailable
// check, and "" when the confirmation passed or the error type is not one
// of the classified confirmation failures (callers treat such an error as
// no verdict: it approves nothing and never settles a failed receipt).
func confirmClass(err error) string {
	var drift confirmDrift
	if errors.As(err, &drift) {
		return "drift"
	}
	var nv confirmNoVerdict
	if errors.As(err, &nv) {
		return "no-verdict"
	}
	return ""
}

// acceptanceSummary is the bounded, classified safe attention summary stored
// on a failed receipt: outcome class and deployment only. Raw producer or
// adapter output stays in the work event history and is never written to
// the receipt detail.
func acceptanceSummary(class string, a ledger.Assignment) string {
	return "outcome class " + class + ": the staging acceptance of deployment " + a.Deployment + " did not pass"
}

// stagingAcceptance runs or reconciles the declared staging acceptance suite
// for this exact deployed release. It returns the evidence the caller binds
// into the result, or an error. A genuine suite failure records a failed
// receipt for this deployment so sibling and retry requests fail without
// repeating the suite; an attempt that reached no verdict releases its claim
// so a later attempt reruns fresh. Nothing here ever fabricates success.
//
// confirm performs the trusted post-suite served-revision observation: it
// re-runs the declared Live adapter and re-reads the served revision after
// the producer exits, returning the revision it observed. A passed suite
// settles only after confirm also observes the exact revision, and a reused
// receipt is returned only after a fresh confirmation, so a revision that
// moved during the suite can never reach Live. Both observations — the
// pre-suite observation the release check already validated and the
// post-suite observation from confirm — are persisted on the receipt so the
// documented p24 verification can compare both SHAs with the release tag and
// the item's live event.
func (p Project) stagingAcceptance(ctx context.Context, s *ledger.Store, a ledger.Assignment, r *ledger.Result, confirm func() (string, error)) (*ledger.Evidence, error) {
	// Rows that deployed before the deployment binding existed, and direct
	// harness calls without a ledger, keep the per-assignment protected run.
	if s == nil || a.Deployment == "" {
		return p.protectedEvidence(ctx, a, r)
	}
	if confirm == nil {
		return nil, errors.New("staging acceptance needs the trusted post-suite served observation")
	}
	target, revision := ledger.StagingTarget, a.Candidate
	deadline := time.Now().Add(acceptanceBudget(a))
	for {
		receipt, lease, wait, err := s.ClaimAcceptance(ctx, target, a.Deployment, revision, a.Proofs, acceptanceLease(a))
		if err != nil {
			return nil, err
		}
		if wait {
			// Another live attempt owns the suite on this deployment. Wait
			// for its receipt instead of duplicating the run; if the owner's
			// stored lease expires first, the next claim takes over and
			// reruns fresh.
			if !time.Now().Before(deadline) {
				return nil, errors.New("timed out waiting for the staging acceptance of deployment " + a.Deployment + "; no verdict, nothing approved")
			}
			select {
			case <-ctx.Done():
				return nil, ctx.Err()
			case <-time.After(acceptancePoll):
			}
			continue
		}
		switch receipt.State {
		case "passed":
			// Safe reuse still needs a fresh served observation: the
			// deployment must serve this revision right now, after the
			// receipt was recorded. A moved revision is drift; an inconclusive
			// or unavailable check is no verdict and approves nothing.
			if _, err := confirm(); err != nil {
				if confirmClass(err) != "drift" {
					r.Detail += "\nStaging acceptance reuse reached no verdict: " + err.Error()
					return nil, err
				}
				r.Outcome = "failed"
				r.Detail += "\nStaging acceptance outcome class: drift\n" + err.Error()
				return nil, err
			}
			r.Detail += "\nReused the staging acceptance receipt for deployment " + a.Deployment
			return receipt.Evidence, nil
		case "failed":
			r.Outcome = "failed"
			r.Detail += "\nStaging acceptance already failed for deployment " + a.Deployment + "; not rerun on the same deployment.\n" + receipt.Detail
			return nil, fmt.Errorf("staging acceptance failed for deployment %s", a.Deployment)
		}
		// This request owns a fresh claim. Run the protected suite once.
		evidence, err := p.protectedEvidence(ctx, a, r)
		if err != nil {
			class := acceptanceExitClass(err)
			var drift producerDrift
			if errors.As(err, &drift) {
				// The producer's own served observation read a valid other
				// revision: the deployment moved, which is drift on the
				// failed receipt, not an outcome class setup fault.
				class = "drift"
			}
			if r.Outcome == "failed" {
				// A genuine failed assertion is settled for this deployment,
				// so siblings and retries fail without repeating its effects.
				if e := s.FinishAcceptance(ctx, target, a.Deployment, revision, lease, "failed", acceptanceSummary(class, a), revision, "", nil); e != nil {
					r.Detail += "\nRecording the failed acceptance receipt: " + e.Error()
				}
			} else if e := s.ReleaseAcceptance(ctx, target, a.Deployment, revision, lease); e != nil {
				// No verdict (inconclusive, missing prerequisite, setup fault,
				// unavailable credentials or external dependency): drop the
				// claim so the next request reruns fresh instead of waiting
				// for the lease or trusting a partial run.
				r.Detail += "\nReleasing the acceptance claim after a " + class + " attempt with no verdict: " + e.Error()
			}
			return nil, fmt.Errorf("protected scenario producer (outcome class %s): %w", class, err)
		}
		// The trusted post-suite observation decides the final class: the
		// deployment must still serve exactly this revision after the cases
		// ran. Only a genuinely observed other revision is drift; an
		// interrupted, unavailable or receipt-less check is no verdict and
		// keeps the existing released-stage semantics: no failed outcome, no
		// failed receipt, no rollback — the claim is released for a fresh run.
		observed, err := confirm()
		if err != nil {
			if confirmClass(err) != "drift" {
				if e := s.ReleaseAcceptance(ctx, target, a.Deployment, revision, lease); e != nil {
					r.Detail += "\nReleasing the acceptance claim after a no-verdict confirmation: " + e.Error()
				}
				r.Detail += "\nStaging acceptance reached no verdict after the suite: " + err.Error()
				return nil, err
			}
			r.Outcome = "failed"
			r.Detail += "\nStaging acceptance outcome class: drift\n" + err.Error()
			if e := s.FinishAcceptance(ctx, target, a.Deployment, revision, lease, "failed", acceptanceSummary("drift", a)+"\n"+err.Error(), revision, observed, nil); e != nil {
				r.Detail += "\nRecording the failed acceptance receipt: " + e.Error()
			}
			return nil, err
		}
		// The trusted coordinator binds the receipt to the exact deployment;
		// producers never learn the deployment token. The bound evidence is
		// validated with the ledger's own rules before completion is stored,
		// so refused evidence — a missing, blank or skipped proof — can never
		// leave a passed receipt behind.
		evidence.Deployment = a.Deployment
		if err := a.CheckEvidence(evidence); err != nil {
			if e := s.ReleaseAcceptance(ctx, target, a.Deployment, revision, lease); e != nil {
				r.Detail += "\nReleasing the acceptance claim after refused evidence: " + e.Error()
			}
			r.Detail += "\nStaging acceptance evidence refused: " + err.Error()
			return nil, fmt.Errorf("protected scenario producer (outcome class missing-prerequisite): refused acceptance evidence: %w", err)
		}
		// The passed receipt stores no raw producer or adapter output: the
		// bounded detail stays empty on success, and raw output remains in
		// the work event history only.
		if err := s.FinishAcceptance(ctx, target, a.Deployment, revision, lease, "passed", "", revision, observed, evidence); err != nil {
			return nil, err
		}
		return evidence, nil
	}
}
