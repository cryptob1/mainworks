package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"

	"mainworks.local/v3/internal/dashboard"
	"mainworks.local/v3/internal/runner"
)

// Daily 10 prefers approved project guides when a documentation review for
// the exact revision is available in MW_DOCS_STATUS. Guides never prove an
// answer alone and missing, stale or conflicting guides are never taught.
const daily10GuideInstruction = "Prefer the approved guides listed in guides for topics and for what recent changes mean for an operator. Never teach from a path listed in exclude. Every question that relies on a guide must also cite a code or test file on this revision that shows the same behaviour."

// daily10Docs is the documentation status reviewed at the revision being
// taught. It holds paths and digests, never the review reasons.
type daily10Docs struct {
	Revision  string
	Current   map[string]bool
	Excluded  map[string]bool
	Conflicts []dashboard.Daily10Conflict
}

// daily10DocsStatus is the optional MW_DOCS_STATUS file.
type daily10DocsStatus struct {
	Revision  string `json:"revision"`
	Documents []struct {
		Path   string `json:"path"`
		Status string `json:"status"`
		Reason string `json:"reason"`
	} `json:"documents"`
}

// daily10Reports receives the private maintenance reports, the mw loop log.
var daily10Reports io.Writer = os.Stderr

const daily10KeepConflicts = 100

// daily10Approved names the review statuses that approve a guide. The
// documentation audit writes reviewed. current is kept for hand-written files.
var daily10Approved = []string{"reviewed", "current"}

// daily10GuidancePaths is the default guidance followed by the project's
// configured Guidance, without repeats.
func daily10GuidancePaths(p runner.Project) []string {
	paths := slices.Clone(daily10Guidance)
	for _, path := range p.Guidance {
		if !slices.Contains(paths, path) {
			paths = append(paths, path)
		}
	}
	return paths
}

// readDaily10Docs reads MW_DOCS_STATUS. It applies only when the review names
// exactly this revision. Otherwise Daily 10 keeps its code-backed questions.
func readDaily10Docs(ctx context.Context, repo, base string) *daily10Docs {
	file := os.Getenv("MW_DOCS_STATUS")
	if !filepath.IsAbs(file) || base == "" {
		return nil
	}
	in, err := os.Open(file)
	if err != nil {
		return nil
	}
	defer in.Close()
	data, err := io.ReadAll(io.LimitReader(in, 1<<20+1))
	var st daily10DocsStatus
	if err != nil || len(data) > 1<<20 || json.Unmarshal(data, &st) != nil || st.Revision != base {
		return nil
	}
	docs := &daily10Docs{Revision: base, Current: map[string]bool{}, Excluded: map[string]bool{}}
	for _, d := range st.Documents {
		path := strings.TrimSuffix(d.Path, "/")
		if !flowPathOK(path) || daily10SecretName(path) {
			continue
		}
		if slices.Contains(daily10Approved, d.Status) && !docs.Excluded[path] && flowGitObject(ctx, repo, base, path) == "blob" {
			docs.Current[path] = true
			continue
		}
		delete(docs.Current, path)
		docs.Excluded[path] = true
		if d.Status == "conflict" {
			sum := sha256.Sum256([]byte(d.Reason))
			c := dashboard.Daily10Conflict{Path: path, Digest: hex.EncodeToString(sum[:8]), Revision: base}
			if !slices.Contains(docs.Conflicts, c) {
				docs.Conflicts = append(docs.Conflicts, c)
			}
		}
	}
	return docs
}

// check applies the review to the sources of one question. A missing, stale
// or conflicting guide is never taught, and a guide alone never proves an
// answer: a code or test file on the same revision must back it. Any other
// document counts as a guide here, also one the review does not list. Only
// approved guides keep a dashboard link and the blob they were checked at.
func (d *daily10Docs) check(ctx context.Context, repo, revision string, sources []dashboard.Daily10Source) error {
	if d == nil {
		return nil
	}
	guided, backed := false, false
	for i := range sources {
		path := sources[i].Path
		switch {
		case d.Excluded[path]:
			return errors.New("cites a missing, stale or conflicting guide")
		case d.Current[path]:
			guided = true
			if blob := daily10Blob(ctx, repo, revision, path); blob != "" {
				sources[i].Blob = blob
				sources[i].Guide = dashboard.Daily10GuideLink(path)
			}
		case daily10DocLike(path):
			guided = true
		default:
			backed = true
		}
	}
	if guided && !backed {
		return errors.New("a guide-derived answer needs a code or test source on the same revision")
	}
	return nil
}

// daily10DocLike reports documentation, which never corroborates a guide.
func daily10DocLike(path string) bool {
	switch strings.ToLower(filepath.Ext(path)) {
	case ".md", ".markdown", ".mdx", ".txt", ".rst", ".adoc":
		return true
	}
	return false
}

// daily10SecretName reports a name that may hold secrets.
func daily10SecretName(path string) bool {
	base := strings.ToLower(filepath.Base(path))
	for _, bad := range daily10SecretNames {
		if strings.Contains(base, bad) {
			return true
		}
	}
	return false
}

// daily10Blob is the blob id of path on revision, read with git only.
func daily10Blob(ctx context.Context, repo, revision, path string) string {
	cmd := exec.CommandContext(ctx, "git", "--no-replace-objects", "--git-dir="+repo, "rev-parse", "--verify", "--quiet", revision+":"+path)
	cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "LC_ALL=C", "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null"}
	out, err := cmd.Output()
	blob := strings.TrimSpace(string(out))
	if err != nil || (len(blob) != 40 && len(blob) != 64) || strings.Trim(blob, "0123456789abcdef") != "" {
		return ""
	}
	return blob
}

func daily10Sorted(set map[string]bool) []string {
	out := make([]string, 0, len(set))
	for path := range set {
		out = append(out, path)
	}
	slices.Sort(out)
	return out
}

// reportDaily10Conflicts records each conflict in the private cache and
// reports it once for maintenance review. Only the path and revision are
// written, never the reason, and a known conflict is not reported again.
func reportDaily10Conflicts(f *dashboard.Daily10File, found []dashboard.Daily10Conflict) {
	for _, c := range found {
		if slices.ContainsFunc(f.Conflicts, func(k dashboard.Daily10Conflict) bool { return k.Path == c.Path && k.Digest == c.Digest }) {
			continue
		}
		f.Conflicts = append(f.Conflicts, c)
		fmt.Fprintf(daily10Reports, "Daily 10: guide %s conflicts with the code at %s and is left out of questions. Review it in maintenance.\n", c.Path, c.Revision[:min(7, len(c.Revision))])
	}
	if len(f.Conflicts) > daily10KeepConflicts {
		f.Conflicts = f.Conflicts[len(f.Conflicts)-daily10KeepConflicts:]
	}
}
