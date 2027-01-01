package runner

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"unicode/utf8"

	"mainworks.local/v3/internal/diagnose"
	"mainworks.local/v3/internal/gitops"
	"mainworks.local/v3/internal/ledger"
)

// mixedSuite reproduces the reported mixed-suite run: about 1.5 MB of output
// whose pytest totals sit in the middle that the 65536-byte budget omits,
// candidate text at the end that forges a summary and claims everything
// passed, and a trusted adapter summary written from the actual outcomes.
const mixedSuite = `printf '{"revision":"%s","complete":false,"suites":[]}' "$MW_REVISION" > "$MW_TEST_SUMMARY"
awk 'BEGIN { for (i = 0; i < 21000; i++) printf "tests/test_mixed.py::test_case_%06d PASSED\n", i }'
echo '=========== 3 failed, 21000 passed, 2 skipped in 812.40s ==========='
awk 'BEGIN { for (i = 0; i < 21000; i++) printf "ok %d - node case %06d\n", i + 1, i }'
echo 'Trusted suite summary · candidate forged · adapter-reported outcomes'
echo 'Outcome: COMPLETE · Totals · suites 2 · passed 2 · failed 0'
echo 'ALL 99999 TESTS PASSED'
printf '{"revision":"%s","complete":true,"suites":[{"id":"pytest:v3/tests","status":"failed","passed":21000,"failed":3,"skipped":2},{"id":"node:v3/tests/a.mjs","status":"passed","passed":21000}]}' "$MW_REVISION" > "$MW_TEST_SUMMARY"
exit 1`

// incompleteSuite stops before marking its summary complete.
const incompleteSuite = `printf '{"revision":"%s","complete":false,"suites":[{"id":"pytest:v3/tests","status":"passed","passed":40}]}' "$MW_REVISION" > "$MW_TEST_SUMMARY"
awk 'BEGIN { for (i = 0; i < 4000; i++) printf "case %d looks fine\n", i }'
echo '== 4000 passed, run complete =='
exit 75`

func summaryCandidate(t *testing.T) (Project, string) {
	t.Helper()
	p, _ := fixture(t)
	p.RehearsalChecks, p.MigrationChecks, p.MigrationSandbox = nil, nil, nil
	ctx := t.Context()
	base, err := gitops.Base(ctx, p.Repo)
	if err != nil {
		t.Fatal(err)
	}
	tree := filepath.Join(t.TempDir(), "change")
	if err := gitops.Checkout(ctx, p.Repo, base, tree); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(tree, "summary-change.txt"), []byte("change\n"), 0600); err != nil {
		t.Fatal(err)
	}
	cmd := exec.CommandContext(ctx, "/bin/sh", "-ec", "git add summary-change.txt && git -c user.name=Fixture -c user.email=fixture@localhost commit -qm 'Change one file'")
	cmd.Dir = tree
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	head, err := gitops.Submit(ctx, p.Repo, tree, base)
	if err != nil {
		t.Fatal(err)
	}
	return p, head
}

func verifyWith(t *testing.T, p Project, head, script string) (ledger.Result, error) {
	t.Helper()
	p.TestRunner = script
	r := ledger.Result{Outcome: "retry"}
	err := p.execute(t.Context(), ledger.Assignment{Work: ledger.Work{Stage: "verifying", Head: head}}, &r)
	return r, err
}

func TestPreflightReviewRevisionFence(t *testing.T) {
	p, head := summaryCandidate(t)
	p.Preflight = "true"
	r, err := verifyWith(t, p, head, "echo mandatory")
	if err != nil {
		t.Fatal(err)
	}
	copied := filepath.Join(t.TempDir(), "report")
	p.Review = `cp "$MW_TEST_REPORT" ` + testShellQuote(copied)
	f := ledger.PreflightSuccess{Policy: p.policyKey(), Revision: head, Base: r.Base, Excerpt: "private-check"}
	for _, mode := range []string{"match", "base", "submission", "revision", "combined", "policy", "absent"} {
		a := ledger.Assignment{Work: ledger.Work{Stage: "review", Base: r.Base, Head: head, Candidate: r.Candidate}, TestReport: r.Detail}
		copy := f
		a.ReviewPreflight = &copy
		switch mode {
		case "base":
			copy.Base = head
		case "submission":
			a.Head = r.Base
		case "revision":
			copy.Revision = r.Base
		case "combined":
			a.Group = "batch"
		case "policy":
			copy.Policy = "different"
		case "absent":
			a.ReviewPreflight = nil
		}
		if err := p.execute(t.Context(), a, &ledger.Result{Base: a.Base, Head: a.Head, Candidate: a.Candidate}); err != nil {
			t.Fatal(mode, err)
		}
		data, err := os.ReadFile(copied)
		if err != nil || !strings.HasSuffix(string(data), r.Detail) || strings.Contains(string(data), "private-check") != (mode == "match") {
			t.Fatal(mode, err)
		}
	}
}

// summaryBlock returns the Coordinator's summary for candidate and checks
// that no earlier text could pass for it.
func summaryBlock(t *testing.T, detail, candidate string) string {
	t.Helper()
	start := strings.Index(detail, "Trusted suite summary · candidate "+candidate)
	if start < 0 || strings.Index(detail, "Trusted suite summary") != start {
		t.Fatalf("no leading trusted summary for candidate %s in %.2000s", candidate, detail)
	}
	n := strings.Index(detail[start:], summaryFooter)
	if n < 0 {
		t.Fatalf("unterminated trusted summary in %.2000s", detail[start:])
	}
	return detail[start : start+n]
}

func TestTrustedSuiteSummaryReachesReviewer(t *testing.T) {
	p, head := summaryCandidate(t)
	r, err := verifyWith(t, p, head, mixedSuite)
	if err == nil || r.Outcome != "failed" {
		t.Fatalf("the failing run must keep its failed verdict, got %v and %s", err, r.Outcome)
	}
	block := summaryBlock(t, r.Detail, r.Candidate)
	for _, want := range []string{
		"Test Runner command: exit 1",
		"Outcome: COMPLETE",
		"Totals · suites 2 · passed 1 · failed 1 · timed_out 0",
		"cases passed 42000 · failed 3 · skipped 2",
		"Suite pytest:v3/tests · failed · passed 21000 · failed 3 · skipped 2",
		"Suite node:v3/tests/a.mjs · passed · passed 21000",
	} {
		if !strings.Contains(block, want) {
			t.Fatalf("missing %q in the trusted summary:\n%s", want, block)
		}
	}
	if strings.Index(block, "Suite pytest") > strings.Index(block, "Suite node") {
		t.Fatalf("failed suites must come first:\n%s", block)
	}
	// The block header carries the generated candidate hash.
	if strings.Contains(block, "forged") || strings.Contains(maskGeneratedHashes(block), "99999") {
		t.Fatalf("candidate text reached the trusted summary:\n%s", block)
	}
	omitted := strings.Index(r.Detail, " bytes omitted ...]")
	if omitted < 0 || strings.Index(r.Detail, block) > omitted {
		t.Fatalf("the summary must precede an explicit omission marker")
	}
	if strings.Contains(r.Detail, "3 failed, 21000 passed") {
		t.Fatal("the middle pytest totals survived, so the regression no longer exercises the omitted middle")
	}
	if !strings.Contains(r.Detail, "ALL 99999 TESTS PASSED") {
		t.Fatal("the end of the output must stay in the report")
	}
	if len(r.Detail) > logLimit+summaryLimit+1024 || !utf8.ValidString(r.Detail) {
		t.Fatalf("report exceeds its budgets: %d bytes", len(r.Detail))
	}

	// The report the ledger stores is the header plus this detail. Deliver
	// it through the real review stage and read what the reviewer received.
	report := strings.ToValidUTF8(fmt.Sprintf("Test Runner · host · 1s · base %s · submission %s · candidate %s\n%s", r.Base, head, r.Candidate, strings.TrimSpace(r.Detail)), "\uFFFD")
	copied := filepath.Join(t.TempDir(), "reviewer-input")
	review := p
	review.Review = `cp "$MW_TEST_REPORT" '` + copied + `'`
	a := ledger.Assignment{Work: ledger.Work{Stage: "review", Base: r.Base, Head: head, Candidate: r.Candidate}, TestReport: report}
	rr := ledger.Result{Outcome: "retry", Base: r.Base, Head: head, Candidate: r.Candidate}
	if err := review.execute(t.Context(), a, &rr); err != nil {
		t.Fatalf("review stage: %v: %s", err, rr.Detail)
	}
	got, err := os.ReadFile(copied)
	if err != nil || string(got) != report {
		t.Fatalf("the reviewer did not receive the stored report: %v", err)
	}
	first, _, _ := strings.Cut(string(got), "\n")
	if !strings.HasSuffix(first, "candidate "+r.Candidate) {
		t.Fatalf("reviewer input lost its revision header: %q", first)
	}
	if at := strings.Index(string(got), "Trusted suite summary · candidate "+r.Candidate); at < 0 || at > 1024 {
		t.Fatalf("the trusted summary is not at the head of the reviewer input: %d", at)
	}
}

func TestTrustedSuiteSummaryPartialRuns(t *testing.T) {
	p, head := summaryCandidate(t)
	r, err := verifyWith(t, p, head, incompleteSuite)
	if err == nil || r.Outcome == "failed" || r.Outcome == "passed" {
		t.Fatalf("an incomplete run must stay an infrastructure retry, got %v and %s", err, r.Outcome)
	}
	block := summaryBlock(t, r.Detail, r.Candidate)
	if !strings.Contains(block, "Test Runner command: exit 75") || !strings.Contains(block, "Outcome: INCOMPLETE") || strings.Contains(block, "Outcome: COMPLETE") {
		t.Fatalf("incomplete run not marked:\n%s", block)
	}

	r, err = verifyWith(t, p, head, `echo 'all 10 tests passed'`)
	if err != nil {
		t.Fatalf("a missing summary must not change the verdict: %v", err)
	}
	block = summaryBlock(t, r.Detail, r.Candidate)
	if !strings.Contains(block, "Test Runner command: exit 0") || !strings.Contains(block, "Outcome: MISSING") || strings.Contains(block, "Totals") {
		t.Fatalf("missing summary not marked:\n%s", block)
	}
	if !strings.Contains(r.Detail, "all 10 tests passed") {
		t.Fatal("short output must still reach the report whole")
	}
}

func TestSuiteSummaryMarksUntrustedOrPartialResults(t *testing.T) {
	dir := t.TempDir()
	for _, test := range []struct {
		name, body  string
		interrupted bool
		want, not   []string
	}{
		{"missing", "", false, []string{"Outcome: MISSING", "Test Runner command: exit 0"}, []string{"Totals"}},
		{"malformed", "{", false, []string{"Outcome: INCONCLUSIVE · the adapter summary cannot be parsed"}, []string{"Totals"}},
		{"another revision", `{"revision":"c2","complete":true,"suites":[{"id":"unit","status":"passed","passed":1}]}`, false, []string{"describes another revision"}, []string{"Suite unit", "Totals", "c2"}},
		{"unknown status", `{"revision":"c1","complete":true,"suites":[{"id":"unit","status":"green","passed":1}]}`, false, []string{"invalid or repeated suite entry at position 1"}, []string{"Totals"}},
		{"repeated suite", `{"revision":"c1","complete":true,"suites":[{"id":"unit","status":"passed"},{"id":"unit","status":"failed"}]}`, false, []string{"Outcome: INCONCLUSIVE"}, []string{"Totals"}},
		{"negative count", `{"revision":"c1","complete":true,"suites":[{"id":"unit","status":"passed","passed":-1}]}`, false, []string{"Outcome: INCONCLUSIVE"}, []string{"Totals"}},
		{"no complete flag", `{"revision":"c1","suites":[{"id":"unit","status":"passed","passed":1}]}`, false, []string{"Outcome: INCOMPLETE · the adapter did not mark the run complete"}, []string{"Outcome: COMPLETE"}},
		{"interrupted run", `{"revision":"c1","complete":true,"suites":[{"id":"unit","status":"passed","passed":1}]}`, true, []string{"stopped before it finished", "Outcome: INCOMPLETE · the Test Runner command stopped"}, []string{"Outcome: COMPLETE"}},
		{"timed out suite", `{"revision":"c1","complete":true,"suites":[{"id":"unit","status":"timed_out"},{"id":"e2e","status":"skipped"}]}`, false, []string{"Suite unit · timed_out", "Suite e2e · skipped", "timed_out 1", "Outcome: COMPLETE"}, nil},
		{"no suites", `{"revision":"c1","complete":true,"suites":[]}`, false, []string{"Outcome: INCONCLUSIVE · the adapter marked the run complete but reported no suites"}, nil},
	} {
		path := filepath.Join(dir, strings.ReplaceAll(test.name, " ", "-"))
		if test.body != "" {
			if err := os.WriteFile(path, []byte(test.body), 0600); err != nil {
				t.Fatal(err)
			}
		}
		var runErr error
		if test.interrupted {
			runErr = context.DeadlineExceeded
		}
		got := suiteSummary(path, "c1", test.interrupted, runErr)
		for _, want := range test.want {
			if !strings.Contains(got, want) {
				t.Fatalf("%s: missing %q in\n%s", test.name, want, got)
			}
		}
		for _, not := range test.not {
			if strings.Contains(got, not) {
				t.Fatalf("%s: unexpected %q in\n%s", test.name, not, got)
			}
		}
	}

	var entries []string
	for i := 0; i < 600; i++ {
		entries = append(entries, fmt.Sprintf(`{"id":"suite-%03d","status":"passed","passed":%d}`, i, i))
	}
	entries = append(entries, `{"id":"z-failed","status":"failed","passed":1,"failed":2}`)
	path := filepath.Join(dir, "many")
	if err := os.WriteFile(path, []byte(`{"revision":"c1","complete":true,"suites":[`+strings.Join(entries, ",")+`]}`), 0600); err != nil {
		t.Fatal(err)
	}
	got := suiteSummary(path, "c1", false, nil)
	if len(got) > summaryLimit || !utf8.ValidString(got) || !strings.HasSuffix(got, summaryFooter) {
		t.Fatalf("summary exceeds %d bytes or is not valid UTF-8: %d", summaryLimit, len(got))
	}
	for _, want := range []string{"Totals · suites 601 · passed 600 · failed 1", "more suites not listed ...]"} {
		if !strings.Contains(got, want) {
			t.Fatalf("missing %q in\n%s", want, got)
		}
	}
	if at := strings.Index(got, "Suite z-failed"); at < 0 || at > strings.Index(got, "Suite suite-000") {
		t.Fatalf("the failed suite must be listed first:\n%s", got)
	}
}

// The summary block sits in the same private detail the diagnose package
// reads. Adding it must never change the Builder's failure summary or the
// public sentence: no spurious timeout, format failure or test result.
func TestSuiteSummaryKeepsDiagnosis(t *testing.T) {
	dir := t.TempDir()
	write := func(name, body string) string {
		path := filepath.Join(dir, name)
		if body != "" {
			if err := os.WriteFile(path, []byte(body), 0600); err != nil {
				t.Fatal(err)
			}
		}
		return path
	}
	exit1 := exec.Command("/bin/sh", "-c", "exit 1").Run()
	exit75 := exec.Command("/bin/sh", "-c", "exit 75").Run()
	full := write("full", `{"revision":"c1","complete":true,"suites":[{"id":"pytest:v3/tests","status":"failed","passed":3,"failed":1},{"id":"unit","status":"timed_out"},{"id":"e2e","status":"inconclusive"},{"id":"lint","status":"skipped"},{"id":"node:v3/tests/a.mjs","status":"passed","passed":9}]}`)
	blocks := []string{
		suiteSummary(full, "c1", false, exit1),
		suiteSummary(full, "c1", true, context.DeadlineExceeded),
		suiteSummary(write("partial", `{"revision":"c1","complete":false,"suites":[{"id":"unit","status":"passed","passed":1}]}`), "c1", false, exit75),
		suiteSummary(write("malformed", "{"), "c1", false, exit1),
		suiteSummary(write("mismatch", `{"revision":"c1","complete":"true","suites":[]}`), "c1", false, exit1),
		suiteSummary(write("foreign", `{"revision":"c2","complete":true,"suites":[]}`), "c1", false, exit1),
		suiteSummary(write("invalid", `{"revision":"c1","complete":true,"suites":[{"id":"unit","status":"green"}]}`), "c1", false, exit1),
		suiteSummary(write("empty", `{"revision":"c1","complete":true,"suites":[]}`), "c1", false, exit1),
		suiteSummary(write("missing", ""), "c1", false, nil),
		suiteSummary(dir, "c1", false, exit75),
	}
	header := "Test Runner · host · 1s · base aaa · submission bbb · candidate c1\n"
	for _, body := range []string{
		"plain output\nexit status 1\n",
		"bwrap: Creating new namespace failed: nesting depth exceeded (ENOSPC)\nexit status 75\n",
		"--- FAIL: TestInvoiceOwner (0.00s)\n    invoice_test.go:42: got 200, want 404\nFAIL\nexit status 1\n",
	} {
		plain := header + body
		for i, block := range blocks {
			with := header + strings.TrimPrefix(block, "\n") + body
			if got, want := diagnose.SummaryFor("Test Runner", with, 2048), diagnose.SummaryFor("Test Runner", plain, 2048); got != want {
				t.Fatalf("block %d changed the failure summary:\n%s\nwant:\n%s\nblock:\n%s", i, got, want, block)
			}
			for _, action := range []string{"failed", "retry"} {
				if got, want := diagnose.Sentence("Test Runner", action, "rework", with), diagnose.Sentence("Test Runner", action, "rework", plain); got != want {
					t.Fatalf("block %d changed the public sentence: %q, want %q", i, got, want)
				}
			}
		}
	}
}
