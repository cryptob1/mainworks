package dashboard

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The Product guide page shows the four core project documents with their
// line counts against the limits and their last change, next to the
// freshness view, plus the Coordinator's filing state: what is missing,
// the one filed item, the opt-out and the proposed Guidance change. A
// missing document never gates the view and nothing here gates work.
func TestGuideCoreDocumentsView(t *testing.T) {
	repo := newGuideRepo(t)
	work := repo.work
	write := func(name, body string) {
		t.Helper()
		path := filepath.Join(work, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write("AGENTS.md", "Read docs/product.md, docs/DESIGN.md and docs/SECURITY.md.\n")
	write("CLAUDE.md", "Read AGENTS.md first.\n")
	write("docs/product.md", "# Product\n")
	write("docs/DESIGN.md", strings.Repeat("line\n", 121)) // over the limit
	gitIn(t, work, "add", "-A")
	gitIn(t, work, "commit", "-q", "-m", "core docs")
	gitIn(t, work, "push", "-q", repo.repo, "HEAD:refs/heads/main")

	state := filepath.Join(t.TempDir(), "docsync.json")
	sync := docSyncView{Missing: []string{"Security (docs/SECURITY.md): 121 lines, over the 120-line limit"}, Item: 6393}
	if data, err := json.Marshal(sync); err != nil || os.WriteFile(state, data, 0o600) != nil {
		t.Fatal(err)
	}
	op := GuideService{Repo: repo.repo, Operator: true, SyncFile: state}
	m := http.NewServeMux()
	RegisterGuide(m, op)
	w := httptest.NewRecorder()
	m.ServeHTTP(w, httptest.NewRequest("GET", "/api/guide?doc="+url.QueryEscape("AGENTS.md"), nil))
	if w.Code != 200 {
		t.Fatal(w.Code, w.Body.String())
	}
	var v guideSnapshot
	if err := json.Unmarshal(w.Body.Bytes(), &v); err != nil {
		t.Fatal(err)
	}
	if len(v.Core) != 4 {
		t.Fatalf("expected four core documents, got %d: %s", len(v.Core), w.Body.String())
	}
	var product, design, security, agents2 bool
	for _, c := range v.Core {
		switch c.Key {
		case "agents":
			agents2 = c.Present && c.Lines == 1 && c.Limit == 80 && c.ChangedAt != ""
		case "product":
			product = c.Present && c.Lines == 1 && c.Limit == 120
		case "design":
			design = c.Present && c.Lines == 121 && strings.Contains(c.Problem, "120-line limit")
		case "security":
			security = !c.Present && c.Problem == "missing"
		}
	}
	if !product || !design || !security || !agents2 {
		t.Fatalf("core statuses wrong: %+v", v.Core)
	}
	// Missing comes from the live check of main, not from the state file:
	// the live report here finds Security missing AND Design over its
	// limit, even though the state file recorded only one entry.
	if v.Sync == nil || v.Sync.Item != 6393 || len(v.Sync.Missing) != 2 {
		t.Fatalf("sync view %+v", v.Sync)
	}
	// The opt-out is shown: the page never suggests `mw docs opt-out` for a
	// project that already opted out. The raw state file is read exactly as
	// the Coordinator startup check writes it, so the JSON keys agree.
	state2 := filepath.Join(t.TempDir(), "docsync.json")
	if err := os.WriteFile(state2, []byte(`{"missing":["Security (docs/SECURITY.md): missing"],"notWanted":true}`+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	op3 := GuideService{Repo: repo.repo, Operator: true, SyncFile: state2}
	m3 := http.NewServeMux()
	RegisterGuide(m3, op3)
	w3 := httptest.NewRecorder()
	m3.ServeHTTP(w3, httptest.NewRequest("GET", "/api/guide?doc="+url.QueryEscape("AGENTS.md"), nil))
	var v3 guideSnapshot
	if w3.Code != 200 || json.Unmarshal(w3.Body.Bytes(), &v3) != nil {
		t.Fatal(w3.Code, w3.Body.String())
	}
	if v3.Sync == nil || !v3.Sync.NotWanted {
		t.Fatalf("the recorded opt-out is not shown: %+v", v3.Sync)
	}
	// The missing list is the live one (Security missing, Design over the
	// limit), so the warning is never a stale subset of main's state.
	if len(v3.Sync.Missing) != 2 {
		t.Fatalf("the live missing list is not shown: %+v", v3.Sync)
	}
	// With one document missing and another over its limit, the view still
	// names the documents that do exist and are within their limits, so the
	// proposed Guidance change and the transactional operator command
	// appear next to the missing warning. It never claims all four exist:
	// Missing stays populated and Shared stays false, and for a recorded
	// opt-out the opt-out state shows `mw docs opt-in`, never
	// `mw docs opt-out`.
	if v.Sync.Shared || len(v.Sync.Missing) != 2 {
		t.Fatalf("partial view must stay unshared with the missing list: %+v", v.Sync)
	}
	got := v.Sync.Proposed
	if len(got) != 2 || got[0] != "AGENTS.md" || !containsPath(got, "docs/product.md") ||
		containsPath(got, "docs/DESIGN.md") || containsPath(got, "docs/SECURITY.md") {
		t.Fatalf("partial proposal must name only the healthy documents, got %q", got)
	}
	// Once every core document is present and within its limit, the view
	// names exactly the documents that Guidance does not share yet, so the
	// page can state that they exist but are not shared.
	write("docs/SECURITY.md", "Security sentinel-QA-263-security\n")
	write("docs/DESIGN.md", "Design sentinel-QA-263-design\n")
	gitIn(t, work, "add", "-A")
	gitIn(t, work, "commit", "-q", "-m", "complete core docs")
	gitIn(t, work, "push", "-q", repo.repo, "HEAD:refs/heads/main")
	m4 := http.NewServeMux()
	RegisterGuide(m4, GuideService{Repo: repo.repo, Operator: true})
	w4 := httptest.NewRecorder()
	m4.ServeHTTP(w4, httptest.NewRequest("GET", "/api/guide?doc="+url.QueryEscape("AGENTS.md"), nil))
	var v4 guideSnapshot
	if w4.Code != 200 || json.Unmarshal(w4.Body.Bytes(), &v4) != nil || v4.Sync == nil {
		t.Fatalf("complete view %d %s", w4.Code, w4.Body.String())
	}
	if len(v4.Sync.Missing) != 0 {
		t.Fatalf("complete repo reported missing %q", v4.Sync.Missing)
	}
	// State after delivery: the same repo served with the Coordinator's
	// state file that still records a missing list and the filed item must
	// show the live state, not the stale one. Nothing is missing any more,
	// so the recorded item is suppressed: the page must not keep telling
	// the operator that documents are missing or that work is outstanding
	// after the filed item delivered them.
	md4 := http.NewServeMux()
	RegisterGuide(md4, GuideService{Repo: repo.repo, Operator: true, SyncFile: state})
	wd4 := httptest.NewRecorder()
	md4.ServeHTTP(wd4, httptest.NewRequest("GET", "/api/guide?doc="+url.QueryEscape("AGENTS.md"), nil))
	var vd4 guideSnapshot
	if wd4.Code != 200 || json.Unmarshal(wd4.Body.Bytes(), &vd4) != nil || vd4.Sync == nil {
		t.Fatalf("delivered view %d %s", wd4.Code, wd4.Body.String())
	}
	if len(vd4.Sync.Missing) != 0 || vd4.Sync.Item != 0 || vd4.Sync.NotWanted {
		t.Fatalf("stale filing state after delivery: %+v", vd4.Sync)
	}
	got4 := v4.Sync.Proposed
	if len(got4) != 4 || got4[0] != "AGENTS.md" || !containsPath(got4, "docs/product.md") ||
		!containsPath(got4, "docs/DESIGN.md") || !containsPath(got4, "docs/SECURITY.md") {
		t.Fatalf("complete unshared proposal %q", got4)
	}
	if v4.Sync.Shared {
		t.Fatal("an unshared complete repo reported shared")
	}
	// With the documents already listed in Guidance, the same repo reports
	// shared with no proposal.
	m5 := http.NewServeMux()
	RegisterGuide(m5, GuideService{Repo: repo.repo, Operator: true,
		Guidance: []string{"AGENTS.md", "docs/product.md", "docs/DESIGN.md", "docs/SECURITY.md"}})
	w5 := httptest.NewRecorder()
	m5.ServeHTTP(w5, httptest.NewRequest("GET", "/api/guide?doc="+url.QueryEscape("AGENTS.md"), nil))
	var v5 guideSnapshot
	if w5.Code != 200 || json.Unmarshal(w5.Body.Bytes(), &v5) != nil || v5.Sync == nil ||
		!v5.Sync.Shared || len(v5.Sync.Proposed) != 0 {
		t.Fatalf("shared view %d %+v", w5.Code, v5.Sync)
	}
	// Without the state file the view still works, with no filing state.
	op2 := GuideService{Repo: repo.repo, Operator: true}
	m2 := http.NewServeMux()
	RegisterGuide(m2, op2)
	w2 := httptest.NewRecorder()
	m2.ServeHTTP(w2, httptest.NewRequest("GET", "/api/guide?doc="+url.QueryEscape("AGENTS.md"), nil))
	var v2 guideSnapshot
	if w2.Code != 200 || json.Unmarshal(w2.Body.Bytes(), &v2) != nil || v2.Sync == nil || v2.Sync.Item != 0 {
		t.Fatalf("no-state view %d %s", w2.Code, w2.Body.String())
	}
	// The shared non-operator listener (`mw serve`, Operator false) shows
	// the core documents status and the filing state too, because that is
	// status metadata only: paths, presence, line counts, limits, dates,
	// the missing list, the work number, the opt-out and the proposed
	// Guidance change. Unshared document text stays withheld, and the
	// accept action remains operator-applied.
	op0 := GuideService{Repo: repo.repo, SyncFile: state}
	m0 := http.NewServeMux()
	RegisterGuide(m0, op0)
	w0 := httptest.NewRecorder()
	m0.ServeHTTP(w0, httptest.NewRequest("GET", "/api/guide?doc="+url.QueryEscape("AGENTS.md"), nil))
	var v0 guideSnapshot
	if w0.Code != 200 || json.Unmarshal(w0.Body.Bytes(), &v0) != nil {
		t.Fatalf("non-operator view %d %s", w0.Code, w0.Body.String())
	}
	if len(v0.Core) != 4 {
		t.Fatalf("non-operator core documents %d: %s", len(v0.Core), w0.Body.String())
	}
	for _, c := range v0.Core {
		if !c.Present || c.Lines != 1 || c.Limit == 0 || c.ChangedAt == "" {
			t.Fatalf("non-operator core status wrong: %+v", c)
		}
	}
	// The state file records the stale filed item, but the live check of
	// the complete repo finds nothing missing, so the item is suppressed
	// here too: status metadata is consistent for every listener.
	if v0.Sync == nil || v0.Sync.Shared || v0.Sync.Item != 0 || len(v0.Sync.Missing) != 0 || len(v0.Sync.Proposed) != 4 {
		t.Fatalf("non-operator sync view %+v", v0.Sync)
	}
	// Unshared document text is still withheld from the shared listener:
	// a unique sentinel in each unshared core document appears nowhere in
	// the whole response, only its status metadata does.
	body := w0.Body.String()
	for _, sentinel := range []string{"sentinel-QA-263-design", "sentinel-QA-263-security"} {
		if strings.Contains(body, sentinel) {
			t.Fatalf("the shared listener exposed unshared document text (%s): %s", sentinel, body)
		}
	}
}

func containsPath(paths []string, path string) bool {
	for _, p := range paths {
		if p == path {
			return true
		}
	}
	return false
}
