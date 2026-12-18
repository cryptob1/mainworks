package diagnose

import (
	"fmt"
	"strings"
	"testing"
	"unicode/utf8"
)

const (
	runnerHeader    = "Test Runner · build1 · 1.2s · base aaa · submission bbb · candidate ccc\n"
	validatorHeader = "Validator · build1 · 3s · base aaa · submission bbb · candidate ccc\n"
	reviewerHeader  = "Code Reviewer · build1 · 9s · base aaa · submission bbb · candidate ccc\n"
	rework          = "a Builder will rework the change."
)

// Every string here is private and must never reach a public sentence.
var secrets = []string{"secret_path", "apiTokenXYZ", "bob@example.com", "Alice", "/srv", "key.pem", "/home/alice", "200", "404", "Paid", "Draft", "invoice", "build1", "TestInvoice", "chromium"}

func public(t *testing.T, sentence string) {
	t.Helper()
	for _, secret := range secrets {
		if strings.Contains(sentence, secret) {
			t.Fatalf("published %q in %q", secret, sentence)
		}
	}
	for _, r := range sentence {
		if !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || strings.ContainsRune(" ;,.", r)) {
			t.Fatalf("unexpected character %q in %q", r, sentence)
		}
	}
}

func TestSentence(t *testing.T) {
	for _, c := range []struct{ name, actor, action, stage, detail, want string }{
		{"compiler", "Test Runner", "failed", "rework", runnerHeader + "# invoice\n./invoice/secret_path.go:12:3: undefined: apiTokenXYZ\nFAIL\tinvoice [build failed]\n",
			"Testing failed because the change did not compile; " + rework},
		{"assertion", "Test Runner", "failed", "rework", runnerHeader + "--- FAIL: TestInvoiceOwner (0.00s)\n    invoice_test.go:42: got 200, want 404 for bob@example.com\nFAIL\n",
			"Testing failed because a test result did not match the expected value; " + rework},
		{"assertion count", "Test Runner", "failed", "rework", runnerHeader + "--- FAIL: TestA (0.00s)\n    a_test.go:1: got 1, want 2\n--- FAIL: TestB (0.00s)\n    --- FAIL: TestB/sub (0.00s)\n        b_test.go:2: got 3, want 4\n",
			"Testing failed because 2 tests did not match their expected values; " + rework},
		{"browser", "Validator", "failed", "rework", validatorHeader + "  ✘  1 [chromium] › tests/invoice.spec.ts:12:5 › Alice sees Paid (5.0s)\nError: Timed out 5000ms waiting for expect(locator).toHaveText(expected)\nExpected string: 'Paid'\nReceived string: 'Draft'\n",
			"Validation failed because a browser check did not find the expected page state; " + rework},
		{"timeout", "Test Runner", "retry", "queued", runnerHeader + "=== RUN TestInvoiceSlow\ncontext deadline exceeded",
			"Testing stopped because a check ran past its time limit; Mainworks will run it again."},
		{"response format", "Validator", "failed", "rework", validatorHeader + "json: cannot unmarshal string into Go value of type main.Invoice at /srv/app\n",
			"Validation failed because a response was not in the expected format; " + rework},
		{"review", "Code Reviewer", "failed", "rework", reviewerHeader + "The change leaks /srv/private/key.pem to Alice\n",
			"Code review returned the change with findings; " + rework},
		{"unrecognized", "Builder", "failed", "rework", "Builder · build1 · 1s · base aaa · submission  · candidate \nBuilder made no commit in /home/alice\n",
			"Building failed for a reason Mainworks does not recognize, and the details are in the private log; " + rework},
		{"live", "Validator", "failed", "released", validatorHeader + "exit status 3\n",
			"The live check failed for a reason Mainworks does not recognize, and the details are in the private log; an operator should decide the next step with mw state."},
		{"interrupted", "Code Reviewer", "retry", "review", reviewerHeader + "Account blue\nexit status 75\n",
			"Code review stopped before reaching a verdict, and the details are in the private log; Mainworks will run it again."},
		{"shared candidate", "Test Runner", "failed", "queued", runnerHeader + "Bob 200\n",
			"Testing failed for a reason Mainworks does not recognize, and the details are in the private log; the change is queued for an individual run."},
		{"passed", "Validator", "passed", "approved", validatorHeader + "AssertionError", ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			got := Sentence(c.actor, c.action, c.stage, c.detail)
			if got != c.want {
				t.Fatalf("got %q, want %q", got, c.want)
			}
			public(t, got)
		})
	}
}

func TestSummaryLongOutput(t *testing.T) {
	noise := strings.Repeat("ok  \tmainworks/invoice/other\t0.01s ü\n", 5000)
	failure := "--- FAIL: TestInvoiceOwner (0.00s)\n    invoice_test.go:42: got 200, want 404\nFAIL\nexit status 1"
	reason := runnerHeader + noise + failure
	got := Summary(reason, 4096)
	if len(got) > 4096 || !utf8.ValidString(got) || !strings.HasPrefix(got, "Failure summary\n") {
		t.Fatalf("invalid summary %q", got)
	}
	for _, want := range []string{"Check: Test Runner (Testing)\n", "Failing test: TestInvoiceOwner\n", "Location: invoice_test.go:42\n", "Expected: 404\n", "Actual: 200\n", "Diagnosis: assertion mismatch\n"} {
		if !strings.Contains(got, want) {
			t.Fatalf("missing %q in\n%s", want, got)
		}
	}
	public(t, Sentence("Test Runner", "failed", "rework", reason))
}

func TestSummaryUnrecognizedAndBounded(t *testing.T) {
	reason := validatorHeader + "exit status 3"
	got := Summary(reason, 4096)
	if !strings.Contains(got, "Check: Validator (Validation)\n") || !strings.Contains(got, "Diagnosis: not recognized") {
		t.Fatal(got)
	}
	if got := Summary(reason, 20); len(got) > 20 || !utf8.ValidString(got) {
		t.Fatal(got)
	}
	if got := Summary(reason, -1); got != "" {
		t.Fatal(got)
	}
}

func TestParsePlaywright(t *testing.T) {
	f := Parse("", validatorHeader+"Required check invoice-access\n  ✘  1 [chromium] › tests/invoice.spec.ts:12:5 › Alice sees Paid (5.0s)\nError: Timed out 5000ms waiting for expect(locator).toHaveText(expected)\nExpected string: 'Paid'\nReceived string: 'Draft'\n")
	if f.Kind != Browser || f.Role != "Validator" || f.Check != "invoice-access" || f.Test != "[chromium] › tests/invoice.spec.ts:12:5 › Alice sees Paid" || f.Location != "tests/invoice.spec.ts:12:5" || f.Expected != "'Paid'" || f.Actual != "'Draft'" {
		t.Fatalf("%+v", f)
	}
}

func TestPassedTests(t *testing.T) {
	tap := "TAP version 13\n# Subtest: invoice\nok 1 - invoice\n  ---\n  duration_ms: 1.2\n  ...\n1..1\n# tests 3\n# suites 0\n# pass 3\n# fail 0\n# cancelled 0\n# skipped 0\n# todo 0\n# duration_ms 12.5\n"
	for _, c := range []struct {
		name, output string
		want         int
	}{
		{"tap", runnerHeader + tap, 3},
		{"spec", "✔ invoice (1ms)\nℹ tests 4\nℹ suites 1\nℹ pass 4\nℹ fail 0\nℹ cancelled 0\n", 4},
		{"database lines", "# tests 5\n# pass 5\n# fail 0", 5},
		{"windows line ends", "# tests 2\r\n# pass 2\r\n# fail 0\r\n", 2},
		{"skipped tests", "# tests 5\n# pass 4\n# fail 0\n# skipped 1\n", 4},
		{"two summaries", tap + tap, 0},
		{"failures", "# tests 3\n# pass 2\n# fail 1\n", 0},
		{"more passes than tests", "# tests 2\n# pass 3\n# fail 0\n", 0},
		{"no passes", "# tests 0\n# pass 0\n# fail 0\n", 0},
		{"missing fail", "# tests 3\n# pass 3\n", 0},
		{"indented", "  # tests 3\n  # pass 3\n  # fail 0\n", 0},
		{"too large", "# tests 1234567\n# pass 1234567\n# fail 0\n", 0},
		{"go test", "ok  \tmainworks/invoice\t0.01s\nPASS\n", 0},
		{"empty", "", 0},
	} {
		t.Run(c.name, func(t *testing.T) {
			if got := PassedTests(c.output); got != c.want {
				t.Fatalf("got %d, want %d", got, c.want)
			}
		})
	}
}

// A Playwright run and a focused rerun, then numbered full suite shards, as in a real Test Runner log.
func shardedLog(counts []int, mark func(int) string) string {
	var b strings.Builder
	b.WriteString("Running 2 tests using 1 worker\n  2 passed (4.6s)\nℹ tests 6\nℹ suites 1\nℹ pass 6\nℹ fail 0\n")
	for i, n := range counts {
		fmt.Fprintf(&b, "%s\n✔ case (1ms)\nℹ tests %d\nℹ suites 0\nℹ pass %d\nℹ fail 0\nℹ cancelled 0\nℹ duration_ms 812\n", mark(i), n, n)
	}
	return b.String()
}

func TestPassedTestsShards(t *testing.T) {
	counts := []int{123, 77, 98, 68, 63, 43, 62, 80}
	shard := func(i int) string { return fmt.Sprintf("Full suite shard %d/8 (exit 0)", i+1) }
	full := shardedLog(counts, shard)
	var kept []string
	for _, line := range strings.Split(full, "\n") {
		if shardMark.MatchString(line) || nodeTotal.MatchString(line) {
			kept = append(kept, line)
		}
	}
	// The lines the database keeps for a passing Test Runner run: the shard
	// markers plus the Node tests/pass/fail totals, nothing else.
	reduced := shardedLog(counts, shard)
	var keptShards []string
	for _, line := range strings.Split(reduced, "\n") {
		if shardMark.MatchString(line) || nodeTotal.MatchString(line) {
			keptShards = append(keptShards, line)
		}
	}
	for _, c := range []struct {
		name, output string
		want         int
	}{
		{"complete", full, 614},
		{"database lines", strings.Join(kept, "\n"), 614},
		{"reduced lines", strings.Join(keptShards, "\n"), 614},
		{"windows line ends", strings.ReplaceAll(full, "\n", "\r\n"), 614},
		{"focused rerun before the shards", full, 614},
		{"identical repeated totals after the last shard", full + "ℹ tests 80\nℹ pass 80\nℹ fail 0\n", 614},
		{"rerun between marker and summary", strings.Replace(full, "shard 1/8 (exit 0)\n", "shard 1/8 (exit 0)\nℹ tests 6\nℹ pass 6\nℹ fail 0\n", 1), 0},
		{"rerun after the last shard", full + "ℹ tests 6\nℹ pass 6\nℹ fail 0\n", 0},
		{"missing shard", shardedLog(counts[:7], shard), 0},
		{"repeated shard", shardedLog(counts, func(i int) string { return fmt.Sprintf("Full suite shard %d/8 (exit 0)", max(i, 1)) }), 0},
		{"mixed shard totals", strings.Replace(full, "shard 3/8", "shard 3/9", 1), 0},
		{"shard exited non-zero", strings.Replace(full, "shard 3/8 (exit 0)", "shard 3/8 (exit 1)", 1), 0},
		{"failing test", strings.Replace(full, "ℹ pass 63\nℹ fail 0", "ℹ pass 61\nℹ fail 2", 1), 0},
		{"missing summary", strings.Replace(full, "ℹ tests 43\n", "", 1), 0},
	} {
		t.Run(c.name, func(t *testing.T) {
			if got := PassedTests(c.output); got != c.want {
				t.Fatalf("got %d, want %d", got, c.want)
			}
		})
	}
}
