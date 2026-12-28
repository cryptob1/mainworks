package runner

import (
	"path/filepath"
	"strings"
	"testing"
	"time"

	"mainworks.local/v3/internal/doctor"
	"mainworks.local/v3/internal/ledger"
)

const gateExample = "Candidate gate failed e2e:knowledge-and-guides\n  e2e:knowledge-and-guides: failed at step 2 knowledge-card-mainworks AC-1: exit 1 | output: private tail"
const gateTitle = "Repair knowledge-and-guides step 2 knowledge-card-mainworks AC-1"
const gateReply = `{"action":"repair","code":"gate-fix","diagnosis":"shared check","repair_title":"Correct the card","repair_criteria":"Exercise the failing check"}`

func TestDoctorSharedCandidateGate(t *testing.T) {
	ctx, s, p, dir := doctorSetup(t)
	doctorScript(t, dir, gateReply)
	create := func(title string) int64 {
		w, err := s.Create(ctx, title, "criteria", 1, 0)
		if err != nil {
			t.Fatal(err)
		}
		return w.ID
	}
	fail := func(id int64, detail string) {
		doctorToStage(t, ctx, s, id, "validation")
		doctorStep(t, ctx, s, id, ledger.Result{Outcome: "failed", Candidate: "c", Detail: detail})
	}
	var ids []int64
	for i := 0; i < 10; i++ {
		id := create("affected")
		ids = append(ids, id)
		fail(id, gateExample)
		if i < 3 {
			fail(id, gateExample)
		}
		if i < 2 {
			fail(id, gateExample)
		}
	}
	fail(create("different"), strings.ReplaceAll(gateExample, "AC-1", "AC-10"))
	fail(create("noise"), "=== RUN   TestNoise\n"+gateExample+"\n--- PASS: TestNoise (0.1s)\nexit status 1")
	fail(create("timeout"), "context deadline exceeded")
	repair := create(gateTitle)
	st, inc := doctorIncidentFor(t, ctx, s, ids[0])
	if inc.Gate == nil || inc.Gate.Failures != 15 || len(inc.Affected) != 10 || inc.Gate.Repair != repair || inc.Gate.Owner != "Builder" {
		t.Fatalf("wrong shared incident: %+v %+v", inc, inc.Gate)
	}
	st.DoctorScope += "other"
	if doctor.Triage(st, time.Now(), 1)[0].Key == inc.Key {
		t.Fatal("project scope missing")
	}
	doctorPasses(t, ctx, s, p, 3)
	p.DoctorDir = filepath.Join(dir, "restart")
	doctorPasses(t, ctx, s, p, 2)
	if len(doctorRequests(t, dir)) != 0 || doctorBriefs(t, ctx, s, "Correct the card") != 0 {
		t.Fatal("existing repair bought another investigation")
	}
	doctorLive(t, ctx, s, repair)
	doctorPasses(t, ctx, s, p, 3)
	p.DoctorDir = filepath.Join(dir, "another")
	doctorPasses(t, ctx, s, p, 2)
	pilot := doctorPreviewW(t, ctx, s, ids[0])
	if pilot.Stage != "rework" || pilot.Failures != 2 || !pilot.LeadReviewed || !doctorPreviewW(t, ctx, s, ids[1]).Parked() {
		t.Fatal("expected one guarded retry", pilot)
	}
	fail(pilot.ID, strings.ReplaceAll(gateExample, "AC-1", "AC-2"))
	doctorPasses(t, ctx, s, p, 2)
	if !doctorPreviewW(t, ctx, s, pilot.ID).Parked() || !doctorPreviewW(t, ctx, s, ids[1]).Parked() {
		t.Fatal("changed cause reused the pilot")
	}
}

func TestDoctorGateCommissionAndStale(t *testing.T) {
	for _, mode := range []string{"new", "stale", "owned"} {
		t.Run(mode, func(t *testing.T) {
			ctx, s, p, dir := doctorSetup(t)
			doctorScript(t, dir, gateReply)
			if mode == "stale" {
				r, err := s.Create(ctx, gateTitle, "criteria", 1, 0)
				if err != nil {
					t.Fatal(err)
				}
				doctorLive(t, ctx, s, r.ID)
			}
			if mode == "owned" {
				p.LeadFollowUp = "lead"
			}
			for i := 0; i < 2; i++ {
				w, err := s.Create(ctx, "target", "criteria", 1, 0)
				if err != nil {
					t.Fatal(err)
				}
				for j := 0; j < 3; j++ {
					doctorToStage(t, ctx, s, w.ID, "validation")
					doctorStep(t, ctx, s, w.ID, ledger.Result{Outcome: "failed", Candidate: "c", Detail: gateExample})
				}
			}
			doctorPasses(t, ctx, s, p, 3)
			p.DoctorDir = filepath.Join(dir, "restart")
			doctorPasses(t, ctx, s, p, 2)
			want := 0
			if mode == "new" {
				want = 1
			}
			if len(doctorRequests(t, dir)) != want || doctorBriefs(t, ctx, s, "Correct the card") != want {
				t.Fatal("wrong number of calls or briefs")
			}
		})
	}
}
