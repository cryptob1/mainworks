package runner

// Interactive candidate validation tests. Every test name starts with
// TestInteractive. Run them with:
//   MW_REQUIRE_DATABASE_TESTS=1 go test ./internal/runner -run TestInteractive -v

import (
	"encoding/json"
	"errors"
	"image"
	"image/png"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"mainworks.local/v3/internal/gitops"
	"mainworks.local/v3/internal/ledger"
	"mainworks.local/v3/internal/pgtest"
)

const interactiveScript = `#!/bin/sh -e
d="$(dirname "$0")"
test -d "$MW_SCENARIO_TREE/.git"
test "$MW_ENVIRONMENT" = candidate
test ! -f "$d/down" || exit 3
test -f "$d/noshot" || cp "$d/screen.png" "$MW_QA_DIR/1.png"
echo "$MW_REVISION" > "$MW_OBSERVED_REVISION"
sed "s/REV/$MW_REVISION/" "$d/answer" > "$MW_QA_RESULT"
`

// interactiveWrapper installs a fake operator wrapper and a private archive.
func interactiveWrapper(t *testing.T, p *Project) string {
	t.Helper()
	dir := t.TempDir()
	pic, err := os.Create(filepath.Join(dir, "screen.png"))
	if err != nil {
		t.Fatal(err)
	}
	if err = png.Encode(pic, image.NewRGBA(image.Rect(0, 0, 2, 2))); err != nil {
		t.Fatal(err)
	}
	pic.Close()
	p.InteractiveQA = filepath.Join(dir, "wrapper")
	p.QAArchive = filepath.Join(dir, "archive")
	if err = os.WriteFile(p.InteractiveQA, []byte(interactiveScript), 0700); err != nil {
		t.Fatal(err)
	}
	return dir
}

func setAnswer(t *testing.T, dir, body string, markers ...string) {
	t.Helper()
	for _, name := range []string{"down", "noshot"} {
		os.Remove(filepath.Join(dir, name))
	}
	for _, name := range markers {
		if err := os.WriteFile(filepath.Join(dir, name), nil, 0600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(dir, "answer"), []byte(body), 0600); err != nil {
		t.Fatal(err)
	}
}

func TestInteractivePaths(t *testing.T) {
	changed := []string{"web/old.js", "webby/x.js", "styles.css", "api/invoice.go", "styles.css.map"}
	got := uxPaths(changed, []string{"web/", "styles.css"})
	if !slices.Equal(got, []string{"web/old.js", "styles.css"}) {
		t.Fatal(got)
	}
}

func TestInteractivePolicy(t *testing.T) {
	p, key := fixture(t)
	path := filepath.Join(t.TempDir(), "project.json")
	load := func(q Project) (string, error) {
		b, err := json.Marshal(q)
		if err != nil {
			t.Fatal(err)
		}
		if err = os.WriteFile(path, b, 0600); err != nil {
			t.Fatal(err)
		}
		_, next, err := Load(path)
		return next, err
	}
	if next, err := load(p); err != nil || next != key {
		t.Fatal("unconfigured policy changed", err)
	}
	archive := filepath.Join(t.TempDir(), "archive")
	for _, bad := range []Project{
		{InteractiveQA: "qa/interactive", QAArchive: archive},
		{InteractiveQA: "/opt/qa/interactive"},
		{InteractiveQA: filepath.Join(p.Repo, "hooks", "interactive"), QAArchive: archive},
		{InteractiveQA: "/opt/qa/interactive", QAArchive: archive, InteractivePaths: []string{"../web"}},
		{InteractiveQA: "/opt/qa/interactive", QAArchive: archive, InteractivePaths: []string{"/web"}},
		{InteractiveQA: "/opt/qa/interactive", QAArchive: archive, InteractivePaths: []string{"."}},
		{QAArchive: archive, InteractivePaths: []string{"web/"}},
	} {
		q := p
		q.InteractiveQA, q.QAArchive, q.InteractivePaths = bad.InteractiveQA, bad.QAArchive, bad.InteractivePaths
		if _, err := load(q); err == nil {
			t.Fatalf("accepted %+v", bad)
		}
	}
	q := p
	q.InteractiveQA, q.QAArchive, q.InteractivePaths = "/opt/qa/interactive", archive, []string{"web/", "src/ui.tsx"}
	if next, err := load(q); err != nil || next == key {
		t.Fatal("interactive policy missing from project key", err)
	}
}

func TestInteractiveScope(t *testing.T) {
	p, _ := fixture(t)
	ctx := t.Context()
	base, err := gitops.Base(ctx, p.Repo)
	if err != nil {
		t.Fatal(err)
	}
	// A candidate that only deletes a file.
	tree := filepath.Join(t.TempDir(), "tree")
	if err = gitops.Checkout(ctx, p.Repo, base, tree); err != nil {
		t.Fatal(err)
	}
	listed, err := exec.Command("git", "-C", tree, "ls-files").Output()
	if err != nil {
		t.Fatal(err)
	}
	removed := strings.SplitN(strings.TrimSpace(string(listed)), "\n", 2)[0]
	for _, args := range [][]string{{"rm", "-q", "--", removed}, {"-c", "user.email=test@localhost", "-c", "user.name=Test", "-c", "commit.gpgsign=false", "commit", "-qm", "Remove a tracked file"}} {
		cmd := exec.Command("git", args...)
		cmd.Dir = tree
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("%s %v", out, err)
		}
	}
	head, err := gitops.Submit(ctx, p.Repo, tree, base)
	if err != nil {
		t.Fatal(err)
	}
	a := ledger.Assignment{Work: ledger.Work{ID: 3, Title: "[UX] Remove a tracked file", Stage: "validation", Base: base, Candidate: head}}
	check := func(prefixes []string, want bool, hits ...string) {
		t.Helper()
		p.InteractivePaths = prefixes
		got, required, err := p.interactiveScope(ctx, a)
		if err != nil || required != want || !slices.Equal(got, hits) {
			t.Fatalf("%v %v %v", got, required, err)
		}
	}
	// Without the wrapper nothing changes, even for marked work.
	check([]string{removed}, false)
	p.InteractiveQA = "/opt/qa/interactive"
	check([]string{"no-such-dir/"}, true)
	check(nil, true)
	a.Title = "Remove a tracked file"
	check([]string{"no-such-dir/"}, false)
	check([]string{removed}, true, removed)
	a.Stage = "released"
	check([]string{removed}, false)
}

func TestInteractiveQA(t *testing.T) {
	p, _ := fixture(t)
	ctx := t.Context()
	base, err := gitops.Base(ctx, p.Repo)
	if err != nil {
		t.Fatal(err)
	}
	dir := interactiveWrapper(t, &p)
	if err = os.MkdirAll(p.QAArchive, 0700); err != nil {
		t.Fatal(err)
	}
	blocker := filepath.Join(dir, "not-a-directory")
	if err = os.WriteFile(blocker, nil, 0600); err != nil {
		t.Fatal(err)
	}
	pass := `{"revision":"REV","verdict":"pass","reason":"Download works"}`
	for _, tc := range []struct {
		name, answer, want string
		candidate, archive string
		markers            []string
		visual             bool
	}{
		{name: "pass", answer: pass},
		{name: "pass beside visual QA", answer: pass, visual: true},
		{name: "fail", answer: `{"revision":"REV","verdict":"fail","reason":"Button clipped"}`, want: "failed", visual: true},
		{name: "blocked", answer: `{"revision":"REV","verdict":"blocked","reason":"Login failed"}`, want: "attention", visual: true},
		{name: "stale revision", answer: `{"revision":"0000000000000000000000000000000000000000","verdict":"pass","reason":"ok"}`, want: "attention"},
		{name: "no reason", answer: `{"revision":"REV","verdict":"pass","reason":" "}`, want: "attention"},
		{name: "unknown verdict", answer: `{"revision":"REV","verdict":"maybe","reason":"ok"}`, want: "attention"},
		{name: "no screenshots", answer: pass, want: "attention", markers: []string{"noshot"}},
		{name: "unavailable", answer: pass, want: "attention", markers: []string{"down"}},
		{name: "missing candidate", answer: pass, want: "attention", candidate: strings.Repeat("0", 40)},
		{name: "archive unavailable", answer: pass, want: "attention", archive: blocker},
	} {
		t.Run(tc.name, func(t *testing.T) {
			setAnswer(t, dir, tc.answer, tc.markers...)
			q := p
			if tc.archive != "" {
				q.QAArchive = tc.archive
			}
			a := ledger.Assignment{Work: ledger.Work{ID: 9, Epoch: 4, Title: "[UX] Download", Stage: "validation", Base: base, Candidate: base}}
			if tc.candidate != "" {
				a.Candidate = tc.candidate
			}
			r := ledger.Result{Outcome: "retry"}
			visual := &ledger.QARecord{Files: []string{"1.png"}, Verdict: "pass", Reason: "Looks right"}
			if tc.visual {
				shared, err := os.MkdirTemp(p.QAArchive, "work-9-")
				if err != nil {
					t.Fatal(err)
				}
				r.QA, r.QAPath = visual, filepath.Base(shared)
			}
			err := q.interactiveQA(ctx, a, &r, []string{"web/app.js"})
			got := r.Interactive
			if got == nil || strings.TrimSpace(got.Reason) == "" {
				t.Fatalf("attempt left no interactive record: %v %+v", err, r)
			}
			if tc.visual && (r.QA != visual || r.QA.Verdict != "pass" || r.QA.Reason != "Looks right" || len(r.QA.Files) != 1) {
				t.Fatalf("interactive QA changed the visual record: %+v", r.QA)
			}
			for _, name := range got.Files {
				if !strings.HasPrefix(name, "interactive-") {
					t.Fatal("media can collide with visual QA", name)
				}
				if _, err := os.Stat(filepath.Join(q.QAArchive, r.QAPath, name)); err != nil {
					t.Fatal(err)
				}
			}
			switch tc.want {
			case "":
				if err != nil || got.Verdict != "pass" || r.Outcome != "retry" || r.Attention != "" || !slices.Contains(got.Files, "interactive-1.png") {
					t.Fatalf("%v %+v %+v", err, r, got)
				}
			case "failed":
				if err == nil || r.Outcome != "failed" || got.Verdict != "fail" || r.Attention != "" {
					t.Fatalf("a defect needs rework: %v %+v %+v", err, r, got)
				}
			default:
				if err == nil || r.Outcome != tc.want || got.Verdict != "blocked" || !strings.Contains(r.Attention, "mw qa-retry 9 4") {
					t.Fatalf("expected a hold for a person: %v %+v %+v", err, r, got)
				}
				if tc.name == "blocked" && !slices.Contains(got.Files, "interactive-1.png") {
					t.Fatal("blocked attempt lost its screenshots", got.Files)
				}
			}
		})
	}
}

func TestInteractiveAttention(t *testing.T) {
	url := pgtest.URL(t)
	p, key := fixture(t)
	ctx := t.Context()
	dir := interactiveWrapper(t, &p)
	p.InteractivePaths = []string{"web/"}
	p.Builder = `mkdir -p web
printf '%s' "$MW_TITLE" > web/app.js
git add web/app.js
git -c user.email=builder@localhost -c user.name=Builder commit -qm "$MW_TITLE"`
	p.TestRunner, p.Review, p.Validate = "true", `test -n "$MW_SUBMISSION"`, "true"
	s, err := ledger.Open(ctx, url, key)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	w, err := s.Create(ctx, "Invoice download button", "The download button saves the invoice", 1, 0)
	if err != nil {
		t.Fatal(err)
	}
	step := func(want string) {
		t.Helper()
		r, err := p.Step(ctx, s, w.ID)
		if err != nil || r.Outcome != want {
			t.Fatalf("%s: %+v %v", want, r, err)
		}
	}
	setAnswer(t, dir, `{"revision":"REV","verdict":"blocked","reason":"Sign-in page unavailable"}`)
	for _, outcome := range []string{"passed", "passed", "passed", "attention"} {
		step(outcome)
	}
	held, err := s.Preview(ctx, w.ID)
	if err != nil || held.Stage != "validation" || !strings.Contains(held.Attention, "mw qa-retry") {
		t.Fatalf("%v %+v", err, held)
	}
	if _, err = p.Step(ctx, s, w.ID); !errors.Is(err, ledger.ErrBusy) {
		t.Fatal("held work was claimed without a person", err)
	}
	work, err := s.FollowUp(ctx)
	if err != nil || !slices.ContainsFunc(work, func(f ledger.Work) bool { return f.ID == w.ID && f.Attention != "" }) {
		t.Fatal("mw attention cannot list the held item", err)
	}
	state, err := s.State(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var stop ledger.Event
	for _, e := range state.Events {
		if e.WorkID == w.ID && e.Action == "attention" {
			stop = e
		}
	}
	if stop.Interactive == nil || stop.Interactive.Verdict != "blocked" || stop.Interactive.Reason != "Sign-in page unavailable" || !slices.Contains(stop.Interactive.Files, "interactive-1.png") {
		t.Fatalf("attempt not recorded: %+v", stop)
	}
	stored, err := s.QAPath(ctx, stop.ID, "interactive-1.png")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = os.Stat(filepath.Join(p.QAArchive, stored, "interactive-1.png")); err != nil {
		t.Fatal(err)
	}
	if err = s.ResolveAttention(ctx, w.ID, held.Epoch-1, "Restarted the preview"); !errors.Is(err, ledger.ErrStale) {
		t.Fatal("stale retry accepted", err)
	}
	if err = s.ResolveAttention(ctx, w.ID, held.Epoch, "Restarted the preview"); err != nil {
		t.Fatal(err)
	}
	if err = s.ResolveAttention(ctx, w.ID, held.Epoch, "Again"); !errors.Is(err, ledger.ErrStale) {
		t.Fatal("repeated retry accepted", err)
	}
	setAnswer(t, dir, `{"revision":"REV","verdict":"pass","reason":"Download saves the invoice"}`)
	step("passed")
	got, err := s.Preview(ctx, w.ID)
	if err != nil || got.Stage != "approved" || got.Attention != "" || got.Candidate != held.Candidate {
		t.Fatalf("%v %+v", err, got)
	}
	// Both attempts keep their own evidence after the rerun.
	state, err = s.State(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var passed ledger.Event
	for _, e := range state.Events {
		if e.WorkID == w.ID && e.Action == "passed" && e.Stage == "approved" {
			passed = e
		}
	}
	if passed.Interactive == nil || passed.Interactive.Verdict != "pass" || !slices.Contains(passed.Interactive.Files, "interactive-1.png") {
		t.Fatalf("passing attempt not recorded: %+v", passed)
	}
	for _, e := range []ledger.Event{stop, passed} {
		dir, err := s.QAPath(ctx, e.ID, "interactive-1.png")
		if err != nil {
			t.Fatal(err)
		}
		if _, err = os.Stat(filepath.Join(p.QAArchive, dir, "interactive-1.png")); err != nil {
			t.Fatal("evidence was not retained", err)
		}
	}
	if again, _ := s.QAPath(ctx, passed.ID, "interactive-1.png"); again == stored {
		t.Fatal("the rerun overwrote the held attempt's evidence")
	}
}
