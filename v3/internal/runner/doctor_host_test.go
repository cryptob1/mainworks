package runner

import (
	"encoding/json"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"mainworks.local/v3/internal/doctor"
	"mainworks.local/v3/internal/ledger"
)

func TestDoctorHostRoutingOffline(t *testing.T) {
	ids := []int64{6178, 6180, 6181}
	for _, tc := range []struct{ actor, detail, code string }{
		{"Test Runner", doctorBwrap, "infra-namespace"},
		{"Test Runner", doctorNoiseLog + "  error: 'getaddrinfo EAI_AGAIN private.example'\n  ...\n", "infra-network"},
		{"Builder", "write: No space left on device", "infra-disk"},
		{"Test Runner", doctorHelper + "getaddrinfo EAI_AGAIN private.example", ""},
		{"Test Runner", "main.go:7:2: undefined: value\n" + doctorBwrap, ""},
		{"Code Reviewer", "Rejected. Quoted output:\n" + doctorBwrap, ""},
		{"Validator", "Rejected. Quoted output:\n" + doctorBwrap, ""},
		{"Test Runner", "bwrap: unknown wrapper option", ""},
	} {
		var st ledger.State
		for _, id := range ids {
			st.Work = append(st.Work, ledger.Work{ID: id, Epoch: 5, Stage: "rework", Failures: 2, Machine: "private-host"})
			st.Events = append(st.Events, ledger.Event{WorkID: id, Action: "failed", Stage: "verifying", Actor: tc.actor, Detail: tc.detail})
		}
		got := doctor.Triage(st, time.Now(), 1)
		if len(got) != 1 || !slices.Equal(got[0].Affected, ids) || got[0].HostFault() != tc.code {
			t.Fatalf("%s %q: unexpected incident %+v", tc.actor, tc.detail, got)
		}
		for _, action := range []string{doctor.Repair, doctor.Feedback} {
			proposal := doctor.Verdict{Action: action, Code: "infra-network", Diagnosis: "private diagnosis", RepairTitle: "Enable namespaces", RepairCriteria: "Change DNS"}
			v := routeDoctorVerdict(got[0], proposal)
			if tc.code == "" {
				if v != proposal {
					t.Fatal("a repository verdict was changed", v)
				}
			} else if v != (doctor.Verdict{Action: doctor.Escalate, Code: tc.code}) {
				t.Fatal("host proposal reached a commissioning path", v)
			}
		}
	}
}

func TestDoctorHostProposalsEscalateOnce(t *testing.T) {
	for _, tc := range []struct{ action, detail, code string }{
		{doctor.Repair, doctorBwrap, "infra-namespace"},
		{doctor.Feedback, "Test Runner · build-1 · 1s\ngetaddrinfo EAI_AGAIN private.example", "infra-network"},
		{doctor.Repair, "Test Runner · build-1 · 1s\nNo space left on device", "infra-disk"},
	} {
		t.Run(tc.code, func(t *testing.T) {
			ctx, s, p, dir := doctorSetup(t)
			doctorScript(t, dir, fmt.Sprintf(`{"action":%q,"code":"private-model-code","diagnosis":"private diagnosis","repair_title":"Change host","repair_criteria":"Change host settings","suggested_fix":"Change DNS"}`, tc.action))
			var jobs []ledger.Work
			for _, title := range []string{"case 6178", "case 6180", "case 6181"} {
				jobs = append(jobs, doctorFailing(t, ctx, s, title, tc.detail))
			}
			if err := p.RequestDoctor(ctx, s, jobs[1].ID, jobs[1].Epoch); err != nil {
				t.Fatal(err)
			}
			doctorPasses(t, ctx, s, p, 3)
			other := p
			other.DoctorDir = filepath.Join(dir, "other")
			doctorPasses(t, ctx, s, other, 2)
			if calls := doctorRequests(t, dir); len(calls) != 1 || len(calls[0].Related) != 3 {
				t.Fatal("expected one grouped investigation", calls)
			}
			st, err := s.State(ctx)
			if err != nil || len(st.Work) != 3 {
				t.Fatal("unexpected Builder work", len(st.Work), err)
			}
			for _, w := range jobs {
				n := 0
				for _, e := range st.Events {
					if e.WorkID == w.ID && e.Action == "escalated" {
						n++
						if !strings.Contains(e.Detail, tc.code) || strings.Contains(e.Detail, "private") {
							t.Fatal("unsafe escalation", e.Detail)
						}
					}
				}
				after := doctorPreviewW(t, ctx, s, w.ID)
				if n != 1 || after.Epoch != w.Epoch || after.Stage != w.Stage || after.Reason != w.Reason || after.Failures != w.Failures || after.Retries != w.Retries {
					t.Fatal("unexpected escalation or work mutation", n, after)
				}
			}
			h, err := doctor.Load(p.DoctorDir)
			if err != nil || len(h.Incidents) != 1 {
				t.Fatal(h, err)
			}
			r := h.Incidents[0]
			public, err := json.Marshal(r.Public())
			if err != nil || r.Code != tc.code || r.Action != doctor.Escalate || r.Outcome != doctor.OutcomeEscalated || r.Repair != 0 || r.Attempts != 1 || !strings.Contains(r.Note, "events:work/") || !strings.Contains(r.Note, "build-1") || strings.Contains(string(public), "private") || strings.Contains(string(public), "build-1") {
				t.Fatal("incorrect operator evidence or public record", r, err)
			}
		})
	}
}
