package runner

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"mainworks.local/v3/internal/gitops"
	"mainworks.local/v3/internal/ledger"
)

// Mainworks #6053: a Builder added v3/tests/mw-launcher-context.py and
// verification passed without that file running. TestDiscovery claims every
// added or edited file a framework pattern matches and requires a per-file
// suite receipt `framework:path` through the existing #5997 mechanism, so a
// new test a static selector silently omits is visible before independent
// review, with no user journey link.
var launcher = []TestFramework{{Suite: "python", Prefixes: []string{"v3/tests/"}, Pattern: `^v3/tests/[^/]+\.py$`, Exclude: []string{`^v3/tests/run-suites\.py$`}}}

// A trusted adapter that receipts every required per-file suite without
// running anything: the Coordinator itself must never execute a proposed
// path, and a scenario proves the gate passes while the committed suite
// would fail if anyone ran it.
const receiptAll = `receipt=
for id in $(printf '%s' "$MW_REQUIRED_SUITES" | sed 's/[][\",]/ /g'); do
  receipt="$receipt${receipt:+,}{\"id\":\"$id\",\"status\":\"passed\",\"cases\":2}"
done
printf '{"revision":"%s","suites":[%s]}' "$MW_REVISION" "$receipt" > "$MW_SUITE_RESULTS"`

func TestDiscoveredTestFiles(t *testing.T) {
	p, _ := fixture(t)
	p.RehearsalChecks, p.MigrationChecks, p.MigrationSandbox = nil, nil, nil
	ctx := t.Context()
	base, err := gitops.Base(ctx, p.Repo)
	if err != nil {
		t.Fatal(err)
	}

	// candidate builds a candidate from files plus optional extra Git commands
	// (a rename needs a second submission, so files may be relative to an
	// earlier candidate tree through follow-up commits).
	candidate := func(t *testing.T, from, files string, extra ...string) string {
		t.Helper()
		tree := filepath.Join(t.TempDir(), "tree")
		if err := gitops.Checkout(ctx, p.Repo, from, tree); err != nil {
			t.Fatal(err)
		}
		script := files + "\n" + strings.Join(extra, "\n") + `
git add -A && git -c user.name=Fixture -c user.email=fixture@localhost commit -qm candidate`
		cmd := exec.CommandContext(ctx, "/bin/sh", "-ec", script)
		cmd.Dir = tree
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("%v: %s", err, out)
		}
		head, err := gitops.Submit(ctx, p.Repo, tree, base)
		if err != nil {
			t.Fatal(err)
		}
		return head
	}

	addLauncher := "mkdir -p v3/tests\ncat > v3/tests/test-launcher-context.py <<'EOF'\nprint('ok 1 - launcher context')\nEOF"
	// An unprefixed new test file, exactly the shape the static filter of
	// #6053 silently omitted: a bare v3/tests/tmp-probe.py.
	addProbe := addLauncher + "\ncat > v3/tests/tmp-probe.py <<'EOF'\nprint('ok 1 - temporary added passing test')\nEOF"
	failing := addLauncher + "\ncat > v3/tests/test-broken.py <<'EOF'\nprint('not ok 1 - deliberate failure')\nraise SystemExit(1)\nEOF"
	neverRun := addLauncher + "\ncat > v3/tests/test-never-run.py <<'EOF'\nraise SystemExit('the Coordinator must never run this proposed path')\nEOF"
	head := candidate(t, base, addLauncher)
	headProbe := candidate(t, base, addProbe)
	broken := candidate(t, base, failing)
	headNeverRun := candidate(t, base, neverRun)
	renamed := candidate(t, head, "",
		"git mv v3/tests/test-launcher-context.py v3/tests/test-renamed.py")
	unrelated := candidate(t, base, "printf 'edited\\n' >> v3/README.md 2>/dev/null || { mkdir -p v3 && printf '# v3\\n' > v3/README.md; }")

	for _, test := range []struct {
		name      string
		discovery []TestFramework
		flows     map[string]TestFlow
		head      string
		script    string
		wantError string
		outcome   string
		detail    []string
	}{
		{"new passing test runs", launcher, nil, head, receiptAll, "", "", []string{"Flow python tested", "expected [python:v3/tests/test-launcher-context.py]", "executed [python:v3/tests/test-launcher-context.py]"}},
		{"temporary unprefixed test is claimed", launcher, nil, headProbe, receiptAll, "", "", []string{"expected [python:v3/tests/test-launcher-context.py python:v3/tests/tmp-probe.py]", "executed [python:v3/tests/test-launcher-context.py python:v3/tests/tmp-probe.py]"}},
		{"selector silently omits the file", launcher, nil, head,
			`printf '{"revision":"%s","suites":[{"id":"unit","status":"passed","cases":1}]}' "$MW_REVISION" > "$MW_SUITE_RESULTS"`,
			"not a Builder defect", "retry", []string{"Flow python NOT tested", "omitted [python:v3/tests/test-launcher-context.py]", "repair owner: the Test Runner wrapper or selector owner, not a Builder"}},
		{"deliberate failing test", launcher, nil, broken, "python3 v3/tests/test-broken.py", "exit status 1", "failed", nil},
		{"skipped is not tested", launcher, nil, head,
			strings.Replace(receiptAll, `\"status\":\"passed\"`, `\"status\":\"skipped\"`, 1),
			"not a Builder defect", "retry", []string{"skipped [python:v3/tests/test-launcher-context.py]"}},
		{"zero cases is not tested", launcher, nil, head,
			strings.Replace(receiptAll, `\"cases\":2`, `\"cases\":0`, 1),
			"not a Builder defect", "retry", []string{"zero-case [python:v3/tests/test-launcher-context.py]"}},
		{"stale receipt", launcher, nil, head,
			strings.Replace(receiptAll, `"$MW_REVISION"`, `"$MW_BASE"`, 1),
			"not candidate", "retry", nil},
		{"rename claims only the new path", launcher, nil, renamed,
			`printf '%s' "$MW_REQUIRED_SUITES" | grep -Fq 'python:v3/tests/test-renamed.py' || exit 1
printf '%s' "$MW_REQUIRED_SUITES" | grep -Fq 'python:v3/tests/test-launcher-context.py' && exit 1
` + receiptAll, "", "", []string{"Flow python tested", "expected [python:v3/tests/test-renamed.py]"}},
		{"unrelated non-test edit", launcher, nil, unrelated,
			`test -z "${MW_REQUIRED_SUITES-}${MW_REQUIRED_FLOWS-}${MW_SUITE_RESULTS-}"`, "", "", nil},
		{"no discovery metadata keeps the default", nil, nil, head,
			`test -z "${MW_REQUIRED_SUITES-}${MW_REQUIRED_FLOWS-}${MW_SUITE_RESULTS-}"`, "", "", nil},
		{"coordinator never runs the proposed path", launcher, nil, headNeverRun, receiptAll, "", "", []string{"Flow python tested"}},
		{"overlap with a journey dedupes", launcher,
			map[string]TestFlow{"launcher-journey": {Suites: []string{"python:v3/tests/test-launcher-context.py"}, Paths: []string{"v3/tests/"}}},
			head,
			`[ "$(printf '%s' "$MW_REQUIRED_SUITES" | grep -o 'python:v3/tests/test-launcher-context.py' | wc -l)" = 1 ] || exit 1
` + receiptAll, "", "", []string{"Flow launcher-journey tested", "Flow python tested"}},
		{"framework name colliding with a flow name merges", launcher,
			map[string]TestFlow{"python": {Suites: []string{"python:v3/tests/test-launcher-context.py"}, Paths: []string{"v3/tests/"}}},
			head,
			`[ "$(printf '%s' "$MW_REQUIRED_SUITES" | grep -o 'python:v3/tests/test-launcher-context.py' | wc -l)" = 1 ] || exit 1
` + receiptAll, "", "", []string{"Flow python tested"}},
	} {
		t.Run(test.name, func(t *testing.T) {
			project := p
			project.TestDiscovery, project.TestFlows, project.TestRunner = test.discovery, test.flows, test.script
			a := ledger.Assignment{Work: ledger.Work{Stage: "verifying", Head: test.head}}
			r := ledger.Result{Outcome: "retry"}
			err := project.execute(ctx, a, &r)
			if test.wantError == "" {
				if err != nil {
					t.Fatalf("err=%v detail=%s", err, r.Detail)
				}
			} else if err == nil || !strings.Contains(err.Error(), test.wantError) || r.Outcome != test.outcome {
				t.Fatalf("wanted %q and %s, got %v and %s: %s", test.wantError, test.outcome, err, r.Outcome, r.Detail)
			}
			for _, want := range test.detail {
				if !strings.Contains(r.Detail, want) || !strings.Contains(r.Detail, "candidate "+r.Candidate) {
					t.Fatalf("missing %q for candidate %s in %s", want, r.Candidate, r.Detail)
				}
			}
		})
	}
}

func TestDiscoveryPolicy(t *testing.T) {
	p, _ := fixture(t)
	path := filepath.Join(t.TempDir(), "project.json")
	load := func(discovery []TestFramework) error {
		t.Helper()
		p.TestDiscovery = discovery
		data, err := json.Marshal(p)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, data, 0600); err != nil {
			t.Fatal(err)
		}
		_, _, err = Load(path)
		return err
	}
	valid := []TestFramework{{Suite: "python", Prefixes: []string{"v3/tests/"}, Pattern: `^v3/tests/test-[^/]+\.py$`}}
	if err := load(valid); err != nil {
		t.Fatalf("valid discovery rejected: %v", err)
	}
	if err := load(nil); err != nil {
		t.Fatalf("projects without discovery metadata keep working: %v", err)
	}
	if err := load([]TestFramework{{Suite: "python", Prefixes: []string{"v3/tests/"}, Pattern: `^v3/tests/[^/]+\.py$`, Exclude: []string{`^v3/tests/run-suites\.py$`}}}); err != nil {
		t.Fatalf("valid exclude list rejected: %v", err)
	}
	for name, bad := range map[string][]TestFramework{
		"repeated suite":     {{Suite: "python", Prefixes: []string{"v3/tests/"}, Pattern: "^x$"}, {Suite: "python", Prefixes: []string{"web/"}, Pattern: "^y$"}},
		"no prefix":          {{Suite: "python", Pattern: "^v3/tests/test-[^/]+\\.py$"}},
		"no pattern":         {{Suite: "python", Prefixes: []string{"v3/tests/"}}},
		"outside prefix":     {{Suite: "python", Prefixes: []string{"/etc"}, Pattern: "^/etc/.+$"}},
		"unanchored":         {{Suite: "python", Prefixes: []string{"v3/tests/"}, Pattern: `test-[^/]+\.py`}},
		"invalid pattern":    {{Suite: "python", Prefixes: []string{"v3/tests/"}, Pattern: "^v3/tests/("}},
		"unanchored exclude": {{Suite: "python", Prefixes: []string{"v3/tests/"}, Pattern: `^v3/tests/[^/]+\.py$`, Exclude: []string{"run-suites"}}},
	} {
		if err := load(bad); err == nil {
			t.Fatalf("%s: accepted", name)
		}
	}
	// The discovery setting is part of the project policy.
	plain, key, err := func() (Project, string, error) {
		p.TestDiscovery = nil
		data, err := json.Marshal(p)
		if err != nil {
			return p, "", err
		}
		if err := os.WriteFile(path, data, 0600); err != nil {
			return p, "", err
		}
		return Load(path)
	}()
	if err != nil {
		t.Fatal(err)
	}
	p.TestDiscovery = valid
	data, err := json.Marshal(p)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0600); err != nil {
		t.Fatal(err)
	}
	_, withDiscovery, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if plain.TestDiscovery != nil || key == withDiscovery {
		t.Fatalf("discovery must bind the policy key: %s = %s", key, withDiscovery)
	}
}
