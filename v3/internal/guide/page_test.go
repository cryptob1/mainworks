package guide

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

func TestRegister(t *testing.T) {
	rows := register()
	if len(rows) != 20 {
		t.Fatal(len(rows))
	}
	for i, r := range rows {
		if r.ID != strconv.Itoa(i+1) || r.Decision == "" || r.Check == "" || r.Scope == "" {
			t.Fatal(r)
		}
	}
	for _, path := range []string{"/help", "/map", "/architecture"} {
		w := httptest.NewRecorder()
		Page(w, httptest.NewRequest("GET", path, nil))
		if !strings.Contains(w.Body.String(), "</html>") {
			t.Fatal("incomplete page", path)
		}
	}
}

var guidePaths = []string{"/help", "/map", "/architecture"}

const deckLink = `href="/help/deck/" target="_blank"`

func writeDeck(t *testing.T) string {
	dir := t.TempDir()
	for name := range deckTypes {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("0123456789 "+name), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("MW_HELP_DECK", dir)
	return dir
}

func fetch(h http.HandlerFunc, path string, header ...string) *httptest.ResponseRecorder {
	r := httptest.NewRequest("GET", path, nil)
	if len(header) == 2 {
		r.Header.Set(header[0], header[1])
	}
	w := httptest.NewRecorder()
	h(w, r)
	return w
}

func linked(t *testing.T, want bool) {
	t.Helper()
	for _, path := range guidePaths {
		body := fetch(Page, path).Body.String()
		if strings.Contains(body, deckLink) != want {
			t.Fatalf("%s deck link present=%v, want %v", path, !want, want)
		}
		if want && !strings.Contains(body, "(opens in a new tab)") {
			t.Fatal("missing new tab indication", path)
		}
	}
}

func TestDeckLink(t *testing.T) {
	t.Setenv("MW_HELP_DECK", "")
	linked(t, false)
	dir := writeDeck(t)
	linked(t, true)
	t.Setenv("MW_HELP_DECK", "relative/web")
	linked(t, false)
	t.Setenv("MW_HELP_DECK", dir)
	if err := os.Remove(filepath.Join(dir, "story.vtt")); err != nil {
		t.Fatal(err)
	}
	linked(t, false)
	if w := fetch(Deck, "/help/deck/"); w.Code != http.StatusNotFound {
		t.Fatal("incomplete deck served", w.Code)
	}
}

func TestDeckFiles(t *testing.T) {
	t.Setenv("MW_HELP_DECK", "")
	if w := fetch(Deck, "/help/deck/"); w.Code != http.StatusNotFound {
		t.Fatal("unset deck served", w.Code)
	}
	dir := writeDeck(t)
	w := fetch(Deck, "/help/deck/")
	if w.Code != 200 || !strings.Contains(w.Body.String(), "index.html") || !strings.HasPrefix(w.Header().Get("Content-Type"), "text/html") {
		t.Fatal("index", w.Code, w.Header())
	}
	for name, kind := range deckTypes {
		w := fetch(Deck, "/help/deck/"+name)
		if w.Code != 200 || w.Header().Get("Content-Type") != kind || !strings.HasSuffix(w.Body.String(), name) {
			t.Fatal(name, w.Code, w.Header().Get("Content-Type"))
		}
	}
	w = fetch(Deck, "/help/deck/story.mp4", "Range", "bytes=2-5")
	if w.Code != http.StatusPartialContent || w.Body.String() != "2345" || w.Header().Get("Accept-Ranges") != "bytes" {
		t.Fatal("range", w.Code, w.Body.String())
	}
	if err := os.Mkdir(filepath.Join(dir, "assets"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "secret.txt"), []byte("no"), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{"/help/deck/secret.txt", "/help/deck/assets/", "/help/deck/../page.go", "/help/deck/%2e%2e/page.go", "/help/deck/index.html/", "/help/deck/sub/index.html", "/help/index.html"} {
		if w := fetch(Deck, path); w.Code != http.StatusNotFound {
			t.Fatal("served", path, w.Code)
		}
	}
}

func TestDeckSymlinks(t *testing.T) {
	dir := writeDeck(t)
	outside := filepath.Join(t.TempDir(), "outside.jpg")
	if err := os.WriteFile(outside, []byte("outside"), 0o644); err != nil {
		t.Fatal(err)
	}
	linkedRoot := filepath.Join(t.TempDir(), "web")
	if err := os.Symlink(dir, linkedRoot); err != nil {
		t.Skip("symlinks unavailable:", err)
	}
	t.Setenv("MW_HELP_DECK", linkedRoot)
	if w := fetch(Deck, "/help/deck/"); w.Code != http.StatusNotFound {
		t.Fatal("symlinked root served", w.Code)
	}
	t.Setenv("MW_HELP_DECK", dir)
	os.Remove(filepath.Join(dir, "manual.jpg"))
	if err := os.Symlink(outside, filepath.Join(dir, "manual.jpg")); err != nil {
		t.Fatal(err)
	}
	if w := fetch(Deck, "/help/deck/manual.jpg"); w.Code != http.StatusNotFound {
		t.Fatal("symlink served", w.Code)
	}
	linked(t, false)
}

func TestDeckRoute(t *testing.T) {
	writeDeck(t)
	m := http.NewServeMux()
	m.HandleFunc("GET /help/deck/", Deck)
	w := httptest.NewRecorder()
	m.ServeHTTP(w, httptest.NewRequest("GET", "/help/deck", nil))
	if (w.Code != http.StatusMovedPermanently && w.Code != http.StatusTemporaryRedirect) || w.Header().Get("Location") != "/help/deck/" {
		t.Fatal("redirect", w.Code, w.Header().Get("Location"))
	}
}
