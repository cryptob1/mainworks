package runner

import (
	"context"
	"strings"
	"testing"

	"mainworks.local/v3/internal/ledger"
)

const doctorNoiseLog = "Test Runner · runner-1 · 9m12s · base b1 · submission · candidate\n" +
	"=== RUN   TestTestLaneExtensionValidation\n" +
	"    testlanes_test.go:108: fraction json: cannot unmarshal number 2.5 into Go struct field .TestLanes of type int\n" +
	"--- PASS: TestTestLaneExtensionValidation (0.00s)\nPASS\nok  \tmainworks.local/v3/cmd/mw\t0.41s\n" +
	"# Subtest: tests/e2e-hard-math-smoke-pinned.test.ts\nnot ok 4 - tests/e2e-hard-math-smoke-pinned.test.ts\n  ---\n"

// #5989 and #6042: the doctor's private request, which the Lead reads too,
// summarizes the failing test, never a passing test's JSON log, and quotes
// no host from the failure. A truncated repeat names its file but no network
// fault. Building the request changes no failure or retry count and
// authorizes nothing.
func TestDoctorRequestIgnoresPassingNoise(t *testing.T) {
	for _, c := range []struct {
		id           int64
		tail         string
		want, absent []string
	}{
		{5989, "  error: 'getaddrinfo EAI_AGAIN files.pythonhosted.org'\n  ...\n",
			[]string{"Diagnosis: infrastructure failure\n", "Infrastructure: the host could not resolve or reach a network service",
				"Failing test: tests/e2e-hard-math-smoke-pinned.test.ts\n"},
			[]string{"response format", "testlanes_test.go", "pythonhosted", "EAI_AGAIN"}},
		{6042, "  duration_ms: 300012\n",
			[]string{"Diagnosis: not recognized", "Failing test: tests/e2e-hard-math-smoke-pinned.test.ts\n"},
			[]string{"response format", "testlanes_test.go", "network", "Infrastructure:"}},
	} {
		w := ledger.Work{ID: c.id, Stage: "rework", Epoch: 2, Failures: 1, Reason: doctorNoiseLog + c.tail}
		req, err := Project{}.DoctorRequestFor(context.Background(), nil, w, 0)
		if err != nil {
			t.Fatal(err)
		}
		for _, want := range c.want {
			if !strings.Contains(req.Summary, want) {
				t.Fatalf("%d: missing %q in\n%s", c.id, want, req.Summary)
			}
		}
		for _, absent := range c.absent {
			if strings.Contains(req.Summary, absent) {
				t.Fatalf("%d: unexpected %q in\n%s", c.id, absent, req.Summary)
			}
		}
		if req.Failures != 1 || req.Retries != 0 || req.Attempts != 0 {
			t.Fatalf("building a request changed counts: %+v", req)
		}
	}
}
