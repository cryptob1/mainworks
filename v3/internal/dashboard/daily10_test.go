package dashboard

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestDaily10API(t *testing.T) {
	path := filepath.Join(t.TempDir(), "daily10.json")
	now := func() time.Time { return time.Date(2026, 12, 24, 9, 0, 0, 0, time.Local) }
	get := func(file string) *httptest.ResponseRecorder {
		m := http.NewServeMux()
		RegisterDaily10(m, file, now)
		rec := httptest.NewRecorder()
		m.ServeHTTP(rec, httptest.NewRequest("GET", "/api/daily10", nil))
		return rec
	}
	if rec := get(""); rec.Code != 200 || rec.Body.String() != `{"enabled":false}` {
		t.Fatal("disabled", rec.Code, rec.Body.String())
	}
	// A configured cache that has no set yet shows the control as not ready.
	if rec := get(path); rec.Code != 200 || rec.Body.String() != `{"enabled":true,"today":"2026-12-24"}` || rec.Header().Get("Cache-Control") != "no-store" {
		t.Fatal("before the first set", rec.Code, rec.Body.String())
	}
	data := `{"set":{"day":"2026-12-23","revision":"abc","generated_at":"x","questions":[]},"failed":{"day":"2026-12-24","at":"y"},"recent":["private earlier question"]}`
	if err := os.WriteFile(path, []byte(data), 0o600); err != nil {
		t.Fatal(err)
	}
	body := get(path).Body.String()
	for _, want := range []string{`"stale":true`, `"failed_day":"2026-12-24"`, `"day":"2026-12-23"`} {
		if !strings.Contains(body, want) {
			t.Fatal("missing", want, body)
		}
	}
	if strings.Contains(body, "private earlier question") || strings.Contains(body, `"at"`) {
		t.Fatal("private fields served", body)
	}
	if err := os.WriteFile(path, []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	if rec := get(path); rec.Code != http.StatusServiceUnavailable {
		t.Fatal("corrupt cache served", rec.Code)
	}
}

// Every dashboard view loads the control: the embedded pages, the archive
// review page that inlines it and pages from other handlers.
func TestDaily10OnEveryView(t *testing.T) {
	for name, page := range map[string][]byte{"factory.html": factory, "reports.html": reports} {
		if !bytes.Contains(page, daily10Tag) {
			t.Fatal(name, "does not load /daily10.js")
		}
	}
	if !bytes.Contains(archivePage, daily10Script) || bytes.Contains(archivePage, []byte("<!--daily10-->")) {
		t.Fatal("archive review page does not inline the Daily 10 control")
	}
	m := http.NewServeMux()
	Register(m, "")
	for _, path := range []string{"/overview", "/lead", "/performance", "/product", "/product/quality", "/releases"} {
		rec := httptest.NewRecorder()
		m.ServeHTTP(rec, httptest.NewRequest("GET", path, nil))
		if rec.Code != 200 || !strings.Contains(rec.Body.String(), string(daily10Tag)) {
			t.Fatal(path, "does not load the Daily 10 control", rec.Code)
		}
	}
	rec := httptest.NewRecorder()
	m.ServeHTTP(rec, httptest.NewRequest("GET", "/daily10.js", nil))
	if rec.Code != 200 || !strings.HasPrefix(rec.Header().Get("Content-Type"), "text/javascript") || !bytes.Equal(rec.Body.Bytes(), daily10Script) {
		t.Fatal("daily10.js not served", rec.Code)
	}
	// The script never opens a panel by itself and works without a help link.
	for _, want := range []string{"mainworksDaily10", "header.append(button)", "box.hidden=true"} {
		if !strings.Contains(string(daily10Script), want) {
			t.Fatal("daily10.js lacks", want)
		}
	}
	// Pages from other handlers get the tag before </head>, once.
	page := WithDaily10(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		io.WriteString(w, "<html><head><title>Lead</title></head><body><header></header></body></html>")
	})
	rec = httptest.NewRecorder()
	page(rec, httptest.NewRequest("GET", "/lead/conversation", nil))
	if got := rec.Body.String(); rec.Code != 200 || !strings.Contains(got, string(daily10Tag)+"</head>") || strings.Count(got, "/daily10.js") != 1 {
		t.Fatal("wrapped page", rec.Code, got)
	}
	data := WithDaily10(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusAccepted)
		io.WriteString(w, `{"head":"</head>"}`)
	})
	rec = httptest.NewRecorder()
	data(rec, httptest.NewRequest("GET", "/x", nil))
	if rec.Code != http.StatusAccepted || rec.Body.String() != `{"head":"</head>"}` {
		t.Fatal("non-HTML response changed", rec.Code, rec.Body.String())
	}
}

// The private archive listener serves the same cache as mw operator.
func TestDaily10OnArchive(t *testing.T) {
	path := filepath.Join(t.TempDir(), "daily10.json")
	t.Setenv("MW_DAILY10_FILE", path)
	h := Archive("")
	rec := httptest.NewRecorder()
	h(rec, httptest.NewRequest("GET", "/api/daily10", nil))
	if rec.Code != 200 || !strings.HasPrefix(rec.Body.String(), `{"enabled":true`) {
		t.Fatal("archive Daily 10", rec.Code, rec.Body.String())
	}
	rec = httptest.NewRecorder()
	h(rec, httptest.NewRequest("GET", "/", nil))
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), "mainworksDaily10") {
		t.Fatal("archive page lacks the control", rec.Code)
	}
	rec = httptest.NewRecorder()
	h(rec, httptest.NewRequest("GET", "/other", nil))
	if rec.Code != http.StatusNotFound {
		t.Fatal("archive serves other paths", rec.Code)
	}
}

// Guide links stay private by default. Only a listener whose document reader
// still shares the exact blob serves a link. Blobs and conflicts never leave.
func TestDaily10GuideLinks(t *testing.T) {
	now := time.Date(2026, 12, 24, 9, 0, 0, 0, time.Local)
	if got := Daily10GuideLink("docs/guide notes.md"); got != "/product/guide?doc=docs%2Fguide+notes.md" {
		t.Fatal("link", got)
	}
	src := []Daily10Source{{Path: "docs/guide.md", Line: 2, Guide: Daily10GuideLink("docs/guide.md"), Blob: "b10b"}, {Path: "src/notes.js", Line: 1}}
	f := Daily10File{Set: &Daily10Set{Day: "2026-12-24", Revision: "rev", Questions: []Daily10Question{{ID: "a", Question: "Q?", Options: []string{"x", "y", "z"}, Sources: src}}},
		Conflicts: []Daily10Conflict{{Path: "docs/clash.md", Digest: "d1", Revision: "rev"}}}
	encode := func(v Daily10View) string {
		t.Helper()
		data, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		return string(data)
	}
	shared := func(path, blob string) bool { return path == "docs/guide.md" && blob == "b10b" }
	moved := func(path, blob string) bool { return path == "docs/guide.md" && blob == "other" }
	for name, body := range map[string]string{"legacy": encode(Daily10Public(f, now)), "moved": encode(Daily10PublicLinked(f, now, moved))} {
		if strings.Contains(body, "/product/guide") || strings.Contains(body, "b10b") || strings.Contains(body, "clash") {
			t.Fatal(name, "serves a link, a blob or a conflict", body)
		}
	}
	if body := encode(Daily10PublicLinked(f, now, shared)); !strings.Contains(body, `"guide":"/product/guide?doc=docs%2Fguide.md"`) || strings.Count(body, `"guide"`) != 1 || strings.Contains(body, "b10b") || strings.Contains(body, "clash") {
		t.Fatal("linked view", body)
	}
	if src[0].Blob != "b10b" || src[0].Guide == "" {
		t.Fatal("the public view changed the cached set")
	}
	path := filepath.Join(t.TempDir(), "daily10.json")
	data, err := json.Marshal(f)
	if err == nil {
		err = os.WriteFile(path, data, 0o600)
	}
	if err != nil {
		t.Fatal(err)
	}
	clock := func() time.Time { return now }
	for link, h := range map[bool]http.HandlerFunc{false: Daily10Handler(path, clock), true: Daily10HandlerLinked(path, clock, shared)} {
		rec := httptest.NewRecorder()
		h(rec, httptest.NewRequest("GET", "/api/daily10", nil))
		if body := rec.Body.String(); rec.Code != 200 || strings.Contains(body, "/product/guide") != link || strings.Contains(body, "b10b") || strings.Contains(body, "clash") {
			t.Fatal("handler", link, rec.Code, body)
		}
	}
}
