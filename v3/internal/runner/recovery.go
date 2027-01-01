package runner

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"syscall"
	"time"

	"mainworks.local/v3/internal/diagnose"
	"mainworks.local/v3/internal/gitops"
	"mainworks.local/v3/internal/ledger"
)

// An active marker points at a complete checkout, even if the Coordinator dies.
// Otherwise the saved edits are authoritative and the tree can be discarded.
type checkpoint struct {
	Brief, Base, Reason string
	Epoch               int64  `json:",omitempty"`
	ScratchConflict     string `json:",omitempty"`
	Active              bool
	Edits               []edit
	// Binding is set only for BuilderSnapshots projects. It names the
	// assignment whose scratch export may supply the edits.
	Restored string          `json:",omitempty"`
	Binding  *scratchBinding `json:",omitempty"`
	// Note is a fixed, count-only report of the latest snapshot restore.
	Note string `json:",omitempty"`

	// Prior is the accepted submission a repair reconciled onto Base with a
	// three-way merge, staged on top of Base. Start is the repair checkout
	// HEAD, which equals Base. Tree is the clean reconciled tree a repair
	// must change. Conflicts lists paths the merge left for the Builder.
	// Snapshot records the reconciled checkout before saved edits return,
	// in the private objects directory beside the marker.
	Prior, PriorBase, Start, Tree, Snapshot string   `json:",omitempty"`
	Conflicts                               []string `json:",omitempty"`
}

type edit struct {
	Name string
	Mode os.FileMode  // zero denotes a deletion
	Data []byte       `json:",omitempty"`
	Ref  *baseRefEdit `json:",omitempty"`
}

func (p Project) recovery(id int64) string {
	return filepath.Join(filepath.Clean(p.Repo)+".mw-recovery", fmt.Sprint(id))
}

func (c checkpoint) save(root string) error {
	data, err := json.Marshal(c)
	if err != nil {
		return err
	}
	tmp := filepath.Join(root, "next")
	if err = os.WriteFile(tmp, data, 0600); err != nil {
		return err
	}
	return os.Rename(tmp, filepath.Join(root, "checkpoint.json"))
}

func (p Project) prepare(ctx context.Context, a ledger.Assignment) (checkpoint, bool, error) {
	root := p.recovery(a.ID)
	tree := filepath.Join(root, "tree")
	var c checkpoint
	if err := os.MkdirAll(root, 0700); err != nil {
		return c, false, err
	}
	// The ledger provides the original title and criteria on every attempt.
	// A new repair after an accepted submission must start a new checkpoint.
	brief := fmt.Sprintf("%x", sha256.Sum256([]byte(a.Title+"\x00"+a.Criteria+"\x00"+a.Head)))
	b, err := os.ReadFile(filepath.Join(root, "checkpoint.json"))
	if err == nil {
		err = json.Unmarshal(b, &c)
	}
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return c, false, err
	}
	resume := c.Brief == brief
	if !resume || a.RehearsalBase != "" {
		base, err := p.Base(ctx)
		if err != nil {
			return c, false, err
		}
		if a.RehearsalBase != "" && (base != a.RehearsalBase || (resume && c.Base != base)) {
			return c, false, errors.New("rehearsal main changed since audit")
		}
		c.Base = base
	}
	if !resume {
		// Find the failure before cutting the ledger reason. A resumed Builder
		// keeps this same excerpt alongside the recovered edits.
		c = checkpoint{Base: c.Base, Brief: brief, Reason: repairExcerpt(a.Reason)}
	} else if c.Active {
		if err = c.capture(ctx, p.Repo, root); err != nil {
			return c, false, err
		}
	}
	// Capture an interrupted checkout before deciding whether its base is
	// still needed. A read-only attempt has no edits tied to the old tree.
	// Reconcile the accepted head again, including for pre-repair markers
	// that bound the head in Brief but did not yet store Prior.
	if resume && len(c.Edits) == 0 && a.RehearsalBase == "" {
		c.ScratchConflict = ""
		c.Conflicts = nil
		if c.Base, err = p.Base(ctx); err != nil {
			return c, false, err
		}
		c.Prior = a.Head
	}
	if err = os.RemoveAll(tree); err != nil {
		return c, false, err
	}
	if err = gitops.Checkout(ctx, p.Repo, c.Base, tree); err != nil {
		return c, false, err
	}
	// Repair of an accepted submission reconciles it onto current main
	// before any saved edits return. A resumed repair repeats the same
	// reconciliation, so the prior work is staged again from Git and the
	// saved edits only add the Builder's own changes on top of it.
	prior := c.Prior
	if !resume {
		prior = a.Head
	}
	if prior != "" {
		// Never change the reconciliation underneath a saved edit, including
		// edits captured by an older runner with no recorded PriorBase.
		if len(c.Edits) == 0 && prior == a.Head {
			c.PriorBase = a.SubmissionBase
		}
		rec, err := gitops.ReconcileRepair(ctx, p.Repo, tree, c.Base, prior, c.PriorBase)
		if err != nil {
			return c, false, fmt.Errorf("reconciling prior submission %s onto %s: %w", prior, c.Base, err)
		}
		c.Prior, c.Start, c.Tree, c.Conflicts = prior, rec.Head, rec.Tree, rec.Conflicts
		if c.Snapshot, err = snapshot(ctx, p.Repo, root, tree); err != nil {
			return c, false, fmt.Errorf("recording the reconciled repair checkout: %w", err)
		}
	}
	if resume && a.Epoch > 0 && c.Epoch > 0 && a.Epoch < c.Epoch {
		return c, false, errors.New("stale recovery epoch")
	}
	if err = c.restore(ctx, p.Repo, root, tree); err != nil {
		return c, false, err
	}
	if resume && len(c.Edits) > 0 && a.Head == "" && a.RehearsalBase == "" && c.ScratchConflict == "" {
		if err = p.moveScratch(ctx, &c, root); err != nil {
			return c, false, err
		}
	}
	c.Restored = ""
	if p.BuilderSnapshots && len(c.Edits) > 0 {
		c.Restored = editDigest(c.Edits)
	}
	if resume && c.Prior != "" && len(c.Conflicts) > 0 && len(c.Edits) > 0 {
		edited := make(map[string]bool, len(c.Edits))
		for _, e := range c.Edits {
			edited[e.Name] = true
		}
		var resolved []string
		for _, name := range c.Conflicts {
			if edited[name] {
				resolved = append(resolved, name)
			}
		}
		if len(resolved) > 0 {
			if err = gitops.StageRepairResolutions(ctx, tree, c.Prior, resolved); err != nil {
				return c, false, err
			}
		}
	}
	c.Active, c.Edits, c.Epoch = true, nil, a.Epoch
	if p.BuilderSnapshots {
		// A fresh binding per assignment. Replacing the export directory
		// drops any snapshot an earlier or stale writer left behind.
		b := scratchBinding{Project: filepath.Clean(p.Repo), Work: a.ID, Brief: brief, Base: c.Base, Previous: a.Head, Epoch: a.Epoch, RepairTree: c.Snapshot}
		if err = writeScratchBinding(root, b); err != nil {
			return c, false, err
		}
		c.Binding = &b
	} else {
		c.Binding = nil
	}
	return c, resume, c.save(root)
}

// Move unsubmitted changes forward by three-way merge. Accepted repairs
// already have their own reconciliation and must keep its original base.
func (p Project) moveScratch(ctx context.Context, c *checkpoint, root string) error {
	next, err := p.Base(ctx)
	if err != nil || next == c.Base {
		return err
	}
	tree := filepath.Join(root, "tree")
	marker, paths, err := gitops.MoveScratch(ctx, p.Repo, tree, c.Base, next)
	if errors.Is(err, gitops.ErrConflict) {
		// A binary or delete/modify conflict cannot show both versions in
		// text. Keep the original checkout and edits intact in that case.
		if err = os.RemoveAll(tree); err != nil {
			return err
		}
		if err = gitops.Checkout(ctx, p.Repo, c.Base, tree); err != nil {
			return err
		}
		return c.restore(ctx, p.Repo, root, tree)
	}
	if err != nil {
		return err
	}
	c.Base, c.ScratchConflict, c.Conflicts = next, marker, paths
	// A later scratch export must be compared with the rebased checkout.
	if p.BuilderSnapshots {
		c.Edits = nil
		return c.readEdits(ctx, p.Repo, root)
	}
	return nil
}

// Check before excerpting so a cut cannot separate a credential from its
// identifying prefix. Treat each source independently so a sensitive log
// cannot suppress the other repair context. Scanner values are withheld
// first, so the gate's rule and location lines survive the check below.
func repairExcerpt(raw string) string {
	raw = diagnose.Scrub(raw)
	raw = strings.ToValidUTF8(strings.ReplaceAll(raw, "\x00", ""), "�")
	if privateData.MatchString(raw) {
		return "[sensitive repair details omitted]"
	}
	return feedbackExcerpt(raw, reasonLimit)
}

// Ignore account files even if the project forgot to add them to .gitignore.
var privateName = regexp.MustCompile(`(?i)(^|/)(\.git|\.gitconfig|\.env[^/]*|\.ssh|\.aws|\.config|\.docker|\.gnupg|\.kube|\.codex|\.claude|\.npmrc|\.netrc|\.pypirc|\.git-credentials|id_[^/]*|[^/]*(secret|credential|password|token)[^/]*|[^/]*\.(pem|key|p12|pfx))(/|$)`)
var privateData = regexp.MustCompile(`(?i)(-----BEGIN [A-Z ]*PRIVATE KEY-----|(?:gh[pousr]_|github_pat_|sk-|AKIA)[a-z0-9_-]{16,}|(?:api[_-]?key|password|secret|token)\s*[:=]\s*['"]?[^\s'"]{8,})`)

// Use a scratch index from the original base. No hooks, filters, index or
// config are read from the interrupted Builder's .git directory.
func (c *checkpoint) readEdits(ctx context.Context, repo, root string) error {
	tree := filepath.Join(root, "tree")
	src, err := os.OpenRoot(tree)
	if err != nil {
		return err
	}
	defer src.Close()
	tmp, err := os.MkdirTemp(root, "index-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(tmp)
	git := func(args ...string) ([]byte, error) {
		cmd := exec.CommandContext(ctx, "git", append([]string{"-c", "core.hooksPath=/dev/null"}, args...)...)
		cmd.Dir = tree
		cmd.Env = []string{
			"GIT_DIR=" + repo, "GIT_WORK_TREE=" + tree, "GIT_INDEX_FILE=" + filepath.Join(tmp, "index"),
			"GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null",
		}
		// A repair snapshot lives in the private objects directory.
		if c.Snapshot != "" {
			cmd.Env = append(cmd.Env, repairObjects(repo, root)...)
		}
		return cmd.Output()
	}
	// Compare against the tree the Builder started from: the base, or the
	// snapshot of a reconciled repair checkout. Untouched reconciliation
	// content, including conflict files, is therefore never saved.
	start := c.Base
	if c.Snapshot != "" {
		start = c.Snapshot
	}
	if _, err = git("read-tree", start); err != nil {
		return err
	}
	names, err := git("ls-files", "-z", "--modified", "--others", "--exclude-standard")
	if err != nil {
		return err
	}
	remaining := int64(32 << 20)
	for _, name := range strings.Split(string(names), "\x00") {
		if name == "" || privateName.MatchString(name) {
			continue
		}
		e := edit{Name: name}
		info, err := src.Lstat(name)
		switch {
		case errors.Is(err, os.ErrNotExist), errors.Is(err, syscall.ENOTDIR):
		case err != nil:
			return err
		case !info.Mode().IsRegular():
			continue
		default:
			if info.Size() > remaining {
				return errors.New("Builder edits exceed 32 MiB, retained active checkout for recovery")
			}
			remaining -= info.Size()
			e.Mode = 0600 | info.Mode().Perm()&0100
			e.Data, err = src.ReadFile(name)
			if err != nil {
				return err
			}
			if privateData.Match(e.Data) {
				ref, ok := c.buildBaseRefEdit(ctx, repo, root, start, name, e.Data)
				if !ok {
					continue
				}
				e.Data = nil
				e.Ref = ref
			}
		}
		c.Edits = append(c.Edits, e)
	}
	return nil
}
func (c *checkpoint) capture(ctx context.Context, repo, root string) error {
	if err := c.readEdits(ctx, repo, root); err != nil {
		return err
	}
	tree := filepath.Join(root, "tree")
	c.Note = ""
	if c.Binding != nil && editDigest(c.Edits) == c.Restored {
		edits, note := readScratchExport(root, *c.Binding, scratchLimit)
		c.Note = note
		if edits != nil {
			c.Edits = edits
		}
	}
	c.Active = false
	if err := c.save(root); err != nil {
		return err
	}
	if c.Binding != nil {
		if err := os.RemoveAll(scratchDir(root)); err != nil {
			return err
		}
	}
	return os.RemoveAll(tree)
}

// Distinguish actual checkout edits from files that the last recovery
// restored. Only an unchanged checkout may yield to a newer scratch export.
func editDigest(edits []edit) string {
	if len(edits) == 0 {
		return ""
	}
	slices.SortFunc(edits, func(a, b edit) int { return strings.Compare(a.Name, b.Name) })
	h := sha256.New()
	for _, e := range edits {
		if e.Ref != nil {
			raw, _ := json.Marshal(e.Ref)
			fmt.Fprintf(h, "%q %d ref:%x\n", e.Name, e.Mode, sha256.Sum256(raw))
			continue
		}
		fmt.Fprintf(h, "%q %d %x\n", e.Name, e.Mode, sha256.Sum256(e.Data))
	}
	return fmt.Sprintf("%x", h.Sum(nil))
}

// repairObjects keeps the objects of a repair snapshot in a private
// directory beside the checkpoint, reading everything else from the bare
// repository. Nothing from the snapshot enters the bare repository.
func repairObjects(repo, root string) []string {
	return []string{
		"GIT_OBJECT_DIRECTORY=" + filepath.Join(root, "objects"),
		"GIT_ALTERNATE_OBJECT_DIRECTORIES=" + filepath.Join(repo, "objects"),
	}
}

// snapshot records the reconciled repair checkout exactly as the Builder
// receives it, conflict files and directory/file victims included, in a
// scratch index. capture compares against this tree, so a resumed repair
// saves only the Builder's own changes. No hooks or config are read from
// the checkout's .git directory.
func snapshot(ctx context.Context, repo, root, tree string) (string, error) {
	objects := filepath.Join(root, "objects")
	if err := os.RemoveAll(objects); err != nil {
		return "", err
	}
	if err := os.Mkdir(objects, 0700); err != nil {
		return "", err
	}
	tmp, err := os.MkdirTemp(root, "index-")
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(tmp)
	git := func(args ...string) (string, error) {
		cmd := exec.CommandContext(ctx, "git", append([]string{"-c", "core.hooksPath=/dev/null", "-c", "gc.auto=0"}, args...)...)
		cmd.Dir = tree
		cmd.Env = append([]string{
			"GIT_DIR=" + repo, "GIT_WORK_TREE=" + tree, "GIT_INDEX_FILE=" + filepath.Join(tmp, "index"),
			"GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null",
		}, repairObjects(repo, root)...)
		out, err := cmd.Output()
		var failed *exec.ExitError
		if errors.As(err, &failed) {
			err = fmt.Errorf("git %s: %w: %s", args[0], err, strings.TrimSpace(string(failed.Stderr)))
		}
		return strings.TrimSpace(string(out)), err
	}
	if _, err = git("add", "-A", "-f", "--", "."); err != nil {
		return "", err
	}
	return git("write-tree")
}

func (c checkpoint) restore(ctx context.Context, repo, root, tree string) error {
	dst, err := os.OpenRoot(tree)
	if err != nil {
		return err
	}
	defer dst.Close()
	// Apply every deletion before any write. A file that replaces a
	// reconciled directory, such as a directory/file conflict resolved by
	// keeping the file side, then finds that directory empty.
	for _, e := range c.Edits {
		if !filepath.IsLocal(e.Name) || filepath.Clean(e.Name) != e.Name {
			return errors.New("invalid recovery path")
		}
		if privateName.MatchString(e.Name) {
			return errors.New("unsafe private recovery path")
		}
		for dir := filepath.Dir(e.Name); dir != "."; dir = filepath.Dir(dir) {
			if info, statErr := dst.Lstat(dir); statErr == nil && info.Mode()&os.ModeSymlink != 0 {
				return errors.New("unsafe recovery parent symlink")
			}
		}
		if e.Mode == 0 {
			if e.Ref != nil || len(e.Data) > 0 {
				return errors.New("invalid deletion recovery edit")
			}
			if err = removeEdit(dst, e.Name); err != nil {
				return err
			}
		}
	}
	for _, e := range c.Edits {
		if e.Mode == 0 {
			continue
		}
		var data []byte
		if e.Ref != nil {
			if len(e.Data) > 0 {
				return errors.New("conflicting recovery edit payload")
			}
			data, err = c.applyBaseRefEdit(ctx, repo, root, e.Name, e.Ref)
			if err != nil {
				return err
			}
		} else {
			if privateData.Match(e.Data) {
				return errors.New("sensitive data in recovery edit")
			}
			data = e.Data
		}
		if err = removeEdit(dst, e.Name); err != nil {
			return err
		}
		if err = dst.MkdirAll(filepath.Dir(e.Name), 0700); err != nil {
			return err
		}
		if err = dst.WriteFile(e.Name, data, e.Mode); err != nil {
			return err
		}
	}
	return nil
}

// removeEdit clears the path of a saved edit. A missing path, or one below
// a file, is already clear. A directory holding only empty directories is
// removed; one that still holds files is an error and is never discarded.
func removeEdit(dst *os.Root, name string) error {
	err := dst.Remove(name)
	if err == nil || errors.Is(err, os.ErrNotExist) || errors.Is(err, syscall.ENOTDIR) {
		return nil
	}
	if info, e := dst.Lstat(name); e == nil && info.IsDir() {
		return removeEmptyDirs(dst, name)
	}
	return err
}

func removeEmptyDirs(dst *os.Root, name string) error {
	f, err := dst.Open(name)
	if err != nil {
		return err
	}
	entries, err := f.ReadDir(-1)
	f.Close()
	if err != nil {
		return err
	}
	for _, entry := range entries {
		if entry.IsDir() {
			if err = removeEmptyDirs(dst, filepath.Join(name, entry.Name())); err != nil {
				return err
			}
		}
	}
	return dst.Remove(name)
}

// Command cancellation must not cancel saving the work.
func (c checkpoint) interrupted(ctx context.Context, repo, root string) error {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()
	return c.capture(ctx, repo, root)
}

// leftAsReceived lists the conflicted paths of a repair reconciliation that
// a submitted commit still holds exactly as the Builder received them, and
// those whose renamed conflict copies such as x~HEAD were committed. Git's
// commit -a and add -A collapse unmerged entries into the working tree, so
// only the commit itself shows whether a conflict was resolved. Paths the
// Builder listed in MW_REPAIR_KEEP were kept deliberately.
func (c checkpoint) leftAsReceived(ctx context.Context, repo, root, head string, keep map[string]bool) ([]string, error) {
	if c.Snapshot == "" || len(c.Conflicts) == 0 {
		return nil, nil
	}
	list := func(rev string) (map[string]string, error) {
		cmd := exec.CommandContext(ctx, "git", "-c", "core.hooksPath=/dev/null", "ls-tree", "-r", "-z", rev)
		cmd.Env = append([]string{"GIT_DIR=" + repo, "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null"}, repairObjects(repo, root)...)
		out, err := cmd.Output()
		var failed *exec.ExitError
		if errors.As(err, &failed) {
			return nil, fmt.Errorf("git ls-tree %s: %w: %s", rev, err, strings.TrimSpace(string(failed.Stderr)))
		}
		if err != nil {
			return nil, err
		}
		entries := map[string]string{}
		for _, entry := range strings.Split(string(out), "\x00") {
			if meta, name, ok := strings.Cut(entry, "\t"); ok {
				entries[name] = meta
			}
		}
		return entries, nil
	}
	trees := make([]map[string]string, 4)
	for i, rev := range []string{c.Snapshot, head, c.Base, c.Prior} {
		var err error
		if trees[i], err = list(rev); err != nil {
			return nil, err
		}
	}
	received, submitted, base, prior := trees[0], trees[1], trees[2], trees[3]
	var left []string
	for _, path := range c.Conflicts {
		if keep[path] {
			continue
		}
		copyOf := func(name string) bool {
			_, inBase := base[name]
			_, inPrior := prior[name]
			return strings.HasPrefix(name, path+"~") && !inBase && !inPrior
		}
		pick := func(entries map[string]string) map[string]string {
			picked := map[string]string{}
			for name, meta := range entries {
				if name == path || strings.HasPrefix(name, path+"/") || copyOf(name) {
					picked[name] = meta
				}
			}
			return picked
		}
		was, now := pick(received), pick(submitted)
		stale := len(was) > 0 && maps.Equal(was, now)
		for name := range now {
			if _, ok := was[name]; ok && copyOf(name) {
				stale = true
			}
		}
		if stale {
			left = append(left, path)
		}
	}
	return left, nil
}

// readRepairKeep reads the conflicted paths a Builder kept deliberately as
// received, one per line, from the file named by MW_REPAIR_KEEP. A missing
// file keeps nothing.
func readRepairKeep(path string) (map[string]bool, error) {
	keep := map[string]bool{}
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if errors.Is(err, os.ErrNotExist) {
		return keep, nil
	}
	if err != nil {
		return nil, fmt.Errorf("reading MW_REPAIR_KEEP: %w", err)
	}
	defer f.Close()
	if info, err := f.Stat(); err != nil || !info.Mode().IsRegular() {
		return nil, errors.New("MW_REPAIR_KEEP must be a regular file")
	}
	data, err := io.ReadAll(io.LimitReader(f, 1<<20+1))
	if err != nil {
		return nil, fmt.Errorf("reading MW_REPAIR_KEEP: %w", err)
	}
	if len(data) > 1<<20 {
		return nil, errors.New("MW_REPAIR_KEEP exceeds 1 MiB")
	}
	for _, line := range strings.Split(string(data), "\n") {
		if line = strings.TrimSpace(line); line != "" {
			keep[line] = true
		}
	}
	return keep, nil
}
