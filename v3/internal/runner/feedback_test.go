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
	checkExcerpt(t, string(got), full, reasonLimit)
	c, _, err := p.prepare(t.Context(), a)
	if err != nil || c.Reason != string(got) {
		t.Fatal("checkpoint reason differs from MW_REASON", err)
	}
}
