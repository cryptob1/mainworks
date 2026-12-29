package runner

import (
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"mainworks.local/v3/internal/ledger"
	"mainworks.local/v3/internal/pgtest"
)

func TestMigrationSandbox(t *testing.T) {
	requireSandbox(t)
	p, _ := fixture(t)
	root := t.TempDir()
	p.Registry = filepath.Join(root, "accounts")
	p.ScenarioProducer = filepath.Join(root, "producer")
	p.BuilderAccounts = []string{"b"}
	p.ReviewAccounts = []string{"r"}
	p.MigrationChecks = map[string]string{"test": `grep -qx pinned /dependencies; test ! -w /dependencies; test "$(id -un)" = runner; touch /tmp/first /scratch/first`}
	p.MigrationChecks["unselected"] = "exit 1"
	p.TestRunner = `test ! -f /tmp/first; test ! -e /scratch/first; grep -qx pinned /dependencies; test "$(df -k --output=size /tmp | tail -1 | tr -d ' ')" = 1048576`
	path := filepath.Join(root, "project.json")
	load := func() (Project, string, error) {
		data, _ := json.Marshal(p)
		if err := os.WriteFile(path, data, 0600); err != nil {
			t.Fatal(err)
		}
		return Load(path)
	}
	_, base, err := load()
	if err != nil {
		t.Fatal(err)
	}
	deps := filepath.Join(root, "bundle")
	disk := t.TempDir()
	p.MigrationSandbox = &MigrationSandbox{Dependencies: deps, TempMiB: 1024, ScratchRoot: disk}
	if _, _, err = load(); err == nil {
		t.Fatal("accepted an unpinned file")
	}
	data := []byte("pinned\n")
	p.MigrationSandbox.SHA256 = fmt.Sprintf("%x", sha256.Sum256(data))
	if err = os.WriteFile(deps, data, 0600); err != nil {
		t.Fatal(err)
	}
	project, key, err := load()
	if err != nil || key == base {
		t.Fatalf("sandbox missing from policy: %v", err)
	}
	head, err := project.Base(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	project.TestRunner += `
test "$PWD" = /work
test ! -w /work
test ! -w /dependencies
test -z "${MW_RESUMED-}"
test "$(git rev-parse HEAD)" = "$MW_REVISION"
echo "$MW_CHECK_CONTEXT $MW_BASE $MW_REVISION"
touch /scratch/runner`
	a := ledger.Assignment{Work: ledger.Work{Stage: "verifying", Head: head, ResumedFrom: "GY-1", SourceChecks: []string{"test"}}}
	var r ledger.Result
	if err = project.execute(t.Context(), a, &r); err != nil {
		t.Fatalf("%v %s", err, r.Detail)
	}
	if !strings.Contains(r.Detail, "Required check test") || !strings.Contains(r.Detail, "historical "+head+" "+r.Candidate) {
		t.Fatal(r.Detail)
	}
	fresh := ledger.Assignment{Work: ledger.Work{Stage: "verifying", Head: head}}
	r = ledger.Result{}
	if err = project.execute(t.Context(), fresh, &r); err != nil || strings.Count(r.Detail, "Required check ") != 1 ||
		!strings.Contains(r.Detail, "candidate "+head+" "+r.Candidate) {
		t.Fatalf("fresh candidate: %v %+v", err, r)
	}
	for _, tc := range []struct {
		code, mapped int
		outcome      string
	}{{1, 42, "failed"}, {2, 75, "retry"}, {75, 75, "retry"}, {79, 79, "slot"}} {
		trial := project
		trial.TestRunner += fmt.Sprintf("\nexit %d", tc.code)
		r = ledger.Result{Outcome: "retry"}
		err = trial.execute(t.Context(), fresh, &r)
		var exit *exec.ExitError
		if !errors.As(err, &exit) || exit.ExitCode() != tc.mapped || r.Outcome != tc.outcome {
			t.Fatalf("exit %d: %v %+v", tc.code, err, r)
		}
	}
	trial := project
	trial.TestFlows = map[string]TestFlow{"release": {Suites: []string{"full"}}}
	r = ledger.Result{Outcome: "retry"}
	if err = trial.execute(t.Context(), fresh, &r); err == nil || !strings.Contains(err.Error(), "no suite results") || r.Outcome != "retry" {
		t.Fatalf("missing trusted receipt: %v %+v", err, r)
	}
	trial.TestRunner = `case "$MW_CHECK_CONTEXT" in candidate) exit 79;; historical) exit 0;; *) exit 75;; esac`
	trial.TestRunnerNested = `printf '{"revision":"%s","suites":[{"id":"full","status":"passed","cases":1}]}' "$MW_REVISION" > "$MW_SUITE_RESULTS"`
	r = ledger.Result{}
	if err = trial.execute(t.Context(), fresh, &r); err != nil || r.Suites == nil || r.Suites.Executed[0].Runner != "" {
		t.Fatalf("full routed gate: %v %+v", err, r)
	}
	if files, err := os.ReadDir(disk); err != nil || len(files) != 0 {
		t.Fatalf("scratch cleanup: %v %v", files, err)
	}
	if err = os.WriteFile(deps, []byte("changed"), 0600); err != nil {
		t.Fatal(err)
	}
	r = ledger.Result{}
	if err = project.execute(t.Context(), a, &r); err == nil || !strings.Contains(err.Error(), "SHA256 mismatch") || r.Outcome == "failed" {
		t.Fatalf("modified bundle: %v %s", err, r.Outcome)
	}
}

func TestSandboxUpgradeAndMissingBundle(t *testing.T) {
	p, _ := fixture(t)
	root := t.TempDir()
	p.Registry = filepath.Join(root, "accounts")
	p.ScenarioProducer = filepath.Join(root, "producer")
	p.BuilderAccounts, p.ReviewAccounts = []string{"b"}, []string{"r"}
	p.MigrationChecks = map[string]string{"old": "exit 1"}
	p.MigrationSandbox = &MigrationSandbox{Dependencies: filepath.Join(root, "absent"), SHA256: strings.Repeat("0", 64)}
	path := filepath.Join(root, "project.json")
	load := func(command string) (Project, error) {
		t.Helper()
		p.TestRunner = command
		data, err := json.Marshal(p)
		if err != nil {
			t.Fatal(err)
		}
		if err = os.WriteFile(path, data, 0600); err != nil {
			t.Fatal(err)
		}
		project, _, err := Load(path)
		return project, err
	}
	for _, command := range []string{
		`if [ "$PWD" = /work ]; then echo build-only; else exec /opt/isolated-test; fi`,
		`case "$(pwd)" in /work) true;; *) exec /opt/full;; esac`,
	} {
		if _, err := load(command); err == nil || !strings.Contains(err.Error(), "MW_CHECK_CONTEXT") {
			t.Fatalf("ambiguous upgrade accepted: %v", err)
		}
	}
	project, err := load(`echo unexpected-host-execution; exit 1`)
	if err != nil {
		t.Fatal(err)
	}
	head, err := project.Base(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	r := ledger.Result{Outcome: "retry"}
	if err = project.execute(t.Context(), ledger.Assignment{Work: ledger.Work{Stage: "verifying", Head: head}}, &r); !errors.Is(err, os.ErrNotExist) || r.Outcome != "retry" || r.Detail != "" {
		t.Fatalf("missing bundle: %v %+v", err, r)
	}
}

func TestLegacyIsolatedSuiteExtension(t *testing.T) {
	ctx, db := t.Context(), pgtest.URL(t)
	p, _ := fixture(t)
	root := t.TempDir()
	p.Registry = filepath.Join(root, "accounts")
	p.ScenarioProducer = filepath.Join(root, "producer")
	p.BuilderAccounts, p.ReviewAccounts = []string{"b"}, []string{"r"}
	p.MigrationChecks = map[string]string{"old": "exit 1"}
	p.MigrationSandbox = &MigrationSandbox{TempMiB: 512}
	p.TestRunner = `if [ "$PWD" = /work ]; then echo historical; else exec /private/isolated-test full; fi`
	p.TestFlows, p.ReuseSuites = nil, nil
	write := func(name string, project Project) string {
		t.Helper()
		path := filepath.Join(root, name)
		data, err := json.Marshal(project)
		if err != nil {
			t.Fatal(err)
		}
		if err = os.WriteFile(path, data, 0600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	bound := write("bound.json", p)
	q := p
	q.TestFlows = map[string]TestFlow{"go": {Suites: []string{"go-unit"}}}
	q.ReuseSuites = []string{"go-unit"}
	staged := write("staged.json", q)
	old, next := p.policyKey(), q.policyKey()
	s, err := ledger.Open(ctx, db, old)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if err = s.Bind(ctx, p.Repo); err != nil {
		t.Fatal(err)
	}
	w, err := s.Create(ctx, "unfinished", "retain history", 0, 1)
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("MW_LEGACY_TEST_PROGRESS_POLICY", "")
	for _, pins := range [][2]string{{}, {old, ""}, {"", next}, {old, old}, {next, old}, {next, next}, {old, "inspect"}} {
		t.Setenv("MW_LEGACY_ISOLATED_POLICY", pins[0])
		t.Setenv("MW_LEGACY_ISOLATED_NEXT_POLICY", pins[1])
		if _, _, _, err := SuiteExtension(bound, staged); err == nil || (pins[1] == "inspect" && !strings.Contains(err.Error(), next)) {
			t.Fatalf("unexpected result for pins %v: %v", pins, err)
		}
	}
	changed := q
	changed.TestRunner += "\ntrue"
	t.Setenv("MW_LEGACY_ISOLATED_NEXT_POLICY", changed.policyKey())
	if _, _, _, err = SuiteExtension(bound, write("changed.json", changed)); err == nil {
		t.Fatal("separate pins allowed a command change")
	}
	t.Setenv("MW_LEGACY_ISOLATED_NEXT_POLICY", next)
	if _, _, err = Load(staged); err == nil {
		t.Fatal("ordinary Load accepted a legacy proposal")
	}
	t.Setenv("MW_LEGACY_TEST_PROGRESS_POLICY", next)
	if _, _, _, err = SuiteExtension(bound, staged); err == nil {
		t.Fatal("accepted premature progress approval")
	}
	t.Setenv("MW_LEGACY_TEST_PROGRESS_POLICY", old)
	repo, from, to, err := SuiteExtension(bound, staged)
	if err != nil || repo != p.Repo || from != old || to != next {
		t.Fatal(repo, from, to, err)
	}
	if err = s.ExtendSuites(ctx, repo, from, to); err == nil {
		t.Fatal("extended without pause")
	}
	if err = s.Pause(ctx, true); err != nil {
		t.Fatal(err)
	}
	if err = s.ExtendSuites(ctx, repo, from, to); err != nil {
		t.Fatal(err)
	}
	if _, unexpected, err := OpenBound(ctx, staged, db); err == nil {
		unexpected.Close()
		t.Fatal("proposal pin granted execution under the old runtime pin")
	}
	t.Setenv("MW_LEGACY_ISOLATED_NEXT_POLICY", "")
	t.Setenv("MW_LEGACY_ISOLATED_POLICY", next)
	t.Setenv("MW_LEGACY_TEST_PROGRESS_POLICY", "")
	loaded, reopened, err := OpenBound(ctx, staged, db)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	state, err := reopened.State(ctx)
	if err != nil || !state.Paused || len(state.Work) != 1 || state.Work[0].ID != w.ID || state.Work[0].Epoch != w.Epoch ||
		loaded.legacyIsolatedPolicy != next || loaded.legacyTestProgress || loaded.checkSandboxRunner() != nil {
		t.Fatal("lost pause, work or independent approval", err)
	}
	if boundPolicy, err := reopened.BoundPolicy(ctx, p.Repo); err != nil || boundPolicy != next {
		t.Fatalf("unexpected bound policy after legacy swap: %q %v", boundPolicy, err)
	}
	if n, err := reopened.PolicyHistory(ctx, old, next); err != nil || n != 1 {
		t.Fatalf("unexpected policy history after legacy swap: %d %v", n, err)
	}
	t.Log("PostgreSQL verified legacy isolated suite extension: pin refusals, inspect digest, progress-pin refusal, paused swap, policy history and reopen with new runtime pin.")
}

func TestLegacyIsolatedUpgrade(t *testing.T) {
	ctx := t.Context()
	db := pgtest.URL(t)
	p, _ := fixture(t)
	root := t.TempDir()
	path := filepath.Join(root, "project.json")
	wrapper := filepath.Join(root, "isolated-test")
	p.Registry = filepath.Join(root, "accounts")
	p.ScenarioProducer = filepath.Join(root, "producer")
	p.BuilderAccounts, p.ReviewAccounts = []string{"b"}, []string{"r"}
	p.MigrationChecks = map[string]string{"old": `grep -qx pinned /dependencies; echo source-ran`, "unused": "exit 1"}
	deps := filepath.Join(root, "deps")
	data := []byte("pinned\n")
	p.MigrationSandbox = &MigrationSandbox{Dependencies: deps, SHA256: fmt.Sprintf("%x", sha256.Sum256(data))}
	p.TestRunner = `if [ "$PWD" = /work ]; then
  grep -qx pinned /dependencies
  echo historical-build
else
  exec ` + wrapper + ` full
fi`
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	must(os.WriteFile(deps, data, 0600))
	write := func(project Project) {
		t.Helper()
		b, err := json.Marshal(project)
		must(err)
		must(os.WriteFile(path, b, 0600))
	}
	write(p)
	// The pre-upgrade binding uses the unchanged Verifier policy encoding.
	key := p.policyKey()
	t.Setenv("MW_LEGACY_ISOLATED_POLICY", key)
	refuse := func() {
		t.Helper()
		if _, s, err := OpenBound(ctx, path, db); err == nil {
			s.Close()
			t.Fatal("accepted an unauthorized compatibility request")
		}
	}
	refuse()
	old, err := ledger.Open(ctx, db, key)
	must(err)
	defer old.Close()
	bound, err := old.BoundPolicy(ctx, p.Repo)
	must(err)
	if bound != "" {
		t.Fatal("compatibility created a binding")
	}
	must(old.Bind(ctx, p.Repo))
	w, err := old.Create(ctx, "unfinished", "preserve the queue", 1, 1)
	must(err)
	if _, _, err = Load(path); err == nil {
		t.Fatal("ordinary validation bypassed")
	}
	t.Setenv("MW_LEGACY_ISOLATED_POLICY", "")
	refuse()
	t.Setenv("MW_LEGACY_ISOLATED_POLICY", key)
	changed := p
	changed.TestRunner += "\ntrue"
	write(changed)
	refuse()
	t.Setenv("MW_LEGACY_ISOLATED_POLICY", changed.policyKey())
	refuse()
	write(p)
	t.Setenv("MW_LEGACY_ISOLATED_POLICY", key)
	upgraded, current, err := OpenBound(ctx, path, db)
	must(err)
	defer current.Close()
	checkWork := func(s *ledger.Store) {
		t.Helper()
		got, err := s.Preview(ctx, w.ID)
		must(err)
		bound, err := s.BoundPolicy(ctx, p.Repo)
		must(err)
		if got.ID != w.ID || got.Stage != w.Stage || got.Epoch != w.Epoch || bound != key {
			t.Fatalf("changed work or policy: %+v %s", got, bound)
		}
	}
	checkWork(current)
	rollback, err := ledger.Open(ctx, db, key)
	must(err)
	defer rollback.Close()
	must(rollback.Bind(ctx, p.Repo))
	checkWork(rollback)
	changed = upgraded
	changed.TestRunner += " "
	if changed.checkSandboxRunner() == nil {
		t.Fatal("execution accepted changed command")
	}

	t.Run("private progress requires separate approval", func(t *testing.T) {
		t.Setenv("MW_LEGACY_TEST_PROGRESS_POLICY", changed.policyKey())
		refuse()
		t.Setenv("MW_LEGACY_TEST_PROGRESS_POLICY", key)
		enabled, dbh, err := OpenBound(ctx, path, db)
		if err != nil {
			t.Fatal(err)
		}
		defer dbh.Close()
		head, err := enabled.Base(ctx)
		if err != nil {
			t.Fatal(err)
		}
		fresh := ledger.Assignment{Work: ledger.Work{Stage: "verifying", Head: head}}
		for _, tc := range []struct {
			project  Project
			revision string
			code     int
			verified bool
		}{
			{upgraded, "$MW_REVISION", 82, false},
			{enabled, "stale", 82, false},
			{enabled, "$MW_REVISION", 75, false},
			{enabled, "$MW_REVISION", 82, true},
		} {
			script := `#!/bin/sh
echo "OOM kill"
if [ -n "$MW_TEST_PROGRESS" ]; then
 printf '{"Attempt":%s,"Revision":"%s","Cause":"oom"}' "$(date +%s%3N)" "` + tc.revision + `" > "$MW_TEST_PROGRESS"
fi
exit ` + fmt.Sprint(tc.code)
			if err := os.WriteFile(wrapper, []byte(script), 0700); err != nil {
				t.Fatal(err)
			}
			r := ledger.Result{Outcome: "retry"}
			err := tc.project.execute(ctx, fresh, &r)
			attested := r.TestTiming != nil && r.TestTiming.Cause == "oom"
			if err == nil || r.Outcome != "retry" || (r.TestTiming != nil) != tc.project.legacyTestProgress ||
				attested != tc.verified || strings.HasPrefix(r.Detail, verifiedOOMLine) != tc.verified {
				t.Fatalf("exit %d approved %v revision %q: %v %+v", tc.code, tc.project.legacyTestProgress, tc.revision, err, r)
			}
		}
	})

	t.Run("whole offline gate and historical checks", func(t *testing.T) {
		requireSandbox(t)
		head, err := upgraded.Base(ctx)
		must(err)
		fresh := ledger.Assignment{Work: ledger.Work{Stage: "verifying", Head: head}}
		// Only the trusted adapter runs outside bwrap. A successful build
		// must never hide an assertion failure in the full gate.
		adapter := `#!/bin/sh
set -eu
test "$1" = full
test "$MW_TEST_SLOTS" = 3
exec /usr/bin/bwrap --unshare-all --unshare-user --disable-userns --die-with-parent --new-session \
  --ro-bind /usr/bin /usr/bin --symlink usr/bin /bin --ro-bind /usr/lib /usr/lib --ro-bind /lib /lib --ro-bind-try /lib64 /lib64 \
  --proc /proc --dev /dev --tmpfs /tmp --ro-bind "$PWD" /work --remount-ro / --chdir /work \
  -- /bin/sh -ec 'test ! -w /work; test "$(git rev-parse HEAD)" = "$MW_REVISION"; echo full-tests-"$MW_REVISION"; exit %d'
`
		t.Setenv("MW_TEST_SLOTS", "3")
		for _, tc := range []struct {
			code int
			want string
		}{{0, ""}, {1, "failed"}, {75, "retry"}, {76, "slot"}, {79, "slot"}} {
			must(os.WriteFile(wrapper, []byte(fmt.Sprintf(adapter, tc.code)), 0700))
			r := ledger.Result{Outcome: "retry"}
			err := upgraded.execute(ctx, fresh, &r)
			if (err == nil) != (tc.code == 0) || (err != nil && r.Outcome != tc.want) ||
				!strings.Contains(r.Detail, "full-tests-"+r.Candidate) || strings.Contains(r.Detail, "historical-build") {
				t.Fatalf("gate exit %d: %v %+v", tc.code, err, r)
			}
		}
		must(os.Remove(wrapper))
		r := ledger.Result{Outcome: "retry"}
		if err := upgraded.execute(ctx, fresh, &r); err == nil || r.Outcome != "retry" || strings.Contains(r.Detail, "historical-build") {
			t.Fatalf("missing isolated adapter: %v %+v", err, r)
		}
		fresh.ResumedFrom, fresh.SourceChecks = "GY-1", []string{"old"}
		r = ledger.Result{}
		if err := upgraded.execute(ctx, fresh, &r); err != nil || !strings.Contains(r.Detail, "source-ran") || !strings.Contains(r.Detail, "historical-build") {
			t.Fatalf("historical gate: %v %+v", err, r)
		}
		must(os.WriteFile(deps, []byte("changed"), 0600))
		r = ledger.Result{Outcome: "retry"}
		if err := upgraded.execute(ctx, fresh, &r); err == nil || !strings.Contains(err.Error(), "SHA256 mismatch") || r.Detail != "" {
			t.Fatalf("changed historical inputs: %v %+v", err, r)
		}
	})
}
