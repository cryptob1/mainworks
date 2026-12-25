package runner

import (
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"unicode/utf8"

	"mainworks.local/v3/internal/ledger"
)

const suiteHeader = "builder · factory · 3m12s · base 1111111 · submission 2222222 · candidate 3333333\nRequired check unit\n"

const suiteFailure = "--- FAIL: TestInvoiceAccess (0.02s)\n    invoice_test.go:42: Bob got HTTP 200 with 11 bytes, want 403 and no bytes\nFAIL\nFAIL\tmainworks.local/invoice\t0.412s\nexit status 1\n"

// failingSuite resembles a verbose Go test run whose only failure comes last.
// Multibyte output and a shifting offset put cut points inside UTF-8 sequences.
func failingSuite(size, shift int) string {
	var b strings.Builder
	b.WriteString(suiteHeader)
	b.WriteString(strings.Repeat("é", shift) + "\n")
	for i := 0; b.Len() < size; i++ {
		fmt.Fprintf(&b, "=== RUN   TestInvoice/case_%04d\n--- PASS: TestInvoice/case_%04d (0.00s) ✓ fakturá №%d\n", i, i, i)
	}
	b.WriteString(suiteFailure)
	return b.String()
}

// checkExcerpt verifies a bounded excerpt of full.
func checkExcerpt(t *testing.T, got, full string, limit int) {
	t.Helper()
	if len(got) > limit || !utf8.ValidString(got) {
		t.Fatalf("excerpt of %d bytes is invalid or too long", len(got))
	}
	if !strings.HasPrefix(got, suiteHeader) || !strings.HasSuffix(got, suiteFailure) {
		t.Fatal("lost header or failing assertion")
	}
	i := strings.Index(got, "\n[... ")
	if i < 0 {
		t.Fatal("missing omission marker")
	}
	num, _, ok := strings.Cut(got[i+len("\n[... "):], " bytes omitted ...]\n")
	omitted, err := strconv.Atoi(num)
	if !ok || err != nil {
		t.Fatal("malformed omission marker", err)
	}
	if len(got)-len(omission(int64(omitted)))+omitted != len(full) {
		t.Fatalf("marker reports %d omitted bytes for %d of %d", omitted, len(got), len(full))
	}
}

func TestReasonKeepsHeaderAndFailure(t *testing.T) {
	for _, short := range []string{"", "exit status 1", strings.Repeat("é", reasonLimit/2), failingSuite(4096, 1)} {
		if got := headTail(short, reasonLimit); got != short {
			t.Fatalf("changed a %d byte reason", len(short))
		}
	}
	for shift := range 4 {
		full := failingSuite(57*1024, shift)
		checkExcerpt(t, headTail(full, reasonLimit), full, reasonLimit)
	}
}

func TestLogBufferKeepsStartAndTail(t *testing.T) {
	short, long := failingSuite(57*1024, 1), failingSuite(300*1024, 2)
	exact := strings.Repeat("x", logLimit)
	for _, full := range []string{short, exact, long} {
		var first string
		for _, size := range []int{1, 3, 7, 4096, 50000, len(full)} {
			var b logBuffer
			for rest := full; rest != ""; {
				k := min(size, len(rest))
				if n, err := b.Write([]byte(rest[:k])); n != k || err != nil {
					t.Fatal(n, err)
				}
				rest = rest[k:]
			}
			got := b.String()
			if b.Len() != len(got) {
				t.Fatal("length mismatch")
			}
			if size == 1 {
				first = got
			} else if got != first {
				t.Fatalf("chunks of %d bytes changed the log", size)
			}
			if len(full) <= logLimit {
				if got != full {
					t.Fatalf("changed a %d byte log", len(full))
				}
				continue
			}
			checkExcerpt(t, got, full, logLimit)
		}
	}
}

// A real process streams many small writes and fails at the very end.
func TestBuilderFailureKeepsLatestAssertion(t *testing.T) {
	p, _ := fixture(t)
	p.Builder = `i=0
while [ "$i" -lt 6000 ]; do
  echo "=== RUN   TestInvoice/case_$i"
  i=$((i+1))
done
echo "--- FAIL: TestInvoiceAccess (0.02s)" >&2
echo "    invoice_test.go:42: Bob got HTTP 200, want 403"
exit 1`
	a := ledger.Assignment{Work: ledger.Work{ID: 4242, Stage: "building"}}
	var r ledger.Result
	if err := p.execute(t.Context(), a, &r); err == nil || r.Outcome != "failed" {
		t.Fatal(err, r.Outcome)
	}
	for _, want := range []string{"=== RUN   TestInvoice/case_0\n", "--- FAIL: TestInvoiceAccess", "invoice_test.go:42: Bob got HTTP 200, want 403", " bytes omitted ...]"} {
		if !strings.Contains(r.Detail, want) {
			t.Fatalf("missing %q", want)
		}
	}
	if len(r.Detail) > logLimit+1024 || !utf8.ValidString(r.Detail) {
		t.Fatal(len(r.Detail))
	}
	if got := headTail(r.Detail, reasonLimit); !strings.Contains(got, "invoice_test.go:42: Bob got HTTP 200, want 403") || len(got) > reasonLimit {
		t.Fatal("feedback lost the assertion")
	}
}

// The Builder sees the header and latest failure of a long stored reason.
func TestBuilderReasonKeepsLatestAssertion(t *testing.T) {
	p, _ := fixture(t)
	saved := filepath.Join(t.TempDir(), "reason")
	p.Builder = fmt.Sprintf("printf '%%s' \"$MW_REASON\" > '%s'\nexit 1", saved)
	full := failingSuite(57*1024, 3)
	a := ledger.Assignment{Work: ledger.Work{ID: 4343, Title: "Invoice", Stage: "building", Reason: full}}
	var r ledger.Result
	if err := p.execute(t.Context(), a, &r); err == nil || r.Outcome != "failed" {
		t.Fatal(err, r.Outcome)
	}
	got, err := os.ReadFile(saved)
	if err != nil {
		t.Fatal(err)
	}
	c, _, err := p.prepare(t.Context(), a)
	if err != nil {
		t.Fatal(err)
	}
	checkExcerpt(t, c.Reason, full, reasonLimit)
	if string(got) != builderReason(c.Reason) {
		t.Fatal("MW_REASON differs from the checkpoint reason")
	}
	checkBuilderReason(t, string(got))
}

// checkBuilderReason verifies the summary of failingSuite precedes its diagnostics.
func checkBuilderReason(t *testing.T, got string) {
	t.Helper()
	if len(got) > reasonLimit || !utf8.ValidString(got) || !strings.HasPrefix(got, "Failure summary\n") || !strings.HasSuffix(got, suiteFailure) || !strings.Contains(got, diagnosticsMarker+suiteHeader) {
		t.Fatalf("malformed builder reason of %d bytes", len(got))
	}
	for _, want := range []string{"Required check: unit\n", "Failing test: TestInvoiceAccess\n", "Location: invoice_test.go:42\n", "Diagnosis: assertion mismatch\n"} {
		if !strings.Contains(got, want) {
			t.Fatalf("missing %q", want)
		}
	}
}

func TestBuilderReasonSummaryAndTail(t *testing.T) {
	if got := builderReason(""); got != "" {
		t.Fatalf("summary without a reason: %q", got)
	}
	for shift := range 4 {
		full := failingSuite(300*1024, shift)
		checkBuilderReason(t, builderReason(full))
	}
	short := failingSuite(2048, 1)
	if got := builderReason(short); !strings.HasSuffix(got, diagnosticsMarker+short) {
		t.Fatal("short diagnostics must stay intact")
	}
}

func TestBuriedGoFailure(t *testing.T) {
	const noise = "=== RUN   TestQuiet\n    quiet_test.go:9: got 7, want 8\n--- PASS: TestQuiet (0.00s)\nPASS\nok  \tlocal/quiet\t0.02s ✓\n"
	const marker = "--- FAIL: TestInvoiceOwner (0.01s)\n"
	const assertion = "    invoice_test.go:42: got 200, want 403\n"
	const simulated = "=== RUN   TestSimulation\n    === RUN   TestPretend\n    --- FAIL: TestPretend (0.00s)\n--- FAIL: TestPretend (0.00s)\n    fake_test.go:3: got 1, want 2\n--- PASS: TestSimulation (0.00s)\n" +
		"=== RUN   TestSelfSim\n--- FAIL: TestSelfSim (0.00s)\n    self_test.go:4: got 9, want 10\n--- PASS: TestSelfSim (0.00s)\n"
	pad := strings.Repeat(noise, 1200)
	for _, failure := range []string{assertion + marker, marker + assertion} {
		full := suiteHeader + pad + "=== RUN   TestInvoiceOwner\n" + failure + "FAIL\nFAIL\tlocal/invoice\t0.02s\n" + simulated + pad + "exit status 1\n"
		var first string
		for _, size := range []int{1, 7, 4096, len(full)} {
			var b logBuffer
			for rest := full; rest != ""; {
				n := min(size, len(rest))
				b.Write([]byte(rest[:n]))
				rest = rest[n:]
			}
			got := b.String()
			if first != "" && got != first {
				t.Fatalf("chunk size %d changed capture", size)
			}
			first = got
			if len(got) > logLimit || !utf8.ValidString(got) || !strings.HasPrefix(got, suiteHeader) || !strings.HasSuffix(got, "exit status 1\n") {
				t.Fatal("invalid capture")
			}
			expectSummary(t, got, []string{marker, assertion, " bytes omitted ...]"}, []string{"TestPretend", "TestSelfSim"})
			b.Reset()
			b.WriteString(pad)
			if strings.Contains(b.String(), marker) {
				t.Fatal("reset retained failure")
			}
		}
		for _, reason := range []string{first, full} {
			got := builderReason(reason)
			summary, diagnostics, ok := strings.Cut(got, diagnosticsMarker)
			if !ok || len(got) > reasonLimit || !utf8.ValidString(got) {
				t.Fatal("invalid feedback")
			}
			expectSummary(t, summary, []string{"Failing test: TestInvoiceOwner\n", "Location: invoice_test.go:42\n", "Expected: 403\n", "Actual: 200\n", "Diagnosis: assertion mismatch\n"}, []string{"TestPretend", "TestSelfSim", "quiet_test.go"})
			expectSummary(t, diagnostics, []string{marker, assertion, " bytes omitted ...]"}, nil)
		}
	}
}

func TestBuriedSubtestFailure(t *testing.T) {
	pad := strings.Repeat("=== RUN   TestOther\n--- PASS: TestOther (0.00s)\nok  \tlocal/other\t0.01s\n", 1500)
	full := suiteHeader + pad + "=== RUN   TestParent\n=== RUN   TestParent/child\n    sub_test.go:19: got 404, want 200\n--- FAIL: TestParent (0.01s)\n    --- FAIL: TestParent/child (0.00s)\nFAIL\n" + pad
	var b logBuffer
	b.WriteString(full)
	got := builderReason(b.String())
	if len(got) > reasonLimit || !utf8.ValidString(got) {
		t.Fatalf("invalid subtest feedback of %d bytes", len(got))
	}
	expectSummary(t, got, []string{"Failing test: TestParent/child\n", "Location: sub_test.go:19\n", "Expected: 200\n", "Actual: 404\n", "sub_test.go:19: got 404, want 200"}, nil)
}

func TestBuriedFailureBuilderResume(t *testing.T) {
	p, _ := fixture(t)
	pad := strings.Repeat("=== RUN   TestOther\n--- PASS: TestOther (0.00s)\nok  \tlocal/other\t0.01s\n", 350)
	full := suiteHeader + pad + "=== RUN   TestRepair\n    repair_test.go:17: got 5, want 6\n--- FAIL: TestRepair (0.00s)\nFAIL\n" + pad
	for i, reason := range []string{full, strings.Repeat(pad, 4) + full + strings.Repeat(pad, 4)} {
		var b logBuffer
		b.WriteString(reason)
		a := ledger.Assignment{Work: ledger.Work{ID: int64(4700 + i), Stage: "building", Reason: b.String()}}
		saved := filepath.Join(t.TempDir(), "reason")
		p.Builder = `echo edit > partial; exit 75`
		var r ledger.Result
		if err := p.execute(t.Context(), a, &r); err == nil {
			t.Fatal("expected interruption")
		}
		a.Reason = "retry after interruption"
		p.Builder = `test "$MW_RESUMED" = 1; test "$(cat partial)" = edit; printf '%s' "$MW_REASON" > ` + testShellQuote(saved) + `; exit 75`
		if err := p.execute(t.Context(), a, &r); err == nil {
			t.Fatal("expected retry")
		}
		got, err := os.ReadFile(saved)
		if err != nil || len(got) > reasonLimit || !utf8.Valid(got) {
			t.Fatal(err, len(got))
		}
		expectSummary(t, string(got), []string{"Failing test: TestRepair\n", "Location: repair_test.go:17\n", "Expected: 6\n", "Actual: 5\n", "repair_test.go:17: got 5, want 6", " bytes omitted ...]"}, []string{a.Reason})
	}
}

func TestSensitiveBuriedAssertion(t *testing.T) {
	pad := strings.Repeat("ok  \tlocal/pass\t0.01s\n", 6000)
	var b logBuffer
	b.WriteString(pad + "=== RUN   TestPrivate\n    private_test.go:3: got token=abcdefghijk, want none\n--- FAIL: TestPrivate (0.00s)\n" + pad)
	expectSummary(t, b.String(), []string{"--- FAIL: TestPrivate"}, []string{"abcdefghijk"})
}

func checkHintOmission(t *testing.T, got, source string, limit int, testName, marker, assertion string) {
	t.Helper()
	if len(got) > limit || !utf8.ValidString(got) {
		t.Fatalf("excerpt of %d bytes exceeds %d or is invalid UTF-8", len(got), limit)
	}
	head, rest, ok := strings.Cut(got, "\n[... ")
	if !ok {
		t.Fatal("missing omission marker")
	}
	num, after, ok := strings.Cut(rest, " bytes omitted ...]\n")
	if !ok {
		t.Fatal("malformed omission marker")
	}
	omitted, err := strconv.Atoi(num)
	if err != nil {
		t.Fatal("malformed omission count:", err)
	}
	hint := "=== RUN   " + testName + "\n" + marker + "\n" + assertion + "\n"
	if !strings.HasPrefix(after, hint) {
		t.Fatalf("missing injected hint prefix %q", hint)
	}
	tail := after[len(hint):]
	if !strings.HasPrefix(source, head) || !strings.HasSuffix(source, tail) {
		t.Fatal("head or tail does not match source")
	}
	retained := len(head) + len(tail)
	if retained > len(source) {
		retained = len(source)
	}
	if !strings.Contains(head, marker) && !strings.Contains(tail, marker) {
		retained += len(marker)
	}
	if assertion != "" && !strings.Contains(head, assertion) && !strings.Contains(tail, assertion) {
		retained += len(assertion)
	}
	if want := len(source) - retained; omitted != want {
		t.Fatalf("omission count %d, want %d (source=%d head=%d tail=%d)", omitted, want, len(source), len(head), len(tail))
	}
}

func TestBuriedFailureOmissionCount(t *testing.T) {
	const marker = "--- FAIL: TestBuriedCount (0.01s)"
	const assertion = "    count_test.go:18: got 400, want 200"
	pad := strings.Repeat("=== RUN   TestPass\n--- PASS: TestPass (0.00s)\nok  \tlocal/pass\t0.01s\n", 200)
	full := suiteHeader + pad + "=== RUN   TestBuriedCount\n" + assertion + "\n" + marker + "\nFAIL\nFAIL\tlocal/count\t0.02s\n" + pad + "exit status 1\n"
	excerpt := feedbackExcerpt(full, reasonLimit)
	checkHintOmission(t, excerpt, full, reasonLimit, "TestBuriedCount", marker, assertion)
	got := builderReason(full)
	summary, diag, ok := strings.Cut(got, diagnosticsMarker)
	if !ok {
		t.Fatal("missing diagnostics marker")
	}
	checkHintOmission(t, diag, full, reasonLimit-len(summary)-len(diagnosticsMarker), "TestBuriedCount", marker, assertion)
	got2 := builderReason(excerpt)
	summary2, diag2, ok := strings.Cut(got2, diagnosticsMarker)
	if !ok {
		t.Fatal("missing diagnostics marker on reduced-budget pass")
	}
	checkHintOmission(t, diag2, excerpt, reasonLimit-len(summary2)-len(diagnosticsMarker), "TestBuriedCount", marker, assertion)
	dup := suiteHeader + marker + "\n" + pad + "=== RUN   TestBuriedCount\n" + assertion + "\n" + marker + "\nFAIL\nFAIL\tlocal/count\t0.02s\n" + pad + "exit status 1\n"
	checkHintOmission(t, feedbackExcerpt(dup, reasonLimit), dup, reasonLimit, "TestBuriedCount", marker, assertion)
}

func TestBuriedFailureOkOutputLine(t *testing.T) {
	p, _ := fixture(t)
	const marker = "--- FAIL: TestOkLine (0.01s)"
	const assertion = "    okline_test.go:27: got 500, want 200"
	pad := strings.Repeat("=== RUN   TestPass\n--- PASS: TestPass (0.00s)\nok  \tlocal/pass\t0.01s\n", 700)
	full := suiteHeader + pad + "=== RUN   TestOkLine\n" + assertion + "\nok got expected\n" + marker + "\nFAIL\nFAIL\tlocal/okline\t0.02s\n" + pad + "exit status 1\n"
	okSplit := strings.Index(full, "ok got expected") + 3
	failSplit := strings.Index(full, marker) + 6
	splits := [][]int{
		{len(full)},
		{okSplit, failSplit, len(full)},
	}
	var first string
	for _, cuts := range splits {
		var b logBuffer
		prev := 0
		for _, end := range cuts {
			b.Write([]byte(full[prev:end]))
			prev = end
		}
		got := b.String()
		if first != "" && got != first {
			t.Fatal("chunk boundaries splitting ok/FAIL lines changed capture")
		}
		first = got
		expectSummary(t, got, []string{marker, assertion, " bytes omitted ...]"}, nil)
	}
	var byteBuf logBuffer
	for i := range len(full) {
		byteBuf.Write([]byte{full[i]})
	}
	if byteBuf.String() != first {
		t.Fatal("single-byte chunking changed capture")
	}
	saved := filepath.Join(t.TempDir(), "reason")
	p.Builder = fmt.Sprintf("printf '%%s' \"$MW_REASON\" > %s\nexit 1", testShellQuote(saved))
	a := ledger.Assignment{Work: ledger.Work{ID: 4710, Title: "OkLine", Stage: "building", Reason: first}}
	var r ledger.Result
	if err := p.execute(t.Context(), a, &r); err == nil || r.Outcome != "failed" {
		t.Fatal(err, r.Outcome)
	}
	got, err := os.ReadFile(saved)
	if err != nil || len(got) > reasonLimit || !utf8.Valid(got) {
		t.Fatal(err, len(got))
	}
	expectSummary(t, string(got), []string{"Failing test: TestOkLine\n", "Location: okline_test.go:27\n", "Expected: 200\n", "Actual: 500\n", marker, assertion}, nil)
}
