package runner

import (
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"mainworks.local/v3/internal/doctor"
	"mainworks.local/v3/internal/ledger"
)

const feedbackFixture = "Candidate gate failed e2e:sample-browser\n  e2e:sample-browser: failed at step 3 fixture-card AC-2: exit 1 | output: private tail"

func TestDoctorFeedbackChainStopsAcrossLoops(t *testing.T) {
	for _, reply := range []string{doctorFeedbackReply, gateReply} {
		t.Run(reply[:10], func(t *testing.T) {
			ctx, s, p, dir := doctorSetup(t)
			doctorScript(t, dir, doctorFeedbackReply)
			root := doctorFailing(t, ctx, s, "original", doctorHelper)
			id := doctorFeedbackFirst(t, ctx, s, p, root, time.Now())
			for range 3 {
				doctorToStage(t, ctx, s, id, "queued")
				doctorStep(t, ctx, s, id, ledger.Result{Outcome: "failed", Detail: doctorFeedbackOwnFailure})
			}
			w := doctorPreviewW(t, ctx, s, id)
			if !w.Parked() || w.FailedGate != "review" {
				t.Fatal("expected a parked test failure with a review queue fence", w)
			}
			doctorScript(t, dir, reply)
			st, inc := doctorIncidentFor(t, ctx, s, id)
			var wg sync.WaitGroup
			var histories [3]doctor.History
			var errs [3]error
			for i := range histories {
				wg.Add(1)
				go func(i int) {
					defer wg.Done()
					errs[i] = p.doctorIncident(ctx, s, &histories[i], st, inc, time.Now())
				}(i)
			}
			wg.Wait()
			decisions := 0
			for i, err := range errs {
				if errors.Is(err, ErrDoctorSkip) {
					continue
				}
				if err != nil {
					t.Fatal(err)
				}
				r := doctorFeedbackRecord(t, &histories[i], inc.Key)
				if r.Outcome != doctor.OutcomeEscalated || r.Attempts != 1 || r.Resolved == nil ||
					!strings.Contains(r.Note, fmt.Sprintf("source #%d", root.ID)) || !strings.Contains(r.Note, "Test Runner / verifying") {
					t.Fatal("missing private escalation", r)
				}
				decisions++
			}
			st, inc = doctorIncidentFor(t, ctx, s, id)
			if err := p.doctorIncident(ctx, s, &doctor.History{}, st, inc, time.Now().Add(24*time.Hour)); !errors.Is(err, ErrDoctorSkip) {
				t.Fatal("restart reopened escalation", err)
			}
			after := doctorPreviewW(t, ctx, s, id)
			if decisions != 1 || len(doctorRequests(t, dir)) != 2 || len(st.Work) != 2 || !after.Parked() ||
				after.Failures != w.Failures || after.Reason != w.Reason || after.Stage != w.Stage || !after.LeadEscalated {
				t.Fatal("recursive dispatch or lost failure", decisions, after)
			}
			// An unrelated item with identical display text still gets feedback.
			other := doctorFailing(t, ctx, s, w.Title, strings.ReplaceAll(doctorHelper, "TestHelper", "TestSeparate"))
			doctorScript(t, dir, doctorFeedbackReply)
			if err := p.RequestDoctor(ctx, s, other.ID, other.Epoch); err != nil {
				t.Fatal(err)
			}
			if ids, err := s.Goal(ctx, doctorFeedbackGoal(other)); err != nil || len(ids) != 1 {
				t.Fatal("same-title work was suppressed", ids, err)
			}
		})
	}
}

func TestDoctorFeedbackLegacyChainReusesLiveLink(t *testing.T) {
	ctx, s, p, dir := doctorSetup(t)
	doctorScript(t, dir, doctorFeedbackReply)
	root := doctorFailing(t, ctx, s, "original", doctorHelper)
	id := doctorFeedbackFirst(t, ctx, s, p, root, time.Now())
	// Replay two more historical plans without any local Doctor history.
	for i := range 2 {
		for range 3 {
			doctorToStage(t, ctx, s, id, "queued")
			doctorStep(t, ctx, s, id, ledger.Result{Outcome: "failed", Detail: fmt.Sprintf("--- FAIL: TestFixture%d\nmissing card", i)})
		}
		w := doctorPreviewW(t, ctx, s, id)
		ids, err := s.Plan(ctx, doctorFeedbackGoal(w), []ledger.Brief{{Title: "historical plan", Criteria: "restore fixture"}})
		if err != nil {
			t.Fatal(err)
		}
		if i == 1 {
			st, inc := doctorIncidentFor(t, ctx, s, id)
			if err := p.doctorIncident(ctx, s, &doctor.History{}, st, inc, time.Now()); !errors.Is(err, ErrDoctorSkip) {
				t.Fatal("did not wait for existing plan", err)
			}
			if len(doctorRequests(t, dir)) != 1 {
				t.Fatal("paid for a pending repair")
			}
			doctorLive(t, ctx, s, ids[0])
			if err := p.RequestDoctor(ctx, s, id, w.Epoch); err != nil {
				t.Fatal(err)
			}
			got := doctorPreviewW(t, ctx, s, id)
			if got.Failures != 2 || !got.LeadReviewed || got.Stage != "rework" || len(doctorRequests(t, dir)) != 2 {
				t.Fatal("expected one guarded retry", got)
			}
			if n, err := s.DoctorResumes(ctx, doctor.IncidentCode(inc.Key)); err != nil || n != 1 {
				t.Fatal("resume budget", n, err)
			}
		}
		id = ids[0]
	}
}

func TestDoctorFeedbackCandidateGateEscalation(t *testing.T) {
	ctx, s, p, dir := doctorSetup(t)
	doctorScript(t, dir, doctorFeedbackReply)
	root := doctorFailing(t, ctx, s, "original", doctorHelper)
	id := doctorFeedbackFirst(t, ctx, s, p, root, time.Now())
	for range 3 {
		doctorToStage(t, ctx, s, id, "validation")
		doctorStep(t, ctx, s, id, ledger.Result{Outcome: "failed", Candidate: "c", Detail: feedbackFixture})
	}
	st, inc := doctorIncidentFor(t, ctx, s, id)
	h := &doctor.History{}
	if err := p.doctorIncident(ctx, s, h, st, inc, time.Now()); err != nil {
		t.Fatal(err)
	}
	r := doctorFeedbackRecord(t, h, inc.Key)
	if r.Outcome != doctor.OutcomeEscalated || !strings.Contains(r.Note, "e2e:sample-browser step 3 fixture-card AC-2") || !strings.Contains(r.Note, "rebase the wrapper change") {
		t.Fatal("lost gate or findings", r)
	}
}
