package runner

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestSuitesJSONStaleRenamedUnrelated covers the remaining probes on the real
// runner in a disposable copy of the v3/tests layout: a stale receipt from an
// earlier run never survives a run that stops before writing, a renamed test
// runs under its new path while its old ID is a runner configuration fault,
// an unrelated non-test file is never a suite, and a requested file that its
// framework neither selects nor discovers is surfaced as MISSED with its
// repair owner instead of being treated as "not a test".
func TestSuitesJSONStaleRenamedUnrelated(t *testing.T) {
	requireSuiteInterpreters(t)
	root, dir, script, config := suitesExampleLayout(t)
	write := func(name, body string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
	}
	write("zz-old.py", "print('ok 1 - renamed probe')\n")
	write("zz-broken.py", "print('not ok 1 - deliberate failure')\nraise SystemExit(1)\n")
	receipt := filepath.Join(t.TempDir(), "receipt.json")
	run := func(ids string) (string, error) {
		return runSuitesExample(root, script, "MW_REVISION=candidate", "MW_REQUIRED_SUITES="+ids, "MW_SUITE_RESULTS="+receipt)
	}

	// Stale receipt: an earlier passing receipt must not survive a failed run.
	if err := os.WriteFile(receipt, []byte(`{"revision":"earlier","suites":[{"id":"python:v3/tests/zz-broken.py","status":"passed","cases":1}]}`), 0600); err != nil {
		t.Fatal(err)
	}
	out, err := run(`["python:v3/tests/zz-broken.py"]`)
	if exitCode(err) != 1 || !strings.Contains(out, "FAIL python:v3/tests/zz-broken.py") {
		t.Fatalf("deliberate failure not reported: err=%v out=%s", err, out)
	}
	if _, err := os.Stat(receipt); !os.IsNotExist(err) {
		t.Fatalf("a stale receipt survived a failed run: %v", err)
	}
	if err := os.Remove(filepath.Join(dir, "zz-broken.py")); err != nil {
		t.Fatal(err)
	}

	// Renamed file: the old ID is a runner configuration fault, the new runs.
	if err := os.Rename(filepath.Join(dir, "zz-old.py"), filepath.Join(dir, "zz-new.py")); err != nil {
		t.Fatal(err)
	}
	out, err = run(`["python:v3/tests/zz-old.py"]`)
	if exitCode(err) != 75 || !strings.Contains(out, "not a committed regular file") {
		t.Fatalf("old path of a renamed test accepted: err=%v out=%s", err, out)
	}
	out, err = run(`["python:v3/tests/zz-new.py"]`)
	if err != nil || !strings.Contains(out, "PASSED python:v3/tests/zz-new.py cases=1") {
		t.Fatalf("renamed test not executed: err=%v out=%s", err, out)
	}
	if data, err := os.ReadFile(receipt); err != nil || !strings.Contains(string(data), `"revision": "candidate"`) {
		t.Fatalf("renamed test not receipted for the candidate: %s %v", data, err)
	}

	// Unrelated non-test edit: never a suite, locally or when requested.
	write("NOTES.md", "# notes\n")
	out, err = runSuitesExample(root, script)
	if err != nil || strings.Contains(out, "NOTES.md") || !strings.Contains(out, "PASSED python:v3/tests/zz-new.py cases=1") {
		t.Fatalf("unrelated edit changed local mode: err=%v out=%s", err, out)
	}
	out, err = run(`["python:v3/tests/NOTES.md"]`)
	if exitCode(err) != 75 || !strings.Contains(out, "matches no declared framework") {
		t.Fatalf("non-test file accepted as a suite: err=%v out=%s", err, out)
	}

	// A requested file both the static and discovery patterns omit is
	// surfaced as MISSED with its repair owner, never dropped or passed.
	narrowed := strings.ReplaceAll(string(config), `"^v3/tests/[^/]+\\.py$"`, `"^v3/tests/test-[^/]+\\.py$"`)
	if narrowed == string(config) {
		t.Fatal("python pattern anchor not found in suites.json; update the fixture")
	}
	if err := os.WriteFile(filepath.Join(dir, "suites.json"), []byte(narrowed), 0600); err != nil {
		t.Fatal(err)
	}
	out, err = run(`["python:v3/tests/zz-new.py"]`)
	if exitCode(err) != 75 || !strings.Contains(out, "MISSED python:v3/tests/zz-new.py") || !strings.Contains(out, "repair owner") || !strings.Contains(out, "not a Builder") {
		t.Fatalf("omitted file not surfaced as missed: err=%v out=%s", err, out)
	}
}
