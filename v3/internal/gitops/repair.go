package gitops

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
)

// RepairStart describes a repair checkout after ReconcileRepair.
type RepairStart struct {
	// Head is the checkout HEAD, always the assigned base: the
	// reconciliation is staged, never committed, so the Builder's
	// submission stays one complete change directly on top of main.
	Head string
	// Tree is the staged reconciled tree after a clean merge. A
	// submission with exactly this tree adds no deliberate repair. It is
	// empty when nothing was applied or conflicts remain.
	Tree string
	// Conflicts lists paths the three-way merge could not resolve. They
	// keep unmerged index entries, and content conflicts carry standard
	// conflict markers labelled HEAD and the prior submission ID.
	Conflicts []string
}

// ReconcileRepair applies a prior accepted submission to a fresh repair
// checkout of base with a three-way merge. Normally the two lines of
// history share the submission base, so changes already on
// main merge cleanly, prior deletions stay deleted and newer main content
// is never replaced by stale files. HEAD stays at base with the result
// staged, so the first parent of the Builder's commit is current main.
// Conflicts are left in the checkout for the Builder, never resolved silently.
// A resumed repair calls it again on a fresh checkout of the same base.
func ReconcileRepair(ctx context.Context, repo, dir, base, prior, submittedOn string) (RepairStart, error) {
	r := RepairStart{Head: base}
	if err := bare(ctx, repo); err != nil {
		return r, err
	}
	for _, id := range []string{base, prior} {
		if err := commit(ctx, repo, id); err != nil {
			return r, err
		}
	}
	if !filepath.IsAbs(dir) {
		return r, errors.New("expected an absolute repair checkout path")
	}
	head, err := git(ctx, dir, "--git-dir=.git", "rev-parse", "--verify", "HEAD^{commit}")
	if err != nil {
		return r, err
	}
	if head != base {
		return r, errors.New("repair checkout is not at the assigned base")
	}
	if landed, err := ancestor(ctx, repo, prior, base); err != nil || landed {
		return r, err
	}
	if err = fetch(ctx, dir, repo, prior); err != nil {
		return r, err
	}
	if submittedOn != "" {
		if err = commit(ctx, repo, submittedOn); err != nil {
			return r, err
		}
		if shared, err := ancestor(ctx, repo, submittedOn, base); err != nil {
			return r, err
		} else if !shared {
			// After a history rewrite, merging from the last common ancestor
			// would also import unrelated changes from the retired main.
			if ok, err := ancestor(ctx, repo, submittedOn, prior); err != nil {
				return r, err
			} else if !ok {
				return r, errors.New("prior submission does not descend from its recorded base")
			}
			return stageMerge(ctx, dir, r, "merge-recursive", submittedOn, "--", "HEAD", prior)
		}
	}
	return squash(ctx, dir, prior, r)
}

func squash(ctx context.Context, dir, prior string, r RepairStart) (RepairStart, error) {
	return stageMerge(ctx, dir, r, "merge", "--squash", "--quiet", prior)
}

func stageMerge(ctx context.Context, dir string, r RepairStart, args ...string) (RepairStart, error) {
	_, err := git(ctx, dir, append([]string{"--git-dir=.git"}, args...)...)
	if exitOne(err) {
		names, e := gitOutput(ctx, dir, "", false, "--git-dir=.git", "diff", "--name-only", "--diff-filter=U", "-z")
		if e != nil {
			return r, e
		}
		for _, name := range strings.Split(string(names), "\x00") {
			if name != "" {
				r.Conflicts = append(r.Conflicts, name)
			}
		}
		if len(r.Conflicts) == 0 {
			return r, err
		}
		return r, nil
	}
	if err != nil {
		return r, err
	}
	r.Tree, err = git(ctx, dir, "--git-dir=.git", "write-tree")
	return r, err
}

// SameRepairTree reports whether a submitted commit has exactly the tree of
// the clean reconciliation, so it adds no deliberate repair edit.
func SameRepairTree(ctx context.Context, repo, head, tree string) (bool, error) {
	if err := commit(ctx, repo, head); err != nil {
		return false, err
	}
	got, err := git(ctx, repo, "rev-parse", "--verify", head+"^{tree}")
	if err != nil {
		return false, err
	}
	return got == tree, nil
}

// StageRepairResolutions stages conflicted paths that a resumed repair
// edited, once their recovered content no longer carries the markers of
// this reconciliation. Untouched conflicted paths must not be passed; paths
// that still carry markers keep their unmerged index entries for the
// Builder.
func StageRepairResolutions(ctx context.Context, dir, prior string, paths []string) error {
	if !filepath.IsAbs(dir) {
		return errors.New("expected an absolute repair checkout path")
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return err
	}
	defer root.Close()
	for _, name := range paths {
		data, err := root.ReadFile(name)
		if err == nil && hasRepairMarkers(string(data), prior) {
			continue
		}
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		if _, err = git(ctx, dir, "--git-dir=.git", "--literal-pathspecs", "add", "-A", "--", name); err != nil {
			return err
		}
	}
	return nil
}

// UnresolvedRepairPaths lists the given paths that still contain the
// conflict markers of reconciling prior in a submitted commit. A path
// absent from the commit is resolved.
func UnresolvedRepairPaths(ctx context.Context, repo, head, prior string, paths []string) ([]string, error) {
	if err := commit(ctx, repo, head); err != nil {
		return nil, err
	}
	if len(paths) == 0 {
		return nil, nil
	}
	out, err := git(ctx, repo, append([]string{"--literal-pathspecs", "ls-tree", "-r", "-z", head, "--"}, paths...)...)
	if err != nil {
		return nil, err
	}
	var left []string
	for _, entry := range strings.Split(out, "\x00") {
		meta, name, ok := strings.Cut(entry, "\t")
		fields := strings.Fields(meta)
		if !ok || len(fields) != 3 || fields[1] != "blob" {
			continue
		}
		data, err := git(ctx, repo, "cat-file", "blob", fields[2])
		if err != nil {
			return nil, err
		}
		if hasRepairMarkers(data, prior) {
			left = append(left, name)
		}
	}
	return left, nil
}

// hasRepairMarkers matches only the closing marker the three-way merge
// writes for this reconciliation, which names the prior submission. A
// resolution may legitimately contain other conflict marker examples.
func hasRepairMarkers(data, prior string) bool {
	closing := ">>>>>>> " + prior
	for _, line := range strings.Split(data, "\n") {
		if strings.TrimSuffix(line, "\r") == closing {
			return true
		}
	}
	return false
}
