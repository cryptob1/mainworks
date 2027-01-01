package diagnose

import (
	"strings"
	"testing"
)

// Built at run time, so no literal here looks like a credential.
var fixtureValue = "mwsyn" + strings.Repeat("Zq4", 8)

const found = "v3/tests/review-bridge.py:1844:generic-api-key"

// gateLog is the candidate gate's stderr for a #6104-style build blocked by
// the secret scan, with location as its finding line prints it.
func gateLog(location string) string {
	return validatorHeader + "Candidate gate failed build secret-scan e2e:smoke e2e:refund\n" +
		"  build: failed at secret-scan, the earliest failing prerequisite\n" +
		"  build: secret-scan finding " + location + "\n" +
		"  build: 2 dependent scenarios did not run because the build stopped first; they are not failures\n" +
		"  e2e:smoke: not run: the build failed at secret-scan first, so the case never started\n" +
		"  e2e:refund: not run: the build failed at secret-scan first, so the case never started\n"
}

// #6104: the summary names the blocked prerequisite and the earliest finding
// by file, line and rule only. The public sentence names none of them.
func TestSecretScanFinding(t *testing.T) {
	reason := gateLog(found)
	has(t, Summary(reason, 2048), []string{"Check: Validator (Validation)\n", "Diagnosis: secret scan failure\n", "Category: product failure\n",
		"Blocked at: build secret-scan, the earliest failing prerequisite\n", "Secret scan: a finding;", "Finding: " + found + "\n",
		"Dependent scenarios: did not run"}, []string{"not recognized", "Missing step", "Location:"})
	if short := Summary(reason, 120); len(short) > 120 || !strings.Contains(short, "Diagnosis: secret scan failure") {
		t.Fatalf("bounded summary lost the cause: %q", short)
	}
	sentence := Sentence("Validator", "failed", "rework", reason)
	if want := "Validation failed because the secret scan reported a finding in the build, so dependent scenarios did not run; " + rework; sentence != want {
		t.Fatalf("got %q, want %q", sentence, want)
	}
	public(t, sentence)
	has(t, sentence, nil, []string{"review", "generic", "1844"})
}

// Only a bounded repository-relative path reaches the summary.
func TestSecretScanUnsafeLocation(t *testing.T) {
	for _, file := range []string{"../../etc/passwd", "/home/alice/review-bridge.py", "v3/./review-bridge.py", "v3//review-bridge.py",
		"v3/" + strings.Repeat("ab", 20) + ".py", strings.Repeat("a/", 100) + "x.py"} {
		has(t, Summary(gateLog(file+":1844:generic-api-key"), 2048), []string{"Secret scan: a finding;", "Finding: location not reported, rule generic-api-key\n"},
			[]string{file, "passwd", "alice"})
	}
	has(t, Summary(gateLog("location not reported"), 2048), []string{"Finding: location not reported\n"}, []string{"rule"})
}

// An engine upgraded before its installed gate reads the older gate's
// failed names and still names the blocked prerequisite.
func TestSecretScanOlderGate(t *testing.T) {
	reason := validatorHeader + "Candidate gate failed build secret-scan e2e:smoke\n  e2e:smoke: missing evidence: the trial returned no result for this case\n"
	has(t, Summary(reason, 2048), []string{"Diagnosis: secret scan failure\n", "Blocked at: build secret-scan", "Finding: location not reported\n",
		"Dependent scenarios: did not run"}, []string{"not recognized"})
}

// A scanner that never ran is no finding: it stays infrastructure.
func TestSecretScanUnavailable(t *testing.T) {
	reason := validatorHeader + "Candidate gate stopped: build: secret-scan scanner unavailable, the earliest failing prerequisite; the change was not scanned and dependent scenarios did not run\n" +
		"The trial's install runner exited (status unknown) naming no failing test\n"
	has(t, Summary(reason, 2048), []string{"Diagnosis: secret scanner unavailable\n", "Category: infrastructure\n", "Secret scan: the scanner did not run",
		"Dependent scenarios: did not run"}, []string{"Finding:", "a finding", "product failure"})
	sentence := Sentence("Validator", "failed", "rework", reason)
	if want := "Validation stopped because the secret scanner was unavailable, so dependent scenarios did not run; " + rework; sentence != want {
		t.Fatalf("got %q, want %q", sentence, want)
	}
	public(t, sentence)
}

// A host fault beside the blocked build stays infrastructure, not a finding.
func TestSecretScanHostFaultFirst(t *testing.T) {
	for _, fault := range []string{"bwrap: Creating new namespace failed: nesting depth exceeded (ENOSPC)\n", "write /tmp/x: No space left on device\n"} {
		reason := gateLog(found) + fault
		has(t, Summary(reason, 2048), []string{"Diagnosis: infrastructure failure\n", "Category: infrastructure\n", "Infrastructure: the ",
			"Blocked at: build secret-scan", "Finding: " + found + "\n"}, []string{"Diagnosis: secret scan failure", "Category: unknown", "product failure"})
		if got := Sentence("Validator", "failed", "rework", reason); got != "Validation stopped because the check environment failed on its host; "+rework {
			t.Fatalf("public sentence %q", got)
		}
	}
}

// An independent test failure stays visible beside the blocked build.
func TestSecretScanBesideIndependentFailure(t *testing.T) {
	reason := gateLog(found) + "--- FAIL: TestCheckoutTotal (0.00s)\n    checkout_test.go:9: got 3, want 4\n"
	has(t, Summary(reason, 2048), []string{"Diagnosis: assertion mismatch\n", "Failing test: TestCheckoutTotal\n", "Location: checkout_test.go:9\n",
		"Blocked at: build secret-scan", "Finding: " + found + "\n"}, nil)
}

// A passing test that logs the gate's blocked-build text stays an assertion:
// only failing, unattributed gate lines decide a secret scan.
func TestSecretScanPassingOutputIsNotAScan(t *testing.T) {
	reason := runnerHeader + "=== RUN TestLeakDiag\n    build: failed at secret-scan, the earliest failing prerequisite\n    build: secret-scan finding " + found + "\n--- PASS: TestLeakDiag (0.00s)\n=== RUN TestReal\n    real_test.go:3: got 1, want 2\n--- FAIL: TestReal (0.00s)\n"
	has(t, Summary(reason, 2048), []string{"Diagnosis: assertion mismatch\n", "Failing test: TestReal\n"},
		[]string{"Blocked at", "Finding:", "Diagnosis: secret scan failure", "Diagnosis: secret scanner unavailable"})
}

// A Code Reviewer that quotes the gate's blocked-build output stays a
// rejection and records no scan state: the quoted text is data.
func TestSecretScanQuotedByReviewIsData(t *testing.T) {
	reason := reviewerHeader + "The candidate gate failed build secret-scan:\n  build: secret-scan finding " + found + "\n"
	f := Parse("Code Reviewer", reason)
	if f.Kind != Review {
		t.Fatalf("kind %v", f.Kind)
	}
	if f.Scan != "" || f.ScanFile != "" || f.ScanRule != "" || f.ScanLine != 0 {
		t.Fatalf("scan state from quoted text: %+v", f)
	}
	has(t, SummaryFor("Code Reviewer", reason, 2048), []string{"Diagnosis: review rejection\n"}, []string{"Blocked at", "Finding:", "Dependent scenarios"})
}

// Excerpts handed to agents withhold scanner values: text fields with their
// continuation lines, a non-numeric Line, and JSON Line, Description and Tags.
func TestScrub(t *testing.T) {
	key := "api" + "_key"
	raw := gateLog(found) +
		"    Finding:     " + key + " = \"\"\"\n" + fixtureValue + "\n\"\"\"\n" +
		"    Secret:      " + fixtureValue + "\n" +
		"    RuleID:      generic-api-key\n" +
		"    File:        v3/tests/review-bridge.py\n" +
		"    Line:        1844\n" +
		"    Message:     add " + fixtureValue + "\n\n" +
		`{"RuleID":"generic-api-key","Line":"` + key + ` = ` + fixtureValue + `","Description":"` + fixtureValue + `","Tags":["` + fixtureValue + `"],"StartLine":1844,"File":"a.go"}` + "\n" +
		"WRN leaks found: 1\n"
	has(t, Scrub(raw), []string{"    Finding: [value withheld]\n[value withheld]\n[value withheld]\n", "    Secret: [value withheld]\n", "    RuleID:      generic-api-key\n",
		"    Line:        1844\n", `"StartLine":1844`, `"File":"a.go"`, `"Line": "[value withheld]"`, `"Tags": ["[value withheld]"]`, "e2e:refund: not run"},
		[]string{fixtureValue, key})
	for _, plain := range []string{"", "Secret: kept\n", runnerHeader + "Fingerprint: kept\n"} {
		if got := Scrub(plain); got != plain {
			t.Fatalf("changed %q to %q", plain, got)
		}
		if s := Summary(plain, 1024); strings.Contains(s, "Blocked at") {
			t.Fatal(s)
		}
	}
}
