package runner

import (
	"context"
	"errors"
	"strings"

	"mainworks.local/v3/internal/gitops"
	"mainworks.local/v3/internal/ledger"
)

var errCostWait = errors.New("waiting for predecessor before costly test")

func costlyMatch(paths []string, prefix string) bool {
	for _, path := range paths {
		if prefix != "" && (path == prefix || strings.HasPrefix(path, prefix+"/")) {
			return true
		}
	}
	return false
}

// Compare the integrated tree with its actual base, including deletions
// and both ends of moves. An unreadable diff cannot grant any approval.
// Fall back to ordinary verification when the cost is unknown.
func (p Project) holdCostly(ctx context.Context, s *ledger.Store, all []ledger.Assignment, base, candidate string) error {
	if !s.CostConfigured() || len(all) == 0 || all[0].QueueBase == "" {
		return nil
	}
	paths, err := gitops.ChangedPaths(ctx, p.Repo, base, candidate)
	if err != nil {
		return ctx.Err()
	}
	for _, prefix := range s.CostlyReviewPaths {
		if costlyMatch(paths, prefix) {
			held, err := s.HoldCostlyReview(ctx, all, base, candidate)
			if held {
				return errCostWait
			}
			if err != nil {
				return err
			}
			break
		}
	}
	if costlyMatch(paths, s.CostlyPath) {
		held, err := s.HoldCostly(ctx, all, base, candidate)
		if held {
			return errCostWait
		}
		return err
	}
	return nil
}
