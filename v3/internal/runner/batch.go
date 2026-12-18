package runner

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"time"

	"mainworks.local/v3/internal/gitops"
	"mainworks.local/v3/internal/ledger"
)

// batchLimit is the most items that share one Test Runner candidate.
// Rehearsal projects always run individually. Native work in a migrated
// installation may batch. The ledger keeps resumed, source-check, repair
// and solo work apart, including as the leader.
func (p Project) batchLimit() int {
	if p.ReleaseStrategy != "adaptive" || len(p.RehearsalChecks) > 0 {
		return 1
	}
	if p.MaxBatchSize == 0 {
		return 4
	}
	return p.MaxBatchSize
}

// leaseCheck is how often a parallel batch review confirms its lease.
var leaseCheck = 5 * time.Second

// watchLease cancels a review of a shared candidate once the ledger revokes
// its assignment, for example when a sibling's failure isolated and requeued
// this member. Cancelling the job context kills the process group and the
// runner then releases the account slot. Only the assignment's own principal
// and epoch are compared, so a newer assignment is never affected. Read
// errors never cancel. The runner stops it before recording a verdict.
func watchLease(ctx context.Context, s *ledger.Store, a ledger.Assignment, cancel context.CancelFunc) {
	t := time.NewTicker(leaseCheck)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		if held, err := s.Holds(ctx, a); err == nil && !held && ctx.Err() == nil {
			fmt.Fprintf(os.Stderr, "Work %d lost assignment %d, stopping its review\n", a.ID, a.Epoch)
			cancel()
			return
		}
	}
}

// verifyGroup tests one combined candidate for several claimed items. Each
// member keeps its own review, validation, proofs and live check.
func (p Project) verifyGroup(ctx context.Context, s *ledger.Store, limit time.Duration, all []ledger.Assignment) (ledger.Result, error) {
	job, cancel := context.WithTimeout(ctx, limit)
	defer cancel()
	start := time.Now()
	heads := make([]string, len(all))
	for i, a := range all {
		heads[i] = a.Head
	}
	shared := ledger.Result{Outcome: "retry"}
	var included []bool
	var ids []string
	var err error
	shared.Base, err = p.Base(job)
	if err == nil {
		shared.Candidate, included, err = gitops.Combine(job, p.Repo, shared.Base, heads)
	}
	conflict := errors.Is(err, gitops.ErrConflict)
	if err == nil {
		first := -1
		for i, ok := range included {
			if ok {
				ids = append(ids, fmt.Sprint(all[i].ID))
				if first < 0 {
					first = i
				}
			}
		}
		combined := all[first]
		combined.Group = strings.Join(ids, ",")
		err = p.execute(job, combined, &shared)
	}
	if err != nil {
		shared.Detail += "\n" + err.Error()
	} else {
		shared.Outcome = "passed"
	}
	host, _ := os.Hostname()
	elapsed := time.Since(start).Round(time.Millisecond)
	results := make([]ledger.Result, len(all))
	for i, a := range all {
		r := shared
		r.Head = a.Head
		switch {
		case conflict || (included != nil && !included[i]):
			r.Outcome = "isolate"
			r.Detail = "Conflicts with the shared candidate. Requeued for an individual run.\n" + r.Detail
		case r.Outcome == "failed" && len(ids) > 1:
			// Never blame one member for a combined failure.
			r.Outcome = "isolate"
			r.Detail = "Shared candidate for work " + strings.Join(ids, ", ") + " failed. Requeued for an individual run.\n" + r.Detail
		}
		r.Detail = fmt.Sprintf("%s · %s · %s · base %s · submission %s · candidate %s\n%s", a.Owner, host, elapsed, r.Base, r.Head, r.Candidate, strings.TrimSpace(r.Detail))
		results[i] = r
		results[i].Detail = strings.ToValidUTF8(strings.ReplaceAll(r.Detail, "\x00", ""), "\ufffd")
	}
	// Isolate first. A later failure would otherwise revoke their leases.
	var errs error
	for _, isolate := range []bool{true, false} {
		for i, a := range all {
			if (results[i].Outcome == "isolate") == isolate {
				errs = errors.Join(errs, s.Finish(ctx, a, results[i]))
			}
		}
	}
	return results[0], errs
}

// releaseTag records the release of one work item on the publication target.
func (p Project) releaseTag(ctx context.Context, w ledger.Work) error {
	tag := fmt.Sprintf("mw-%d", w.ID)
	if len(p.RehearsalChecks) > 0 {
		tag = "rehearsal/" + w.Candidate + "/" + tag
	}
	if w.Repairs > 0 {
		tag += fmt.Sprintf("-repair-%d", w.Repairs)
	}
	if p.Remote != "" {
		return gitops.ReleaseRemote(ctx, p.Repo, p.Remote, w.Candidate, tag)
	}
	return gitops.Release(ctx, p.Repo, w.Candidate, tag)
}
