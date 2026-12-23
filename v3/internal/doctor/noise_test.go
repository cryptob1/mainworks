package doctor

import (
	"slices"
	"strings"
	"testing"
	"time"

	"mainworks.local/v3/internal/ledger"
)

// #5989, #6042, #6056 and #6116: a passing Go test logs a JSON decode message
// before the real failing node test. Only the failing test's evidence groups
// the incident. The DNS fault and the sandbox namespace fault stay apart,
// genuine repeats on one host share one investigation, another host never
// merges, and a genuine JSON failure in a failing test still groups by test.
// #6042 names the same failed file as #5989 but its truncated log proves no
// DNS failure: it never joins the network incident or reads as network.
func TestPassingNoiseKeepsUnrelatedFailuresApart(t *testing.T) {
	const noise = "=== RUN   TestTestLaneExtensionValidation\n" +
		"    testlanes_test.go:108: fraction json: cannot unmarshal number 2.5 into Go struct field .TestLanes of type int\n" +
		"--- PASS: TestTestLaneExtensionValidation (0.00s)\nPASS\nok  \tmainworks.local/v3/cmd/mw\t0.41s\n"
	const file = "tests/e2e-hard-math-smoke-pinned.test.ts"
	network := "# Subtest: " + file + "\nnot ok 4 - " + file + "\n  ---\n  error: 'getaddrinfo EAI_AGAIN files.pythonhosted.org'\n  ...\n"
	truncated := "# Subtest: " + file + "\nnot ok 4 - " + file + "\n  ---\n  duration_ms: 300012\n"
	namespace := "# Subtest: tests/browser-check-skips-overloaded-host.test.ts\nnot ok 7 - tests/browser-check-skips-overloaded-host.test.ts\n" +
		"  ---\n  error: 'bwrap: Creating new namespace failed: nesting depth or /proc/sys/user/max_user_namespaces exceeded (ENOSPC)'\n  ...\n"
	decode := "--- FAIL: TestDecodeLanes (0.00s)\n    decode_test.go:31: json: cannot unmarshal number 2.5 into Go struct field .Lanes of type int\nFAIL\n"
	now := time.Now()
	var st ledger.State
	add := func(id int64, failures int, host, failing string) {
		st.Work = append(st.Work, ledger.Work{ID: id, Stage: "rework", Epoch: 1, Failures: failures, Updated: now, Machine: "build-9"})
		st.Events = append(st.Events,
			ledger.Event{WorkID: id, Actor: "Builder", Action: "assigned", Stage: "verifying", Detail: "Assignment 1 · " + host + " · Reserved alias x"},
			ledger.Event{WorkID: id, Actor: "Test Runner", Action: "failed", Stage: "verifying",
				Detail: "Test Runner · " + host + " · 9m12s · base b1 · submission · candidate\n" + noise + failing})
	}
	causes := func() map[string][]int64 {
		out := map[string][]int64{}
		for _, inc := range Triage(st, now, 2) {
			out[inc.Cause] = inc.Affected
		}
		return out
	}
	add(5989, 1, "runner-1", network)
	add(6042, 2, "runner-1", truncated)
	add(6056, 1, "runner-1", namespace)
	add(6116, 1, "runner-1", namespace)
	got := causes()
	if len(got) != 3 || !slices.Equal(got["infra:network@runner-1"], []int64{5989}) || !slices.Equal(got["infra:namespace@runner-1"], []int64{6056, 6116}) ||
		!slices.Equal(got["unrecognized|test:"+file], []int64{6042}) {
		t.Fatal("passing output grouped unrelated failures, or a file name implied a cause:", got)
	}
	for cause, ids := range got {
		if slices.Contains(ids, 6042) && (strings.Contains(cause, "network") || strings.Contains(cause, "infra")) {
			t.Fatal("the truncated repeat was labelled with a cause its log does not show:", cause)
		}
	}
	// A genuine repeat of the DNS fault on the same host shares the incident.
	add(6043, 1, "runner-1", network)
	if got = causes(); !slices.Equal(got["infra:network@runner-1"], []int64{5989, 6043}) {
		t.Fatal("a genuine repeat on one host did not share the investigation:", got)
	}
	add(6200, 1, "runner-2", network)
	if got = causes(); len(got) != 4 || !slices.Equal(got["infra:network@runner-2"], []int64{6200}) {
		t.Fatal("the same fault on another host merged:", got)
	}
	add(6300, 2, "runner-1", decode)
	add(6301, 2, "runner-1", decode)
	if got = causes(); len(got) != 5 || !slices.Equal(got["response format|test:TestDecodeLanes"], []int64{6300, 6301}) {
		t.Fatal("a genuine JSON failure did not group by its failing test:", got)
	}
}
