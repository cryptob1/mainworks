package runner

import (
	"context"
	"errors"

	"mainworks.local/v3/internal/gitops"
	"mainworks.local/v3/internal/ledger"
)

// beforePreflightConflict lets tests move main after a Builder submitted and
// before its early conflict check. It does nothing in production.
var beforePreflightConflict = func() {}

// preflightConflict runs after a Builder submission was verified and before
// the configured Preflight. When main moved past the submission base it asks
// the trusted merge-tree check that the queued scan also uses whether the
// exact submission conflicts with current main, outside every ledger
// transaction. Only a genuine conflict, confirmed against an unchanged main,
// returns true: the caller skips the preflight and the ledger returns the
// exact submission to Builder rework with its paths and original base. A
// clean merge, an unchanged main or any Git fault returns false, so the full
// preflight still runs and alone decides. Rehearsal and audited work stays
// on its pinned base. See docs/premerge.md.
func (p Project) preflightConflict(ctx context.Context, a ledger.Assignment, r *ledger.Result) (bool, error) {
	if len(p.RehearsalChecks) > 0 || a.RehearsalBase != "" || a.ResumedFrom != "" || r.Head == "" || r.Base == "" {
		return false, nil
	}
	beforePreflightConflict()
	tip, err := p.Base(ctx)
	if err != nil {
		r.Detail += "\nEarly conflict check unavailable, running the full preflight: " + err.Error()
		return false, nil
	}
	if tip == r.Base {
		return false, nil
	}
	paths, err := gitops.Conflicts(ctx, p.Repo, tip, r.Head)
	if err == nil {
		r.Detail += "\nNo conflict with current main " + tip + ". Running the full preflight."
		return false, nil
	}
	if !errors.Is(err, gitops.ErrConflict) {
		r.Detail += "\nEarly conflict check unavailable, running the full preflight: " + err.Error()
		return false, nil
	}
	if again, err := p.Base(ctx); err != nil || again != tip {
		r.Detail += "\nMain moved during the early conflict check. Running the full preflight."
		return false, nil
	}
	// A rework item can still carry the Candidate of an earlier failed
	// merge or release. A Builder conflict never has a candidate, so the
	// ledger records the returned submission instead of refusing an
	// unexpected conflict and stranding the assignment.
	r.Candidate = ""
	r.Outcome = "conflict"
	return true, errors.New(ledger.ConflictReason(tip, r.Head, paths) +
		"\nOriginal submission base " + r.Base + ". The preflight was skipped: no check ran and nothing was accepted.")
}
