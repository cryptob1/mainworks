package runner

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"time"

	"mainworks.local/v3/internal/ledger"
)

// earlyEvidenceExit is the early review exit code that approves the change
// but asks for the Test Runner result of the same candidate before a final
// verdict. The ledger then keeps today's order for that candidate: the
// review runs again after the test, with the test report attached.
const earlyEvidenceExit = 85

// RunEarlyReview claims one prepared candidate whose Test Runner run is
// live and executes the independent Code Reviewer on it while the test
// runs, instead of after the test verdict. The verdict goes to
// FinishEarlyReview:
//
//   - exit 1 (a rejection naming a source finding) returns the item to its
//     Builder at once and cancels the running test through the released
//     test lease, which the lease watcher already polls.
//   - exit 0 records an approval bound to the exact candidate. It counts
//     only when the Test Runner later passes the same candidate; the ledger
//     then advances the item straight to validation without a second review
//     run.
//   - exit 85 records an approval that asks for the test evidence; the
//     candidate keeps today's order and the reviewer sees the test report
//     in the later review, exactly as before.
//
// The early review receives no MW_TEST_REPORT (the launcher instead sees
// MW_EARLY_REVIEW): it has no test result yet,
// which is the visible difference from a review stage request.
// Infrastructure faults and launch failures record no verdict and allow
// another reviewer attempt; after the attempt bound the candidate keeps
// today's order.
//
// Returns ledger.ErrBusy when nothing is eligible, so the dispatch loop
// treats it like an idle poll.
func (p Project) RunEarlyReview(ctx context.Context, s *ledger.Store) (ledger.Result, error) {
	if s == nil || !p.EarlyReview || !s.EarlyReview() {
		return ledger.Result{}, ledger.ErrBusy
	}
	// Machine placement follows the ordinary path exactly (step): a review
	// runs only on a host whose Machines entry admits the review stage and
	// counts against that host's slot limit. ErrBusy leaves the candidate
	// untouched, like any other dispatch poll.
	if p.Machines != "" {
		host, e := os.Hostname()
		if e != nil {
			return ledger.Result{}, e
		}
		machine, e := p.machine(host, "review")
		if e != nil {
			return ledger.Result{}, e
		}
		defer machine.Close()
	}
	a, err := s.ClaimEarlyReview(ctx, p.Lease(), "")
	if err != nil {
		return ledger.Result{}, err
	}
	r := ledger.Result{Outcome: "retry", Base: a.Base, Head: a.Head, Candidate: a.Candidate}
	// Factory Settings Build and Review switches apply to every new
	// reservation. Dispatch reads them from the ledger for each attempt,
	// exactly like step, so a reviewer role switched off is never used.
	if len(p.BuilderAccounts)+len(p.ReviewAccounts) > 0 {
		roles, e := s.Roles(ctx)
		if e != nil {
			// Inconclusive, no verdict, no blame, and no attempt consumed:
			// release the claim and defer the next dispatch by the backoff,
			// so idle polls do not burn the attempt bound on a transient
			// lookup failure and silently degrade the candidate.
			r.Detail += "\n" + e.Error()
			return r, s.ReleaseEarlyReview(ctx, a, r.Detail)
		}
		p.RolesOff = roles.Off
	}
	if p.AccountProbe != "" {
		if e := p.refresh(ctx); e != nil {
			fmt.Fprintln(os.Stderr, "Account refresh failed, using unexpired observations only")
		}
	}
	// The reviewer claims its account through the same reservation path as
	// a review stage run: the mapped reviewer alias is never one of the
	// item's Builders, registry role, health, budget and login-slot rules
	// apply, and the review executes with MW_ACCOUNT set. An empty pool
	// keeps the single-account behavior of the ordinary review.
	alias, slot, wait, err := p.reserve(ledger.Work{ID: a.Work.ID, Retries: a.Work.Retries,
		Stage: "review", Builders: a.Work.Builders})
	if err != nil {
		// A transient registry or probe error is inconclusive, no verdict,
		// no blame, and no attempt consumed: refund the claim and defer the
		// next dispatch by the backoff, like a reserve wait, so transient
		// errors cannot exhaust the attempt bound and silently skip the
		// candidate.
		r.Detail += "\n" + err.Error()
		return r, s.ReleaseEarlyReview(ctx, a, r.Detail)
	}
	if alias == "" && wait != "" {
		// No reviewer account is currently eligible: inconclusive, no
		// verdict, no blame, and no attempt consumed. Release the claim and
		// defer the next dispatch by the backoff, so a busy reviewer pool
		// never exhausts the attempt bound on consecutive idle polls.
		r.Detail += "\n" + wait
		return r, s.ReleaseEarlyReview(ctx, a, r.Detail)
	}
	// The login slot is held only for the duration of this review, like a
	// review stage run; it must never outlive the early verdict.
	if slot != nil {
		defer slot.Close()
	}
	a.Account = alias
	// Audit parity with an ordinary review claim: record the reserved alias
	// and the agent labels on the early claim's assigned event. A failure
	// here is a plain error before any verdict; the claim stays releasable.
	harness, model := "", ""
	if slot != nil {
		harness, model = slot.snapshot.Setup("reviewer")
	}
	if e := s.RecordEarlyReviewAccount(ctx, a, alias, harness, model); e != nil {
		return r, e
	}
	job, cancel := context.WithTimeout(ctx, time.Duration(p.Seconds)*time.Second)
	defer cancel()
	err = p.executeReserved(job, a, &r, slot)
	var ex *exec.ExitError
	if errors.As(err, &ex) && ex.ExitCode() == earlyEvidenceExit {
		// An approval that defers to the test evidence: no defect claim, no
		// verdict that can consume anything; the ledger keeps today's order.
		r.Outcome = "passed"
		r.WantsTestEvidence = true
		err = nil
	}
	if err != nil {
		r.Detail += "\n" + err.Error()
		// A canceled context means the early review was interrupted, not
		// failed: normalize to a retry without a verdict.
		if ctx.Err() != nil {
			r.Outcome = "retry"
		}
	} else {
		r.Outcome = "passed"
	}
	host, _ := os.Hostname()
	r.Detail = fmt.Sprintf("%s · %s · early review · base %s · submission %s · candidate %s\n%s",
		a.Owner, host, r.Base, r.Head, r.Candidate,
		strings.ToValidUTF8(strings.ReplaceAll(r.Detail, "\x00", ""), "�"))
	return r, s.FinishEarlyReview(ctx, a, r)
}
