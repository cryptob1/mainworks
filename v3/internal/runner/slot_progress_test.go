package runner

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"mainworks.local/v3/internal/ledger"
)

// Only a direct operator-owned mw-test command may receive the private
// progress channel. Raw strings keep the shell quoting valid Go.
func TestIsTrustedMWTest(t *testing.T) {
	repo := "/srv/repo.git"
	for _, tc := range []struct {
		name, script string
		want         bool
	}{
		{"direct", `/opt/mw/bin/mw-test -hosts local -image sha256:abc -- 'node --test'`, true},
		{"path and exec", `PATH='/tmp/shim:/usr/bin:/bin' exec '/tmp/bin/mw-test' -hosts local -- 'echo '\''hi'\''; true'`, true},
		{"custom command", `go test ./...`, false},
		{"gate wrapper", `/opt/mw/scripts/mw-gate-isolated -- go test ./...`, false},
		{"chained command", `/opt/mw/bin/mw-test -hosts local -- 'true' && ./after.sh`, false},
		{"subshell", `/opt/mw/bin/mw-test -hosts local -- "$(id)"`, false},
		{"relative binary", `bin/mw-test -hosts local -- 'true'`, false},
		{"repo binary", `/srv/repo.git/mw-test -hosts local -- 'true'`, false},
		{"empty", `   `, false},
	} {
		if got := isTrustedMWTest(tc.script, repo); got != tc.want {
			t.Errorf("%s: got %v, want %v", tc.name, got, tc.want)
		}
	}
}

func slotTestAssignment(t *testing.T, p Project, id int64) ledger.Assignment {
	t.Helper()
	base, err := p.Base(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	a := ledger.Assignment{Work: ledger.Work{ID: id, Title: "Download", Criteria: "Deny Bob", Stage: "verifying", Reason: "waiting"}}
	a.Head = base
	return a
}

// A custom runner can neither read the progress channel nor forge a slot
// verdict: its exit 76 keeps the legacy guard and a hang stays a retry.
func TestCustomRunnerCannotSpoofSlot(t *testing.T) {
	for _, tc := range []struct {
		name, tail string
		limit      time.Duration
	}{
		{"exit 76 keeps the legacy guard", "exit 76", 20 * time.Second},
		{"deadline hang stays a retry", "sleep 10", time.Second},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p, _ := fixture(t)
			leak := filepath.Join(t.TempDir(), "leaked")
			p.TestRunner = `if [ -n "${MW_TEST_PROGRESS-}" ] || [ -n "${MW_TEST_DEADLINE_MS-}" ]; then : > ` + shellQuote(leak) + `; fi
printf '{"Waiting":%s,"Busy":true}' "$(date +%s%3N)" > "$HOME/progress.json"
` + tc.tail
			a := slotTestAssignment(t, p, 21)
			a.Slot, a.Retries = true, 1
			ctx, cancel := context.WithTimeout(t.Context(), tc.limit)
			defer cancel()
			r := ledger.Result{Outcome: "retry"}
			if err := p.execute(ctx, a, &r); err == nil {
				t.Fatalf("custom runner %q succeeded: %s", tc.tail, r.Detail)
			}
			if r.Outcome != "retry" || r.TestTiming != nil {
				t.Fatalf("custom runner forged a slot verdict: outcome %q timing %+v\n%s", r.Outcome, r.TestTiming, r.Detail)
			}
			if _, err := os.Stat(leak); !os.IsNotExist(err) {
				t.Fatal("custom runner received the trusted progress channel")
			}
		})
	}
}

// A routed nested gate runs without the adapter's private channel and
// records no slot timing from the adapter that asked for routing.
func TestNestedRouteClearsProgressAndTiming(t *testing.T) {
	p, _ := fixture(t)
	bin := t.TempDir()
	adapter := filepath.Join(bin, "mw-test")
	nested := filepath.Join(bin, "mw-gate-nested")
	for path, body := range map[string]string{
		adapter: `#!/bin/sh
test -n "${MW_TEST_PROGRESS-}" || exit 98
case "$MW_TEST_PROGRESS" in "$HOME"/*) exit 97;; esac
now=$(date +%s%3N)
printf '{"Waiting":%s,"Attempt":%s}' "$now" "$now" > "$MW_TEST_PROGRESS"
exit 79
`,
		nested: `#!/bin/sh
if [ -n "${MW_TEST_PROGRESS-}" ] || [ -n "${MW_TEST_DEADLINE_MS-}" ]; then exit 96; fi
exit 0
`,
	} {
		if err := os.WriteFile(path, []byte(body), 0700); err != nil {
			t.Fatal(err)
		}
	}
	p.TestRunner = shellQuote(adapter) + " -hosts local -- 'true'"
	p.TestRunnerNested = nested
	a := slotTestAssignment(t, p, 22)
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	var r ledger.Result
	if err := p.execute(ctx, a, &r); err != nil {
		t.Fatalf("nested route failed: %v\n%s", err, r.Detail)
	}
	if r.TestTiming != nil {
		t.Fatalf("nested route kept adapter timing %+v", r.TestTiming)
	}
	if !strings.Contains(r.Detail, "nested-worker test host") {
		t.Fatalf("gate was not routed: %s", r.Detail)
	}
}

// Trusted-adapter counterpart of the custom runner exit 76 path: only the
// first all-busy report of a fresh assignment is an uncharged wait. Later
// reports count as infrastructure retries, so a permanently full host
// auto-parks at the retry limit and shows in mw attention.
func TestTrustedAdapterSlotWaitParks(t *testing.T) {
	p, _ := fixture(t)
	adapter := filepath.Join(t.TempDir(), "mw-test")
	if err := os.WriteFile(adapter, []byte(`#!/bin/sh
test -n "${MW_TEST_PROGRESS-}" || exit 98
now=$(date +%s%3N)
printf '{"Waiting":%s,"Busy":true}' "$now" > "$MW_TEST_PROGRESS"
echo 'Every eligible Test Runner host has all its slots busy' >&2
exit 76
`), 0700); err != nil {
		t.Fatal(err)
	}
	p.Builder = `printf 'busy\n' > "item-$MW_ID"
git add -A
git -c user.email=builder@localhost -c user.name=Builder commit -qm "item-$MW_ID"`
	p.TestRunner = shellQuote(adapter) + " -hosts local -- 'true'"
	if !p.trustedTestAdapter() {
		t.Fatal("the fake adapter must take the trusted path")
	}
	s := nestedDispatchStore(t, p)
	w, err := s.Create(t.Context(), "busy hosts", "Waits for a free slot", 1, 1)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = p.Step(t.Context(), s, w.ID); err != nil {
		t.Fatal(err)
	}
	for i, want := range []string{"slot", "retry", "retry", "retry"} {
		r, err := p.Step(t.Context(), s, w.ID)
		if err != nil {
			t.Fatalf("report %d: %v", i, err)
		}
		got, err := s.Preview(t.Context(), w.ID)
		if err != nil {
			t.Fatal(err)
		}
		if r.Outcome != want || got.Stage != "queued" || got.Retries != i || got.Slot != (i == 0) || got.Parked() != (i == 3) {
			t.Fatalf("report %d: outcome %q, %+v", i, r.Outcome, got)
		}
	}
}

// Only an explicit -cgroup-parent (one or two dashes, flag or = form) marks
// the trusted adapter as contained: exit 82 is honored for this exact
// operator configuration and for no other command.
func TestContainedAdapterFlag(t *testing.T) {
	repo := "/srv/repo.git"
	for _, tc := range []struct {
		name, script string
		want         bool
	}{
		{"single dash flag", `/opt/mw/bin/mw-test -cgroup-parent /outside/cg2/mw-test -hosts local -- 'true'`, true},
		{"double dash flag", `/opt/mw/bin/mw-test --cgroup-parent /outside/cg2/mw-test -hosts local -- 'true'`, true},
		{"equals single", `/opt/mw/bin/mw-test -cgroup-parent=/outside/cg2/mw-test -- 'true'`, true},
		{"equals double", `/opt/mw/bin/mw-test --cgroup-parent=/outside/cg2/mw-test -- 'true'`, true},
		{"no flag", `/opt/mw/bin/mw-test -hosts local -- 'true'`, false},
		{"empty value", `/opt/mw/bin/mw-test --cgroup-parent= -- 'true'`, false},
		{"value missing", `/opt/mw/bin/mw-test --cgroup-parent`, false},
		{"untrusted command with flag", `./mw-test --cgroup-parent /outside/cg2/mw-test -- 'true'`, false},
	} {
		if got := containedAdapter(tc.script, repo); got != tc.want {
			t.Errorf("%s: got %v, want %v", tc.name, got, tc.want)
		}
	}
}
