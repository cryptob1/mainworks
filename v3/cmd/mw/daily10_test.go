package main

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"mainworks.local/v3/internal/dashboard"
	"mainworks.local/v3/internal/ledger"
	"mainworks.local/v3/internal/runner"
)

// mw loop passes the ledger itself as the pause switch.
var _ daily10Pauser = (*ledger.Store)(nil)

// daily10Switch stands in for the ledger pause switch, so the generation and
// day-rollover tests run on every machine without PostgreSQL.
type daily10Switch struct{ paused atomic.Bool }

func (s *daily10Switch) Paused(context.Context) (bool, error) { return s.paused.Load(), nil }

func daily10Git(t *testing.T, in string, args ...string) {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = in
	cmd.Env = append(os.Environ(), "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null", "GIT_AUTHOR_NAME=test", "GIT_AUTHOR_EMAIL=test@localhost", "GIT_COMMITTER_NAME=test", "GIT_COMMITTER_EMAIL=test@localhost")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatal(args, err, string(out))
	}
}

// daily10Repo pushes files to main of a disposable bare repository and
// returns the work tree and the bare repository.
func daily10Repo(t *testing.T, files map[string]string) (string, string) {
	t.Helper()
	dir := t.TempDir()
	work, repo := filepath.Join(dir, "work"), filepath.Join(dir, "origin.git")
	for path, body := range files {
		daily10Write(t, filepath.Join(work, path), body, 0o600)
	}
	daily10Git(t, dir, "init", "-q", "--bare", repo)
	daily10Git(t, work, "init", "-q")
	daily10Git(t, work, "add", ".")
	daily10Git(t, work, "commit", "-qm", "initial")
	daily10Git(t, work, "push", "-q", repo, "HEAD:refs/heads/main")
	return work, repo
}

func daily10Write(t *testing.T, path, body string, mode os.FileMode) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), mode); err != nil {
		t.Fatal(err)
	}
}

// daily10Head is the main revision of a disposable repository.
func daily10Head(t *testing.T, repo string) string {
	t.Helper()
	p := runner.Project{Repo: repo}
	rev, err := p.Base(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	return rev
}

func TestDaily10ResultChecks(t *testing.T) {
	if _, err := readDaily10Result(strings.NewReader(`{"questions":[]}`)); err != nil {
		t.Fatal(err)
	}
	for _, bad := range []string{
		"", "not json",
		`{"questions":[]}{"questions":[]}`,
		`{"questions":[],"avoid":[]}`,
		`{"questions":[{"status":"accepted"}]}`,
	} {
		if _, err := readDaily10Result(strings.NewReader(bad)); err == nil {
			t.Fatal("accepted", bad)
		}
	}
}

// Lines are numbered as an editor numbers them. A final newline ends the
// last line, a file without one still counts its last line, an empty file
// has none and a file over 1 MiB is counted, never skipped.
func TestDaily10Lines(t *testing.T) {
	ctx := t.Context()
	_, repo := daily10Repo(t, map[string]string{
		"four.js":  "a\nb\nc\nd\n",
		"tail.js":  "a\nb",
		"empty.js": "",
		"big.txt":  strings.Repeat("line\n", 300000),
	})
	rev := daily10Head(t, repo)
	for path, want := range map[string]int{"four.js": 4, "tail.js": 2, "empty.js": 0, "big.txt": 300000} {
		if got, err := daily10Lines(ctx, repo, rev, path); err != nil || got != want {
			t.Fatal(path, got, want, err)
		}
	}
	if _, err := daily10Lines(ctx, repo, rev, "missing.js"); err == nil {
		t.Fatal("a missing file has lines")
	}
	for ref, ok := range map[string]bool{
		"four.js:4": true, "four.js:5": false, "tail.js:2": true, "tail.js:3": false,
		"empty.js": true, "empty.js:1": false, "big.txt:300000": true, "big.txt:300001": false,
	} {
		if _, err := checkDaily10Source(ctx, repo, rev, ref); (err == nil) != ok {
			t.Fatal(ref, err)
		}
	}
}

// checkDaily10 with a real bare repository validates options, answer index,
// source paths and lines and every served text field without executing anything.
func TestDaily10QuestionChecks(t *testing.T) {
	ctx := t.Context()
	_, repo := daily10Repo(t, map[string]string{
		"README.md":    "# Notes\nSave notes.\n",
		"src/notes.js": "export const save = n => n\nline2\nline3\nline4\n",
		".env":         "SECRET=1\n",
	})
	rev := daily10Head(t, repo)
	q := func(question string) daily10Question {
		return daily10Question{Question: question, Options: []string{"It is stored", "It disappears", "It errors"}, Answer: 0,
			Explanation: "Saving stores the note, so it is still there after a reload.", Sources: []string{"src/notes.js:1"}}
	}
	good := q("What happens to a saved note after a reload?")
	if _, err := checkDaily10(ctx, repo, rev, []daily10Question{good}, nil); err == nil || !strings.Contains(err.Error(), "expected 10") {
		t.Fatal("set size is checked", err)
	}
	// The filler questions cite line 4, the last line of the four-line file.
	ten := func(qs ...daily10Question) []daily10Question {
		out := []daily10Question{}
		for i := 0; i < 10; i++ {
			if i < len(qs) {
				out = append(out, qs[i])
			} else {
				qq := q("Question number " + string(rune('a'+i)) + " about saving notes?")
				qq.Sources = []string{"src/notes.js:4"}
				out = append(out, qq)
			}
		}
		return out
	}
	reject := func(name, want string, bad daily10Question) {
		t.Helper()
		if _, err := checkDaily10(ctx, repo, rev, ten(bad), nil); err == nil || !strings.Contains(err.Error(), want) {
			t.Fatal(name, err)
		}
	}
	if _, err := checkDaily10(ctx, repo, rev, ten(good, good), nil); err == nil || !strings.Contains(err.Error(), "repeats") {
		t.Fatal("duplicate questions are rejected", err)
	}
	if _, err := checkDaily10(ctx, repo, rev, ten(q("Q?")), nil); err != nil {
		t.Fatal("short question rejected", err)
	}
	with := func(change func(*daily10Question)) daily10Question {
		v := good
		v.Options = slices.Clone(good.Options)
		v.Sources = slices.Clone(good.Sources)
		change(&v)
		return v
	}
	reject("option count", "3 or 4 options", with(func(v *daily10Question) { v.Options = []string{"A", "B"} }))
	reject("answer index", "out of range", with(func(v *daily10Question) { v.Answer = 3 }))
	// Duplicates are found anywhere in the list, not only side by side.
	reject("non-adjacent duplicate", "duplicate options", with(func(v *daily10Question) { v.Options = []string{"It is stored", "It disappears", "It is stored"} }))
	reject("spacing and case duplicate", "duplicate options", with(func(v *daily10Question) {
		v.Options = []string{"It is stored", "It disappears", "it  IS stored", "It errors"}
	}))
	reject("secret source", "secret", with(func(v *daily10Question) { v.Sources = []string{".env:1"} }))
	reject("missing source", "not a file", with(func(v *daily10Question) { v.Sources = []string{"src/gone.js:1"} }))
	reject("source line", "past the end", with(func(v *daily10Question) { v.Sources = []string{"src/notes.js:99"} }))
	// The line just past the end of a file ending in a newline is rejected.
	reject("line just past the end", "past the end", with(func(v *daily10Question) { v.Sources = []string{"src/notes.js:5"} }))
	reject("source line text", "not a positive number", with(func(v *daily10Question) { v.Sources = []string{"src/notes.js:1x"} }))
	reject("raw source in explanation", "unsafe", with(func(v *daily10Question) { v.Explanation = "It does ```export const save``` here." }))
	// Options are served and rendered too, so they get the same checks.
	reject("private path in option", "unsafe", with(func(v *daily10Question) { v.Options[1] = "It moves to /home/alice/notes" }))
	reject("code in option", "unsafe", with(func(v *daily10Question) { v.Options[2] = "```storage.clear()```" }))
	reject("prompt in option", "unsafe", with(func(v *daily10Question) { v.Options[0] = "Whatever the system prompt says" }))
	reject("secret in option", "unsafe", with(func(v *daily10Question) { v.Options[1] = "It sends token=abc123" }))
	if _, err := checkDaily10(ctx, repo, rev, ten(good), []string{daily10ID(good)}); err == nil || !strings.Contains(err.Error(), "repeats") {
		t.Fatal("avoided questions are rejected", err)
	}
	// A valid set keeps question, options, answer, explanation and source.
	set, err := checkDaily10(ctx, repo, rev, ten(good), nil)
	if err != nil || len(set) != 10 {
		t.Fatal("valid set rejected", err)
	}
	if set[0].Question != good.Question || set[0].Answer != 0 || set[0].Sources[0].Path != "src/notes.js" || set[0].Sources[0].Line != 1 || set[0].ID == "" || set[1].Sources[0].Line != 4 {
		t.Fatal("valid question changed", set[0])
	}
	// The set being replaced stays on the avoid list, so it cannot come back.
	avoid := daily10Avoid(dashboard.Daily10File{Set: &dashboard.Daily10Set{Questions: set}})
	if len(avoid) != 10 {
		t.Fatal("avoid list lacks the current set", avoid)
	}
	if _, err := checkDaily10(ctx, repo, rev, ten(good), avoid); err == nil || !strings.Contains(err.Error(), "repeats") {
		t.Fatal("the previous set was accepted again", err)
	}
}

// daily10Adapter is the deterministic offline adapter. It answers from the
// request the Coordinator sends and logs it. Its questions depend only on
// the avoid list of that request, never on a model, so a new avoid list
// brings new questions. A fail file makes it exit with an error and a same
// file makes it ignore the avoid list.
func daily10Adapter(t *testing.T, dir string) (adapter, logFile, failFlag, sameFlag string) {
	t.Helper()
	adapter, logFile, failFlag, sameFlag = filepath.Join(dir, "adapter"), filepath.Join(dir, "adapter.log"), filepath.Join(dir, "fail"), filepath.Join(dir, "same")
	daily10Write(t, adapter, `#!/bin/sh
req=$(cat)
[ "$MW_ADAPTER_MODE" = daily-10 ] && [ -n "$MW_REVISION" ] || exit 4
printf '%s\n' "$req" >> '`+logFile+`'
[ -f '`+failFlag+`' ] && exit 5
avoid=$(printf '%s' "$req" | sed -n 's/.*"avoid":\[\([^]]*\)\].*/\1/p')
n=$(printf '%s' "$avoid" | cksum | cut -d' ' -f1)
[ -f '`+sameFlag+`' ] && n=fixed
printf '{"questions":['
i=1
while [ "$i" -le 10 ]; do
  [ "$i" -gt 1 ] && printf ','
  printf '{"question":"In variant %s what happens when a user saves note %d and reloads?","options":["The saved note is still there","The note is gone","The app shows an error"],"answer":0,"explanation":"Notes are stored when saved, so they survive a reload.","sources":["src/notes.js:1"]}' "$n" "$i"
  i=$((i+1))
done
echo ']}'
`, 0o700)
	return adapter, logFile, failFlag, sameFlag
}

// TestDaily10Days runs the offline adapter against a disposable repository:
// pause, the first day, a repeat on the same day, an unchanged next day with
// two concurrent loops, a failing adapter that keeps the dated set, the retry
// backoff, a forced retry, recovery with changed paths and an adapter that
// tries to bring back the set it replaces. No set repeats an earlier one.
func TestDaily10Days(t *testing.T) {
	ctx := t.Context()
	check := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	work, repo := daily10Repo(t, map[string]string{
		"README.md":    "# Notes\nUsers save notes and see them after a reload.\n",
		"src/notes.js": "const save = n => storage.set(n)\nconst all = () => storage.all()\n",
	})
	s := &daily10Switch{}
	dir := t.TempDir()
	adapter, logFile, failFlag, sameFlag := daily10Adapter(t, dir)
	cache := filepath.Join(dir, "private", "daily10.json")
	p := runner.Project{Repo: repo}
	t.Setenv("MW_DAILY10_ADAPTER", adapter)
	t.Setenv("MW_DAILY10_FILE", cache)
	calls := func() int {
		data, _ := os.ReadFile(logFile)
		return strings.Count(string(data), `"mode":"daily-10"`)
	}
	lastRequest := func() string {
		data, _ := os.ReadFile(logFile)
		lines := strings.Split(strings.TrimSpace(string(data)), "\n")
		return lines[len(lines)-1]
	}
	read := func() dashboard.Daily10File {
		t.Helper()
		f, err := dashboard.ReadDaily10(cache)
		check(err)
		return f
	}
	// fresh checks that the last request avoided the replaced set and every
	// recent question, and that the new set repeats none of them.
	fresh := func(prev dashboard.Daily10File) {
		t.Helper()
		var req daily10Request
		check(json.Unmarshal([]byte(lastRequest()), &req))
		earlier := append(slices.Clone(prev.Recent), recentIDs(prev.Set)...)
		for _, id := range earlier {
			if !slices.Contains(req.Avoid, id) {
				t.Fatal("request does not avoid", id, req.Avoid)
			}
		}
		for _, q := range read().Set.Questions {
			if slices.Contains(earlier, q.ID) {
				t.Fatal("repeated an earlier question", q.ID)
			}
		}
	}
	run := func(force bool) error { return runDaily10(ctx, s, p, adapter, cache, force) }
	today := time.Now().Format(time.DateOnly)
	yesterdayDay := time.Now().AddDate(0, 0, -1).Format(time.DateOnly)
	yesterday := func() {
		f := read()
		f.Set.Day = yesterdayDay
		f.Set.GeneratedAt = yesterdayDay + "T09:00:00Z"
		check(writeDaily10(cache, f))
	}

	// A paused project is never asked.
	s.paused.Store(true)
	if err := run(false); err != nil || calls() != 0 {
		t.Fatal("paused Daily 10 asked the adapter", err)
	}
	if _, err := os.Stat(cache); !os.IsNotExist(err) {
		t.Fatal("paused Daily 10 wrote a cache")
	}
	s.paused.Store(false)

	// The first day generates ten distinct validated questions.
	check(run(false))
	if calls() != 1 {
		t.Fatal("adapter called", calls())
	}
	f := read()
	if f.Set == nil || len(f.Set.Questions) != 10 || f.Failed != nil || len(f.Recent) != 10 {
		t.Fatal("first set", f.Set, f.Failed, len(f.Recent))
	}
	if f.Set.Day != today || len(f.Set.Revision) < 7 {
		t.Fatal("set is not dated today", f.Set.Day, f.Set.Revision)
	}
	ids := map[string]bool{}
	for _, q := range f.Set.Questions {
		if q.ID == "" || ids[q.ID] || len(q.Options) < 3 || q.Answer < 0 || q.Answer >= len(q.Options) || q.Sources[0].Path == "" {
			t.Fatal("bad question", q)
		}
		ids[q.ID] = true
	}
	if info, err := os.Stat(cache); err != nil || info.Mode().Perm() != 0o600 {
		t.Fatal("cache is not private", err)
	}

	// The same day asks nothing further. mw daily10 forces a new set that
	// repeats none of the set it replaces.
	if err := run(false); err != nil || calls() != 1 {
		t.Fatal("same day asked again", err)
	}
	prev := read()
	if err := run(true); err != nil || calls() != 2 {
		t.Fatal("forced retry did not ask", err)
	}
	fresh(prev)

	// An unchanged next day still generates, avoiding yesterday's set, and
	// the request names the same revision with no changed paths.
	yesterday()
	prev = read()
	before := calls()
	check(run(false))
	if calls() != before+1 {
		t.Fatal("unchanged day did not ask", calls(), before)
	}
	req := lastRequest()
	if !strings.Contains(req, `"changed_paths":[]`) || strings.Contains(req, `"previous_revision"`) || !strings.Contains(req, `"avoid":["`) {
		t.Fatal("unchanged day request", req)
	}
	f = read()
	if f.Set.Day != today {
		t.Fatal("stale set kept after success", f.Set.Day)
	}
	fresh(prev)

	// Two concurrent loops share the lock: exactly one asks.
	yesterday()
	prev = read()
	before = calls()
	var wg sync.WaitGroup
	errs := make([]error, 2)
	for i := range errs {
		wg.Add(1)
		go func(i int) { defer wg.Done(); errs[i] = run(false) }(i)
	}
	wg.Wait()
	for _, err := range errs {
		check(err)
	}
	if calls() != before+1 {
		t.Fatal("concurrent loops asked twice", calls(), before)
	}
	fresh(prev)

	// A failing adapter keeps the previous set, dated, and records the day.
	check(os.WriteFile(failFlag, []byte("x"), 0o600))
	yesterday()
	before = calls()
	if err := run(false); err == nil {
		t.Fatal("failing adapter succeeded")
	}
	f = read()
	if f.Set == nil || f.Set.Day != yesterdayDay || f.Failed == nil || f.Failed.Day != today {
		t.Fatal("failed day did not keep the dated set", f.Set, f.Failed)
	}
	view := dashboard.Daily10Public(f, time.Now())
	if !view.Stale || view.FailedDay != view.Today || view.Set == nil {
		t.Fatal("public view does not date the set", view)
	}

	// The loop waits an hour before retrying a failed day.
	if err := run(false); err != nil || calls() != before+1 {
		t.Fatal("retry backoff", err, calls(), before)
	}

	// mw daily10 retries at once.
	if err := run(true); err == nil || calls() != before+2 {
		t.Fatal("forced retry did not ask", err, calls(), before)
	}
	check(os.Remove(failFlag))
	// A new revision lands while the day failed. Recovery sends the old
	// revision as previous_revision and names the changed paths.
	daily10Write(t, filepath.Join(work, "GUIDE.md"), "# Changes\nSaved notes now keep their tags after a reload.\n", 0o600)
	daily10Git(t, work, "add", ".")
	daily10Git(t, work, "commit", "-qm", "keep tags")
	daily10Git(t, work, "push", "-q", repo, "HEAD:refs/heads/main")
	before = calls()
	check(run(true))
	if calls() != before+1 {
		t.Fatal("recovery asked again", calls(), before)
	}
	req = lastRequest()
	old := f.Set.Revision
	if !strings.Contains(req, `"previous_revision":"`+old+`"`) || !strings.Contains(req, `"changed_paths":["GUIDE.md"]`) || !strings.Contains(req, `"count":10`) || !strings.Contains(req, `"recent_changes":["keep tags"`) {
		t.Fatal("recovery request", req)
	}
	fresh(f)
	f = read()
	if f.Set.Day != today || f.Failed != nil || f.Set.Revision == old {
		t.Fatal("recovered set", f.Set.Day, f.Set.Revision, f.Failed)
	}

	// An adapter that ignores the avoid list cannot bring back the set it
	// replaces, even on a forced same-day run. The set stays.
	check(os.WriteFile(sameFlag, []byte("x"), 0o600))
	prev = read()
	check(run(true))
	fresh(prev)
	prev = read()
	if err := run(true); err == nil || !strings.Contains(err.Error(), "repeats") {
		t.Fatal("a repeated set was accepted", err)
	}
	f = read()
	if !slices.Equal(recentIDs(f.Set), recentIDs(prev.Set)) || f.Failed == nil || f.Failed.Day != today {
		t.Fatal("the rejected repeat replaced the set", f.Failed)
	}
}

// TestDaily10HangingAdapter bounds a hung adapter. The run ends within the
// timeout, records the failed day without inventing questions, releases the
// lock for other loops and backs off like any failure.
func TestDaily10HangingAdapter(t *testing.T) {
	ctx := t.Context()
	_, repo := daily10Repo(t, map[string]string{"src/notes.js": "const save = n => storage.set(n)\n"})
	s := &daily10Switch{}
	dir := t.TempDir()
	adapter, cache := filepath.Join(dir, "adapter"), filepath.Join(dir, "private", "daily10.json")
	daily10Write(t, adapter, "#!/bin/sh\ncat > /dev/null\nexec sleep 120\n", 0o700)
	t.Setenv("MW_DAILY10_TIMEOUT", "2s")
	p := runner.Project{Repo: repo}
	start := time.Now()
	err := runDaily10(ctx, s, p, adapter, cache, false)
	if err == nil || !strings.Contains(err.Error(), "did not finish within 2s") {
		t.Fatal("hung adapter was not stopped", err)
	}
	if took := time.Since(start); took < 2*time.Second || took > 45*time.Second {
		t.Fatal("hung adapter held the run for", took)
	}
	f, err := dashboard.ReadDaily10(cache)
	if err != nil {
		t.Fatal(err)
	}
	if f.Set != nil || f.Failed == nil || f.Failed.Day != time.Now().Format(time.DateOnly) {
		t.Fatal("hung adapter did not record a failed day", f.Set, f.Failed)
	}
	if view := dashboard.Daily10Public(f, time.Now()); view.Set != nil || view.FailedDay != view.Today {
		t.Fatal("public view after a hang", view)
	}
	// Another loop gets the lock at once and backs off without asking.
	done := make(chan error, 1)
	go func() { done <- runDaily10(ctx, s, p, adapter, cache, false) }()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(20 * time.Second):
		t.Fatal("the lock stayed held after the hang")
	}
}
