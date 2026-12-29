package gitops

import (
	"context"
	"os"
)

// MoveScratch runs only in the fresh checkout populated by the checkpoint
// reader. The temporary commit never becomes a parent or enters the mirror.
// A conflict without both sides visible as text must stay on the old base.
func MoveScratch(ctx context.Context, repo, dir, old, next string) (string, []string, error) {
	if ok, err := ancestor(ctx, repo, old, next); err != nil {
		return "", nil, err
	} else if !ok {
		return "", nil, ErrConflict
	}
	run := func(args ...string) (string, error) { return git(ctx, dir, args...) }
	if _, err := run("add", "-f", "-A"); err != nil {
		return "", nil, err
	}
	tree, err := run("write-tree")
	if err != nil {
		return "", nil, err
	}
	scratch, err := run("commit-tree", tree, "-p", old, "-m", "Local checkpoint")
	if err != nil {
		return "", nil, err
	}
	if err = fetch(ctx, dir, repo, next); err != nil {
		return "", nil, err
	}
	if _, err = run("checkout", "--detach", "--force", next); err != nil {
		return "", nil, err
	}
	merged, err := squash(ctx, dir, scratch, RepairStart{Head: next})
	if err != nil {
		return "", nil, err
	}
	marker := ""
	for _, path := range merged.Conflicts {
		if !hasScratchConflict(dir, path, scratch) {
			return "", nil, ErrConflict
		}
		marker = scratch
	}
	if _, err = run("reset", "--mixed", "HEAD"); err != nil {
		return "", nil, err
	}
	return marker, merged.Conflicts, nil
}

func hasScratchConflict(dir, path, scratch string) bool {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return false
	}
	defer root.Close()
	info, err := root.Lstat(path)
	if err != nil || !info.Mode().IsRegular() {
		return false
	}
	data, err := root.ReadFile(path)
	return err == nil && hasRepairMarkers(string(data), scratch)
}
