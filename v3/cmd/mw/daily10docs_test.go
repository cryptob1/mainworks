package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"mainworks.local/v3/internal/dashboard"
	"mainworks.local/v3/internal/runner"
)

// daily10DocsRepo has two approved guides, a stale one, a conflicting one
// and the code that backs them.
func daily10DocsRepo(t *testing.T) (string, string) {
	t.Helper()
	_, repo := daily10Repo(t, map[string]string{
		"README.md":     "# Notes\nSaved notes stay after a reload.\n",
		"docs/guide.md": "# Guide\nSave a note with the save button.\n",
		"docs/old.md":   "# Old\nNotes vanish on reload.\n",
		"docs/clash.md": "# Clash\nNotes need a restart.\n",
		"src/notes.js":  "const save = n => storage.set(n)\nconst all = () => storage.all()\n",
	})
	return repo, daily10Head(t, repo)
}

// daily10DocsStatusFile writes MW_DOCS_STATUS for revision with the statuses
// the documentation audit writes, plus current and conflict. The conflict
// reason holds a marker that must never be served, cached or logged.
func daily10DocsStatusFile(t *testing.T, revision string) {
	t.Helper()
	file := filepath.Join(t.TempDir(), "docs-status.json")
	body, err := json.Marshal(map[string]any{"revision": revision, "documents": []map[string]string{
		{"path": "README.md", "status": "reviewed"},
		{"path": "docs/guide.md", "status": "current"},
		{"path": "docs/old.md", "status": "needs-review", "reason": "older than src/notes.js"},
		{"path": "docs/older.md", "status": "stale"},
		{"path": "docs/odd.md", "status": "unknown"},
		{"path": "docs/clash.md", "status": "conflict", "reason": "XYZZY says notes need a restart"},
		{"path": "docs/clash.md", "status": "conflict", "reason": "XYZZY says notes need a restart"},
		{"path": "CHANGELOG.md", "status": "missing"},
		{"path": "docs/gone.md", "status": "reviewed"},
		{"path": ".env", "status": "reviewed"},
		{"path": "/etc/hosts", "status": "reviewed"},
	}})
	if err != nil {
		t.Fatal(err)
	}
	daily10Write(t, file, string(body), 0o600)
	t.Setenv("MW_DOCS_STATUS", file)
}

// daily10TenWith is a set whose first question cites sources and whose
// other nine cite code only.
func daily10TenWith(sources ...string) []daily10Question {
	opts := []string{"They stay after a reload", "They vanish", "They show an error"}
	out := []daily10Question{{Question: "What happens to a saved note after a reload?", Options: opts, Explanation: "The guide and the save code agree that notes are stored.", Sources: sources}}
	for i := 1; i < 10; i++ {
		out = append(out, daily10Question{Question: fmt.Sprintf("Filler question %d about saved notes?", i), Options: opts, Explanation: "Saving stores the note.", Sources: []string{"src/notes.js:1"}})
	}
	return out
}

// TestDaily10DocsReview reads the review only at the exact revision and
// applies it to sources: excluded guides are never taught, an approved guide
// needs code or test corroboration and keeps a private link.
func TestDaily10DocsReview(t *testing.T) {
	ctx := t.Context()
	repo, rev := daily10DocsRepo(t)
	t.Setenv("MW_DOCS_STATUS", "")
	if readDaily10Docs(ctx, repo, rev) != nil {
		t.Fatal("no review still grounded questions")
	}
	daily10DocsStatusFile(t, strings.Repeat("0", 40))
	if readDaily10Docs(ctx, repo, rev) != nil {
		t.Fatal("a review of another revision was used")
	}
	daily10DocsStatusFile(t, rev)
	docs := readDaily10Docs(ctx, repo, rev)
	if docs == nil || !slices.Equal(daily10Sorted(docs.Current), []string{"README.md", "docs/guide.md"}) {
		t.Fatal("approved guides", docs)
	}
	for _, path := range []string{"docs/old.md", "docs/older.md", "docs/odd.md", "docs/clash.md", "CHANGELOG.md", "docs/gone.md"} {
		if !docs.Excluded[path] {
			t.Fatal("not excluded", path)
		}
	}
	if docs.Excluded[".env"] {
		t.Fatal("a secret-named document was considered")
	}
	if len(docs.Conflicts) != 1 || docs.Conflicts[0].Path != "docs/clash.md" || docs.Conflicts[0].Revision != rev {
		t.Fatal("conflicts", docs.Conflicts)
	}
	if data, _ := json.Marshal(docs.Conflicts); strings.Contains(string(data), "XYZZY") {
		t.Fatal("a conflict keeps its reason", string(data))
	}
	for name, c := range map[string]struct {
		sources []string
		want    string
	}{
		"guide alone":       {[]string{"README.md:2"}, "code or test source"},
		"two guides":        {[]string{"README.md:2", "docs/guide.md:2"}, "code or test source"},
		"stale guide":       {[]string{"docs/old.md:2", "src/notes.js:1"}, "missing, stale or conflicting"},
		"conflicting guide": {[]string{"docs/clash.md:2", "src/notes.js:1"}, "missing, stale or conflicting"},
	} {
		if _, err := checkDaily10Docs(ctx, repo, rev, daily10TenWith(c.sources...), nil, docs); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Fatal(name, err)
		}
	}
	set, err := checkDaily10Docs(ctx, repo, rev, daily10TenWith("README.md:2", "src/notes.js:1"), nil, docs)
	if err != nil {
		t.Fatal(err)
	}
	if src := set[0].Sources; src[0].Guide != "/product/guide?doc=README.md" || len(src[0].Blob) < 40 || src[1].Guide != "" || src[1].Blob != "" || set[1].Sources[0].Guide != "" {
		t.Fatal("guide links", src)
	}
	set, err = checkDaily10Docs(ctx, repo, rev, daily10TenWith("docs/guide.md:2", "src/notes.js:2"), nil, docs)
	if err != nil || set[0].Sources[0].Guide != "/product/guide?doc=docs%2Fguide.md" {
		t.Fatal("encoded guide link", err)
	}
	// Without a review the existing code-backed checks apply unchanged.
	set, err = checkDaily10(ctx, repo, rev, daily10TenWith("README.md:2"), nil)
	if err != nil || set[0].Sources[0].Guide != "" || set[0].Sources[0].Blob != "" {
		t.Fatal("fallback changed", err)
	}
	other := *docs
	other.Revision = strings.Repeat("1", 40)
	if _, err := checkDaily10Docs(ctx, repo, rev, daily10TenWith("src/notes.js:1"), nil, &other); err == nil || !strings.Contains(err.Error(), "another revision") {
		t.Fatal("a review of another revision was applied", err)
	}
	daily10Write(t, os.Getenv("MW_DOCS_STATUS"), "{", 0o600)
	if readDaily10Docs(ctx, repo, rev) != nil {
		t.Fatal("a malformed review was used")
	}
}

// TestDaily10DocsDays runs an offline fake adapter with a review: one call
// per run, approved guides and project Guidance in the request, links kept
// privately, a conflict reported once across runs and the fallback.
func TestDaily10DocsDays(t *testing.T) {
	ctx := t.Context()
	repo, rev := daily10DocsRepo(t)
	dir := t.TempDir()
	adapter, logFile, cache := filepath.Join(dir, "adapter"), filepath.Join(dir, "adapter.log"), filepath.Join(dir, "private", "daily10.json")
	daily10Write(t, adapter, `#!/bin/sh
req=$(cat)
printf '%s\n' "$req" >> '`+logFile+`'
avoid=$(printf '%s' "$req" | sed -n 's/.*"avoid":\[\([^]]*\)\].*/\1/p')
n=$(printf '%s' "$avoid" | cksum | cut -d' ' -f1)
printf '{"questions":['
i=1
while [ "$i" -le 10 ]; do
  [ "$i" -gt 1 ] && printf ','
  printf '{"question":"In variant %s what does guide step %d tell a user about saved notes?","options":["They stay after a reload","They vanish","They show an error"],"answer":0,"explanation":"The guide and the save code agree that notes are stored.","sources":["README.md:2","src/notes.js:1"]}' "$n" "$i"
  i=$((i+1))
done
echo ']}'
`, 0o700)
	var reports strings.Builder
	old := daily10Reports
	daily10Reports = &reports
	t.Cleanup(func() { daily10Reports = old })
	s := &daily10Switch{}
	p := runner.Project{Repo: repo, Guidance: []string{"docs/guide.md", "docs/clash.md"}}
	requests := func() []daily10Request {
		t.Helper()
		data, _ := os.ReadFile(logFile)
		var out []daily10Request
		for _, line := range strings.Split(strings.TrimSpace(string(data)), "\n") {
			var req daily10Request
			if err := json.Unmarshal([]byte(line), &req); err != nil {
				t.Fatal(err, line)
			}
			out = append(out, req)
		}
		return out
	}
	read := func() dashboard.Daily10File {
		t.Helper()
		f, err := dashboard.ReadDaily10(cache)
		if err != nil {
			t.Fatal(err)
		}
		return f
	}
	daily10DocsStatusFile(t, rev)
	for run := 1; run <= 2; run++ {
		if err := runDaily10(ctx, s, p, adapter, cache, true); err != nil {
			t.Fatal(run, err)
		}
		reqs := requests()
		if len(reqs) != run {
			t.Fatal("adapter calls", len(reqs), run)
		}
		req := reqs[run-1]
		if !slices.Equal(req.Guides, []string{"README.md", "docs/guide.md"}) || !slices.Contains(req.Exclude, "docs/clash.md") || !slices.Contains(req.Exclude, "docs/old.md") || !strings.Contains(req.Instruction, "approved guides") {
			t.Fatal("grounded request", req)
		}
		if !slices.Contains(req.Guidance, "docs/guide.md") || slices.Contains(req.Guidance, "docs/clash.md") || !slices.Contains(req.Guidance, "README.md") {
			t.Fatal("project guidance", req.Guidance)
		}
		f := read()
		if f.Set == nil || len(f.Set.Questions) != 10 || f.Set.Questions[0].Sources[0].Guide != "/product/guide?doc=README.md" || f.Set.Questions[0].Sources[0].Blob == "" || len(f.Conflicts) != 1 {
			t.Fatal("grounded set", f.Set, f.Conflicts)
		}
	}
	if strings.Count(reports.String(), "docs/clash.md") != 1 || strings.Contains(reports.String(), "XYZZY") {
		t.Fatal("conflict reports", reports.String())
	}
	if raw, _ := os.ReadFile(cache); strings.Contains(string(raw), "XYZZY") {
		t.Fatal("the cache keeps the conflict reason")
	}
	f := read()
	now := time.Now()
	legacy, _ := json.Marshal(dashboard.Daily10Public(f, now))
	if strings.Contains(string(legacy), "/product/guide") || strings.Contains(string(legacy), `"blob"`) || strings.Contains(string(legacy), "clash") {
		t.Fatal("the public view leaks", string(legacy))
	}
	blob := f.Set.Questions[0].Sources[0].Blob
	linked, _ := json.Marshal(dashboard.Daily10PublicLinked(f, now, func(path, b string) bool { return path == "README.md" && b == blob }))
	if !strings.Contains(string(linked), `"guide":"/product/guide?doc=README.md"`) || strings.Contains(string(linked), blob) {
		t.Fatal("the linked view", string(linked))
	}
	// A review of another revision falls back to the code-backed questions.
	daily10DocsStatusFile(t, strings.Repeat("0", 40))
	if err := runDaily10(ctx, s, p, adapter, cache, true); err != nil {
		t.Fatal(err)
	}
	reqs := requests()
	last := reqs[len(reqs)-1]
	if len(reqs) != 3 || len(last.Guides) != 0 || len(last.Exclude) != 0 || strings.Contains(last.Instruction, "approved guides") || !slices.Contains(last.Guidance, "docs") || !slices.Contains(last.Guidance, "docs/clash.md") {
		t.Fatal("fallback request", last)
	}
	f = read()
	for _, q := range f.Set.Questions {
		for _, src := range q.Sources {
			if src.Guide != "" || src.Blob != "" {
				t.Fatal("the fallback kept a guide link", src)
			}
		}
	}
	if len(f.Conflicts) != 1 || strings.Count(reports.String(), "docs/clash.md") != 1 {
		t.Fatal("the fallback reported again", f.Conflicts, reports.String())
	}
}

// Project Guidance joins the default guidance once, also in the fallback.
func TestDaily10GuidancePaths(t *testing.T) {
	got := daily10GuidancePaths(runner.Project{Guidance: []string{"README.md", "docs/ops.md", "docs/ops.md"}})
	if !slices.Equal(got, append(slices.Clone(daily10Guidance), "docs/ops.md")) {
		t.Fatal(got)
	}
	if !slices.Equal(daily10GuidancePaths(runner.Project{}), daily10Guidance) {
		t.Fatal("default guidance changed")
	}
}

// A documentation path the review does not list is still a guide: alone it
// never proves an answer, and it gets no link or blob. Listed guides keep both.
func TestDaily10DocsUnlisted(t *testing.T) {
	ctx := t.Context()
	repo, rev := daily10DocsRepo(t)
	file := filepath.Join(t.TempDir(), "docs-status.json")
	body, err := json.Marshal(map[string]any{"revision": rev, "documents": []map[string]string{{"path": "docs/guide.md", "status": "reviewed"}}})
	if err != nil {
		t.Fatal(err)
	}
	daily10Write(t, file, string(body), 0o600)
	t.Setenv("MW_DOCS_STATUS", file)
	docs := readDaily10Docs(ctx, repo, rev)
	if docs == nil || !slices.Equal(daily10Sorted(docs.Current), []string{"docs/guide.md"}) || len(docs.Excluded) != 0 {
		t.Fatal("review", docs)
	}
	for name, sources := range map[string][]string{
		"unlisted doc alone":     {"README.md:2"},
		"unlisted doc and guide": {"README.md:2", "docs/guide.md:2"},
		"unlisted docs together": {"README.md:2", "docs/old.md:2"},
	} {
		if _, err := checkDaily10Docs(ctx, repo, rev, daily10TenWith(sources...), nil, docs); err == nil || !strings.Contains(err.Error(), "code or test source") {
			t.Fatal(name, err)
		}
	}
	set, err := checkDaily10Docs(ctx, repo, rev, daily10TenWith("docs/guide.md:2", "src/notes.js:1"), nil, docs)
	if err != nil {
		t.Fatal(err)
	}
	if src := set[0].Sources; src[0].Guide != "/product/guide?doc=docs%2Fguide.md" || len(src[0].Blob) < 40 || src[1].Guide != "" || src[1].Blob != "" {
		t.Fatal("guide link", src)
	}
	set, err = checkDaily10Docs(ctx, repo, rev, daily10TenWith("README.md:2", "src/notes.js:1"), nil, docs)
	if err != nil {
		t.Fatal("an unlisted doc backed by code was rejected", err)
	}
	if src := set[0].Sources[0]; src.Guide != "" || src.Blob != "" {
		t.Fatal("an unlisted doc got a link", src)
	}
}
