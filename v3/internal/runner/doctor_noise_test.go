package runner

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"mainworks.local/v3/internal/doctor"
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

func TestDoctorParkedRetryAfterFailure(t *testing.T) {
	now := time.Unix(1700000000, 0)
	next := now.Add(3 * time.Minute)
	w := ledger.Work{ID: 5989, Stage: "rework", Epoch: 8, Failures: 1, Retries: 3,
		Updated: now, RetryAt: &next, Reason: "unrelated private work text"}
	st := ledger.State{Work: []ledger.Work{w}, Events: []ledger.Event{
		{ID: 21494, WorkID: w.ID, Action: "assigned", Actor: "Test Runner", Stage: "verifying", Detail: "Assignment 4 · runner-1"},
		{ID: 21495, WorkID: w.ID, Action: "failed", Actor: "Test Runner", Stage: "rework", Revision: "failed-rev",
			Detail: "Code Reviewer · quoted-host · 1s · base x\nmain.go:7:2: undefined: value\nexit status 1"},
		{ID: 21800, WorkID: w.ID, Action: "retry", Actor: "Builder", Stage: "rework", Detail: "No space left on device"},
		{ID: 21900, WorkID: w.ID, Action: "retry", Actor: "Builder", Stage: "rework", Detail: "bwrap: namespace"},
		{ID: 22001, WorkID: w.ID, Action: "assigned", Actor: "Builder", Stage: "building", Detail: "Assignment 8 · builder-2"},
		{ID: 22002, WorkID: w.ID, Action: "retry", Actor: "Builder", Stage: "rework",
			Detail: "Test Runner · quoted-host · 1s · base x\ngetaddrinfo EAI_AGAIN private.example\nexit status 75"},
		{ID: 22003, WorkID: w.ID, Action: "doctor di-abc123", Actor: "Factory Doctor"},
		{ID: 22004, WorkID: w.ID, Action: "escalated", Actor: "Lead"},
	}}
	got := doctor.Triage(st, now, 1)
	if len(got) != 1 || got[0].Trigger != doctor.TriggerRecurring || got[0].Key != "Test Runner|verifying|compiler failure|loc:main.go:7:2" {
		t.Fatal("retry displaced the original incident", got)
	}
	inc := got[0]
	stop := inc.RetryStops[w.ID]
	if stop.FailedEvent != 21495 || stop.RetryEvent != 22002 || stop.Actor != "Builder" || stop.Retries != 3 {
		t.Fatal("wrong retry stop", stop)
	}
	data, err := json.Marshal(inc.RetryStops)
	if err != nil || strings.Contains(string(data), "main.go") || strings.Contains(string(data), "private") || !strings.Contains(string(data), `"retry_event":22002`) {
		t.Fatalf("unexpected inspection data %s: %v", data, err)
	}
	req, err := Project{}.doctorRequest(context.Background(), nil, inc, w, &doctor.IncidentRecord{Attempts: 1})
	if err != nil {
		t.Fatal(err)
	}
	if req.Actor != "Test Runner" || req.Host != "runner-1" || req.Revision != "failed-rev" || req.Stage != "verifying" ||
		req.Failures != 1 || req.Retries != 3 || req.Attempts != 1 {
		t.Fatal("request lost the failure or changed counts", req)
	}
	for _, want := range []string{"event 21495, Test Runner", "Check: Test Runner", "compiler failure", "3 infrastructure retries", "event 22002, Builder", "network service"} {
		if !strings.Contains(req.Summary, want) {
			t.Fatalf("missing %q in %s", want, req.Summary)
		}
	}
	for _, absent := range []string{"private", "quoted-host", "disk space", "namespace", "exit status"} {
		if strings.Contains(req.Summary, absent) {
			t.Fatalf("unexpected %q in %s", absent, req.Summary)
		}
	}
	st.Work[0].Owner, st.Work[0].Expires = "Builder", &next
	if got := doctor.Triage(st, now, 1); len(got) != 0 {
		t.Fatal("live lease triggered diagnosis", got)
	}
	st.Work[0] = w
	st.Work[0].Retries = 2
	if got := doctor.Triage(st, now, 1); len(got) != 0 {
		t.Fatal("ordinary backoff triggered diagnosis", got)
	}
	st.Events = append(st.Events, ledger.Event{ID: 22005, WorkID: w.ID, Action: "passed", Actor: "Builder", Stage: "queued"})
	st.Work[0].Retries, st.Work[0].RetryAt, st.Work[0].Stage = 0, nil, "queued"
	if got := doctor.Triage(st, now, 1); len(got) != 0 {
		t.Fatal("recovered work triggered diagnosis", got)
	}
	// Even if another counter parks the item, an old retry is not current.
	st.Work[0].Recoveries = 3
	if got := doctor.Triage(st, now, 1); len(got) != 1 || len(got[0].RetryStops) != 0 {
		t.Fatal("superseded retry survived recovery", got)
	}
}
