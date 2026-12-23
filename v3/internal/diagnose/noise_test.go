package diagnose

import "testing"

// #5989, #6042, #6056 and #6116 compacted: passing and skipped Go tests and a
// passing node file log JSON decode messages before the real failing test.
const (
	passingNoise = "=== RUN   TestTestLaneExtensionValidation\n" +
		"    testlanes_test.go:108: fraction json: cannot unmarshal number 2.5 into Go struct field .TestLanes of type int\n" +
		"--- PASS: TestTestLaneExtensionValidation (0.00s)\n" +
		"=== RUN   TestLaneSkipped\n    skipped_test.go:9: invalid character 'x' looking for beginning of value\n--- SKIP: TestLaneSkipped (0.00s)\n" +
		"PASS\nok  \tmainworks.local/v3/cmd/mw\t0.41s\n" +
		"# Subtest: tests/quiet.test.ts\n    # Subtest: decodes\n    ok 1 - decodes\n      ---\n      duration_ms: 2\n      ...\n" +
		"unexpected end of JSON input\nok 1 - tests/quiet.test.ts\n  ---\n  duration_ms: 3\n  ...\n"
	// #5989: the failing file prints the name lookup that failed.
	networkFailure = "# Subtest: tests/e2e-hard-math-smoke-pinned.test.ts\nnot ok 2 - tests/e2e-hard-math-smoke-pinned.test.ts\n" +
		"  ---\n  duration_ms: 812\n  error: 'getaddrinfo EAI_AGAIN files.pythonhosted.org'\n  code: 'EAI_AGAIN'\n  ...\n"
	// #6042: the same failing file, but its log was cut before any cause.
	truncatedFailure = "# Subtest: tests/e2e-hard-math-smoke-pinned.test.ts\nnot ok 2 - tests/e2e-hard-math-smoke-pinned.test.ts\n  ---\n  duration_ms: 812\n"
	// #6056 and #6116: the failing file reports the sandbox namespace fault.
	namespaceFailure = "# Subtest: tests/browser-check-skips-overloaded-host.test.ts\nnot ok 3 - tests/browser-check-skips-overloaded-host.test.ts\n" +
		"  ---\n  error: 'bwrap: Creating new namespace failed: nesting depth or /proc/sys/user/max_user_namespaces exceeded (ENOSPC)'\n  ...\n"
	infraSentence   = "Testing stopped because the check environment failed on its host; " + rework
	unknownSentence = "Testing failed for a reason Mainworks does not recognize, and the details are in the private log; " + rework
	assertSentence  = "Testing failed because a test result did not match the expected value; " + rework
)

// Only the failing test's evidence decides the cause. The private summary
// the Builder and the Lead read and the public sentence name the real fault,
// never a passing test's log, and quote no host or path from the failure.
// A truncated repeat (#6042) names its failing file but proves no cause:
// the file name never implies the network fault an earlier run showed.
func TestSummaryIgnoresPassingNoise(t *testing.T) {
	summaries(t, []summaryCase{
		{"network fault after passing noise", runnerHeader + passingNoise + networkFailure, infraSentence,
			[]string{"Diagnosis: infrastructure failure\n", "Category: infrastructure\n",
				"Infrastructure: the host could not resolve or reach a network service", "Failing test: tests/e2e-hard-math-smoke-pinned.test.ts\n"},
			[]string{"response format", "namespace", "testlanes_test.go", "TestTestLane", "pythonhosted", "EAI_AGAIN", "Location:", "Failing tests:"}},
		{"truncated repeat proves no cause", runnerHeader + passingNoise + truncatedFailure, unknownSentence,
			[]string{"Diagnosis: not recognized", "Failing test: tests/e2e-hard-math-smoke-pinned.test.ts\n"},
			[]string{"Infrastructure:", "network", "Category: infrastructure", "response format", "testlanes_test.go"}},
		{"namespace fault after passing noise", runnerHeader + passingNoise + namespaceFailure, infraSentence,
			[]string{"Diagnosis: infrastructure failure\n", "Infrastructure: the sandbox could not create a user namespace",
				"Failing test: tests/browser-check-skips-overloaded-host.test.ts\n"},
			[]string{"response format", "network", "testlanes_test.go", "/proc", "ENOSPC", "Location:"}},
		{"genuine JSON failure beside passing noise", runnerHeader + passingNoise + "--- FAIL: TestDecodeLanes (0.00s)\n    decode_test.go:31: json: cannot unmarshal number 2.5 into Go struct field .Lanes of type int\nFAIL\n",
			"Testing failed because a response was not in the expected format; " + rework,
			[]string{"Diagnosis: response format\n", "Category: product failure\n", "Failing test: TestDecodeLanes\n", "Location: decode_test.go:31\n"},
			[]string{"testlanes_test.go", "skipped_test.go", "Infrastructure:"}},
		{"assertion beside passing noise", runnerHeader + passingNoise + "--- FAIL: TestInvoiceOwner (0.00s)\n    invoice_test.go:42: got 200, want 404\nFAIL\n", assertSentence,
			[]string{"Diagnosis: assertion mismatch\n", "Failing test: TestInvoiceOwner\n", "Location: invoice_test.go:42\n", "Expected: 404\n", "Actual: 200\n"},
			[]string{"response format", "testlanes_test.go"}},
		{"passing noise alone proves nothing", runnerHeader + passingNoise + "exit status 1\n", unknownSentence,
			[]string{"Diagnosis: not recognized"},
			[]string{"response format", "Location:", "Failing test:"}},
	})
}

// Output is attributed to the test that printed it. A passing subtest's
// decorated lines stay with it, never with its failing parent, and after a
// passing TAP subtest only its own YAML block is dropped: a failing sibling
// at the same indent keeps its body, YAML and fault.
func TestFailingEvidenceAttribution(t *testing.T) {
	summaries(t, []summaryCase{
		{"decorated lines of a passing subtest", runnerHeader + "=== RUN   TestP\n=== RUN   TestP/sub\n✖ decorated noise (1ms)\nnot ok 1 - fake tap noise\n" +
			"=== RUN   TestP/real\n--- FAIL: TestP (0.00s)\n    --- PASS: TestP/sub (0.00s)\n    --- FAIL: TestP/real (0.00s)\n        real_test.go:9: got 1, want 2\nFAIL\n", assertSentence,
			[]string{"Diagnosis: assertion mismatch\n", "Failing test: TestP/real\n", "Location: real_test.go:9\n", "Expected: 2\n", "Actual: 1\n"},
			[]string{"decorated", "fake", "Failing tests:"}},
		{"passing subtest before a failing sibling with YAML", runnerHeader + "# Subtest: tests/browser-check-skips-overloaded-host.test.ts\n" +
			"    # Subtest: runs on an idle host\n    ok 1 - runs on an idle host\n      ---\n      duration_ms: 4\n      ...\n" +
			"    # Subtest: skips an overloaded host\n    not ok 2 - skips an overloaded host\n      ---\n      duration_ms: 9\n" +
			"      error: 'bwrap: Creating new namespace failed: nesting depth exceeded (ENOSPC)'\n      ...\n    1..2\n" +
			"not ok 7 - tests/browser-check-skips-overloaded-host.test.ts\n", infraSentence,
			[]string{"Diagnosis: infrastructure failure\n", "Infrastructure: the sandbox could not create a user namespace",
				"Failing test: tests/browser-check-skips-overloaded-host.test.ts\n"},
			[]string{"runs on an idle host", "ENOSPC", "Diagnosis: not recognized"}},
		{"failing sibling body right after a passing subtest", runnerHeader + "# Subtest: tests/e2e-hard-math-smoke-pinned.test.ts\n" +
			"    ok 1 - pins the oracle\n        Error: getaddrinfo EAI_AGAIN files.pythonhosted.org\n    not ok 2 - installs the oracle\n" +
			"      ---\n      code: 'EAI_AGAIN'\n      ...\nnot ok 4 - tests/e2e-hard-math-smoke-pinned.test.ts\n", infraSentence,
			[]string{"Diagnosis: infrastructure failure\n", "Infrastructure: the host could not resolve or reach a network service"},
			[]string{"pythonhosted", "EAI_AGAIN"}},
		{"log indented below a passing Go result", runnerHeader + "--- PASS: TestQuiet (0.00s)\n    quiet_test.go:3: json: cannot unmarshal number 2.5 into Go struct field .Lanes of type int\n" +
			"--- FAIL: TestLoud (0.00s)\n    loud_test.go:8: got 1, want 2\nFAIL\n", assertSentence,
			[]string{"Diagnosis: assertion mismatch\n", "Failing test: TestLoud\n", "Location: loud_test.go:8\n"},
			[]string{"response format", "quiet_test.go"}},
	})
}

type summaryCase struct {
	name, reason, sentence string
	want, absent           []string
}

// summaries checks each private summary and its exact public sentence.
func summaries(t *testing.T, cases []summaryCase) {
	t.Helper()
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			has(t, Summary(c.reason, 2048), c.want, c.absent)
			got := Sentence("Test Runner", "failed", "rework", c.reason)
			if got != c.sentence {
				t.Fatalf("got %q, want %q", got, c.sentence)
			}
			public(t, got)
		})
	}
}
