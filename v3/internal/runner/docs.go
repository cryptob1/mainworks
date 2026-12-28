package runner

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"

	"mainworks.local/v3/internal/gitops"
	"mainworks.local/v3/internal/job"
)

type docsRow struct {
	Path   string `json:"path"`
	Status string `json:"status"`
	Reason string `json:"reason"`
}

type docsReport struct {
	Revision  string    `json:"revision"`
	Documents []docsRow `json:"documents"`
}

type docsRecord struct {
	Refs     []string
	Affected []string
	Sources  []string
	Open     string
	Reviewed string
	Evidence string
}

type docsState struct {
	Repo, Revision, Day, Inputs string
	Guides                      map[string]docsRecord
}

type docsReview struct {
	Revision, Source, Reason string
}

func docsRead(file string, dst any, optional bool) error {
	data, err := job.ReadRegular(file, 16<<20)
	if optional && os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	return json.Unmarshal(data, dst)
}

func docsWrite(file string, value any) error {
	data, err := json.MarshalIndent(value, "", "  ")
	if err != nil || len(data) >= 16<<20 {
		return errDocsLimit
	}
	data = append(data, '\n')
	if info, err := os.Lstat(file); err == nil {
		if !info.Mode().IsRegular() {
			return errors.New("unsafe guide audit target")
		}
		if prior, err := job.ReadRegular(file, 16<<20); err == nil && bytes.Equal(prior, data) && info.Mode().Perm() == 0600 {
			return nil
		}
	}
	f, err := os.CreateTemp(filepath.Dir(file), ".docs-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	if _, err = f.Write(data); err == nil {
		err = f.Sync()
	}
	if err = errors.Join(err, f.Close()); err != nil {
		return err
	}
	return os.Rename(f.Name(), file)
}

func (p Project) docsHome(file string) error {
	dir := filepath.Dir(file)
	if !filepath.IsAbs(file) || filepath.Clean(file) != file || file == "/" {
		return errors.New("MW_DOCS_STATUS needs an absolute private file")
	}
	repo, err := filepath.EvalSymlinks(p.Repo)
	if err != nil {
		return err
	}
	if rel, err := filepath.Rel(repo, file); err != nil || filepath.IsLocal(rel) {
		return errors.New("keep guide status outside the repository")
	}
	if err := os.MkdirAll(dir, 0700); err != nil {
		return err
	}
	resolved, err := filepath.EvalSymlinks(dir)
	info, statErr := os.Lstat(dir)
	if err != nil || statErr != nil || resolved != dir || !info.IsDir() || info.Mode().Perm()&0077 != 0 {
		return errors.New("guide status requires a private directory without links")
	}
	return p.ensureLeadDir()
}

// AuditDocs runs locally. Only a private owner receipt for the exact main
// revision and a mapped or cited source can settle an open review.
func (p Project) AuditDocs(ctx context.Context, now time.Time) error {
	file := os.Getenv("MW_DOCS_STATUS")
	if file == "" {
		return nil
	}
	if err := p.docsHome(file); err != nil {
		return err
	}
	lock, err := fileLock(file+".lock", syscall.LOCK_NB)
	if err != nil {
		return err
	}
	defer lock.Close()
	state := docsState{Repo: p.Repo, Guides: map[string]docsRecord{}}
	if err = docsRead(file+".state", &state, true); err != nil {
		return err
	}
	if state.Repo != p.Repo || state.Guides == nil || state.Revision != "" && !docsSHA.MatchString(state.Revision) {
		return errors.New("invalid guide audit state or repository")
	}
	var config docsMap
	if src := os.Getenv("MW_FEATURE_MAP"); src != "" {
		if err = docsRead(src, &config, false); err != nil {
			return err
		}
	}
	mapped, err := config.mappings()
	if err != nil {
		return err
	}
	reviews := map[string]docsReview{}
	if err = docsRead(file+".reviews", &reviews, true); err != nil {
		return err
	}
	input, _ := json.Marshal([]any{mapped, reviews, p.Guidance})
	key := fmt.Sprintf("%x", sha256.Sum256(input))
	tip, err := p.Base(ctx)
	if err != nil {
		return err
	}
	day := now.UTC().Format(time.DateOnly)
	if state.Revision == tip && state.Day == day && state.Inputs == key {
		if info, err := os.Lstat(file); err == nil && info.Mode().IsRegular() && info.Mode().Perm() == 0600 {
			return nil
		}
	}
	changes, gap, err := p.docsChanges(ctx, state.Revision, tip)
	if err != nil {
		return err
	}
	decisions, err := p.docsGit(ctx, "ls-tree", "-r", "-z", "--name-only", tip, "--", "docs/decisions")
	if err != nil {
		return err
	}
	names := slices.Clone(standardDocs)
	names = append(names, p.Guidance...)
	names = append(names, slices.Sorted(maps.Keys(mapped))...)
	names = append(names, slices.Sorted(maps.Keys(state.Guides))...)
	for _, name := range strings.Split(decisions, "\x00") {
		if ok, _ := path.Match("docs/decisions/*.md", name); ok {
			names = append(names, name)
		}
	}
	slices.Sort(names)
	names = slices.Compact(names)
	if len(names) > 128 {
		return errDocsLimit
	}
	for _, name := range names {
		if !docsLocal(name) {
			return errors.New("invalid guide path")
		}
	}
	modes, err := gitops.TreeModes(ctx, p.Repo, tip, names)
	if err != nil {
		return err
	}
	report := docsReport{Revision: tip}
	var notes []string
	for _, name := range names {
		r := state.Guides[name]
		row := docsRow{name, "unknown", "No source review recorded"}
		regular := modes[name] == "100644" || modes[name] == "100755"
		refs := slices.Clone(mapped[name])
		if regular {
			refs, err = p.docsRefs(ctx, tip, name, mapped[name])
			if err != nil && !errors.Is(err, gitops.ErrTooLarge) && !errors.Is(err, errDocsLimit) {
				return err
			}
			if err != nil {
				regular = false
			}
		}
		watch := append(slices.Clone(r.Refs), refs...)
		slices.Sort(watch)
		if gap || !slices.Equal(r.Refs, refs) || !regular {
			r.Reviewed = ""
		}
		for _, change := range changes {
			if state.Revision == "" && slices.Contains(change.paths, name) {
				break
			}
			for _, changed := range change.paths {
				if err := ctx.Err(); err != nil {
					return err
				}
				if changed == name {
					r.Reviewed = ""
				}
				if changed != name && docsTouches(watch, changed) {
					r.Reviewed = ""
					if !slices.Contains(r.Affected, change.commit) && len(r.Affected) < 128 {
						r.Affected = append(r.Affected, change.commit)
					}
					if docsLocal(changed) && len(r.Sources) < 128 && !slices.Contains(r.Sources, changed) {
						r.Sources = append(r.Sources, changed)
					}
				}
			}
		}
		if regular {
			r.Refs = refs
		}
		if gap && r.Open == "" {
			r.Open = tip
		}
		proof := reviews[name]
		// Require a cited affected path when one is known, including a
		// deletion. An unrelated file under a broad prefix is insufficient.
		affected := slices.Contains(r.Sources, proof.Source)
		relevant := affected || len(r.Sources) == 0 && docsTouches(refs, proof.Source)
		if regular && proof.Revision == tip && proof.Source != name && docsLocal(proof.Source) && relevant && len(strings.TrimSpace(proof.Reason)) >= 12 && len(proof.Reason) <= 1024 {
			source, e := gitops.TreeModes(ctx, p.Repo, tip, []string{proof.Source})
			if e != nil {
				return e
			}
			if source[proof.Source] == "100644" || source[proof.Source] == "100755" || affected && source[proof.Source] == "" {
				r = docsRecord{Refs: refs, Reviewed: tip, Evidence: proof.Source + " — " + proof.Reason}
			}
		}
		switch {
		case modes[name] == "":
			row.Status, row.Reason = "missing", "Guide absent on main"
		case !regular:
			row.Reason = "Guide is not a bounded regular file"
		case r.Reviewed != "":
			row.Status, row.Reason = "reviewed", "Source review at " + r.Reviewed
		case len(r.Affected) > 0 || r.Open != "":
			row.Status, row.Reason = "needs-review", "Outstanding source review since " + r.Open
		}
		if len(r.Affected) > 0 {
			row.Reason = "Affected main commits " + strings.Join(r.Affected, ", ")
		}
		if row.Status == "missing" || row.Status == "needs-review" || r.Open != "" || len(r.Affected) > 0 {
			if r.Open == "" {
				r.Open = tip
			}
			id := fmt.Sprintf("%x", sha256.Sum256([]byte(name)))
			label := "private guide " + id[:16]
			if slices.Contains(standardDocs, name) {
				label = name
			}
			notes = append(notes, "Guide upkeep proposal for "+label+" opened at "+r.Open+". Consult the private guide status and affected commits. Check readers, writers and tests on main, propose missing or stale documentation through an owner goal and record source review. No spending or approval authorized.")
		}
		state.Guides[name] = r
		report.Documents = append(report.Documents, row)
	}
	if err = ctx.Err(); err != nil {
		return err
	}
	if len(notes) > 0 {
		shared, e := fileLock(filepath.Join(p.LeadDir, "decisions.lock"), syscall.LOCK_NB)
		if e != nil {
			return e
		}
		defer shared.Close()
		if err = p.appendLockedDecisions(notes, now); err != nil {
			return err
		}
	}
	state.Revision, state.Day, state.Inputs = tip, day, key
	if err = docsWrite(file, report); err != nil {
		return err
	}
	return docsWrite(file+".state", state)
}
