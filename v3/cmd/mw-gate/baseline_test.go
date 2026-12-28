package main

import (
	"bytes"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

// selectionFix returns a fixture whose selection check runs the two named
// test scripts; each script's body is the given shell text. SELECTION
// chooses which files the base and candidate selections resolve. Every
// selected file runs even when one fails, so several cases of one check
// can fail and be told apart.
func selectionFix(t *testing.T, aScript, bScript string) (base string) {
	t.Helper()
	fixture(t, gates)
	write(t, "tests/a.test.ts", aScript)
	write(t, "tests/b.test.ts", bScript)
	write(t, "run", `status=0
for file; do sh "$file" || status=$?; done
exit $status
`)
	return commit(t)
}

// mustFail runs the gate and returns the private comparison, expecting the check to
// fail with its explicit exit 1.
func mustFail(t *testing.T, base string, log *bytes.Buffer) string {
	t.Helper()
	head, err := git("rev-parse", "HEAD")
	if err != nil {
		t.Fatal(err)
	}
	if runErr := run(base, strings.TrimSpace(head), "", log); runErr == nil {
		t.Fatal("expected a check failure")
	} else if _, ok := runErr.(*failed); !ok {
		t.Fatalf("expected an explicit check failure, got %v", runErr)
	}
	_, details, _ := strings.Cut(log.String(), "BASELINE ")
	return details
}

const sharedFailure = `echo "not ok tests/a.test.ts reason-shared"
exit 1
`

func TestBaselineVerdicts(t *testing.T) {
	t.Setenv("MW_CANDIDATE_BASELINE", "1")

	t.Run("mixed: pre-existing and explicitly new in one base run", func(t *testing.T) {
		// The base fails a the same way and records b passing; the candidate fails both.
		base := selectionFix(t, sharedFailure, "echo \"ok tests/b.test.ts\"\nexit 0\n")
		write(t, "tests/a.test.ts", sharedFailure)
		write(t, "tests/b.test.ts", "echo \"not ok tests/b.test.ts reason-candidate\"\nexit 1\n")
		_ = commit(t)
		t.Setenv("SELECTION", "affected: chosen\ntests/a.test.ts\ntests/b.test.ts")
		var log bytes.Buffer
		details := mustFail(t, base, &log)
		if !strings.Contains(details, "case=tests/a.test.ts verdict=pre-existing") {
			t.Fatalf("pre-existing case missing: details=%q log=%q", details, log.String())
		}
		if !strings.Contains(details, "case=tests/b.test.ts verdict=new") {
			t.Fatalf("new case missing: details=%q log=%q", details, log.String())
		}
		if !strings.Contains(details, "summary pre-existing=1 new=1 unknown=0") {
			t.Fatalf("summary missing: details=%q", details)
		}
		if !strings.Contains(log.String(), "case=tests/a.test.ts verdict=pre-existing") {
			t.Fatalf("log missing per-case finding: %q", log.String())
		}
	})
	t.Run("an explicit pass at the base is new evidence", func(t *testing.T) {
		base := selectionFix(t, "echo ok tests/a.test.ts\n", "exit 0\n")
		write(t, "tests/a.test.ts", sharedFailure)
		_ = commit(t)
		var log bytes.Buffer
		details := mustFail(t, base, &log)
		if !strings.Contains(details, "case=tests/a.test.ts verdict=new") {
			t.Fatalf("new case missing: details=%q log=%q", details, log.String())
		}
	})
	t.Run("an unparsed base failure stays unknown, never new", func(t *testing.T) {
		// Regression: the base check exits 1, but its output holds no
		// recognizable failure header and no pass header for the
		// candidate-failed case — an aborted or unparsed base run. There is
		// no explicit pass evidence, so the case must stay unknown.
		base := selectionFix(t, "echo \"tests/a.test.ts blew up somewhere\"\nexit 1\n", "exit 0\n")
		write(t, "tests/a.test.ts", sharedFailure)
		_ = commit(t)
		var log bytes.Buffer
		details := mustFail(t, base, &log)
		if !strings.Contains(details, "case=tests/a.test.ts verdict=unknown") ||
			!strings.Contains(details, "the exit code and case results disagree") {
			t.Fatalf("an unparsed base failure must stay unknown: details=%q log=%q", details, log.String())
		}
		if strings.Contains(details, "verdict=new") || strings.Contains(details, "verdict=pre-existing") {
			t.Fatalf("unparsed base evidence must not be classified: details=%q", details)
		}
	})
	t.Run("a base run that aborts stays unknown", func(t *testing.T) {
		// The base check dies with its own infrastructure exit code, which is
		// no verdict about any case.
		base := selectionFix(t, "echo \"not ok tests/a.test.ts reason-shared\"\necho base crashed >&2\nexit 2\n", "exit 0\n")
		write(t, "tests/a.test.ts", sharedFailure)
		_ = commit(t)
		var log bytes.Buffer
		details := mustFail(t, base, &log)
		if !strings.Contains(details, "case=tests/a.test.ts verdict=unknown") ||
			!strings.Contains(details, "exited 2") {
			t.Fatalf("an aborted base run must stay unknown: details=%q log=%q", details, log.String())
		}
	})
	t.Run("different base evidence stays unknown", func(t *testing.T) {
		// The base checkout cannot see the candidate's working edits: the
		// base commit's a fails with reason-base; the candidate's with
		// reason-candidate.
		base := selectionFix(t, "echo \"not ok tests/a.test.ts reason-base\"\nexit 1\n", "exit 0\n")
		write(t, "tests/a.test.ts", "echo \"not ok tests/a.test.ts reason-candidate\"\nexit 1\n")
		_ = commit(t)
		var log bytes.Buffer
		details := mustFail(t, base, &log)
		if !strings.Contains(details, "verdict=unknown") || !strings.Contains(details, "case=tests/a.test.ts") {
			t.Fatalf("want unknown for different evidence: details=%q log=%q", details, log.String())
		}
		if strings.Contains(details, "verdict=pre-existing") {
			t.Fatalf("different evidence must not match: details=%q", details)
		}
	})
	t.Run("a base timeout matches nothing whatever its case-sensitivity", func(t *testing.T) {
		for _, spelling := range []string{"request timed out after 30s", "command Timed Out", "TIMEOUT"} {
			t.Run(spelling, func(t *testing.T) {
				base := selectionFix(t, "echo \"not ok tests/a.test.ts reason-shared\"\necho "+fmt.Sprintf("%q", spelling)+"\nexit 1\n", "exit 0\n")
				write(t, "tests/a.test.ts", sharedFailure)
				_ = commit(t)
				var log bytes.Buffer
				details := mustFail(t, base, &log)
				if !strings.Contains(details, "verdict=unknown") || !strings.Contains(details, "names a timeout") {
					t.Fatalf("a base timeout must stay unknown: details=%q log=%q", details, log.String())
				}
			})
		}
	})
	t.Run("a candidate timeout never clones or runs the base", func(t *testing.T) {
		// Regression: ambiguous candidate evidence must skip the whole base
		// clone and rerun, whose output could never be used.
		base := selectionFix(t, sharedFailure, "exit 0\n")
		write(t, "tests/a.test.ts", "echo \"not ok tests/a.test.ts reason-shared\"\necho \"command timed out\"\nexit 1\n")
		_ = commit(t)
		var log bytes.Buffer
		details := mustFail(t, base, &log)
		if !strings.Contains(details, "verdict=unknown") || !strings.Contains(details, "timeout") {
			t.Fatal(details)
		}
	})
	t.Run("a plain command check is not compared", func(t *testing.T) {
		fixture(t, `[{"check":"plain","command":"sh fail"}]`)
		write(t, "fail", "echo \"not ok x\"\nexit 1\n")
		head := commit(t)
		var log bytes.Buffer
		details := mustFail(t, head, &log)
		if !strings.Contains(details, "no baseline run") {
			t.Fatalf("a check without selection must not run a baseline: details=%q log=%q", details, log.String())
		}
	})
}

// The documented 15-minute ceiling must actually kill a baseline command
// that blocks past it, and the comparison must answer unknown for it.
func TestBaselineTimeoutKillsABlockedRun(t *testing.T) {
	t.Setenv("MW_CANDIDATE_BASELINE", "1")

	saved := baselineTimeout
	baselineTimeout = 1500 * time.Millisecond
	t.Cleanup(func() { baselineTimeout = saved })
	// The base commits a check case that ignores any deadline; only the
	// context passed into its construction can stop it.
	base := selectionFix(t, "sleep 30\n", "exit 0\n")
	write(t, "tests/a.test.ts", sharedFailure)
	_ = commit(t)
	var log bytes.Buffer
	started := time.Now()
	details := mustFail(t, base, &log)
	if elapsed := time.Since(started); elapsed > 8*time.Second {
		t.Fatalf("the baseline run was not killed at its ceiling: %s", elapsed)
	}
	if !strings.Contains(details, "verdict=unknown") || !strings.Contains(details, "did not finish within its time limit") {
		t.Fatalf("a baseline timeout must stay unknown: details=%q log=%q", details, log.String())
	}
}

// A baseline checkout must not need a writable candidate checkout: the
// isolated Test Runner mounts it read-only, which a worktree registered in
// its .git cannot survive. A local clone into a temporary directory does,
// and links the candidate's installed dependencies in.
func TestBaselineReadOnlyCheckoutKeepsInstalledDependencies(t *testing.T) {
	t.Setenv("MW_CANDIDATE_BASELINE", "1")

	base := selectionFix(t, "cat node_modules/dep || exit 5\n"+sharedFailure, "exit 0\n")
	write(t, ".gitignore", "node_modules/\n")
	if err := os.MkdirAll("node_modules", 0700); err != nil {
		t.Fatal(err)
	}
	write(t, filepath.Join("node_modules", "dep"), "pinned\n")
	// The candidate fails with the same evidence as the base, so a
	// pre-existing verdict proves the base run really executed the same
	// script through the linked node_modules.
	write(t, "tests/a.test.ts", "cat node_modules/dep || exit 5\n"+sharedFailure)
	_ = commit(t)
	// Read-only checkout: no worktree can be registered in this .git.
	if err := os.Chmod(".git", 0555); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(".git", 0755) })
	var log bytes.Buffer
	details := mustFail(t, base, &log)
	if !strings.Contains(details, "case=tests/a.test.ts verdict=pre-existing") {
		t.Fatalf("the read-only checkout must still compare: details=%q log=%q", details, log.String())
	}
}

func TestBaselineNoFalseClassification(t *testing.T) {
	t.Setenv("MW_CANDIDATE_BASELINE", "1")
	for _, test := range []struct{ name, base, candidate string }{
		{"different continuation", "echo not ok tests/a.test.ts reason-shared; echo unexpected; exit 1", sharedFailure},
		{"only duration", "echo 'not ok tests/a.test.ts (2ms)'; exit 1", "echo 'not ok tests/a.test.ts (2ms)'; exit 1"},
		{"silent success", "exit 0", sharedFailure},
		{"filename only", "echo not ok tests/a.test.ts; exit 1", "echo not ok tests/a.test.ts; exit 1"},
		{"contradictory success", "echo not ok tests/a.test.ts reason-shared", sharedFailure},
		{"duplicate result", "echo ok tests/a.test.ts; echo ok tests/a.test.ts", sharedFailure},
		{"skipped", "echo 'ok tests/a.test.ts # SKIP'", sharedFailure},
		{"different hash", "echo not ok tests/a.test.ts mismatch 0123456789abcdef; exit 1", "echo not ok tests/a.test.ts mismatch 0123456789abcdee; exit 1"},
		{"private log", "echo not ok tests/a.test.ts private-baseline-message; exit 1", sharedFailure},
	} {
		t.Run(test.name, func(t *testing.T) {
			base := selectionFix(t, test.base, "exit 0")
			write(t, "tests/a.test.ts", test.candidate)
			commit(t)
			var log bytes.Buffer
			got := mustFail(t, base, &log)
			if !strings.Contains(got, "verdict=unknown") || strings.Contains(log.String(), "private-baseline-message") {
				t.Fatal(log.String())
			}
		})
	}
}
func TestBaselineBoundedNodeEvidence(t *testing.T) {
	if _, err := exec.LookPath("node"); err != nil {
		t.Skip("node unavailable")
	}
	t.Setenv("MW_CANDIDATE_BASELINE", "1")
	fixture(t, gates)
	_, file, _, _ := runtime.Caller(0)
	helpers := filepath.Join(filepath.Dir(file), "..", "..", "..", "tests", "helpers")
	for _, name := range []string{"bounded-tests.mjs", "closed-stdin.cjs", "file-host-accounts.cjs"} {
		data, err := os.ReadFile(filepath.Join(helpers, name))
		if err != nil {
			t.Fatal(err)
		}
		write(t, name, string(data))
	}
	write(t, "run", `export COMPILED_LAUNCH_TESTS=$(node -e 'console.log(JSON.stringify(Object.fromEntries(process.argv.slice(1).map(f=>[require("node:path").resolve(f),f]))))' "$@")
exec node bounded-tests.mjs --file-timeout=60000 "$@"`)
	const fail = "require('node:test')('case 1',()=>require('node:assert').strictEqual(2,3))"
	write(t, "tests/a.test.ts", fail)
	write(t, "tests/b.test.ts", "require('node:test')('case 1',()=>{})")
	base := commit(t)
	write(t, "tests/b.test.ts", fail)
	commit(t)
	t.Setenv("SELECTION", "affected: chosen\ntests/a.test.ts\ntests/b.test.ts")
	var log bytes.Buffer
	got := mustFail(t, base, &log)
	if !strings.Contains(got, "summary pre-existing=1 new=1 unknown=0") {
		t.Fatal(log.String())
	}
}

func TestBaselineDedupPinnedRunner(t *testing.T) {
	t.Setenv("MW_CANDIDATE_BASELINE", "1")
	t.Setenv("MW_BASELINE_RUNNER", "image-a")
	count := filepath.Join(t.TempDir(), "count")
	t.Setenv("BASECOUNT", count)
	base := selectionFix(t, "echo a >> \"$BASECOUNT\"\n"+sharedFailure, "echo b >> \"$BASECOUNT\"\nexit 0")
	write(t, "tests/a.test.ts", sharedFailure)
	write(t, "tests/b.test.ts", "echo ok tests/b.test.ts")
	commit(t)
	t.Setenv("SELECTION", "affected: chosen\ntests/a.test.ts\ntests/b.test.ts")
	for _, id := range []string{"image-a", "image-a", "image-b"} {
		t.Setenv("MW_BASELINE_RUNNER", id)
		var log bytes.Buffer
		got := mustFail(t, base, &log)
		if !strings.Contains(got, "verdict=pre-existing") {
			t.Fatal(log.String())
		}
	}
	data, err := os.ReadFile(count)
	if err != nil || string(data) != "a\na\n" {
		t.Fatalf("run only a once per runner: %q %v", data, err)
	}
}
