package runner

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"slices"
	"strings"

	"mainworks.local/v3/internal/job"
)

// The trusted adapter summary contract, documented in docs/testing.md
// (Trusted suite summary in MW_TEST_REPORT). Every Test Runner assignment
// gets a private path in MW_TEST_SUMMARY. A trusted adapter writes the
// outcomes it actually observed there as JSON data, and the Coordinator
// renders a bounded summary ahead of the raw output, so a 65536-byte output
// budget that omits the middle of a large log can never drop it. The summary
// is evidence for the Code Reviewer only: it never changes an outcome, never
// replaces a required suite and is never read from the command output.
//
// The rendered text lands in the private Test Runner detail, which the
// diagnose package reads for the Builder's failure summary and the public
// sentence. Its fixed wording therefore avoids every phrase diagnose matches:
// no timeout or deadline wording, no JSON parse wording, no expected, got or
// want, and adapter text is never quoted beyond validated suite IDs.
// TestSuiteSummaryKeepsDiagnosis enforces this.
const (
	summaryEnv    = "MW_TEST_SUMMARY"
	summaryLimit  = 4096
	summaryRead   = 65536
	summaryCases  = 1 << 30
	summaryFooter = "End of trusted suite summary\n"
)

// summaryOrder lists the suites a reviewer must see first.
var summaryOrder = map[string]int{"failed": 0, "timed_out": 1, "inconclusive": 2, "skipped": 3, "passed": 4}

type summarySuite struct {
	ID      string `json:"id"`
	Status  string `json:"status"`
	Passed  int    `json:"passed"`
	Failed  int    `json:"failed"`
	Skipped int    `json:"skipped"`
}

type adapterSummary struct {
	Revision string         `json:"revision"`
	Complete *bool          `json:"complete"`
	Suites   []summarySuite `json:"suites"`
}

// commandResult states how the Test Runner command itself ended. It comes
// from the process, never from what the command printed.
func commandResult(interrupted bool, err error) string {
	var ex *exec.ExitError
	switch {
	case interrupted:
		return "stopped before it finished, cancelled or over its time limit"
	case err == nil:
		return "exit 0"
	case errors.As(err, &ex):
		return fmt.Sprintf("exit %d", ex.ExitCode())
	default:
		return "did not start or finish cleanly"
	}
}

// suiteSummary renders the adapter summary at path for candidate within
// summaryLimit bytes. Missing, malformed, foreign, incomplete and interrupted
// summaries say so explicitly. Apart from the separator the text is ASCII
// with validated suite IDs, so it stays valid UTF-8.
func suiteSummary(path, candidate string, interrupted bool, runErr error) string {
	var b strings.Builder
	fmt.Fprintf(&b, "\nTrusted suite summary · candidate %s · adapter-reported outcomes from %s, never a verdict\n", candidate, summaryEnv)
	fmt.Fprintf(&b, "Test Runner command: %s\n", commandResult(interrupted, runErr))
	end := func(outcome string) string {
		b.WriteString("Outcome: " + outcome + "\n")
		b.WriteString(summaryFooter)
		return b.String()
	}
	if _, err := os.Lstat(path); errors.Is(err, fs.ErrNotExist) {
		return end("MISSING · the Test Runner adapter wrote no summary, so suite outcomes are unknown")
	}
	data, err := job.ReadRegular(path, summaryRead)
	if err != nil {
		return end("INCONCLUSIVE · the adapter summary is unreadable, not a regular file or over 65536 bytes")
	}
	var s adapterSummary
	if err := json.Unmarshal(data, &s); err != nil {
		return end("INCONCLUSIVE · the adapter summary cannot be parsed as the summary data and was ignored")
	}
	if s.Revision != candidate {
		return end("INCONCLUSIVE · the adapter summary describes another revision, not this candidate, and was ignored")
	}
	seen := map[string]bool{}
	counts := map[string]int{}
	var passed, failed, skipped int
	for i, x := range s.Suites {
		_, known := summaryOrder[x.Status]
		if !known || !suiteID.MatchString(x.ID) || seen[x.ID] || min(x.Passed, x.Failed, x.Skipped) < 0 || max(x.Passed, x.Failed, x.Skipped) > summaryCases {
			return end(fmt.Sprintf("INCONCLUSIVE · the adapter summary has an invalid or repeated suite entry at position %d and was ignored", i+1))
		}
		seen[x.ID] = true
		counts[x.Status]++
		passed, failed, skipped = passed+x.Passed, failed+x.Failed, skipped+x.Skipped
	}
	outcome := "COMPLETE · every suite the adapter selected reported an outcome"
	switch {
	case interrupted:
		outcome = "INCOMPLETE · the Test Runner command stopped before it finished, so the outcomes below are partial"
	case s.Complete == nil || !*s.Complete:
		outcome = "INCOMPLETE · the adapter did not mark the run complete, so the outcomes below are partial"
	case len(s.Suites) == 0:
		outcome = "INCONCLUSIVE · the adapter marked the run complete but reported no suites"
	}
	b.WriteString("Outcome: " + outcome + "\n")
	fmt.Fprintf(&b, "Totals · suites %d · passed %d · failed %d · timed_out %d · inconclusive %d · skipped %d · cases passed %d · failed %d · skipped %d\n",
		len(s.Suites), counts["passed"], counts["failed"], counts["timed_out"], counts["inconclusive"], counts["skipped"], passed, failed, skipped)
	suites := slices.Clone(s.Suites)
	slices.SortFunc(suites, func(x, y summarySuite) int {
		if d := summaryOrder[x.Status] - summaryOrder[y.Status]; d != 0 {
			return d
		}
		return strings.Compare(x.ID, y.ID)
	})
	for i, x := range suites {
		line := fmt.Sprintf("Suite %s · %s · passed %d · failed %d · skipped %d\n", x.ID, x.Status, x.Passed, x.Failed, x.Skipped)
		more := fmt.Sprintf("[... %d more suites not listed ...]\n", len(suites)-i)
		if b.Len()+len(line)+len(more)+len(summaryFooter) > summaryLimit {
			b.WriteString(more)
			break
		}
		b.WriteString(line)
	}
	b.WriteString(summaryFooter)
	return b.String()
}
