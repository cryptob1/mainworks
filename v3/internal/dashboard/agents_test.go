package dashboard

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
	"strings"
	"testing"
)

func TestProjectLabel(t *testing.T) {
	for _, c := range []struct{ name, repo, want string }{
		{"Invoice Portal", "/srv/git/billing.git", "Invoice Portal"},
		{"", "/srv/git/billing.git", "billing"},
		{"  ", "/home/alice/projects/mail-ui", "mail-ui"},
		{"/home/alice/secret", "/srv/git/billing.git", "billing"},
		{"https://user:token@example.org/x.git", "", "Project"},
		{"git@github.com:org/private.git", "/srv/repo.git", "Project"},
		{"<b>Mail</b>", "/srv/git/mail.git", "mail"},
		{"Mail\nInbox", "", "Project"},
		{"sk-ant-api03-AbCdEf0123456789AbCdEf0123", "", "Project"},
		{"", "/srv/git/repo.git", "Project"},
		{"", "/srv/git/.git", "Project"},
		{"", "/srv/git/.hidden.git", "Project"},
		{"", "/srv/3f9a1c22d4e5b6a7c8d9e0f1a2b3c4d5", "Project"},
		{"", "", "Project"},
		{"project", "/srv/git/main.git", "Project"},
		{strings.Repeat("a", 49), "", "Project"},
	} {
		if got := ProjectLabel(c.name, c.repo); got != c.want {
			t.Errorf("ProjectLabel(%q, %q) = %q, want %q", c.name, c.repo, got, c.want)
		}
	}
}

// The API publishes only the label, pool sizes and whether a registry exists.
func TestAgentsPrivacy(t *testing.T) {
	m := http.NewServeMux()
	Register(m, "")
	RegisterAgents(m, Agents{Name: "/srv/private/billing.git", Builders: 2, Reviewers: -1, Registry: true})
	rec := httptest.NewRecorder()
	m.ServeHTTP(rec, httptest.NewRequest("GET", "/api/project", nil))
	var got map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil || rec.Header().Get("Cache-Control") != "no-store" {
		t.Fatal(err, rec.Body.String())
	}
	want := map[string]any{"name": "Project", "builders": 2.0, "reviewers": 0.0, "registry": true}
	if !reflect.DeepEqual(got, want) || strings.Contains(rec.Body.String(), "srv") {
		t.Fatal(rec.Body.String())
	}
	m = http.NewServeMux()
	RegisterAgents(m, Agents{Name: ProjectLabel("Invoice Portal", "/srv/private/billing.git")})
	rec = httptest.NewRecorder()
	m.ServeHTTP(rec, httptest.NewRequest("GET", "/api/project", nil))
	if rec.Body.String() != `{"name":"Invoice Portal","builders":0,"reviewers":0,"registry":false}` {
		t.Fatal(rec.Body.String())
	}
}

// Every page loads the header script, which writes text only and never mutates.
func TestAgentsMarkup(t *testing.T) {
	m := http.NewServeMux()
	Register(m, "")
	rec := httptest.NewRecorder()
	m.ServeHTTP(rec, httptest.NewRequest("GET", "/agents.js", nil))
	script := rec.Body.String()
	for _, want := range []string{"/api/project", "showModal", "BuilderAccounts", "ReviewAccounts", "'Registry'", "mw agents", "mw attention", "/api/version", "engine-version", "updated_source", "'Updated '", "'Binary date '", "'Update unknown'", ".brand-line", ".brand-text"} {
		if rec.Code != http.StatusOK || !strings.Contains(script, want) {
			t.Fatal("agents.js lacks", want)
		}
	}
	for _, banned := range []string{"innerHTML", "POST", "method:", "localStorage"} {
		if strings.Contains(script, banned) {
			t.Fatal("agents.js uses", banned)
		}
	}
	guide, err := os.ReadFile("../guide/page.html")
	if err != nil {
		t.Fatal(err)
	}
	for name, page := range map[string][]byte{"reports": reports, "factory": factory, "guide": guide} {
		head, _, _ := bytes.Cut(page, []byte("</head>"))
		if !bytes.Contains(head, []byte(`<script defer src="/agents.js"></script>`)) || bytes.Contains(page, []byte("MW_PROJECT_NAME")) {
			t.Fatal(name, "lacks the shared header script")
		}
		if bytes.Contains(page, []byte("<small>V3</small>")) || !bytes.Contains(page, []byte(`<span class="brand-text"><span class="brand-line">Mainworks</span></span>`)) {
			t.Fatal(name, "needs the compact two-line brand without a static version tag")
		}
	}
	if bytes.Contains(archiveHTML, []byte("<small>V3</small>")) {
		t.Fatal("archive keeps a static version tag")
	}
}
