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
	"time"
)

func TestGuideDocuments(t *testing.T) {
	repo := newGuideRepo(t)
	writeFile := func(name, data string) {
		t.Helper()
		path := filepath.Join(repo.work, name)
		if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
	}
	const product = "briefs/Product brief.md"
	const decision = "docs/decisions/001-private.md"
	const content = "# Approved\n<script>unsafe()</script>\n"
	writeFile(product, content)
	writeFile(decision, content)
	writeFile("docs/architecture.md", "token = abcdefghijklmnop")
	writeFile("docs/workflows.md", "binary\x00text")
	writeFile("docs/decisions/nested/no.md", "nested")
	writeFile("other.md", "outside catalog")
	if err := os.Symlink("../other.md", filepath.Join(repo.work, "docs/invariants.md")); err != nil {
		t.Skip(err)
	}
	repo.commit(t, content, false)
	status := filepath.Join(t.TempDir(), "review.json")
	op := GuideService{Repo: repo.repo, Operator: true, Guidance: []string{product, product, "../other.md"}, StatusFile: status}
	get := func(g GuideService, name string, code int) (guideSnapshot, string) {
		t.Helper()
		m := http.NewServeMux()
		RegisterGuide(m, g)
		w := httptest.NewRecorder()
		m.ServeHTTP(w, httptest.NewRequest("GET", "/api/guide?doc="+url.QueryEscape(name), nil))
		var v guideSnapshot
		if w.Code != code || json.Unmarshal(w.Body.Bytes(), &v) != nil || w.Header().Get("Cache-Control") != "no-store" {
			t.Fatal(name, w.Code, w.Body.String())
		}
		return v, w.Body.String()
	}
	v, raw := get(op, product, 200)
	if v.Text != content || v.Blob == "" || v.Editable || v.Change != v.Revision || v.ChangedAt == "" || v.Status != "unknown" || strings.Contains(raw, "<script>") {
		t.Fatal(raw)
	}
	if len(v.Documents) != 7 || !strings.Contains(raw, decision) || strings.Contains(raw, "nested") {
		t.Fatal(raw)
	}
	writeFile(product, "uncommitted")
	if current, _ := get(op, product, 200); current.Text != content {
		t.Fatal("working tree content served")
	}
	for _, name := range []string{"other.md", "../other.md", "/etc/passwd", "docs/../other.md", "docs/decisions/nested/no.md", "docs/*.md"} {
		if _, body := get(op, name, 404); strings.Contains(body, name) {
			t.Fatal(body)
		}
	}
	for _, name := range []string{"docs/architecture.md", "docs/workflows.md", "docs/invariants.md"} {
		if d, body := get(op, name, 200); !d.Withheld || d.Text != "" || d.Blob != "" || strings.Contains(body, "abcdefghijklmnop") {
			t.Fatal(body)
		}
	}
	if d, _ := get(op, "docs/product.md", 200); !d.Missing || d.Status != "missing" {
		t.Fatal(d)
	}
	shared := op
	shared.Operator = false
	shared.Shared = []string{v.Blob}
	get(shared, product, 404)
	shared.Shared = []string{url.PathEscape(product) + ":" + v.Blob}
	get(shared, decision, 404)
	if d, body := get(shared, rootGuide, 200); !d.Withheld || strings.Contains(body, decision) {
		t.Fatal(body)
	}
	putStatus := func(data string) {
		if err := os.WriteFile(status, []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
	}
	for _, state := range []string{"reviewed", "needs-review", "missing", "unknown", "private-value"} {
		putStatus(`{"revision":"` + v.Revision + `","documents":[{"path":"` + product + `","status":"` + state + `","reason":"private-reason"},{"path":"` + decision + `","status":"reviewed"}]}`)
		d, body := get(shared, product, 200)
		if state == "private-value" {
			state = "unknown"
		}
		if d.Status != state || d.Blob != "" || d.Text != content || len(d.Documents) != 1 || strings.Contains(body, "private") {
			t.Fatal(body)
		}
	}
	putStatus("{")
	if d, _ := get(op, product, 200); d.Status != "unknown" {
		t.Fatal(d)
	}
	putStatus(`{"revision":"` + v.Revision + `","documents":[{"path":"` + product + `","status":"reviewed"}]}`)
	cache := filepath.Join(t.TempDir(), "daily.json")
	data := `{"set":{"revision":"` + v.Revision + `","questions":[{"sources":[{"path":"` + product + `"},{"path":"` + decision + `"},{"path":"src/app.js"}]}]}}`
	if err := os.WriteFile(cache, []byte(data), 0600); err != nil {
		t.Fatal(err)
	}
	daily := func() string {
		w := httptest.NewRecorder()
		Daily10Handler(cache, time.Now, shared)(w, httptest.NewRequest("GET", "/api/daily10", nil))
		return w.Body.String()
	}
	if body := daily(); !strings.Contains(body, `"documents":["`+product+`"]`) || strings.Contains(body, decision) || !strings.Contains(body, "src/app.js") {
		t.Fatal(body)
	}
	writeFile(product, content)
	repo.commit(t, "unrelated change", false)
	if d, _ := get(shared, product, 200); d.Status != "unknown" || d.Revision == v.Revision || d.Change != v.Revision {
		t.Fatal(d)
	}
	if body := daily(); strings.Contains(body, product) || strings.Contains(body, "documents") {
		t.Fatal(body)
	}
	writeFile(product, "changed")
	repo.commit(t, "unrelated change", false)
	get(shared, product, 404)
}

func TestGuideProseAndDecisionNames(t *testing.T) {
	repo := newGuideRepo(t)
	writeFile := func(name, data string) {
		t.Helper()
		path := filepath.Join(repo.work, name)
		if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
	}
	const prose = "# Guide\nBasic authentication and basic configuration provide Basic functionality.\n"
	const tokenDecision = "docs/decisions/004-token-rotation.md"
	const secretDecision = "docs/decisions/005-secrets-handling.md"
	writeFile(tokenDecision, "# Token rotation\nBasic configuration notes.\n")
	writeFile(secretDecision, "# Secrets handling\nBasic authentication notes.\n")
	writeFile(".env", "ignored")
	repo.commit(t, prose, false)

	drafts := t.TempDir()
	var created []string
	op := GuideService{
		Repo:     repo.repo,
		Operator: true,
		Guidance: []string{".env"},
		Drafts:   drafts,
		Create:   proposals(&created),
	}
	m := http.NewServeMux()
	RegisterGuide(m, op)
	get := func(name string) (guideSnapshot, string) {
		t.Helper()
		w := httptest.NewRecorder()
		m.ServeHTTP(w, httptest.NewRequest("GET", "/api/guide?doc="+url.QueryEscape(name), nil))
		var v guideSnapshot
		if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &v) != nil {
			t.Fatal(name, w.Code, w.Body.String())
		}
		return v, w.Body.String()
	}

	v, raw := get(rootGuide)
	if v.Secret || !v.Editable || v.Text != prose {
		t.Fatal(raw)
	}
	if !strings.Contains(raw, tokenDecision) || !strings.Contains(raw, secretDecision) || strings.Contains(raw, ".env") {
		t.Fatal(raw)
	}
	for _, name := range []string{tokenDecision, secretDecision} {
		d, body := get(name)
		if d.Withheld || d.Missing || d.Text == "" {
			t.Fatal(name, body)
		}
	}

	// Legacy guide editing must still accept ordinary prose like "basic authentication".
	body, _ := json.Marshal(map[string]string{
		"base": v.Blob,
		"rev":  v.Revision,
		"text": "# Guide\nUpdated basic authentication and basic configuration.\n",
	})
	req := httptest.NewRequest("POST", "/api/guide", strings.NewReader(string(body)))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	m.ServeHTTP(w, req)
	if w.Code != 200 || len(created) != 1 {
		t.Fatal(w.Code, w.Body.String(), created)
	}
}
