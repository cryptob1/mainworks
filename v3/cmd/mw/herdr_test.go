package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestHerdrBoundSessions(t *testing.T) {
	dir := t.TempDir()
	write := func(name, body string) string {
		t.Helper()
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, []byte(body), 0700); err != nil {
			t.Fatal(err)
		}
		return path
	}
	exe := write("fake", `#!/bin/sh
set -eu
cd "${0%/*}"
test "$1" = --session && test "$2" = local-private || exit 1
shift 2
echo "$1 $2" >> calls
case "$1 $2" in
 'pane list') cat list;;
 'pane read')
  test "$*" = 'pane read --source visible --lines 40 --format text pane-private' || exit 1
  if test -f swap; then cp swap list; fi
  if test -f fail; then echo sensitive-error >&2; echo sensitive-output; exit 1; fi
  if test -f large; then head -c 70000 /dev/zero; exit; fi
  printf 'hello <script>\nAPI_KEY=private-value\nBearer hidden\n';;
 'agent prompt')
  test "$#" = 4 && test "$3" = pane-private || exit 1
  printf '%s' "$4" > sent;;
 *) exit 1;;
esac
`)
	config := `{"repo":"/bound.git","executable":"` + exe + `","session":"local-private","panes":[
{"name":"Blue","pane_id":"pane-private","workspace_id":"ws-private","terminal_id":"term-private","agent":"codex","prompt":true},
{"name":"Gold","pane_id":"second","workspace_id":"ws-private","terminal_id":"two","agent":"claude","prompt":false}]}`
	path := write("config", config)
	list := `{"result":{"panes":[
{"pane_id":"foreign","workspace_id":"other","terminal_id":"elsewhere","agent":"codex","agent_status":"working"},
{"pane_id":"pane-private","workspace_id":"ws-private","terminal_id":"term-private","agent":"codex","agent_status":"working","title":"hidden"},
{"pane_id":"second","workspace_id":"ws-private","terminal_id":"two","agent":"claude","agent_status":"idle"}]}}`
	write("list", list)
	mux := func(operator bool, repo string) *http.ServeMux {
		m := http.NewServeMux()
		registerHerdr(m, path, repo, operator)
		return m
	}
	request := func(m http.Handler, route, body, origin string) *httptest.ResponseRecorder {
		t.Helper()
		method := "GET"
		if body != "" {
			method = "POST"
		}
		r := httptest.NewRequest(method, "/api/herdr"+route, strings.NewReader(body))
		r.Header.Set("Origin", origin)
		r.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		m.ServeHTTP(w, r)
		return w
	}
	const origin = "http://example.com"
	shared, operator := mux(false, "/bound.git"), mux(true, "/bound.git")
	if w := request(mux(true, "/other.git"), "", "", ""); w.Code != 204 {
		t.Fatal("wrong project", w.Code)
	}
	w := request(shared, "", "", "")
	if strings.TrimSpace(w.Body.String()) != `[{"name":"Blue","state":"working"},{"name":"Gold","state":"idle"}]` {
		t.Fatal(w.Body.String())
	}
	var rows []herdrTile
	w = request(operator, "", "", "")
	if json.Unmarshal(w.Body.Bytes(), &rows) != nil || len(rows) != 2 || rows[0].Handle == "" || !rows[0].Prompt || rows[1].Prompt {
		t.Fatal(w.Body.String())
	}
	preview := `{"handle":"` + rows[0].Handle + `"}`
	prompt := `{"handle":"` + rows[0].Handle + `","text":"check $(false) ; details"}`
	for _, route := range []string{"/preview", "/prompt"} {
		if request(shared, route, prompt, origin).Code < 400 || request(operator, route, prompt, "http://foreign").Code != 403 {
			t.Fatal("access boundary", route)
		}
	}
	for _, body := range []string{`{"handle":"pane-private","text":"hello"}`, strings.Replace(prompt, rows[0].Handle, rows[1].Handle, 1), strings.Replace(prompt, "check", "--flag", 1), strings.Replace(prompt, "check", `a\nb`, 1), prompt + "{}", `{"pane_id":"foreign","text":"hello"}`} {
		if request(operator, "/prompt", body, origin).Code < 400 {
			t.Fatal("bad prompt accepted")
		}
	}
	w = request(operator, "/preview", preview, origin)
	if w.Code != 200 || w.Header().Get("Cache-Control") != "private, no-store" || !strings.Contains(w.Body.String(), "hello") || strings.Contains(w.Body.String(), "private-value") || strings.Contains(w.Body.String(), "hidden") {
		t.Fatal(w.Code, w.Body.String())
	}
	stale := strings.Replace(list, "term-private", "reused", 1)
	write("swap", stale)
	if w = request(operator, "/preview", preview, origin); w.Code != 409 || w.Body.Len() != 0 {
		t.Fatal("stale read", w.Body.String())
	}
	if request(operator, "/prompt", prompt, origin).Code != 409 {
		t.Fatal("stale prompt")
	}
	if _, err := os.Stat(filepath.Join(dir, "sent")); !os.IsNotExist(err) {
		t.Fatal("unexpected prompt")
	}
	for _, status := range []string{"unknown", "running", "", "idle", "working", "blocked", "done"} {
		live := strings.Replace(list, `"working","title"`, `"`+status+`","title"`, 1)
		write("list", live)
		write("swap", live)
		active := status == "idle" || status == "working" || status == "blocked" || status == "done"
		want := status
		if !active {
			want = "unknown"
		}
		if w = request(shared, "", "", ""); strings.TrimSpace(w.Body.String()) != `[{"name":"Blue","state":"`+want+`"},{"name":"Gold","state":"idle"}]` {
			t.Fatal("shared status", status, w.Body.String())
		}
		var current []herdrTile
		w = request(operator, "", "", "")
		if json.Unmarshal(w.Body.Bytes(), &current) != nil || len(current) != 2 || current[0].State != want || (current[0].Handle != "") != active || current[0].Prompt != active {
			t.Fatal("operator status", status, w.Body.String())
		}
		if !active {
			if request(operator, "/preview", preview, origin).Code != 409 || request(operator, "/prompt", prompt, origin).Code != 409 {
				t.Fatal("inactive handle accepted", status)
			}
			if _, err := os.Stat(filepath.Join(dir, "sent")); !os.IsNotExist(err) {
				t.Fatal("unexpected prompt", status)
			}
			continue
		}
		if w = request(operator, "/preview", preview, origin); w.Code != 200 || !strings.Contains(w.Body.String(), "hello") {
			t.Fatal("preview refused", status, w.Code)
		}
		if request(operator, "/prompt", strings.Replace(prompt, "check", status, 1), origin).Code != 200 {
			t.Fatal("prompt refused", status)
		}
		if got, err := os.ReadFile(filepath.Join(dir, "sent")); err != nil || string(got) != status+" $(false) ; details" {
			t.Fatal("wrong argv", status, err)
		}
	}
	for _, fault := range []string{"large", "fail"} {
		write(fault, "")
		if w = request(operator, "/preview", preview, origin); w.Code != 409 || w.Body.Len() != 0 {
			t.Fatal("unsafe error", fault, w.Code)
		}
	}
	if err := os.Chmod(path, 0644); err != nil || loadHerdr(path, "/bound.git") != nil || request(operator, "/prompt", prompt, origin).Code != 409 {
		t.Fatal("insecure config accepted", err)
	}
}
