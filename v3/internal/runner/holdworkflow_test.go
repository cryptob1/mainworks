package runner

// End to end: a real blocked wrapper verdict naming the mapped fixture
// assertions travels through interactiveQA, holdForPerson, Finish and the
// shared dashboard. The dashboard publishes the trusted bounded code that
// the runner derived against the recorded Test Runner receipts; prose
// behind the same prefix gets no code at all.

import (
	"strconv"
	"strings"
	"testing"

	"mainworks.local/v3/internal/ledger"
	"mainworks.local/v3/internal/pgtest"
)

func TestHoldBlockedWorkflowCode(t *testing.T) {
	url := pgtest.URL(t)
	p, key := fixture(t)
	ctx := t.Context()
	dir := interactiveWrapper(t, &p)
	p.InteractivePaths = []string{"web/"}
	p.Builder = `mkdir -p web
printf '%s' "$MW_TITLE" > web/app.js
git add web/app.js
git -c user.email=builder@localhost -c user.name=Builder commit -qm "$MW_TITLE"`
	// A Test Runner pass records the trusted receipts this work item holds.
	p.TestFlows = map[string]TestFlow{"proof-journey": {Suites: []string{"proof-suite"}}}
	p.TestRunner = `printf '{"revision":"%s","suites":[{"id":"proof-suite","status":"passed","cases":2,"assertions":["desktop-check","full-flow-check"]}]}' "$MW_REVISION" > "$MW_SUITE_RESULTS"`
	p.Review, p.Validate = "true", "true"
	s, err := ledger.Open(ctx, url, key)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	w, err := s.Create(ctx, "Invoice download button", "The download button saves the invoice", 1, 0)
	if err != nil {
		t.Fatal(err)
	}
	reason := "Automated proof is missing for mapped fixture assertions: proof-journey proof-suite desktop-check, proof-journey proof-suite full-flow-check"
	setAnswer(t, dir, `{"revision":"REV","verdict":"blocked","reason":`+strconv.Quote(reason)+`}`)
	for _, want := range []string{"passed", "passed", "passed", "attention"} {
		r, err := p.Step(ctx, s, w.ID)
		if err != nil || r.Outcome != want {
			t.Fatalf("%s: %+v %v", want, r, err)
		}
	}
	held, err := s.Preview(ctx, w.ID)
	if err != nil || held.Stage != "validation" || held.Attention == "" {
		t.Fatalf("%v %+v", err, held)
	}
	// The private attention keeps the exact recovery command for operators.
	if !strings.Contains(held.Attention, "mw qa-retry") {
		t.Fatal("the private hold lost the operator guidance", held.Attention)
	}
	// The recorded attempt carries the trusted bounded code beside the raw reason.
	state, err := s.State(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var stop ledger.Event
	for _, e := range state.Events {
		if e.WorkID == w.ID && e.Action == "attention" {
			stop = e
		}
	}
	code := "the automated proof for the mapped fixture checks is missing: proof-journey proof-suite"
	if stop.Interactive == nil || stop.Interactive.Reason != reason || stop.Interactive.Code != code {
		t.Fatalf("the run recorded no trusted code: %+v", stop.Interactive)
	}
	// The shared view publishes the trusted code naming the missing checks,
	// never the raw reason, its command or the epoch guidance.
	shared, _, err := s.Dashboard(ctx, false, "")
	if err != nil {
		t.Fatal(err)
	}
	for _, sw := range shared.Work {
		if sw.ID != w.ID {
			continue
		}
		if sw.Hold == nil || sw.Hold.Code != code {
			t.Fatal("the trusted code did not reach the shared view", sw.Hold)
		}
		pub := sw.Attention
		if !strings.Contains(pub, code) || strings.Contains(pub, "the check asked for more evidence") {
			t.Fatal("the shared hold does not name the missing checks", pub)
		}
		for _, banned := range []string{"qa-retry", "Inspect the private log", "'what changed'", "desktop-check", "full-flow-check"} {
			if strings.Contains(pub, banned) {
				t.Fatal("the shared hold leaked private guidance or a model-written assertion name", banned, pub)
			}
		}
	}
	// The requested end-to-end case: the same recognized flow and suite with
	// an unlisted synthetic assertion in place of the prose. The pair code
	// still publishes (a receipt fact); the model-supplied marker never does.
	if err = s.ResolveAttention(ctx, w.ID, held.Epoch, "Reblocked with an unlisted assertion"); err != nil {
		t.Fatal(err)
	}
	markerReason := "Automated proof is missing for mapped fixture assertions: proof-journey proof-suite SYNTHETIC-MARKER-zz86"
	setAnswer(t, dir, `{"revision":"REV","verdict":"blocked","reason":`+strconv.Quote(markerReason)+`}`)
	r, err := p.Step(ctx, s, w.ID)
	if err != nil || r.Outcome != "attention" {
		t.Fatalf("validation did not block on the unlisted assertion: %+v %v", r, err)
	}
	state, err = s.State(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range state.Events {
		if e.WorkID == w.ID && e.Action == "attention" {
			stop = e
		}
	}
	if stop.Interactive == nil || stop.Interactive.Reason != markerReason || stop.Interactive.Code != code {
		t.Fatalf("the unlisted-assertion run recorded the wrong code: %+v", stop.Interactive)
	}
	shared, _, err = s.Dashboard(ctx, false, "")
	if err != nil {
		t.Fatal(err)
	}
	for _, sw := range shared.Work {
		if sw.ID != w.ID {
			continue
		}
		if sw.Hold == nil || sw.Hold.Code != code {
			t.Fatal("the pair code did not reach the shared view", sw.Hold)
		}
		pub := sw.Attention
		if !strings.Contains(pub, "proof-journey proof-suite") || !strings.Contains(pub, "Nothing was approved") {
			t.Fatal("the shared hold lost its useful explanation", pub)
		}
		if strings.Contains(pub, "SYNTHETIC-MARKER-zz86") {
			t.Fatal("the model-supplied assertion name reached the shared view", pub)
		}
	}
	// The same workflow with prose behind the trusted prefix gets no code:
	// the names are not triples the receipts hold, so nothing publishes.
	if held, err = s.Preview(ctx, w.ID); err != nil {
		t.Fatal(err)
	}
	if err = s.ResolveAttention(ctx, w.ID, held.Epoch, "Reblocked with prose"); err != nil {
		t.Fatal(err)
	}
	setAnswer(t, dir, `{"revision":"REV","verdict":"blocked","reason":"Automated proof is missing for mapped fixture assertions: private campaign Acme password hunter2"}`)
	r, err = p.Step(ctx, s, w.ID)
	if err != nil || r.Outcome != "attention" {
		t.Fatalf("validation did not block again: %+v %v", r, err)
	}
	shared, _, err = s.Dashboard(ctx, false, "")
	if err != nil {
		t.Fatal(err)
	}
	for _, sw := range shared.Work {
		if sw.ID != w.ID {
			continue
		}
		if sw.Hold == nil || sw.Hold.Code != "" {
			t.Fatal("prose produced a code", sw.Hold)
		}
		pub := sw.Attention
		if !strings.Contains(pub, "the check asked for more evidence") {
			t.Fatal("the prose hold did not keep the generic sentence", pub)
		}
		for _, banned := range []string{"hunter2", "Acme", "campaign"} {
			if strings.Contains(pub, banned) {
				t.Fatal("the prose reached the shared view", banned, pub)
			}
		}
	}
}
