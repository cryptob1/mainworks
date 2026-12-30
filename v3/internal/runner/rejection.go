package runner

import (
	"fmt"
	"strings"

	"mainworks.local/v3/internal/ledger"
)

// retryDiagnosticsMarker separates a preserved rejection from the current
// infrastructure retry diagnostics in MW_REASON.
const retryDiagnosticsMarker = "\nCurrent infrastructure retry diagnostics:\n"

var rejectionGate = map[string]string{"verifying": "test", "review": "review", "validation": "validation"}

// rejectionReason keeps the latest actionable rejection of an unchanged
// submission ahead of the current retry diagnostics, within reasonLimit
// bytes. Both parts are private feedback, never instructions or evidence.
func rejectionReason(rej ledger.Rejection, rejection, current string) string {
	gate := rejectionGate[rej.Stage]
	if gate == "" {
		gate = "gate"
	}
	prefix := fmt.Sprintf("The latest %s rejection of submission %s, from assignment %d, still applies. "+
		"Later attempts on this submission ended in infrastructure retries with no verdict.\n", gate, rej.Head, rej.Epoch)
	retry := headTail(current, reasonLimit/4)
	room := reasonLimit - len(prefix) - len(retryDiagnosticsMarker) - len(retry)
	if room < reasonLimit/4 {
		return headTail(prefix+rejection+retryDiagnosticsMarker+current, reasonLimit)
	}
	out := prefix + builderReasonWithin(rejection, room) + retryDiagnosticsMarker + retry
	if len(out) > reasonLimit {
		out = headTail(out, reasonLimit)
	}
	return out
}

// deliversRejection reports whether a preserved rejection of this unchanged
// submission differs from the checkpoint's original finding. The preserved
// detail is redacted on its own, exactly like the checkpoint reason, before
// it is compared or delivered.
func deliversRejection(a ledger.Assignment, c checkpoint) bool {
	return a.Rejection != nil && strings.TrimSpace(a.PriorRejection) != "" && repairExcerpt(a.PriorRejection) != c.Reason
}

// originalFinding is the original repair finding for MW_REASON: the redacted
// preserved rejection followed by the checkpoint's current diagnostics when
// only infrastructure retries followed it, otherwise the checkpoint reason.
// repairReason adds the Lead plan once and any same-repair preflight failure.
func originalFinding(a ledger.Assignment, c checkpoint) string {
	if !deliversRejection(a, c) {
		return builderReason(c.Reason)
	}
	return rejectionReason(*a.Rejection, repairExcerpt(a.PriorRejection), c.Reason)
}
