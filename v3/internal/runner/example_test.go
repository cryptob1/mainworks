package runner

import (
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// suitesExampleLayout copies the repository runner example and its
// suites.json into a disposable v3/tests layout. Tests never write into the
// checkout, which is read-only inside the Test Runner sandbox.
func suitesExampleLayout(t *testing.T) (root, dir, script string, config []byte) {
	t.Helper()
	original, err := os.ReadFile("../../tests/run-suites.py")
	if err != nil {
		t.Fatal(err)
	}
	config, err = os.ReadFile("../../tests/suites.json")
	if err != nil {
		t.Fatal(err)
	}
	root = t.TempDir()
	dir = filepath.Join(root, "v3", "tests")
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	script = filepath.Join(dir, "run-suites.py")
	if err := os.WriteFile(script, original, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "suites.json"), config, 0600); err != nil {
		t.Fatal(err)
	}
	return root, dir, script, config
}

// runSuitesExample runs the example from the layout root with only PATH and
// the given variables.
func runSuitesExample(root, script string, env ...string) (string, error) {
	cmd := exec.Command("python3", script)
	cmd.Dir = root
	cmd.Env = append([]string{"PATH=" + os.Getenv("PATH")}, env...)
	out, err := cmd.CombinedOutput()
	return string(out), err
}

func requireSuiteInterpreters(t *testing.T) {
	t.Helper()
	for _, tool := range []string{"python3", "node"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skipf("%s is unavailable on this host: recorded as a skip, never a pass", tool)
		}
	}
}

// TestRunSuitesExample runs the repository runner example
// (tests/run-suites.py) through its documented modes on a disposable copy of
// the v3/tests layout, so the example stays working without a coordinator.
func TestRunSuitesExample(t *testing.T) {
	requireSuiteInterpreters(t)
	root, dir, script, config := suitesExampleLayout(t)
	suites := map[string]string{
		"test-suite.py": "print('ok 1 - first')\nprint('ok 2 - second')\n",
		// Skipped assertions and ordinary prose are never executed checks
		// (integration observations on #6053 receipts): a lone skip line is a
		// skip, "okay, startup" is not a case, and a mixed run stays passed
		// with only the executed line counted.
		"test-skip.py": "print('ok 1 - unavailable # SKIP no browser')\n",
		// A 1..0 plan declares zero cases: a skip, never executed evidence.
		"test-plan.py": "print('1..0')\n",
		"test-mixed.py": "print('okay, startup')\n" +
			"print('ok 1 - unavailable # SKIP no browser')\n" +
			"print('ok 2 - real check')\n",
		"check-suite.mjs": `import test from 'node:test';
import assert from 'node:assert/strict';
test('arithmetic holds', () => assert.equal(1 + 1, 2));
`,
	}
	for name, body := range suites {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
	}
	run := func(env ...string) (string, error) { return runSuitesExample(root, script, env...) }

	// Local mode discovers and runs every suite of both frameworks.
	out, err := run()
	if err != nil || !strings.Contains(out, "PASSED python:v3/tests/test-suite.py cases=2") ||
		!strings.Contains(out, "PASSED node:v3/tests/check-suite.mjs cases=1") ||
		!strings.Contains(out, "PASSED python:v3/tests/test-mixed.py cases=1") ||
		!strings.Contains(out, "SKIPPED python:v3/tests/test-plan.py cases=0") ||
		!strings.Contains(out, "SKIPPED python:v3/tests/test-skip.py cases=0") || strings.Contains(out, "MISSED") {
		t.Fatalf("local mode: err=%v out=%s", err, out)
	}

	// Coordinator mode receipts exactly the required per-file suites,
	// including the mixed skip/execute suite through the real command and
	// receipt path.
	receipt := filepath.Join(t.TempDir(), "receipt.json")
	required := `["python:v3/tests/test-suite.py","node:v3/tests/check-suite.mjs","python:v3/tests/test-skip.py","python:v3/tests/test-plan.py","python:v3/tests/test-mixed.py"]`
	out, err = run("MW_REVISION=b7561b914150ec5baa92b97e7dc5073c7d147e39", "MW_REQUIRED_SUITES="+required, "MW_SUITE_RESULTS="+receipt)
	if err != nil {
		t.Fatalf("coordinator mode: %v: %s", err, out)
	}
	data, err := os.ReadFile(receipt)
	if err != nil {
		t.Fatal(err)
	}
	var got struct {
		Revision string
		Suites   []suiteResult
	}
	if err := json.Unmarshal(data, &got); err != nil {
		t.Fatal(err)
	}
	if got.Revision != "b7561b914150ec5baa92b97e7dc5073c7d147e39" || len(got.Suites) != 5 {
		t.Fatalf("unexpected receipt: %s", data)
	}
	statuses := map[string]suiteResult{}
	for _, s := range got.Suites {
		statuses[s.ID] = s
	}
	if statuses["python:v3/tests/test-suite.py"].Status != "passed" || statuses["python:v3/tests/test-suite.py"].Cases != 2 ||
		statuses["node:v3/tests/check-suite.mjs"].Status != "passed" ||
		statuses["python:v3/tests/test-skip.py"].Status != "skipped" || statuses["python:v3/tests/test-skip.py"].Cases != 0 ||
		statuses["python:v3/tests/test-plan.py"].Status != "skipped" || statuses["python:v3/tests/test-plan.py"].Cases != 0 ||
		statuses["python:v3/tests/test-mixed.py"].Status != "passed" || statuses["python:v3/tests/test-mixed.py"].Cases != 1 {
		t.Fatalf("unexpected suite statuses: %v", statuses)
	}

	// A deliberate suite failure exits 1: an actual failed test, not a
	// configuration gap.
	if err := os.WriteFile(filepath.Join(dir, "test-bad.py"), []byte("print('not ok 1 - broken')\nraise SystemExit(1)\n"), 0600); err != nil {
		t.Fatal(err)
	}
	out, err = run("MW_REVISION=b7561b9", `MW_REQUIRED_SUITES=["python:v3/tests/test-bad.py"]`, "MW_SUITE_RESULTS="+filepath.Join(t.TempDir(), "r.json"))
	if err == nil || !strings.Contains(out, "FAIL python:v3/tests/test-bad.py") || exitCode(err) != 1 {
		t.Fatalf("failing suite accepted: err=%v out=%s", err, out)
	}

	// A proposal is data: traversal paths and framework mismatches are
	// configuration faults with the distinct exit status 75, never exit 1.
	out, err = run("MW_REVISION=b7561b9", `MW_REQUIRED_SUITES=["python:../../etc/passwd"]`, "MW_SUITE_RESULTS="+filepath.Join(t.TempDir(), "r.json"))
	if err == nil || (!strings.Contains(out, "unsafe suite path") && !strings.Contains(out, "matches no declared framework")) || exitCode(err) != 75 {
		t.Fatalf("unsafe path accepted: err=%v out=%s", err, out)
	}
	out, err = run("MW_REVISION=b7561b9", `MW_REQUIRED_SUITES=["node:v3/tests/test-suite.py"]`, "MW_SUITE_RESULTS="+filepath.Join(t.TempDir(), "r.json"))
	if err == nil || !strings.Contains(out, "matches no declared framework") || exitCode(err) != 75 {
		t.Fatalf("framework mismatch accepted: err=%v out=%s", err, out)
	}
	out, err = run("MW_REQUIRED_SUITES=" + required)
	if err == nil || !strings.Contains(out, "given together") || exitCode(err) != 75 {
		t.Fatalf("mismatched variables accepted: err=%v out=%s", err, out)
	}
	out, err = run(`MW_REQUIRED_SUITES=["python:v3/tests/test-suite.py"]`, "MW_SUITE_RESULTS="+filepath.Join(t.TempDir(), "r.json"))
	if err == nil || !strings.Contains(out, "MW_REVISION is required") || exitCode(err) != 75 {
		t.Fatalf("missing revision accepted: err=%v out=%s", err, out)
	}
	out, err = run("MW_REVISION=b7561b9", `MW_REQUIRED_SUITES=[]`, "MW_SUITE_RESULTS="+filepath.Join(t.TempDir(), "r.json"))
	if err == nil || !strings.Contains(out, "names no suite") || exitCode(err) != 75 {
		t.Fatalf("empty suite list accepted: err=%v out=%s", err, out)
	}
	out, err = run("MW_REVISION=b7561b9", `MW_REQUIRED_SUITES=[python:v3/tests/test-suite.py]`, "MW_SUITE_RESULTS="+filepath.Join(t.TempDir(), "r.json"))
	if err == nil || !strings.Contains(out, "not valid JSON") || exitCode(err) != 75 {
		t.Fatalf("invalid JSON accepted: err=%v out=%s", err, out)
	}
	out, err = run("MW_REVISION=b7561b9", `MW_REQUIRED_SUITES=["python:v3/tests/test-suite.py",42]`, "MW_SUITE_RESULTS="+filepath.Join(t.TempDir(), "r.json"))
	if err == nil || !strings.Contains(out, "array of per-file suite ID strings") || exitCode(err) != 75 {
		t.Fatalf("non-string entry accepted: err=%v out=%s", err, out)
	}
	out, err = run("MW_REVISION=b7561b9", `MW_REQUIRED_SUITES=["python:v3/tests/test-suite.py"]`, "MW_SUITE_RESULTS="+filepath.Join(root, "missing-dir", "r.json"))
	if err == nil || !strings.Contains(out, "cannot write the suite receipt") || exitCode(err) != 75 {
		t.Fatalf("unwritable receipt accepted: err=%v out=%s", err, out)
	}
	// A malformed suites.json entry is a configuration fault (75), never an
	// uncaught KeyError or re.error (1).
	broken := strings.Replace(string(config), `"command": ["python3", "{path}"]`, `"pattern": "^v3/tests/[^/]+\\.py$"`, 1)
	if broken == string(config) {
		t.Fatalf("suites.json anchor not found; update the malformed-entry fixture")
	}
	if err := os.WriteFile(filepath.Join(dir, "suites.json"), []byte(broken), 0600); err != nil {
		t.Fatal(err)
	}
	out, err = run("MW_REVISION=b7561b9", `MW_REQUIRED_SUITES=["python:v3/tests/test-suite.py"]`, "MW_SUITE_RESULTS="+filepath.Join(t.TempDir(), "r.json"))
	if err == nil || (!strings.Contains(out, "command must be a direct argv list") && !strings.Contains(out, "invalid pattern")) || exitCode(err) != 75 {
		t.Fatalf("malformed suites.json accepted: err=%v out=%s", err, out)
	}
	// A missing framework interpreter is a runner setup fault (75), never a
	// failed test (1): no Builder retry for a host configuration gap.
	missingBin := strings.Replace(string(config), `["python3", "{path}"]`, `["mw-no-such-interpreter", "{path}"]`, 1)
	if missingBin == string(config) {
		t.Fatalf("interpreter anchor not found; update the missing-interpreter fixture")
	}
	if err := os.WriteFile(filepath.Join(dir, "suites.json"), []byte(missingBin), 0600); err != nil {
		t.Fatal(err)
	}
	out, err = run("MW_REVISION=b7561b9", `MW_REQUIRED_SUITES=["python:v3/tests/test-suite.py"]`, "MW_SUITE_RESULTS="+filepath.Join(t.TempDir(), "r.json"))
	if err == nil || !strings.Contains(out, "interpreter cannot start") || exitCode(err) != 75 {
		t.Fatalf("missing interpreter charged as a failed test: err=%v out=%s", err, out)
	}
}

// exitCode reports the exit status of a failed command, 0 when it started.
func exitCode(err error) int {
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		return exit.ExitCode()
	}
	return 0
}

// TestSuitesJSONCoversMissedFile guards the actual gap of #6053: the original
// missed filename v3/tests/mw-launcher-context.py must be covered by a
// configured pattern, every committed Python file under v3/tests stays
// claimed (an unprefixed new test can never be silently omitted), the
// node framework claims every committed .mjs file with no prefix requirement,
// and the runner script itself is not a suite.
func TestSuitesJSONCoversMissedFile(t *testing.T) {
	config, err := os.ReadFile("../../tests/suites.json")
	if err != nil {
		t.Fatal(err)
	}
	var declared struct {
		Frameworks []struct {
			ID      string   `json:"id"`
			Pattern string   `json:"pattern"`
			Exclude []string `json:"exclude"`
			Command []string `json:"command"`
		} `json:"frameworks"`
	}
	if err := json.Unmarshal(config, &declared); err != nil {
		t.Fatal(err)
	}
	if len(declared.Frameworks) < 2 {
		t.Fatalf("the example needs at least two frameworks, got %d", len(declared.Frameworks))
	}
	type framework struct {
		id      string
		pattern *regexp.Regexp
		exclude []*regexp.Regexp
	}
	var frameworks []framework
	for _, fw := range declared.Frameworks {
		re, err := regexp.Compile(fw.Pattern)
		if err != nil {
			t.Fatalf("framework %s: invalid pattern: %v", fw.ID, err)
		}
		one := framework{id: fw.ID, pattern: re}
		for _, ex := range fw.Exclude {
			parsed, err := regexp.Compile(ex)
			if err != nil {
				t.Fatalf("framework %s: invalid exclude pattern: %v", fw.ID, err)
			}
			one.exclude = append(one.exclude, parsed)
		}
		frameworks = append(frameworks, one)
	}
	claimedBy := func(name string) string {
		for _, fw := range frameworks {
			if !fw.pattern.MatchString(name) {
				continue
			}
			excluded := false
			for _, ex := range fw.exclude {
				if ex.MatchString(name) {
					excluded = true
					break
				}
			}
			if excluded {
				continue
			}
			return fw.id
		}
		return ""
	}
	for _, name := range []string{"v3/tests/mw-launcher-context.py", "v3/tests/test-launcher-context.py", "v3/tests/tmp-probe.py"} {
		if claimedBy(name) == "" {
			t.Fatalf("the originally missed file %s matches no configured pattern", name)
		}
	}
	// Every committed Python file directly under v3/tests except the runner
	// script itself, and every committed .mjs file, must be claimed by a
	// framework's static pattern: an unprefixed new test can never be
	// silently omitted. The .cjs files are browser fixtures with their own
	// wrappers, not suites here.
	entries, err := os.ReadDir("../../tests")
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() || (!strings.HasSuffix(name, ".py") && !strings.HasSuffix(name, ".mjs")) {
			continue
		}
		path := "v3/tests/" + name
		if fw := claimedBy(path); path == "v3/tests/run-suites.py" {
			if fw != "" {
				t.Fatal("the runner script itself must not be a suite")
			}
		} else if fw == "" {
			t.Fatalf("committed test %s is claimed by no framework and would stay invisible", path)
		}
	}
	// Every exclude pattern must name a file that exists in v3/tests, so the
	// list stays an honest, reviewed boundary instead of a silent filter.
	for _, fw := range frameworks {
		for _, ex := range fw.exclude {
			matched := false
			for _, entry := range entries {
				if !entry.IsDir() && ex.MatchString("v3/tests/"+entry.Name()) {
					matched = true
					break
				}
			}
			if !matched {
				t.Fatalf("framework %s: exclude %q names no committed file", fw.id, ex)
			}
		}
	}
}

// TestSuitesJSONExecutesMissedFile proves reconciliation end to end on the
// real runner inside a disposable copy of the v3/tests layout (the checkout
// itself may be read-only). A temporarily added unprefixed node test, the
// shape #6053 silently omitted, is discovered, executed and receipted; a
// deliberately failing one is an actual failed test (exit 1); and when the
// static node pattern omits the file while discovery still claims it, the
// file is executed in isolation and surfaced as MISSED with exit 75 and the
// repair owner, never silently dropped and never charged to a Builder.
func TestSuitesJSONExecutesMissedFile(t *testing.T) {
	requireSuiteInterpreters(t)
	root, dir, script, config := suitesExampleLayout(t)
	write := func(name, body string) string {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
		return "node:v3/tests/" + name
	}
	claimed := write("check-claimed.mjs", `import test from 'node:test';
import assert from 'node:assert/strict';
test('claimed by the static pattern', () => assert.equal(1 + 1, 2));
`)
	passing := write("zz-regression.mjs", `import test from 'node:test';
import assert from 'node:assert/strict';
test('temporary added passing test', () => assert.equal(2 + 2, 4));
`)
	failing := write("zz-broken.mjs", `import test from 'node:test';
import assert from 'node:assert/strict';
test('deliberate failure', () => assert.equal(2 + 2, 5));
`)
	receipt := filepath.Join(t.TempDir(), "receipt.json")
	required := func(ids ...string) []string {
		t.Helper()
		data, err := json.Marshal(ids)
		if err != nil {
			t.Fatal(err)
		}
		os.Remove(receipt)
		return []string{"MW_REVISION=zz-regression", "MW_REQUIRED_SUITES=" + string(data), "MW_SUITE_RESULTS=" + receipt}
	}
	run := func(env ...string) (string, error) { return runSuitesExample(root, script, env...) }

	// The committed configuration claims every .mjs file: both temporary
	// files run, the failure is an actual failed test and nothing is missed.
	out, err := run(required(passing, failing)...)
	if exitCode(err) != 1 || !strings.Contains(out, "FAIL "+failing) || !strings.Contains(out, "PASSED "+passing+" cases=1") || strings.Contains(out, "MISSED") {
		t.Fatalf("temporary regression suites not executed honestly: err=%v out=%s", err, out)
	}
	out, err = run(required(passing)...)
	if err != nil || !strings.Contains(out, "PASSED "+passing+" cases=1") || strings.Contains(out, "MISSED") {
		t.Fatalf("passing regression suite not receipted: err=%v out=%s", err, out)
	}

	// A static selector that silently omits the file: the node pattern only
	// names check-*.mjs while discovery still claims every .mjs file.
	narrowed := strings.Replace(string(config), `"pattern": "^v3/tests/[^/]+\\.mjs$",`,
		`"pattern": "^v3/tests/check-[^/]+\\.mjs$",`, 1)
	if narrowed == string(config) {
		t.Fatal("node pattern anchor not found in suites.json; update the narrowed fixture")
	}
	if err := os.WriteFile(filepath.Join(dir, "suites.json"), []byte(narrowed), 0600); err != nil {
		t.Fatal(err)
	}
	out, err = run(required(passing)...)
	if exitCode(err) != 75 || !strings.Contains(out, "MISSED "+passing) || !strings.Contains(out, "PASSED "+passing+" cases=1") ||
		!strings.Contains(out, "repair owner") || !strings.Contains(out, "not a Builder") {
		t.Fatalf("omitted file not executed and surfaced as missed: err=%v out=%s", err, out)
	}
	data, err := os.ReadFile(receipt)
	if err != nil {
		t.Fatalf("the missed file's execution was not receipted: %v", err)
	}
	var got struct {
		Revision string
		Suites   []suiteResult
	}
	if err := json.Unmarshal(data, &got); err != nil || got.Revision != "zz-regression" || len(got.Suites) != 1 ||
		got.Suites[0].ID != passing || got.Suites[0].Status != "passed" || got.Suites[0].Cases != 1 {
		t.Fatalf("unexpected receipt for the missed file: %s (%v)", data, err)
	}
	// A missed file that fails is still an actual failed test.
	out, err = run(required(failing)...)
	if exitCode(err) != 1 || !strings.Contains(out, "FAIL "+failing) || !strings.Contains(out, "MISSED "+failing) {
		t.Fatalf("failing missed file not reported as a failed test: err=%v out=%s", err, out)
	}
	// A file the static pattern claims is never reported as missed.
	out, err = run(required(claimed)...)
	if err != nil || !strings.Contains(out, "PASSED "+claimed+" cases=1") || strings.Contains(out, "MISSED") {
		t.Fatalf("claimed file reported as missed: err=%v out=%s", err, out)
	}
	// Local mode reconciles every discovered file against the static
	// patterns: the omitted file runs and is surfaced, the claimed one is not.
	if err := os.Remove(filepath.Join(dir, "zz-broken.mjs")); err != nil {
		t.Fatal(err)
	}
	out, err = run()
	if exitCode(err) != 75 || !strings.Contains(out, "MISSED "+passing) || !strings.Contains(out, "PASSED "+passing+" cases=1") ||
		!strings.Contains(out, "PASSED "+claimed+" cases=1") || strings.Contains(out, "MISSED "+claimed) {
		t.Fatalf("local mode did not reconcile the omitted file: err=%v out=%s", err, out)
	}
	// Without discovery metadata the narrowed pattern alone makes the omitted
	// ID a runner configuration fault, never a pass.
	static := strings.Replace(narrowed, `"discover": "^v3/tests/[^/]+\\.mjs$",`, "", 1)
	if err := os.WriteFile(filepath.Join(dir, "suites.json"), []byte(static), 0600); err != nil {
		t.Fatal(err)
	}
	out, err = run(required(passing)...)
	if exitCode(err) != 75 || !strings.Contains(out, "matches no declared framework") {
		t.Fatalf("static omission accepted: err=%v out=%s", err, out)
	}
}
