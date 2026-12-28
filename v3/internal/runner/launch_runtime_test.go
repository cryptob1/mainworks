package runner

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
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

// A launcher that proves its configured runtime absent writes runtime_missing
// and exits 75. Builder and independent Code Review then record no verdict
// and no code failure, keep the candidate, stop assigning any item to the
// held alias until the probe publishes a fresh registry, and recover on that
// probe. The registry keeps advertising the alias throughout, as it does when
// the executable was present at probe time and is absent at launch.
func TestLaunchRuntimeMissingEndToEnd(t *testing.T) {
	p, key := fixture(t)
	dir := t.TempDir()
	p.Registry = filepath.Join(dir, "accounts.json")
	host, _ := os.Hostname()
	account := func(role string) Account {
		return Account{Host: host, Roles: []string{role}, State: "available", Slots: 1, ValidUntil: time.Now().Add(time.Hour)}
	}
	// publish is a fresh healthy probe. The pause guarantees a new
	// modification time, which is what ends a runtime hold.
	publish := func() {
		t.Helper()
		time.Sleep(20 * time.Millisecond)
		worker, reviewer := account("worker"), account("reviewer")
		data, _ := json.Marshal(map[string]Account{"builder": worker, "b1": worker, "b2": worker, "b3": worker, "one": reviewer, "two": reviewer})
		if err := os.WriteFile(p.Registry, data, 0600); err != nil {
			t.Fatal(err)
		}
	}
	publish()
	sentence := diagnose.LaunchSentences[diagnose.LaunchRuntimeMissing]
	commit := `git -c user.email=b@localhost -c user.name=b commit -qm "$MW_TITLE" --allow-empty`
	p.BuilderAccounts, p.ReviewAccounts = []string{"builder"}, []string{"one", "two"}
	p.Builder, p.TestRunner, p.Validate = commit, "exit 0", "exit 0"
	// gone exists while the configured runtime is absent on this host.
	gone := filepath.Join(dir, "gone")
	absent := func() {
		t.Helper()
		if err := os.WriteFile(gone, nil, 0600); err != nil {
			t.Fatal(err)
		}
	}
	reinstall := func() {
		t.Helper()
		if err := os.Remove(gone); err != nil {
			t.Fatal(err)
		}
		publish()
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
	type attempt struct{ action, alias string }
	// history lists the launched attempts of one role from the private audit
	// trail: retries, verdicts and code failures, with the alias of each.
	history := func(id int64, actor string) []attempt {
		t.Helper()
		state, err := s.State(ctx)
		if err != nil {
			t.Fatal(err)
		}
		var out []attempt
		for _, e := range state.Events {
			if e.WorkID != id || e.Actor != actor || !slices.Contains([]string{"retry", "passed", "failed"}, e.Action) {
				continue
			}
			one := attempt{action: e.Action}
			for _, line := range strings.Split(e.Detail, "\n") {
				if name, ok := strings.CutPrefix(line, "Account "); ok {
					one.alias = name
				}
			}
			out = append(out, one)
		}
		return out
	}
	// summary is the public summary of the latest retry on the shared dashboard.
	summary := func(id int64) string {
		t.Helper()
		view, _, err := s.Dashboard(ctx, false, "")
		if err != nil {
			t.Fatal(err)
		}
		got := ""
		for _, e := range view.Events {
			if e.WorkID == id && e.Action == "retry" {
				got = e.Summary
			}
		}
		return got
	}
	// reserved is the alias dispatch would assign to a new item now.
	reserved := func(q Project, id int64, stage string) string {
		t.Helper()
		name, slot, _, err := q.reserve(ledger.Work{ID: id, Stage: stage})
		if err != nil {
			t.Fatal(err)
		}
		if slot != nil {
			slot.Close()
		}
		return name
	}

	// Builder: the first alias launched finds its runtime absent at launch.
	builders := p
	builders.BuilderAccounts = []string{"b1", "b2", "b3"}
	builders.Builder = fmt.Sprintf("f=%s\ntest -e \"$f\" || printf '%%s' \"$MW_ACCOUNT\" > \"$f\"\n"+
		"if [ -e %s ] && [ \"$MW_ACCOUNT\" = \"$(cat \"$f\")\" ]; then printf runtime_missing > \"$MW_LAUNCH_CODE\"; exit 75; fi\n%s",
		testShellQuote(filepath.Join(dir, "first-builder")), testShellQuote(gone), commit)
	absent()
	item, err := s.Create(ctx, "builder runtime missing", "empty is fine", 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	before, err := s.Preview(ctx, item.ID)
	if err != nil {
		t.Fatal(err)
	}
	w := step(builders, item.ID, "retry")
	tried := history(item.ID, "Builder")
	if len(tried) != 1 || tried[0].action != "retry" || tried[0].alias == "" || w.Stage != "rework" ||
		!slices.Equal(w.Launches, []string{tried[0].alias}) || w.Candidate != before.Candidate {
		t.Fatalf("Builder runtime failure: %v %+v", tried, w)
	}
	failed := tried[0].alias
	if got := summary(item.ID); !strings.HasPrefix(got, sentence) || strings.Contains(got, failed) {
		t.Fatalf("shared summary %q", got)
	}
	// No new assignment of any item reaches the held alias, whatever the
	// rotation, while the registry still advertises it.
	for id := int64(0); id < 3; id++ {
		if got := reserved(builders, id, "building"); got == "" || got == failed {
			t.Fatalf("dispatch offered %q against the missing runtime", got)
		}
	}
	step(builders, item.ID, "passed")
	if tried = history(item.ID, "Builder"); len(tried) != 2 || tried[1].action != "passed" || tried[1].alias == failed {
		t.Fatalf("Builder retry stayed on the missing runtime: %v", tried)
	}
	// A fresh healthy probe after reinstalling ends the hold.
	reinstall()
	recovered := false
	for id := int64(0); id < 3; id++ {
		recovered = reserved(builders, id, "building") == failed || recovered
	}
	if !recovered {
		t.Fatal("the Builder never recovered on a fresh healthy probe")
	}

	// Independent Code Review: every reviewer finds the runtime absent, so
	// review waits, then recovers on a fresh healthy probe.
	review, err := s.Create(ctx, "review runtime missing", "empty is fine", 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	step(p, review.ID, "passed")
	before = step(p, review.ID, "passed")
	if before.Stage != "review" || before.Candidate == "" {
		t.Fatalf("not ready for review: %+v", before)
	}
	reviewers := p
	reviewers.Review = fmt.Sprintf("if [ -e %s ]; then printf runtime_missing > \"$MW_LAUNCH_CODE\"; exit 75; fi\nexit 0", testShellQuote(gone))
	absent()
	w = step(reviewers, review.ID, "retry")
	tried = history(review.ID, "Code Reviewer")
	if len(tried) != 1 || tried[0].action != "retry" || w.Stage != "review" || w.Candidate != before.Candidate || w.LaunchNote != ledger.AlternateNote {
		t.Fatalf("review runtime failure: %v %+v", tried, w)
	}
	w = step(reviewers, review.ID, "retry")
	tried = history(review.ID, "Code Reviewer")
	if len(tried) != 2 || tried[1].action != "retry" || tried[1].alias == tried[0].alias || w.Retries != 2 ||
		w.Candidate != before.Candidate || w.LaunchNote != ledger.NoAlternateNote {
		t.Fatalf("second reviewer: %v %+v", tried, w)
	}
	if got := summary(review.ID); !strings.HasPrefix(got, sentence) || !strings.Contains(got, "Code review stopped before reaching a verdict") {
		t.Fatalf("shared summary %q", got)
	}
	// Both reviewers are held: nothing launches against the missing runtime.
	if w = step(reviewers, review.ID, "busy"); w.Waiting != "No eligible account with current credit and health information" {
		t.Fatalf("all-unavailable wait: %+v", w)
	}
	if got := reserved(reviewers, review.ID+1, "review"); got != "" || len(history(review.ID, "Code Reviewer")) != 2 {
		t.Fatalf("dispatch offered %q against the missing runtime", got)
	}
	reinstall()
	if w = step(reviewers, review.ID, "passed"); w.Stage != "validation" || w.Candidate != before.Candidate {
		t.Fatalf("no recovery: %+v", w)
	}
	if tried = history(review.ID, "Code Reviewer"); len(tried) != 3 || tried[2].action != "passed" {
		t.Fatalf("review history: %v", tried)
	}
}
