package runner

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"mainworks.local/v3/internal/gitops"
	"mainworks.local/v3/internal/ledger"
)

// An active marker points at a complete checkout, even if the Coordinator dies.
// Otherwise the saved edits are authoritative and the tree can be discarded.
type checkpoint struct {
	Brief, Base, Reason string
	Active              bool
	Edits               []edit
	// Binding is set only for BuilderSnapshots projects. It names the
	// assignment whose scratch export may supply the edits.
	Restored string          `json:",omitempty"`
	Binding  *scratchBinding `json:",omitempty"`
	// Note is a fixed, count-only report of the latest snapshot restore.
	Note string `json:",omitempty"`
}

type edit struct {
	Name string
	Mode os.FileMode // zero denotes a deletion
	Data []byte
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
		c = checkpoint{Base: c.Base, Brief: brief, Reason: feedbackExcerpt(a.Reason, reasonLimit)}
		if privateData.MatchString(c.Reason) {
			c.Reason = "[sensitive repair details omitted]"
		}
	} else if c.Active {
		if err = c.capture(ctx, p.Repo, root); err != nil {
			return c, false, err
		}
	}
	if err = os.RemoveAll(tree); err != nil {
		return c, false, err
	}
	if err = gitops.Checkout(ctx, p.Repo, c.Base, tree); err != nil {
		return c, false, err
	}
	if err = c.restore(tree); err != nil {
		return c, false, err
	}
	c.Restored = ""
	if p.BuilderSnapshots && len(c.Edits) > 0 {
		c.Restored = editDigest(c.Edits)
	}
	c.Active, c.Edits = true, nil
	if p.BuilderSnapshots {
		// A fresh binding per assignment. Replacing the export directory
		// drops any snapshot an earlier or stale writer left behind.
		b := scratchBinding{Project: filepath.Clean(p.Repo), Work: a.ID, Brief: brief, Base: c.Base, Previous: a.Head, Epoch: a.Epoch}
		if err = writeScratchBinding(root, b); err != nil {
			return c, false, err
		}
		c.Binding = &b
	} else {
		c.Binding = nil
	}
	return c, resume, c.save(root)
}

// Ignore account files even if the project forgot to add them to .gitignore.
var privateName = regexp.MustCompile(`(?i)(^|/)(\.git|\.gitconfig|\.env[^/]*|\.ssh|\.aws|\.config|\.docker|\.gnupg|\.kube|\.codex|\.claude|\.npmrc|\.netrc|\.pypirc|\.git-credentials|id_[^/]*|[^/]*(secret|credential|password|token)[^/]*|[^/]*\.(pem|key|p12|pfx))(/|$)`)
var privateData = regexp.MustCompile(`(?i)(-----BEGIN [A-Z ]*PRIVATE KEY-----|(?:gh[pousr]_|github_pat_|sk-|AKIA)[a-z0-9_-]{16,}|(?:api[_-]?key|password|secret|token)\s*[:=]\s*['"]?[^\s'"]{8,})`)

// Use a scratch index from the original base. No hooks, filters, index or
// config are read from the interrupted Builder's .git directory.
func (c *checkpoint) capture(ctx context.Context, repo, root string) error {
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
		return cmd.Output()
	}
	if _, err = git("read-tree", c.Base); err != nil {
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
		case errors.Is(err, os.ErrNotExist):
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
				continue
			}
		}
		c.Edits = append(c.Edits, e)
	}
	c.Note = ""
	if c.Binding != nil && editDigest(c.Edits) == c.Restored {
		edits, note := readScratchExport(root, *c.Binding, scratchLimit)
		c.Note = note
		if edits != nil {
			c.Edits = edits
		}
	}
	c.Active = false
	if err = c.save(root); err != nil {
		return err
	}
	if c.Binding != nil {
		if err = os.RemoveAll(scratchDir(root)); err != nil {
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
		fmt.Fprintf(h, "%q %d %x\n", e.Name, e.Mode, sha256.Sum256(e.Data))
	}
	return fmt.Sprintf("%x", h.Sum(nil))
}

func (c checkpoint) restore(tree string) error {
	dst, err := os.OpenRoot(tree)
	if err != nil {
		return err
	}
	defer dst.Close()
	for _, e := range c.Edits {
		if !filepath.IsLocal(e.Name) || filepath.Clean(e.Name) != e.Name {
			return errors.New("invalid recovery path")
		}
		for dir := filepath.Dir(e.Name); dir != "."; dir = filepath.Dir(dir) {
			if info, statErr := dst.Lstat(dir); statErr == nil && info.Mode()&os.ModeSymlink != 0 {
				return errors.New("unsafe recovery parent symlink")
			}
		}
		if err = dst.Remove(e.Name); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		if e.Mode != 0 {
			if err = dst.MkdirAll(filepath.Dir(e.Name), 0700); err != nil {
				return err
			}
			if err = dst.WriteFile(e.Name, e.Data, e.Mode); err != nil {
				return err
			}
		}
	}
	return nil
}

// Command cancellation must not cancel saving the work.
func (c checkpoint) interrupted(ctx context.Context, repo, root string) error {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()
	return c.capture(ctx, repo, root)
}
