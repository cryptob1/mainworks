package gitops

import (
	"context"
	"strings"
)

// ChangedPaths lists every path that differs between two commits. A move
// reports its old and new path. A deletion reports the removed path.
func ChangedPaths(ctx context.Context, repo, base, candidate string) ([]string, error) {
	if err := bare(ctx, repo); err != nil {
		return nil, err
	}
	for _, id := range []string{base, candidate} {
		if err := commit(ctx, repo, id); err != nil {
			return nil, err
		}
	}
	out, err := git(ctx, repo, "diff-tree", "-r", "-z", "--no-renames", "--name-only", "--no-commit-id", base, candidate)
	if err != nil {
		return nil, err
	}
	var paths []string
	for _, name := range strings.Split(out, "\x00") {
		if name != "" {
			paths = append(paths, name)
		}
	}
	return paths, nil
}
