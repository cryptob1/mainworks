package runner

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"unicode/utf8"

	"mainworks.local/v3/internal/ledger"
)

// An offline fake launcher exits 75 and records MW_REASON. The preserved
// review rejection comes first, then the current retry diagnostics.
func TestRejectionReachesBuilderAfterRetry(t *testing.T) {
	p, _ := fixture(t)
	review := "Code Reviewer\nRejected: unnecessary scan bypass in a fixture; missing timing evidence\n"
	launcher := "Builder\nlauncher error: exit status 75\n"
	rej := &ledger.Rejection{Head: "ebcec54b", Stage: "review", Epoch: 7}
	run := func(id int64, reason, prior string) string {
		t.Helper()
		saved := filepath.Join(t.TempDir(), "reason")
		p.Builder = fmt.Sprintf("printf '%%s' \"$MW_REASON\" > %s\nexit 75", testShellQuote(saved))
		a := ledger.Assignment{Work: ledger.Work{ID: id, Title: "Scan", Stage: "building", Reason: reason, Rejection: rej}, PriorRejection: prior}
		// Initialized like the caller in step: an exit 75 keeps the retry.
		r := ledger.Result{Outcome: "retry"}
		err := p.execute(t.Context(), a, &r)
		var ex *exec.ExitError
		if !errors.As(err, &ex) || ex.ExitCode() != 75 || r.Outcome != "retry" {
			t.Fatal("expected retry", err, r.Outcome)
		}
		got, err := os.ReadFile(saved)
		if err != nil {
			t.Fatal(err)
		}
		return string(got)
	}
	got := run(4901, launcher, review)
	i, j, k := strings.Index(got, "scan bypass"), strings.Index(got, retryDiagnosticsMarker), strings.Index(got, "exit status 75")
	if !strings.HasPrefix(got, "The latest review rejection of submission ebcec54b, from assignment 7") || i < 0 || j < i || k < j || len(got) > reasonLimit {
		t.Fatalf("unexpected MW_REASON %q", got)
	}
	// Without a preserved rejection, or when the reason already is it,
	// feedback is unchanged.
	if got := run(4902, launcher, ""); got != builderReason(launcher) {
		t.Fatal("changed feedback without a rejection")
	}
	if got := run(4903, review, review); got != builderReason(review) {
		t.Fatal("duplicated the rejection")
	}
}

// Long rejections and long retry logs stay within the MW_REASON budget and
// keep the failing assertion of each.
func TestRejectionReasonSizeLimit(t *testing.T) {
	rej := ledger.Rejection{Head: "abc", Stage: "verifying", Epoch: 3}
	for shift := range 4 {
		got := rejectionReason(rej, failingSuite(300*1024, shift), failingSuite(57*1024, shift+1))
		if len(got) > reasonLimit || !utf8.ValidString(got) {
			t.Fatalf("invalid reason of %d bytes", len(got))
		}
		before, after, ok := strings.Cut(got, retryDiagnosticsMarker)
		if !ok || !strings.HasPrefix(before, "The latest test rejection") || !strings.Contains(before, "Failing test: TestInvoiceAccess") ||
			!strings.HasSuffix(before, suiteFailure) || !strings.HasSuffix(after, suiteFailure) {
			t.Fatal("lost the rejection or the retry diagnostics")
		}
	}
	if got := rejectionReason(rej, "short", "retry"); !strings.Contains(got, "short"+retryDiagnosticsMarker+"retry") {
		t.Fatal("short parts must stay intact")
	}
}
