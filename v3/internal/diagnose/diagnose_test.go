package diagnose

import (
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
