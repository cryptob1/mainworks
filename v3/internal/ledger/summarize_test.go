package ledger

import (
	"fmt"
	"strings"
	"testing"

	"mainworks.local/v3/internal/diagnose"
)

const summarySecret = "token=sk-SECRETVALUE123456 /home/operator/private/key.pem operator@example.com"

// historyEvents builds a large mixed history: many failures and retries with
// both repeated and unique runner output, plus other actions with detail.
func historyEvents(n int) []Event {
	details := []func(i int) string{
		func(i int) string {
			var b strings.Builder
			b.WriteString("Test Runner · verify\n" + summarySecret + "\n")
			for t := 0; t < i%7+1; t++ {
				fmt.Fprintf(&b, "--- FAIL: TestCase%d_%d (0.00s)\n    case_test.go:%d: got %d, want %d\n", t, i, t+10, t, t+1)
			}
			b.WriteString("FAIL\n")
			return b.String()
		},
		func(int) string { return "context deadline exceeded " + summarySecret },
		func(int) string { return "bwrap: setting up uid map: Permission denied\n" + summarySecret },
		func(i int) string { return fmt.Sprintf("Review finding %d: %s", i, summarySecret) },
		func(int) string { return "src/app.ts(3,1): error TS2304: Cannot find name 'x'.\n" + summarySecret },
		func(int) string { return "Interactive QA · blocked · " + summarySecret },
		func(int) string { return strings.Repeat("noise line "+summarySecret+"\n", 200) },
	}
	actors := []string{"Test Runner", "Builder", "Validator", "Code Reviewer", "Validator", "Deployer", "Unknown"}
	stages := []string{"rework", "queued", "released", "rework", "validation", "merged", "rework"}
	actions := []string{"failed", "retry", "failed", "failed", "retry", "passed", "assigned"}
	events := make([]Event, n)
	for i := range events {
		k := i % len(details)
		events[i] = Event{
			ID: int64(i + 1), WorkID: int64(i%40 + 1),
			Actor: actors[(i/len(details))%len(actors)], Action: actions[(i/3)%len(actions)],
			Stage: stages[(i/5)%len(stages)], Detail: details[k](i % 50),
		}
	}
	return events
}

func TestSummarizeParityWithSerialSentence(t *testing.T) {
	for _, workers := range []int{0, 1, 2, summaryWorkers, 64} {
		events := historyEvents(3000)
		want := make([]string, len(events))
		failures := 0
		for i, e := range events {
			want[i] = diagnose.Sentence(e.Actor, e.Action, e.Stage, e.Detail)
			if e.Action == "failed" || e.Action == "retry" {
				failures++
			}
		}
		if failures < 1000 {
			t.Fatalf("fixture has only %d failures or retries", failures)
		}
		summarize(events, workers)
		for i, e := range events {
			if e.ID != int64(i+1) {
				t.Fatalf("workers %d: order changed at %d: id %d", workers, i, e.ID)
			}
			if e.Summary != want[i] {
				t.Fatalf("workers %d: event %d summary %q, want %q", workers, e.ID, e.Summary, want[i])
			}
			if (e.Action == "failed" || e.Action == "retry") && e.Summary == "" {
				t.Fatalf("workers %d: event %d has no summary", workers, e.ID)
			}
		}
	}
}

func TestSummarizeKeepsSharedEventsPrivate(t *testing.T) {
	events := historyEvents(2000)
	summarize(events, summaryWorkers)
	for _, e := range events {
		if e.Detail != "" {
			t.Fatalf("event %d kept raw detail", e.ID)
		}
		for _, leak := range []string{"sk-", "SECRETVALUE", "/home", "key.pem", "example.com", "TestCase", "case_test.go", "noise line", "Review finding"} {
			if strings.Contains(e.Summary, leak) {
				t.Fatalf("event %d summary leaks %q: %q", e.ID, leak, e.Summary)
			}
		}
	}
}

func TestSummarizeIsFreshPerCall(t *testing.T) {
	first := []Event{{ID: 1, Actor: "Test Runner", Action: "failed", Stage: "rework", Detail: "context deadline exceeded"}}
	summarize(first, summaryWorkers)
	second := []Event{{ID: 1, Actor: "Test Runner", Action: "failed", Stage: "rework", Detail: "src/app.ts(3,1): error TS2304: x"}}
	summarize(second, summaryWorkers)
	if first[0].Summary == second[0].Summary {
		t.Fatalf("summaries must follow the current detail: %q", second[0].Summary)
	}
	if want := diagnose.Sentence("Test Runner", "failed", "rework", "src/app.ts(3,1): error TS2304: x"); second[0].Summary != want {
		t.Fatalf("summary %q, want %q", second[0].Summary, want)
	}
	empty := []Event{}
	summarize(empty, summaryWorkers)
	other := []Event{{ID: 2, Action: "passed", Summary: "stale", Detail: "x"}}
	summarize(other, summaryWorkers)
	if other[0].Summary != "" || other[0].Detail != "" {
		t.Fatalf("non-failure event kept %+v", other[0])
	}
}

func TestSummarizeConflictEvents(t *testing.T) {
	events := []Event{
		{ID: 1, Actor: "Coordinator", Action: "conflict", Stage: "rework", Detail: ConflictReason("5fd59b9", "87a1d44", []string{"/home/operator/private/key.pem"})},
		{ID: 2, Actor: "Test Runner", Action: "conflict", Stage: "rework", Detail: "main conflicts with " + summarySecret},
	}
	summarize(events, summaryWorkers)
	want := []string{
		"A check failed because the change conflicted with main; a Builder will rework the change.",
		"Testing failed because the change conflicted with main; a Builder will rework the change.",
	}
	for i, e := range events {
		if e.Detail != "" {
			t.Fatalf("event %d kept raw detail: %q", e.ID, e.Detail)
		}
		if e.Summary != want[i] {
			t.Fatalf("event %d summary %q, want %q", e.ID, e.Summary, want[i])
		}
	}
}
