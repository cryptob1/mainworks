package runner

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"mainworks.local/v3/internal/ledger"
)

// TestEnvironmentFaultRetry runs a real interactive QA attempt whose trusted
// wrapper reports an environment fault: the preview could not serve the
// scenario's start page. The attempt releases as a plain retry — no attention
// hold, no recorded verdict — so the item is retried without being charged a
// QA block that waits for a person.
func TestEnvironmentFaultRetry(t *testing.T) {
	p, approved, candidate := guideFixture(t)
	ctx := t.Context()
	dir := interactiveWrapper(t, &p)
	const reason = "Environment fault: scenario guide start page did not load on the preview"
	setAnswer(t, dir, `{"revision":"REV","verdict":"blocked","reason":"`+reason+`","environment":true}`)
	a := ledger.Assignment{Work: ledger.Work{ID: 6400, Epoch: 1, Title: "Project guide layout", Criteria: "The guide page loads with documents", Stage: "validation", Base: approved, Candidate: candidate}}
	r := ledger.Result{Outcome: "retry"}
	err := p.interactiveQA(ctx, a, &r, nil)
	if err == nil {
		t.Fatal("an environment fault must stop the attempt")
	}
	if !strings.Contains(err.Error(), "environment fault") || !strings.Contains(err.Error(), "retried") {
		t.Fatalf("error %q", err)
	}
	if r.Outcome != "retry" || r.Attention != "" || (r.Interactive != nil && r.Interactive.Verdict != "") {
		t.Fatalf("an environment fault was charged as a hold: %+v", r)
	}

	// The free retry is capped: after two retries of this candidate the fault persists, so the
	// item holds for a person instead of cycling through the retry budget forever.
	setAnswer(t, dir, `{"revision":"REV","verdict":"blocked","reason":"`+reason+`","environment":true}`)
	capped := ledger.Assignment{Work: ledger.Work{ID: 6401, Epoch: 1, Title: "Project guide layout", Criteria: "The guide page loads with documents", Stage: "validation", Base: approved, Candidate: candidate}, PriorRetries: 2}
	r = ledger.Result{Outcome: "retry"}
	if err := p.interactiveQA(ctx, capped, &r, nil); err == nil || r.Outcome != "attention" {
		t.Fatalf("a repeated environment fault was retried again: %v %+v", err, r)
	}
	if !strings.Contains(r.Attention, "environment fault") || !strings.Contains(r.Attention, "mw qa-retry") {
		t.Fatalf("the capped hold lost its recovery wording: %q", r.Attention)
	}
	one := ledger.Assignment{Work: ledger.Work{ID: 6402, Epoch: 1, Title: "Project guide layout", Criteria: "The guide page loads with documents", Stage: "validation", Base: approved, Candidate: candidate}, PriorRetries: 1}
	r = ledger.Result{Outcome: "retry"}
	if err := p.interactiveQA(ctx, one, &r, nil); err == nil || r.Outcome != "retry" || r.Attention != "" {
		t.Fatalf("the first repeated fault must still retry free: %v %+v", err, r)
	}

	// Only the fixed wording passes. Anything else with the environment flag is
	// an ordinary blocked verdict and holds for a person as before.
	for _, bad := range []string{
		`{"revision":"REV","verdict":"blocked","reason":"Environment fault: scenario Guide start page did not load on the preview","environment":true}`,
		`{"revision":"REV","verdict":"blocked","reason":"Environment fault: scenario guide start page did not load on the preview. The page showed Acme","environment":true}`,
		`{"revision":"REV","verdict":"blocked","reason":"Environment fault: scenario guide start page did not load on the preview"}`,
		`{"revision":"OTHER","verdict":"blocked","reason":"` + reason + `","environment":true}`,
	} {
		setAnswer(t, dir, bad)
		r = ledger.Result{Outcome: "retry"}
		if err := p.interactiveQA(ctx, a, &r, nil); err == nil || r.Outcome != "attention" {
			t.Fatalf("unrecognized environment wording was retried: %v %+v", err, r)
		}
	}

	// The verdict reader accepts exactly the fixed reason for this candidate.
	file := filepath.Join(t.TempDir(), "result.json")
	write := func(body string) {
		t.Helper()
		if err := os.WriteFile(file, []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
	}
	write(`{"revision":"c1","verdict":"blocked","reason":"` + reason + `","environment":true}`)
	if !envFaultVerdict(file, "c1") {
		t.Fatal("the fixed environment fault was not recognized")
	}
	// A --path wrapper or a launcher that never announced an origin names no scenario.
	write(`{"revision":"c1","verdict":"blocked","reason":"Environment fault: start page did not load on the preview","environment":true}`)
	if !envFaultVerdict(file, "c1") {
		t.Fatal("the generic environment fault was not recognized")
	}
	write(`{"revision":"c1","verdict":"blocked","reason":"` + reason + `"}`)
	if envFaultVerdict(file, "c1") {
		t.Fatal("a blocked verdict without the flag is no environment fault")
	}
	write(`{"revision":"c1","verdict":"pass","reason":"fine","environment":true}`)
	if envFaultVerdict(file, "c1") {
		t.Fatal("a pass is no environment fault")
	}
	if envFaultVerdict(filepath.Join(dir, "missing.json"), "c1") {
		t.Fatal("a missing result is no environment fault")
	}
}
