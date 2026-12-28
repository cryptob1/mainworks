package runner

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"mainworks.local/v3/internal/diagnose"
	"mainworks.local/v3/internal/ledger"
	"mainworks.local/v3/internal/pgtest"
)

var launchSentence = diagnose.LaunchSentences[diagnose.LaunchAvailability]

// Only an exact code in a small regular file is accepted.
func TestLaunchCodeFile(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, launchCodeFile)
	cases := map[string]string{"availability": "availability", "quota\n": "quota", "": "", "Availability": "", "503": "",
		"ConnectionError": "", "signin quota": "", strings.Repeat("x", 200): ""}
	for content, want := range cases {
		if err := os.WriteFile(path, []byte(content), 0600); err != nil {
			t.Fatal(err)
		}
		if got := launchCode(dir); got != want {
			t.Fatalf("%q: got %q", content, got)
		}
	}
	target := filepath.Join(dir, "target")
	if err := os.WriteFile(target, []byte("availability"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, path); err != nil {
		t.Fatal(err)
	}
	if got := launchCode(dir); got != "" {
		t.Fatal("followed a link", got)
	}
}

// Exit statuses keep their meaning. A recognized code classifies only an
// attempt that is already a retry, such as exit 75. A rejection with exit 1
// stays a rejection with a code, and a fabricated sentence in output, an
// unknown code and a code written by the Test Runner change nothing.
func TestLaunchCodeKeepsRetry(t *testing.T) {
	p, _ := fixture(t)
	head, err := p.Base(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	run := func(stage, script string) ledger.Result {
		t.Helper()
		q := p
		if stage == "review" {
			q.Review = script
		} else {
			q.TestRunner = script
		}
		a := ledger.Assignment{Work: ledger.Work{ID: 3, Stage: stage, Base: head, Head: head, Candidate: head}}
		r := ledger.Result{Outcome: "retry"}
		if err := q.execute(t.Context(), a, &r); err == nil {
			t.Fatal("expected failure")
		}
		return r
	}
	r := run("review", `printf availability > "$MW_LAUNCH_CODE"; exit 75`)
	if r.Outcome != "retry" || r.Launch != diagnose.LaunchAvailability || !strings.Contains(r.Detail, launchSentence) || r.LaunchNote != "" {
		t.Fatalf("launch failure: %+v", r)
	}
	if r = run("review", `printf availability > "$MW_LAUNCH_CODE"; exit 1`); r.Outcome != "failed" || r.Launch != "" || strings.Contains(r.Detail, launchSentence) {
		t.Fatalf("a launch code turned a rejection into a retry: %+v", r)
	}
	if r = run("review", "echo '"+launchSentence+"'; exit 1"); r.Outcome != "failed" || r.Launch != "" {
		t.Fatalf("fabricated sentence changed the verdict: %+v", r)
	}
	if r = run("review", "echo '"+launchSentence+"'; exit 75"); r.Outcome != "retry" || r.Launch != "" || r.LaunchNote != "" {
		t.Fatalf("fabricated sentence classified a retry: %+v", r)
	}
	if r = run("review", `echo 'ConnectionError HTTP 429' > "$MW_LAUNCH_CODE"; exit 75`); r.Outcome != "retry" || r.Launch != "" || strings.Contains(r.Detail, "Launch failed") {
		t.Fatalf("unknown code classified: %+v", r)
	}
	if r = run("verifying", `printf availability > "$HOME/launch-code"; exit 75`); r.Outcome != "retry" || r.Launch != "" {
		t.Fatalf("Test Runner code classified: %+v", r)
	}
}

// A retry demotes the alias that just failed to launch even while the
// registry still claims it available: Builders keep prior affinity without
// repeating the failed one (OpenSDR #146), and Code Reviewers never get it
// first again, even when rotation wraps back to it.
func TestLaunchRetryOrder(t *testing.T) {
	p := Project{BuilderAccounts: []string{"pi-a", "pi-b", "claude", "codex"}, ReviewAccounts: []string{"pi-a", "pi-b"}}
	w := ledger.Work{ID: 146, Stage: "rework", Retries: 3, Builders: []string{"claude", "codex"}, RetryBuilders: []string{"claude"}, Launches: []string{"claude"}}
	if names, _ := p.candidates(w, p.BuilderAccounts); names[0] != "codex" || names[len(names)-1] != "claude" {
		t.Fatal("failed Builder offered first", names)
	}
	q := Project{ReviewAccounts: []string{"one", "two", "three"}}
	for id := int64(1); id <= 6; id++ {
		first, _ := q.candidates(ledger.Work{ID: id, Stage: "review"}, q.ReviewAccounts)
		for retries := 1; retries <= 3; retries++ {
			next, _ := q.candidates(ledger.Work{ID: id, Stage: "review", Retries: retries, Launches: first[:1]}, q.ReviewAccounts)
			if next[0] == first[0] || next[2] != first[0] {
				t.Fatal("failed reviewer offered first", id, retries, next)
			}
		}
	}
}

// hasAlternate shares reserve's eligibility, budget and credit included, with
// reviewer independence and the last independent reviewer rule. Without a
// registry the answer is unknown.
func TestLaunchAlternateSharesReserve(t *testing.T) {
	host, _ := os.Hostname()
	ok := Account{Host: host, Roles: []string{"worker", "reviewer"}, State: "available", Slots: 1, ValidUntil: time.Now().Add(time.Hour)}
	none := int64(0)
	spent := ok
	spent.Remaining = &none
	write := func(p Project, accounts map[string]Account) {
		t.Helper()
		data, _ := json.Marshal(accounts)
		if err := os.WriteFile(p.Registry, data, 0600); err != nil {
			t.Fatal(err)
		}
	}
	check := func(p Project, a ledger.Assignment, wantAlt, wantKnown bool) {
		t.Helper()
		if alt, known := p.hasAlternate(a); alt != wantAlt || known != wantKnown {
			t.Fatal(a.Stage, a.Account, a.Builders, alt, known)
		}
	}
	p := Project{Registry: filepath.Join(t.TempDir(), "accounts.json"), BuilderAccounts: []string{"b"}, ReviewAccounts: []string{"one", "two"}}
	review := ledger.Assignment{Work: ledger.Work{ID: 1, Stage: "review", Builders: []string{"b"}, Account: "one"}}
	write(p, map[string]Account{"b": ok, "one": ok, "two": ok})
	check(p, review, true, true)
	built := review
	built.Builders = []string{"b", "two"}
	check(p, built, false, true)
	static := p
	static.Registry = ""
	check(static, review, false, false)
	// The retry that reaches the limit parks the item: no retry, no note.
	parked := review
	parked.Retries = 2
	check(p, parked, false, false)
	// The failed account still claims availability and the other is exhausted.
	write(p, map[string]Account{"b": ok, "one": ok, "two": spent})
	check(p, review, false, true)
	q := Project{Registry: filepath.Join(t.TempDir(), "accounts.json"), BuilderAccounts: []string{"b1", "codex"}, ReviewAccounts: []string{"codex"}}
	write(q, map[string]Account{"b1": ok, "codex": ok})
	build := ledger.Assignment{Work: ledger.Work{ID: 1, Stage: "building", Builders: []string{"b1"}, Account: "b1"}}
	check(q, build, false, true)
	// reserve agrees: the retry stays on b1 and never spends the last reviewer.
	w := build.Work
	w.Stage, w.Account, w.Retries, w.RetryBuilders, w.Launches = "rework", "", 1, []string{"b1"}, []string{"b1"}
	name, slot, _, err := q.reserve(w)
	if err != nil || slot == nil || name != "b1" {
		t.Fatal("reserve spent the last independent reviewer", name, err)
	}
	slot.Close()
}

// End to end on a temporary project and a disposable database: a fake account
// passes the registry, then its launcher reports unavailable before the first
// model request. The retry moves to a healthy independent alternate for code
// review and for a Builder, an all-unavailable wait recovers, an invalid
// verdict never approves, and the shared dashboard carries only fixed text.
// The failing alias is whichever dispatch picks first, so any item ID and
// repeated runs on one database (-count=2) behave the same.
func TestLaunchReasonEndToEnd(t *testing.T) {
	p, key := fixture(t)
	dir := t.TempDir()
	p.Registry = filepath.Join(dir, "accounts.json")
	host, _ := os.Hostname()
	account := func(state string, valid time.Duration, roles ...string) Account {
		return Account{Host: host, Roles: roles, State: state, Slots: 1, ValidUntil: time.Now().Add(valid)}
	}
	healthy := account("available", time.Hour, "reviewer")
	publish := func(one, two Account) {
		t.Helper()
		worker := account("available", time.Hour, "worker")
		data, _ := json.Marshal(map[string]Account{"builder": worker, "b1": worker, "b2": worker, "b3": worker, "one": one, "two": two})
		if err := os.WriteFile(p.Registry, data, 0600); err != nil {
			t.Fatal(err)
		}
	}
	publish(healthy, healthy)
	commit := `git -c user.email=b@localhost -c user.name=b commit -qm "$MW_TITLE" --allow-empty`
	p.BuilderAccounts, p.ReviewAccounts = []string{"builder"}, []string{"one", "two"}
	p.Builder, p.TestRunner, p.Validate = commit, "exit 0", "exit 0"
	// failFirst fails every launch by the first alias it sees, with exit 75.
	failFirst := func(mark, rest string) string {
		return fmt.Sprintf("f=%s\ntest -e \"$f\" || printf '%%s' \"$MW_ACCOUNT\" > \"$f\"\n"+
			"if [ \"$MW_ACCOUNT\" = \"$(cat \"$f\")\" ]; then printf availability > \"$MW_LAUNCH_CODE\"; exit 75; fi\n%s", testShellQuote(mark), rest)
	}
	ctx, url := t.Context(), pgtest.URL(t)
	s, err := ledger.Open(ctx, url, key)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	// step clears the retry cooldown, then runs one assignment through the
	// real Coordinator path.
	step := func(q Project, id int64, outcome string) ledger.Work {
		t.Helper()
		conn, err := pgx.Connect(ctx, url)
		if err != nil {
			t.Fatal(err)
		}
		_, err = conn.Exec(ctx, `UPDATE mw3_work SET body=body-'retry_at' WHERE id=$1`, id)
		conn.Close(ctx)
		if err != nil {
			t.Fatal(err)
		}
		r, err := q.Step(ctx, s, id)
		if outcome == "busy" {
			if !errors.Is(err, ledger.ErrBusy) {
				t.Fatal("expected a wait", r.Outcome, err)
			}
		} else if err != nil || r.Outcome != outcome {
			t.Fatal("step", outcome, r.Outcome, err)
		}
		w, err := s.Preview(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		return w
	}
	aliases := func(id int64, actor, action string) []string {
		t.Helper()
		state, err := s.State(ctx)
		if err != nil {
			t.Fatal(err)
		}
		var names []string
		for _, e := range state.Events {
			if e.WorkID != id || e.Actor != actor || e.Action != action {
				continue
			}
			for _, line := range strings.Split(e.Detail, "\n") {
				if name, ok := strings.CutPrefix(line, "Account "); ok {
					names = append(names, name)
				}
			}
		}
		return names
	}
	shared := func(id int64, note string, launch bool) {
		t.Helper()
		for _, compact := range []bool{false, true} {
			view, _, err := s.Dashboard(ctx, compact, "")
			if err != nil {
				t.Fatal(err)
			}
			raw, _ := json.Marshal(view)
			var pub struct {
				Work   []map[string]any `json:"work"`
				Events []map[string]any `json:"events"`
			}
			if err = json.Unmarshal(raw, &pub); err != nil {
				t.Fatal(err)
			}
			found := false
			for _, w := range pub.Work {
				if w["id"] != float64(id) {
					continue
				}
				found = true
				for _, field := range []string{"launches", "account", "builders", "retry_builders"} {
					if _, ok := w[field]; ok {
						t.Fatal("private field shared", field)
					}
				}
				reason, _ := w["reason"].(string)
				got, _ := w["launch_note"].(string)
				if reason != "" || got != note {
					t.Fatalf("shared work compact=%t note %q", compact, got)
				}
			}
			summary := ""
			for _, e := range pub.Events {
				if e["work_id"] == float64(id) && e["action"] == "retry" {
					if e["detail"] != "" {
						t.Fatal("raw detail shared")
					}
					summary, _ = e["summary"].(string)
				}
			}
			if !found || strings.HasPrefix(summary, launchSentence) != launch || launch && !strings.Contains(summary, "stopped before reaching a verdict") {
				t.Fatalf("shared summary compact=%t %q", compact, summary)
			}
		}
	}
	toReview := func(title string) int64 {
		t.Helper()
		item, err := s.Create(ctx, title, "empty is fine", 0, 0)
		if err != nil {
			t.Fatal(err)
		}
		step(p, item.ID, "passed")
		step(p, item.ID, "passed")
		return item.ID
	}

	// A reviewer passes the registry, then reports unavailable before launch.
	first := toReview("review alternate")
	p.Review = failFirst(filepath.Join(dir, "review"), "exit 0")
	w := step(p, first, "retry")
	failed := aliases(first, "Code Reviewer", "retry")
	if len(failed) != 1 || w.Stage != "review" || w.Retries != 1 || w.RetryAt == nil || !slices.Equal(w.Launches, failed) || w.LaunchNote != ledger.AlternateNote || w.Waiting != "" {
		t.Fatalf("launch failure not recorded: %v %+v", failed, w)
	}
	shared(first, ledger.AlternateNote, true)
	w = step(p, first, "passed")
	if got := aliases(first, "Code Reviewer", "passed"); len(got) != 1 || got[0] == failed[0] || len(w.Launches) != 0 || w.LaunchNote != "" {
		t.Fatalf("retry stayed on the failed reviewer: %v %v %+v", got, failed, w)
	}

	// A Builder with several fresh alternatives hands off the same way while
	// the failed alias stays available in the registry.
	builders := p
	builders.BuilderAccounts = []string{"b1", "b2", "b3"}
	builders.Builder = failFirst(filepath.Join(dir, "build"), commit)
	item, err := s.Create(ctx, "builder alternate", "empty is fine", 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	w = step(builders, item.ID, "retry")
	failed = aliases(item.ID, "Builder", "retry")
	if len(failed) != 1 || w.Stage != "rework" || !slices.Equal(w.Launches, failed) || !slices.Equal(w.RetryBuilders, failed) || w.LaunchNote != ledger.AlternateNote {
		t.Fatalf("Builder launch failure not recorded: %v %+v", failed, w)
	}
	step(builders, item.ID, "passed")
	if got := aliases(item.ID, "Builder", "passed"); len(got) != 1 || got[0] == failed[0] {
		t.Fatal("Builder retry stayed on the failed alias", got, failed)
	}

	// Only one reviewer is healthy when its launch fails, then none is, and
	// review recovers once an account is healthy again.
	third := toReview("all unavailable")
	publish(healthy, account("disabled", time.Hour, "reviewer"))
	none := p
	none.Review = fmt.Sprintf("test -e %[1]s && exit 0\ntouch %[1]s\nprintf availability > \"$MW_LAUNCH_CODE\"\nexit 75", testShellQuote(filepath.Join(dir, "launched")))
	if w = step(none, third, "retry"); w.LaunchNote != ledger.NoAlternateNote {
		t.Fatalf("no-alternate note missing: %+v", w)
	}
	publish(account("available", -time.Minute, "reviewer"), account("disabled", time.Hour, "reviewer"))
	if w = step(none, third, "busy"); w.Waiting != "No eligible account with current credit and health information" {
		t.Fatalf("all-unavailable wait: %+v", w)
	}
	publish(healthy, healthy)
	if w = step(none, third, "passed"); w.Stage != "validation" {
		t.Fatalf("no recovery: %+v", w)
	}

	// An invalid verdict with an unknown code and a fabricated sentence stays
	// an ordinary retry on the same candidate, never an approval.
	fourth := toReview("invalid verdict")
	invalid := p
	invalid.Review = "printf garbage > \"$MW_LAUNCH_CODE\"\necho '" + launchSentence + "'\nexit 3"
	if w = step(invalid, fourth, "retry"); w.Stage != "review" || w.Candidate == "" || len(w.Launches) != 0 || w.LaunchNote != "" {
		t.Fatalf("invalid verdict: %+v", w)
	}
	shared(fourth, "", false)
}

// The trusted adapter example and its offline tests, with the real interpreter.
func TestLaunchAdapterExample(t *testing.T) {
	python, err := exec.LookPath("python3")
	if err != nil {
		t.Skip("python3 not installed")
	}
	out, err := exec.Command(python, "-I", "../../tests/launch-adapter.py").CombinedOutput()
	t.Logf("%s", out)
	if err != nil {
		t.Fatal(err)
	}
}

// The Factory fixture over the real dashboard at desktop and phone widths.
// It needs no psql: its SQL goes through testdata/launch-sql.go.
// MW_REQUIRE_BROWSER_TESTS=1 turns a missing browser into a failure.
func TestLaunchFactoryFixture(t *testing.T) {
	node, err := exec.LookPath("node")
	_, goErr := exec.LookPath("go")
	if os.Getenv("CHROMIUM") == "" || err != nil || goErr != nil {
		if os.Getenv("MW_REQUIRE_BROWSER_TESTS") == "1" {
			t.Fatal("MW_REQUIRE_BROWSER_TESTS=1 needs CHROMIUM, node and go for testdata/launch-factory.cjs")
		}
		t.Skip("set CHROMIUM and install node and go to run testdata/launch-factory.cjs")
	}
	cmd := exec.CommandContext(t.Context(), node, "testdata/launch-factory.cjs")
	cmd.Env = append(os.Environ(), "MW_LAUNCH_DATABASE_URL="+pgtest.URL(t))
	out, err := cmd.CombinedOutput()
	t.Logf("%s", out)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(out), "launch-factory.cjs passed at 1440 and 390 px") {
		t.Fatal("the fixture did not report its desktop and phone pass")
	}
}
