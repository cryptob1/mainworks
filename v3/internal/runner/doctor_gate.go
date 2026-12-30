package runner

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"mainworks.local/v3/internal/doctor"
	"mainworks.local/v3/internal/ledger"
)

func (p Project) gateSnapshot(ctx context.Context, s *ledger.Store, key string) (ledger.State, doctor.Incident, error) {
	st, err := s.State(ctx)
	if err != nil {
		return st, doctor.Incident{}, err
	}
	for _, inc := range doctor.Triage(st, time.Now(), p.doctorWorkers()) {
		if inc.Gate != nil && inc.Key == key {
			return st, inc, nil
		}
	}
	return st, doctor.Incident{}, ErrDoctorSkip
}

func gatePilot(w ledger.Work) bool {
	return w.Plannable() && w.NeedsLead() && !w.LeadReviewed && !w.LeadEscalated && w.LeadPlan == nil &&
		w.Owner == "" && w.Expires == nil && w.Head != "" && w.Candidate == "" && w.FailedRelease == "" &&
		w.Retries < 3 && w.Recoveries < 3 && w.Conflicts < 3 && w.HoldRepair == 0
}

// Serialize the decision across hosts, then rebuild it from the ledger. A
// marker reserves the single call before launch and the single pilot before
// authorization. A crash in either gap leaves the decision with the operator.
func (p Project) doctorGate(ctx context.Context, s *ledger.Store, h *doctor.History, prior doctor.Incident, now time.Time) error {
	unlock, ok, err := s.TryGoalLock(ctx)
	if err != nil {
		return err
	}
	if !ok {
		return ErrDoctorSkip
	}
	defer unlock()
	st, inc, err := p.gateSnapshot(ctx, s, prior.Key)
	if err != nil {
		return err
	}
	g, code := inc.Gate, doctor.IncidentCode(inc.Key)
	m, err := s.DoctorLast(ctx, code)
	if err != nil {
		return err
	}
	if strings.HasPrefix(m.Checked, doctorUsedPrefix) || m.Checked == doctorEscalatedCheck || m.Checked == "closed" {
		return ErrDoctorSkip
	}
	var acting ledger.Work
	for _, w := range st.Work {
		if !slices.Contains(inc.Affected, w.ID) || p.doctorLeadOwned(w) {
			continue
		}
		if m.Checked == "pilot" && !m.Binds(w.ID, w.Epoch) {
			continue
		}
		if acting.ID == 0 || gatePilot(w) && !gatePilot(acting) || gatePilot(w) == gatePilot(acting) && w.ID < acting.ID {
			acting = w
		}
	}
	if acting.ID == 0 || prior.Gate.Events[acting.ID] != g.Events[acting.ID] {
		return ErrDoctorSkip
	}
	r := h.Open(inc.Key, inc.Trigger, inc.Stage, inc.Actor, acting.ID, acting.Epoch, acting.Head, now)
	if r.Resolved != nil {
		return ErrDoctorSkip
	}
	r.Touch(inc.Affected, acting.ID, acting.Epoch, acting.Head, now)
	r.Repair, r.RepairStage = g.Repair, g.Status
	mark := func(check string, id int64) error {
		return s.DoctorSeen(ctx, acting.ID, code, ledger.DoctorMarker{Epoch: acting.Epoch, Repair: id, Checked: check, Until: now.Add(doctorClosedWait)})
	}
	escalate := func(reason string) error {
		if err := s.DoctorEscalate(ctx, acting, code); err != nil {
			return err
		}
		r.Mark("", "gate-operator", doctor.OutcomeEscalated, reason, now)
		r.Action = doctor.Escalate
		return mark(doctorEscalatedCheck, g.Repair)
	}
	if g.Owner == "operator" || m.Repair != 0 && m.Repair != g.Repair {
		return escalate("The gate repair needs operator review: " + g.Status)
	}
	if g.Repair != 0 {
		r.Outcome, r.Code = doctor.OutcomeRepairing, "gate-repair"
		if g.Status != "live" {
			check := "waiting"
			if gatePilot(acting) {
				check = "pilot"
			}
			if m.Repair == g.Repair && m.Checked == check {
				return ErrDoctorSkip
			}
			return mark(check, g.Repair)
		}
		if !gatePilot(acting) || !parkedRemediationVerified(st, acting, g.Repair, "live") {
			return escalate("No eligible parked pilot for the verified gate repair")
		}
		n, err := s.DoctorResumes(ctx, code)
		if err != nil {
			return err
		}
		if n != 0 {
			return ErrDoctorSkip
		}
		if err := mark(doctorUsed(g.Repair), 0); err != nil {
			return err
		}
		if err := s.LeadDecision(ctx, acting, true); err != nil {
			r.Mark("", "gate-operator", doctor.OutcomeRefused, "Pilot authorization refused", now)
			return err
		}
		r.Mark("", "gate-repair", doctor.OutcomeResumed, "One pilot authorized for fresh gates", now)
		r.Action = doctor.Resume
		return nil
	}
	if m.Found || r.Attempts != 0 {
		return escalate("No matching repair after the reserved investigation")
	}
	if r.NextAt != nil && now.Before(*r.NextAt) {
		return ErrDoctorSkip
	}
	agent, release, wait, err := p.doctorAgent(acting)
	if err != nil {
		return err
	}
	if wait != "" {
		r.Mark("", "", doctor.OutcomeUnavailable, doctor.ClampLine(wait, 300), now)
		return ErrDoctorSkip
	}
	defer release()
	if err := mark("investigating", 0); err != nil {
		return err
	}
	req := doctor.Request{Task: acting.ID, Epoch: acting.Epoch, Revision: acting.Head, Stage: inc.Stage, Actor: inc.Actor,
		Trigger: inc.Trigger, Incident: r.ID, Related: inc.Affected, Cause: inc.Cause, Failures: acting.Failures,
		Summary: fmt.Sprintf("%s failed %d times. Investigate one shared repair.", g.Label(), g.Failures), Evidence: []string{fmt.Sprintf("events:work/%d", acting.ID)}}
	v, err := doctor.CallWith(ctx, p.Doctor, req, agent)
	r.Attempts++
	if err != nil || v.Action != doctor.Repair && v.Action != doctor.Feedback {
		return escalate("No actionable shared repair verdict")
	}
	_, fresh, err := p.gateSnapshot(ctx, s, inc.Key)
	if err != nil {
		return err
	}
	if fresh.Gate.Status != "unlinked" || fresh.Gate.Events[acting.ID] != g.Events[acting.ID] {
		return ErrDoctorSkip
	}
	source, err := s.DoctorFeedbackSource(ctx, acting.ID)
	if err != nil {
		return err
	}
	if source != 0 {
		return escalate(doctorFeedbackNote(source, acting, inc, v))
	}
	if v.Action == doctor.Feedback {
		v = doctorFeedback(acting, v)
	}
	ids, err := s.PlanWhileRunning(ctx, g.Goal(), []ledger.Brief{{Title: v.RepairTitle, Feature: acting.Feature, Criteria: g.Label() + ". " + v.RepairCriteria}})
	if err != nil {
		return err
	}
	r.Repair, r.RepairStage, r.Outcome, r.Action, r.Code = ids[0], "ready", doctor.OutcomeRepairing, doctor.Repair, v.Code
	return mark("waiting", ids[0])
}
