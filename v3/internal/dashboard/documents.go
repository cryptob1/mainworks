package dashboard

import (
	"context"
	"encoding/json"
	"io/fs"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"

	"mainworks.local/v3/internal/docsync"
	"mainworks.local/v3/internal/gitops"
	"mainworks.local/v3/internal/job"
)

const rootGuide = "AGENTS.md"

var canonicalGuides = []string{rootGuide, "docs/product.md", "docs/architecture.md", "docs/workflows.md", "docs/invariants.md"}
var unsafeGuideName = regexp.MustCompile(`(?i)(^|/)(?:\.|id_rsa|id_ed25519)|\.(?:pem|key|p12|pfx|crt|env)$|[[:cntrl:]:\\]`)

func unsafeDocument(text string) bool {
	return !utf8.ValidString(text) || strings.ContainsRune(text, 0) || credential.MatchString(text)
}

func validGuidePath(path string) bool {
	return len(path) <= 512 && fs.ValidPath(path) && path != "." && !unsafeGuideName.MatchString(path) && !unsafeDocument(path)
}

// Only this projection crosses the listener boundary. Audit reasons never
// become part of the reader response, even on the operator listener.
type documentLink struct {
	Path   string `json:"path"`
	Status string `json:"status"`
	Ready  bool   `json:"ready"`
}

type guideSnapshot struct {
	Revision  string         `json:"revision"`
	Documents []documentLink `json:"documents"`
	// Core lists the four core project documents with their line counts
	// against their limits and last change, next to the freshness view.
	Core      []guideCore  `json:"core,omitempty"`
	Sync      *docSyncView `json:"sync,omitempty"`
	Path      string       `json:"path,omitempty"`
	Status    string       `json:"status,omitempty"`
	Change    string       `json:"change,omitempty"`
	ChangedAt string       `json:"changedAt,omitempty"`
	Blob      string       `json:"blob,omitempty"`
	Share     string       `json:"share,omitempty"`
	Text      string       `json:"text,omitempty"`
	Missing   bool         `json:"missing,omitempty"`
	Withheld  bool         `json:"withheld,omitempty"`
	Secret    bool         `json:"secret,omitempty"`
	Editable  bool         `json:"editable,omitempty"`
	Error     string       `json:"error,omitempty"`
}

type guideCore struct {
	Key       string `json:"key"`
	Path      string `json:"path"`
	Title     string `json:"title"`
	Present   bool   `json:"present"`
	Lines     int    `json:"lines,omitempty"`
	Limit     int    `json:"limit"`
	Problem   string `json:"problem,omitempty"`
	Change    string `json:"change,omitempty"`
	ChangedAt string `json:"changedAt,omitempty"`
}

// docSyncView is the projection of the Coordinator's private core documents
// state: which documents are missing, the one filed work item, whether an
// operator opted out, and the proposed Guidance change for the operator to
// accept or ignore. A missing document never gates anything.
type docSyncView struct {
	Missing   []string `json:"missing,omitempty"`
	Item      int64    `json:"item,omitempty"`
	NotWanted bool     `json:"notWanted,omitempty"`
	Proposed  []string `json:"proposed,omitempty"`
	Shared    bool     `json:"shared"`
}

// readDocSync reads the private state file the Coordinator startup check
// writes. It is optional; a missing file means the check has not run here.
func (g GuideService) readDocSync() docSyncView {
	var out docSyncView
	file := g.SyncFile
	if !filepath.IsAbs(file) || filepath.Clean(file) != file {
		return out
	}
	resolved, err := filepath.EvalSymlinks(file)
	if err != nil || resolved != file {
		return out
	}
	data, err := job.ReadRegular(file, 1<<20)
	if err != nil || json.Unmarshal(data, &out) != nil {
		return docSyncView{}
	}
	return out
}

// coreDocs reads the four core project documents at rev with their line
// counts against the limits, their last change and the Coordinator's
// filing state. It reads Git and the private state file only.
func (g GuideService) coreDocs(ctx context.Context, rev string) []guideCore {
	report, err := docsync.Check(ctx, g.Repo, rev, g.Guidance)
	if err != nil {
		return nil
	}
	var out []guideCore
	for _, d := range docsync.Documents() {
		var st docsync.Status
		for _, s := range report.Docs {
			if s.Key == d.Key {
				st = s
			}
		}
		core := guideCore{Key: d.Key, Path: d.Path, Title: d.Title, Limit: d.Limit, Present: st.Present, Lines: st.Lines, Problem: st.Reason}
		if st.Found != "" {
			core.Path = st.Found
		}
		if st.Present {
			core.Change, core.ChangedAt = gitops.GuideChange(ctx, g.Repo, rev, core.Path)
		}
		out = append(out, core)
	}
	return out
}

func documentStatuses(file, repo, revision string) map[string]string {
	if !filepath.IsAbs(file) || filepath.Clean(file) != file {
		return nil
	}
	resolved, err := filepath.EvalSymlinks(file)
	if err != nil || resolved != file {
		return nil
	}
	root, err := filepath.EvalSymlinks(repo)
	if err != nil {
		return nil
	}
	if rel, err := filepath.Rel(root, file); err != nil || filepath.IsLocal(rel) {
		return nil
	}
	info, err := os.Lstat(file)
	if err != nil || !info.Mode().IsRegular() || info.Mode().Perm()&0077 != 0 {
		return nil
	}
	data, err := job.ReadRegular(file, 1<<20)
	var report struct {
		Revision  string
		Documents []struct{ Path, Status string }
	}
	if err != nil || json.Unmarshal(data, &report) != nil || report.Revision != revision {
		return nil
	}
	result := map[string]string{}
	for _, row := range report.Documents {
		if _, duplicate := result[row.Path]; duplicate {
			result[row.Path] = "unknown"
			continue
		}
		switch row.Status {
		case "missing", "needs-review", "reviewed", "unknown":
			result[row.Path] = row.Status
		default:
			result[row.Path] = "unknown"
		}
	}
	return result
}

func guideShare(path, blob string) string {
	if path == rootGuide {
		return blob
	}
	return url.PathEscape(path) + ":" + blob
}

// The selector can only choose from the catalog. Daily 10 passes the set of
// cited paths to avoid reading unrelated blobs or the private audit report.
func (g GuideService) documents(ctx context.Context, selected string, cited map[string]bool) (guideSnapshot, error) {
	var out guideSnapshot
	rev, err := gitops.Base(ctx, g.Repo)
	if err != nil {
		return out, err
	}
	out.Revision = rev
	out.Documents = []documentLink{}
	paths := slices.Clone(canonicalGuides)
	for _, name := range g.Guidance {
		if validGuidePath(name) && !slices.Contains(paths, name) {
			paths = append(paths, name)
		}
	}
	entries, err := gitops.GuideEntries(ctx, g.Repo, rev, paths)
	if err != nil {
		return out, err
	}
	files := map[string]gitops.GuideEntry{}
	for _, entry := range entries {
		if !validGuidePath(entry.Path) {
			continue
		}
		files[entry.Path] = entry
		if !slices.Contains(paths, entry.Path) {
			paths = append(paths, entry.Path)
		}
	}
	var statuses map[string]string
	if cited == nil {
		statuses = documentStatuses(g.StatusFile, g.Repo, rev)
	}
	// The core documents view and the Coordinator's filing state are
	// status metadata only: paths, presence, line counts, limits, dates,
	// the missing list, the work number, the opt-out and the proposed
	// Guidance change. They are shown on the shared listener too, so the
	// owner and every user of the Product guide page sees the four-document
	// status. Unshared document text stays withheld below, and accepting
	// the Guidance change remains an operator command.
	if cited == nil {
		out.Core = g.coreDocs(ctx, rev)
		sync := g.readDocSync()
		if report, err := docsync.Check(ctx, g.Repo, rev, g.Guidance); err == nil {
			// The page always reports the live state of main, never the
			// Coordinator's private state file, which is written at most
			// once a day: the missing list comes from this live check, and
			// the recorded work item is shown only while the live check
			// still finds something missing. Otherwise a page would keep
			// telling the operator that documents are missing after the
			// filed item already delivered them.
			sync.Missing = report.Missing
			if len(report.Missing) == 0 {
				sync.Item = 0
			}
			sync.Proposed = report.ProposedGuidance(g.Guidance)
			sync.Shared = len(g.Guidance) > 0 && len(sync.Proposed) == 0 && len(report.Missing) == 0
		}
		out.Sync = &sync
	}
	read := gitops.ReadMirror(ctx, g.Repo)
	for _, name := range paths {
		if cited != nil && !cited[name] {
			continue
		}
		file, exists := files[name]
		legacy := name == rootGuide && selected == rootGuide
		if legacy && exists && file.Blob == "" {
			out.Error = "AGENTS.md on main is a link or directory. Replace it with a regular file through a work item."
		} else if legacy && file.Size > gitops.GuideLimit {
			out.Error = "AGENTS.md on main is over 256 KiB. Shorten it through a work item."
		}
		if !g.Operator && (file.Blob == "" || !slices.Contains(g.Shared, guideShare(name, file.Blob))) {
			if legacy {
				out.Path, out.Missing, out.Withheld = rootGuide, !exists, exists
			}
			continue
		}
		item := documentLink{Path: name, Status: "unknown"}
		var text string
		if !exists {
			item.Status = "missing"
		} else if file.Blob != "" && file.Size <= gitops.GuideLimit {
			if name == selected || !g.Operator || cited != nil {
				// The immutable ID and size came from the same regular tree entry.
				data, readErr := read("", "cat-file", "blob", file.Blob)
				if readErr == nil && int64(len(data)) == file.Size && !unsafeDocument(data) {
					text, item.Ready = data, true
					if status := statuses[name]; status != "" {
						item.Status = status
					}
				} else if legacy && g.Operator && readErr == nil {
					out.Secret = true
				}
			} else {
				item.Ready = true
				if status := statuses[name]; status != "" {
					item.Status = status
				}
			}
		}
		if !item.Ready && !g.Operator {
			if legacy {
				out.Path, out.Withheld = rootGuide, true
			}
			continue
		}
		out.Documents = append(out.Documents, item)
		if name != selected {
			continue
		}
		out.Path, out.Status, out.Missing = name, item.Status, !exists
		out.Editable = legacy && g.Operator && g.Create != nil && (!exists || item.Ready)
		if item.Ready {
			out.Text = text
			out.Change, out.ChangedAt = gitops.GuideChange(ctx, g.Repo, rev, name)
			if g.Operator {
				out.Blob = file.Blob
				out.Share = guideShare(name, file.Blob)
			}
		} else if exists && !out.Secret {
			out.Withheld = true
		}
	}
	if tip, err := gitops.Base(ctx, g.Repo); err != nil || tip != rev {
		return guideSnapshot{}, gitops.ErrStaleBase
	}
	return out, nil
}

func (g GuideService) view(w http.ResponseWriter, r *http.Request) {
	query, err := url.ParseQuery(r.URL.RawQuery)
	selected := rootGuide
	if query.Has("doc") {
		selected = query.Get("doc")
	}
	if err != nil || len(query["doc"]) > 1 || !validGuidePath(selected) {
		guideError(w, http.StatusNotFound, "Document unavailable.")
		return
	}
	out, err := g.documents(r.Context(), selected, nil)
	if err != nil {
		guideReadError(w, err)
		return
	}
	if out.Path == "" {
		guideError(w, http.StatusNotFound, "Document unavailable.")
		return
	}
	body, _ := json.Marshal(out)
	if out.Error != "" {
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		w.WriteHeader(http.StatusConflict)
		w.Write(body)
		return
	}
	write(w, "application/json", body)
}
