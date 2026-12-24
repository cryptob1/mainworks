package runner

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"mainworks.local/v3/internal/ledger"
	"mainworks.local/v3/internal/pgtest"
)

// An infrastructure retry demotes the Builder that just failed behind every
// other eligible login. Ordinary repair keeps the prior Builder first, and the
// last independent Code Reviewer is never spent on a failover.
func TestCandidatesRetryFailover(t *testing.T) {
	p := Project{BuilderAccounts: []string{"a", "b", "c"}, ReviewAccounts: []string{"a", "b", "c", "d"}}
	for _, tc := range []struct {
		name              string
		builders, retried []string
		want              []string
	}{
		{"normal repair", []string{"a"}, nil, nil},
		{"single failure", []string{"a"}, []string{"a"}, nil},
		{"repeated failures", []string{"a", "b"}, []string{"a", "b"}, []string{"c", "a", "b"}},
		{"latest failure last", []string{"a", "b"}, []string{"b", "a"}, []string{"c", "b", "a"}},
		{"healthy prior kept", []string{"a", "b"}, []string{"b"}, []string{"a", "c", "b"}},
	} {
		for retries := 0; retries < 3; retries++ {
			w := ledger.Work{ID: 1, Stage: "rework", Retries: retries, Builders: tc.builders, RetryBuilders: tc.retried}
			names, withheld := p.candidates(w, p.BuilderAccounts)
			if withheld || len(names) != 3 {
				t.Fatal(tc.name, names, withheld)
			}
			switch {
			case tc.want != nil:
				if !slices.Equal(names, tc.want) {
					t.Fatal(tc.name, names)
				}
			case tc.retried == nil:
				if names[0] != "a" {
					t.Fatal("normal repair lost affinity", names)
				}
			default:
				if names[0] == "a" || names[2] != "a" {
					t.Fatal("failed Builder preferred", names)
				}
			}
			if name, _, _, err := p.reserve(w); err != nil || name != names[0] {
				t.Fatal(tc.name, name, err)
			}
		}
	}

	// Constrained: the only other login is the last independent reviewer.
	q := Project{BuilderAccounts: []string{"a", "b"}, ReviewAccounts: []string{"a", "b"}}
	w := ledger.Work{ID: 1, Stage: "rework", Builders: []string{"a"}, RetryBuilders: []string{"a"}}
	if names, withheld := q.candidates(w, q.BuilderAccounts); !withheld || !slices.Equal(names, []string{"a"}) {
		t.Fatal("failover spent the last independent reviewer", names, withheld)
	}
	q.Registry = filepath.Join(t.TempDir(), "accounts.json")
	host, _ := os.Hostname()
	fresh := Account{Host: host, Roles: []string{"worker", "reviewer"}, State: "available", Slots: 1, ValidUntil: time.Now().Add(time.Hour)}
	spent := fresh
	spent.State = "exhausted"
	publish := func(a Account) {
		data, _ := json.Marshal(map[string]Account{"a": a, "b": fresh})
		if err := os.WriteFile(q.Registry, data, 0600); err != nil {
			t.Fatal(err)
		}
	}
	publish(spent)
	if name, slot, wait, err := q.reserve(w); err != nil || slot != nil || !strings.Contains(wait, "withheld") {
		t.Fatal("consumed the last reviewer on failover", name, wait, err)
	}
	publish(fresh)
	name, slot, _, err := q.reserve(w)
	if err != nil || slot == nil || name != "a" {
		t.Fatal("constrained retry did not return to the earlier Builder", name, err)
	}
	slot.Close()
}

// A configured third reviewer that is exhausted or ineligible does not count
// as independent review capacity. Failover then reuses the earlier eligible
// Builder and keeps the only available independent reviewer for review. A
// healthy or merely busy third reviewer still lets failover move on.
func TestFailoverKeepsLastAvailableReviewer(t *testing.T) {
	p := Project{BuilderAccounts: []string{"a", "b"}, ReviewAccounts: []string{"a", "b", "c"}}
	p.Registry = filepath.Join(t.TempDir(), "accounts.json")
	host, _ := os.Hostname()
	fresh := Account{Host: host, Roles: []string{"worker", "reviewer"}, State: "available", Slots: 1, ValidUntil: time.Now().Add(time.Hour)}
	spent := fresh
	spent.State = "exhausted"
	away := fresh
	away.Host = host + "-elsewhere"
	publish := func(a, c Account) {
		t.Helper()
		data, err := json.Marshal(map[string]Account{"a": a, "b": fresh, "c": c})
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p.Registry, data, 0600); err != nil {
			t.Fatal(err)
		}
	}
	w := ledger.Work{ID: 1, Stage: "rework", Retries: 1, Builders: []string{"a"}, RetryBuilders: []string{"a"}}
	expect := func(label string, w ledger.Work, want string) {
		t.Helper()
		name, slot, wait, err := p.reserve(w)
		if slot != nil {
			slot.Close()
		}
		if err != nil || slot == nil || name != want {
			t.Fatalf("%s: got %q %q %v, want %q", label, name, wait, err, want)
		}
	}

	// Reproduction: c is exhausted, so b is the only available independent
	// reviewer. The retry reuses a and review still has b.
	publish(fresh, spent)
	expect("exhausted third reviewer", w, "a")
	expect("review after reuse", ledger.Work{ID: 1, Stage: "review", Builders: []string{"a"}}, "b")

	// A third reviewer that is not eligible on this host does not count either.
	publish(fresh, away)
	expect("ineligible third reviewer", w, "a")

	// A healthy third reviewer remains, so failover prefers the other Builder.
	publish(fresh, fresh)
	expect("healthy third reviewer", w, "b")

	// Busy slots are transient and do not block failover.
	hold, err := reserveSlot(filepath.Dir(p.Registry), "c", 1)
	if err != nil || hold == nil {
		t.Fatal("hold c slot", err)
	}
	expect("busy third reviewer", w, "b")
	hold.Close()

	// The earlier Builder is unavailable too: wait instead of spending b.
	publish(spent, spent)
	name, slot, wait, err := p.reserve(w)
	if slot != nil {
		slot.Close()
	}
	if err != nil || slot != nil || !strings.Contains(wait, "withheld") {
		t.Fatal("spent the last available reviewer", name, wait, err)
	}

	// Without failover history a healthy third reviewer keeps normal affinity.
	publish(fresh, fresh)
	expect("normal repair", ledger.Work{ID: 1, Stage: "rework", Retries: 1, Builders: []string{"a"}}, "a")
}

// A fake first Builder fails with an infrastructure exit. The next retry goes
// to the healthy alternate, which resumes the saved edits. An independent
// reviewer reviews, a normal defect repair keeps prior Builder affinity and
// the tested candidate reaches verified live automatically.
func TestBuilderInfrastructureFailover(t *testing.T) {
	url := pgtest.URL(t)
	p, key := fixture(t)
	ctx := t.Context()
	s, err := ledger.Open(ctx, url, key)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	s.RequiredProofs = []string{"Alice", "Bob"}
	item, err := s.Create(ctx, "invoice", "private", 0, 1)
	if err != nil {
		t.Fatal(err)
	}
	p.BuilderAccounts = []string{"a", "b"}
	p.ReviewAccounts = []string{"a", "b", "c"}
	p.Registry = filepath.Join(t.TempDir(), "accounts.json")
	host, _ := os.Hostname()
	ready := Account{Host: host, Roles: []string{"worker", "reviewer"}, State: "available", Slots: 1, ValidUntil: time.Now().Add(time.Hour)}
	data, err := json.Marshal(map[string]Account{"a": ready, "b": ready, "c": ready})
	if err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(p.Registry, data, 0600); err != nil {
		t.Fatal(err)
	}
	src, err := filepath.Abs("../../demo/invoice.py")
	if err != nil {
		t.Fatal(err)
	}
	marks := t.TempDir()
	first, second := filepath.Join(marks, "first"), filepath.Join(marks, "second")
	p.Builder = fmt.Sprintf(`first=%s
second=%s
if ! test -e "$first"; then
  echo "$MW_ACCOUNT" > "$first"
  cp %s .
  exit 75
fi
if ! test -e "$second"; then
  test "${MW_RESUMED:-}" = 1
  test -f invoice.py
  test "$MW_ACCOUNT" != "$(cat "$first")"
  echo "$MW_ACCOUNT" > "$second"
else
  test "$MW_ACCOUNT" = "$(cat "$first")" || test "$MW_ACCOUNT" = "$(cat "$second")"
fi
`, testShellQuote(first), testShellQuote(second), testShellQuote(src)) + p.Builder
	p.Review = "test \"$MW_ACCOUNT\" = c || exit 1\n" + p.Review
	step := func(manual bool, outcome, stage string) ledger.Work {
		t.Helper()
		run := p.Automatic
		if manual {
			run = p.Step
		}
		r, e := run(ctx, s, item.ID)
		got, readErr := s.Preview(ctx, item.ID)
		if e != nil || readErr != nil || r.Outcome != outcome || got.Stage != stage {
			t.Fatalf("%v %v %+v %s", e, readErr, r, got.Stage)
		}
		return got
	}

	// The first Builder starts editing and fails on infrastructure.
	failed := step(true, "retry", "rework")
	if len(failed.Builders) != 1 || !slices.Equal(failed.RetryBuilders, failed.Builders) || failed.Retries != 1 {
		t.Fatalf("failed Builder not recorded: %+v", failed)
	}
	var c checkpoint
	b, err := os.ReadFile(filepath.Join(p.recovery(item.ID), "checkpoint.json"))
	if err == nil {
		err = json.Unmarshal(b, &c)
	}
	if err != nil || c.Active || len(c.Edits) != 1 || c.Edits[0].Name != "invoice.py" {
		t.Fatalf("edits not saved: %s %v", b, err)
	}

	// Both logins are healthy. The retry still moves to the other one, which
	// resumes the saved edits. The retry counter keeps its normal meaning.
	built := step(true, "passed", "queued")
	if len(built.Builders) != 2 || built.Builders[0] != failed.Builders[0] || built.Builders[1] == failed.Builders[0] ||
		len(built.RetryBuilders) != 0 || built.Retries != 0 || built.Head == "" {
		t.Fatalf("failover not recorded: %+v", built)
	}
	if _, err = os.Stat(p.recovery(item.ID)); !os.IsNotExist(err) {
		t.Fatalf("checkpoint left behind: %v", err)
	}
	step(false, "passed", "review")
	step(false, "passed", "validation")
	// The demo's first candidate misses the negative access check.
	step(false, "failed", "rework")

	// Normal defect repair stays with the Builders that already built it.
	repaired := step(false, "passed", "queued")
	if !slices.Equal(repaired.Builders, built.Builders) || len(repaired.RetryBuilders) != 0 {
		t.Fatalf("repair left the prior Builders: %+v", repaired)
	}
	for _, stage := range []string{"review", "validation", "approved", "merged", "released", "live"} {
		step(false, "passed", stage)
	}

	state, err := s.State(ctx)
	if err != nil {
		t.Fatal(err)
	}
	alias := func(detail string) string {
		for _, line := range strings.Split(detail, "\n") {
			if name, ok := strings.CutPrefix(line, "Account "); ok {
				return name
			}
		}
		return ""
	}
	var builds, reviews []string
	for _, e := range state.Events {
		if e.WorkID != item.ID || e.Action == "assigned" || e.Action == "recovered" {
			continue
		}
		switch e.Actor {
		case "Builder":
			builds = append(builds, e.Action+" "+alias(e.Detail))
		case "Code Reviewer":
			reviews = append(reviews, e.Action+" "+alias(e.Detail))
		}
	}
	x, y := built.Builders[0], built.Builders[1]
	if len(builds) != 3 || builds[0] != "retry "+x || builds[1] != "passed "+y ||
		(builds[2] != "passed "+x && builds[2] != "passed "+y) {
		t.Fatalf("launches %v", builds)
	}
	if !slices.Equal(reviews, []string{"passed c", "passed c"}) {
		t.Fatalf("reviews %v", reviews)
	}
	pub, _, err := s.Dashboard(ctx, false, "")
	if err != nil {
		t.Fatal(err)
	}
	for _, w := range pub.Work {
		if len(w.RetryBuilders) != 0 || len(w.Builders) != 0 {
			t.Fatal("Builder history in shared view", w)
		}
	}
}
