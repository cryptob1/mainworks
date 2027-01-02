package runner

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"syscall"
	"time"

	"mainworks.local/v3/internal/diagnose"
	"mainworks.local/v3/internal/doctor"
	"mainworks.local/v3/internal/ledger"
)

// Factory Doctor supervision. The Coordinator detects incidents from ledger
// state, groups shared root causes under their authoritative actor and asks
// the operator-configured doctor once per incident. Verdicts act only
// through existing authorized ledger paths. A configured LeadQA or
// LeadFollowUp keeps its work and the doctor never acts twice on it.

const (
	// doctorMaxCalls bounds the doctor calls of one pass.
	doctorMaxCalls = 4
	// doctorQueueConfirm is how long a queue stall must persist first.
	doctorQueueConfirm = 10 * time.Minute
	// doctorQueueGap is the longest pause between sightings that still
	// counts as one continuously observed queue stall.
	doctorQueueGap = 5 * time.Minute
	// doctorClosedWait keeps the cross-host marker of a closed incident in
	// force. A changed epoch is a new question regardless.
	doctorClosedWait = 30 * 24 * time.Hour
	// escalatedWait bounds the wait-until of an escalated incident's
	// marker. The decision itself stays in the marker's checked field
	// forever, so an unchanged escalation never buys a second paid call
	// even after this wait, on any host.
	escalatedWait = time.Hour
	// doctorEscalatedCheck marks a marker as recording an escalation
	// decision for its exact work item and epoch.
	doctorEscalatedCheck = "esc"
	// doctorUsedPrefix marks a marker whose repair a resume consumed. The
	// repair never vouches for a later occurrence and never links again.
	doctorUsedPrefix = "used-"
)

var (
	// ErrNoIncident: the requested work is healthy; the doctor is not called.
	ErrNoIncident = errors.New("no incident")
	// ErrDoctorSkip: the Lead owns the work, or the incident is closed,
	// backing off, waiting on its repair or handled by another loop.
	ErrDoctorSkip      = errors.New("skipped")
	errDoctorDuplicate = errors.New("duplicate repair verdict")
	errDoctorNoResume  = errors.New("resume has no authorized path")
	errDoctorFeedbackBlocked = errors.New("feedback for this unchanged failure is already commissioned")
	// errDoctorNoAgent: no approved agent was available, so the doctor was
	// not started and no attempt was spent.
	errDoctorNoAgent   = errors.New("no approved agent is available")
)

// doctorPreview is the read seam for a linked repair's state. ErrBusy means
// the repair row is locked by another writer right now: the incident waits
// instead of guessing an empty state.
var doctorPreview = func(ctx context.Context, s *ledger.Store, id int64) (ledger.Work, error) {
	return s.Preview(ctx, id)
}

// DoctorPass investigates the incidents detected now. Without Doctor it does
// nothing, so an upgrade without the setting keeps the previous behavior.
func (p Project) DoctorPass(ctx context.Context, s *ledger.Store) error {
	return p.doctorPass(ctx, s, 0, 0)
}

// RequestDoctor asks about one work item at its current epoch. It joins the
// same incident and dedup as automatic detection and offers no stage control.
func (p Project) RequestDoctor(ctx context.Context, s *ledger.Store, task, epoch int64) error {
	if task == 0 {
		return ErrNoIncident
	}
	return p.doctorPass(ctx, s, task, epoch)
}

func (p Project) doctorWorkers() int {
	if p.Workers > 0 {
		return p.Workers
	}
	return 1
}

// doctorLeadOwned reports work an existing Lead path owns. Holds stay with
// LeadQA, including the holds it explicitly left for the operator. Parked
// and long-waiting work stays with LeadFollowUp until the Lead recorded its
// one decision; after it handed off or exhausted its path the doctor may
// diagnose it, through the same ledger checks and never at the same time.
// With the setting absent the doctor owns the category.
func (p Project) doctorLeadOwned(w ledger.Work) bool {
	if w.Held() {
		return p.LeadQA != ""
	}
	if w.Parked() || (w.Waiting != "" && time.Since(w.Updated) >= doctor.AgentGrace) {
		return p.LeadFollowUp != "" && !w.LeadReviewed
	}
	return false
}

// doctorLeadOwnedIncident reports whether every affected item of an
// incident is owned by an existing Lead path.
func (p Project) doctorLeadOwnedIncident(st ledger.State, inc doctor.Incident) bool {
	byID := map[int64]ledger.Work{}
	for _, w := range st.Work {
		byID[w.ID] = w
	}
	for _, id := range inc.Affected {
		if w, ok := byID[id]; ok && !p.doctorLeadOwned(w) {
			return false
		}
	}
	return true
}

// doctorActing picks the item this pass acts on: the lowest-ID affected
// item the doctor owns. Lead ownership of one sibling must never starve
// the rest of a shared incident.
func (p Project) doctorActing(ctx context.Context, s *ledger.Store, inc doctor.Incident) (ledger.Work, bool) {
	if !p.doctorLeadOwned(inc.Primary) {
		return inc.Primary, true
	}
	for _, id := range inc.Affected {
		if id == inc.Primary.ID {
			continue
		}
		if w, err := doctorPreview(ctx, s, id); err == nil && !p.doctorLeadOwned(w) {
			return w, true
		}
	}
	return ledger.Work{}, false
}

func (p Project) doctorDir() string {
	if p.DoctorDir != "" {
		return p.DoctorDir
	}
	if p.LeadDir != "" {
		return p.LeadDir + "-doctor"
	}
	return ""
}

func quietDoctor(err error) bool {
	return errors.Is(err, ErrDoctorSkip) || errors.Is(err, ledger.ErrStale) || errors.Is(err, ledger.ErrBusy) || errors.Is(err, syscall.EWOULDBLOCK)
}

// doctorPass runs one bounded pass under the history lock, so restarts and
// competing loops on this host share incidents. An explicit request (task
// != 0) uses the same detection and the same incident.
func (p Project) doctorPass(ctx context.Context, s *ledger.Store, task, epoch int64) error {
	if p.Doctor == "" {
		return nil
	}
	dir := p.doctorDir()
	if dir == "" {
		return errors.New("doctor history directory is not set")
	}
	lock, err := doctor.Lock(ctx, dir)
	if err != nil {
		return err
	}
	defer lock.Close()
	h, err := doctor.Load(dir)
	if err != nil {
		return err
	}
	st, err := s.State(ctx)
	if err != nil {
		return err
	}
	now := time.Now()
	incidents := doctor.Triage(st, now, p.doctorWorkers())
	if task != 0 {
		return errors.Join(p.doctorExplicit(ctx, s, h, st, incidents, task, epoch, now), h.Save(dir))
	}
	// Lead-owned work never takes a slot: an incident is dropped only when
	// every affected item belongs to an existing Lead path, so one owned
	// sibling never starves the rest of a shared incident.
	kept := slices.DeleteFunc(incidents, func(inc doctor.Incident) bool { return p.doctorLeadOwnedIncident(st, inc) })
	type rank struct{ attempts, seen int }
	ranks := map[string]rank{}
	for _, inc := range kept {
		a, seen := h.Rank(inc.Key)
		ranks[inc.Key] = rank{a, seen}
	}
	sort.SliceStable(kept, func(i, j int) bool {
		a, b := ranks[kept[i].Key], ranks[kept[j].Key]
		if a.attempts != b.attempts {
			return a.attempts < b.attempts
		}
		return a.seen < b.seen
	})
	called := 0
	var failures error
	for _, inc := range kept {
		if ctx.Err() != nil || called >= doctorMaxCalls {
			break
		}
		err := p.doctorIncident(ctx, s, h, st, inc, now)
		if !errors.Is(err, ErrDoctorSkip) {
			called++
		}
		if err != nil && ctx.Err() == nil && !quietDoctor(err) {
			failures = errors.Join(failures, err)
		}
		// Persist after every incident so a commissioned repair link survives
		// a shutdown mid-pass.
		if err := h.Save(dir); err != nil {
			return errors.Join(failures, err)
		}
	}
	if ctx.Err() != nil {
		return errors.Join(ctx.Err(), h.Save(dir))
	}
	return errors.Join(failures, h.Save(dir))
}

// doctorExplicit asks about one work item at its current epoch through the
// incident automatic detection builds for it, with every sibling that
// shares its cause. Healthy work reports no incident.
func (p Project) doctorExplicit(ctx context.Context, s *ledger.Store, h *doctor.History, st ledger.State, incidents []doctor.Incident, task, epoch int64, now time.Time) error {
	i := slices.IndexFunc(st.Work, func(w ledger.Work) bool { return w.ID == task })
	if i < 0 {
		return fmt.Errorf("no work item %d", task)
	}
	if st.Work[i].Epoch != epoch {
		return ledger.ErrStale
	}
	if p.doctorLeadOwned(st.Work[i]) {
		return ErrDoctorSkip
	}
	for _, inc := range incidents {
		if slices.Contains(inc.Affected, task) {
			return p.doctorIncident(ctx, s, h, st, inc, now)
		}
	}
	return ErrNoIncident
}

// doctorRepairWaiting reports a linked repair still being built or checked.
func doctorRepairWaiting(stage string) bool {
	return stage != "" && stage != "live" && stage != "archived" && stage != "rework"
}

// doctorIncident deduplicates locally and across loops, asks the doctor at
// most once and applies the verdict through authorized ledger paths only.
func (p Project) doctorIncident(ctx context.Context, s *ledger.Store, h *doctor.History, st ledger.State, inc doctor.Incident, now time.Time) error {
	if inc.Gate != nil {
		return p.doctorGate(ctx, s, h, inc, now)
	}
	acting, ok := p.doctorActing(ctx, s, inc)
	if !ok {
		return ErrDoctorSkip
	}
	source, err := s.DoctorFeedbackSource(ctx, acting.ID)
	if err != nil {
		return err
	}
	if source != 0 && inc.HostFault() == "" {
		// Serialize the investigation through marker publication across hosts.
		// A competing pass may have finished since this snapshot was taken.
		unlock, acquired, err := s.TryGoalLock(ctx)
		if err != nil {
			return err
		}
		if !acquired {
			return ErrDoctorSkip
		}
		defer unlock()
		fresh, err := doctorPreview(ctx, s, acting.ID)
		if err != nil || fresh.Epoch != acting.Epoch || fresh.Stage != acting.Stage || doctorRevision(fresh) != doctorRevision(acting) {
			return errors.Join(err, ErrDoctorSkip)
		}
	}
	// The previous sighting, before this pass touches it, tells whether a
	// queue stall was watched continuously or only seen again after a gap.
	_, prevSeen := h.Rank(inc.Key)
	record := h.Open(inc.Key, inc.Trigger, inc.Stage, inc.Actor, acting.ID, acting.Epoch, inc.Revision, now)
	code := doctor.IncidentCode(inc.Key)
	fault := inc.HostFault()
	// A decided host incident can acquire another sibling or a new
	// sibling epoch while the primary remains unchanged. Extend the same
	// decision without another call, even with a fresh local history.
	if fault != "" && record.Outcome != doctor.OutcomeOperator && hostDecision(st, inc, code) {
		record.Touch(inc.Affected, acting.ID, acting.Epoch, inc.Revision, now)
		if err := p.escalateHost(ctx, s, st, inc, code, now); err != nil {
			return err
		}
		if record.Resolved == nil {
			record.Mark("", fault, doctor.OutcomeEscalated, hostNote(inc), now)
			record.Action = doctor.Escalate
		}
		return ErrDoctorSkip
	}
	if record.Resolved != nil {
		// Escalated or operator-resolved with an unchanged occurrence.
		return ErrDoctorSkip
	}
	record.Touch(inc.Affected, acting.ID, acting.Epoch, inc.Revision, now)
	if record.Holds == nil {
		record.Holds = map[int64]string{}
	}
	if record.Attempts >= doctor.MaxAttempts {
		// The paid budget is spent, but the incident must not vanish: the
		// Lead and the operator are told through the authorized escalation
		// path before the pass closes the occurrence.
		note := "attempt limit reached; the Lead and the operator decide the next step"
		if fault != "" {
			record.Code, note = fault, hostNote(inc)
		}
		escErr := p.doctorEscalate(ctx, s, st, inc, code, now)
		if fault != "" && escErr != nil {
			return escErr
		}
		record.Mark("", record.Code, doctor.OutcomeEscalated, note, now)
		// The Lead escalation path advances the epoch of parked work. The
		// record and the marker follow it, exactly as on the verdict path,
		// so neither this loop after the cooldown nor a competing loop with
		// a fresh history pays again for the unchanged escalation.
		if after, err := doctorPreview(ctx, s, acting.ID); err == nil {
			record.Epoch = after.Epoch
		}
		return errors.Join(escErr, p.publishDoctor(ctx, s, acting.ID, code, record, now))
	}
	marker, err := s.DoctorLast(ctx, code)
	if err != nil {
		return err
	}
	// A marker speaks only for the work item and epoch it was recorded on.
	// A sibling's marker or one for an earlier epoch never suppresses this
	// occurrence; its repair link is adopted only from an affected item.
	bound := marker.Binds(acting.ID, acting.Epoch)
	if bound && marker.Checked == doctorEscalatedCheck {
		// Another loop already escalated exactly this occurrence. The
		// decision outlives the marker's wait-until, so a fresh history
		// on any host, at any later time, never pays for it again.
		return ErrDoctorSkip
	}
	// One repair per incident: adopt a link another loop or the hold path
	// recorded, link it to every eligible hold, and wait while it progresses.
	// The marker is keyed by the incident code, so its repair belongs to the
	// whole shared incident: a competing loop adopts it even when the
	// primary recovered and the marker's own task is no longer failing,
	// so a sibling with a fresh history never commissions a second brief.
	// A repair a resume already consumed, here or on another host, never
	// vouches for this occurrence and is never adopted again.
	if record.Repair != 0 && marker.Checked == doctorUsed(record.Repair) {
		record.Repair, record.RepairStage, record.RepairChecked = 0, "", ""
	}
	if record.Repair == 0 && marker.Repair != 0 && !strings.HasPrefix(marker.Checked, doctorUsedPrefix) {
		record.Repair = marker.Repair
	}
	if record.Repair == 0 && inc.Primary.Held() && inc.Primary.HoldRepair != 0 {
		record.Repair = inc.Primary.HoldRepair
	}
	// A linked repair that went live before the acting item's latest
	// failure or hold did not fix this occurrence: it is stale. Drop the
	// link so a fresh repair or Builder feedback stays commissionable.
	if record.Repair != 0 && doctorRepairStale(st, acting.ID, record.Repair) {
		record.Repair, record.RepairStage, record.RepairChecked = 0, "", ""
	}
	if source != 0 && fault == "" {
		// The original incident can now be acting on its own failed repair.
		// That incoming link supplies provenance, never remediation.
		if record.Repair == acting.ID {
			record.Repair, record.RepairStage, record.RepairChecked = 0, "", ""
		}
		if record.Repair == 0 {
			// Recover an older installation's outgoing plan even if it stopped
			// between committing the goal and publishing the incident marker.
			ids, err := s.Goal(ctx, doctorFeedbackGoal(acting))
			if err != nil {
				return err
			}
			if len(ids) == 1 && ids[0] != acting.ID && marker.Checked != doctorUsed(ids[0]) && !doctorRepairStale(st, acting.ID, ids[0]) {
				record.Repair = ids[0]
			}
		}
	}
	repairStage := record.RepairStage
	token := ""
	if record.Repair != 0 {
		repair, err := doctorPreview(ctx, s, record.Repair)
		if errors.Is(err, ledger.ErrBusy) {
			// The repair is locked by another writer: its true stage is
			// unknown, so this incident waits instead of assuming a state.
			return ErrDoctorSkip
		}
		if err != nil {
			return err
		}
		repairStage = repair.Stage
		record.RepairStage = repairStage
		if err = doctorLinkHolds(ctx, s, st, inc.Affected, record.Repair, fmt.Sprintf("Doctor incident %s shares repair #%d.", record.ID, record.Repair), record.Holds); err != nil {
			return err
		}
		if doctorRepairWaiting(repairStage) {
			return ErrDoctorSkip
		}
		// A finished repair is verified once per repair state, here or by a
		// competing loop. Otherwise backoff and markers apply as usual.
		token = fmt.Sprintf("%d:%d:%s", record.Repair, repair.Epoch, repairStage)
		if token == record.RepairChecked || token == marker.Checked {
			token = ""
		}
	}
	verifying := token != ""
	if !verifying {
		// A first queue-stall sighting only starts the confirmation window,
		// and so does one after any gap such as a restart or a stall that
		// cleared and came back: only a stall seen on every pass across the
		// window is worth a paid call. The gap is checked before the backoff,
		// so a gap inside the window restarts it.
		gap := now.Sub(time.Unix(int64(prevSeen), 0)) > doctorQueueGap
		if inc.Trigger == doctor.TriggerQueue && (!record.QueueConfirm || gap) {
			record.QueueConfirm = true
			at := now.Add(doctorQueueConfirm)
			record.NextAt = &at
			return ErrDoctorSkip
		}
		if record.NextAt != nil && now.Before(*record.NextAt) {
			return ErrDoctorSkip
		}
		if bound && marker.Until.After(now) {
			return ErrDoctorSkip
		}
	}
	req, err := p.doctorRequest(ctx, s, inc, acting, record)
	if err != nil {
		return err
	}
	// The doctor runs only on an approved, available agent with its existing
	// identity, health, spending limit and session slot. Without one it is
	// not started, no attempt is spent and the outcome says why.
	agent, release, wait, err := p.doctorAgent(acting)
	if err != nil {
		return err
	}
	if wait != "" {
		record.Mark("", record.Code, doctor.OutcomeUnavailable, doctor.ClampLine(wait, 300), now)
		return errors.Join(fmt.Errorf("doctor incident %s: %w: %s", record.ID, errDoctorNoAgent, wait), p.publishDoctor(ctx, s, acting.ID, code, record, now))
	}
	verdict, err := doctor.CallWith(ctx, p.Doctor, req, agent)
	release()
	if ctx.Err() != nil {
		// A shutdown is not a doctor fault and records nothing.
		return ctx.Err()
	}
	if verifying {
		record.RepairChecked = token
	}
	if err != nil {
		record.Mark(doctor.None, "", doctor.OutcomeRefused, doctor.ClampLine(err.Error(), 300), now)
		return errors.Join(fmt.Errorf("doctor incident %s: %w", record.ID, err), p.publishDoctor(ctx, s, acting.ID, code, record, now))
	}
	verdict = routeDoctorVerdict(inc, verdict)
	// Apply only to the exact state the doctor saw.
	current, err := doctorPreview(ctx, s, acting.ID)
	if err != nil {
		// A busy or unreadable primary never re-asks on every pass: the
		// answer is recorded as observed behind the usual backoff.
		record.Mark(doctor.None, verdict.Code, doctor.OutcomeObserved, "the work could not be read after the doctor answered", now)
		if pubErr := p.publishDoctor(ctx, s, acting.ID, code, record, now); pubErr != nil {
			return pubErr
		}
		return err
	}
	if current.Epoch != acting.Epoch || current.Stage != acting.Stage || doctorRevision(current) != doctorRevision(acting) {
		record.Mark(doctor.None, verdict.Code, doctor.OutcomeObserved, "the work changed while the doctor ran", now)
		return errors.Join(ledger.ErrStale, p.publishDoctor(ctx, s, acting.ID, code, record, now))
	}
	feedbackNote := ""
	if source != 0 && fault == "" && (verdict.Action == doctor.Feedback || verdict.Action == doctor.Repair) {
		feedbackNote = doctorFeedbackNote(source, current, inc, verdict)
		if record.Repair == 0 {
			// Neither another feedback verdict nor a model-supplied repair
			// title independently authorizes a descendant. Escalate only the
			// acting item, leaving unrelated siblings with their owners.
			verdict.Action = doctor.Escalate
			inc.Affected = []int64{current.ID}
		}
	}
	// Verified resumes are bounded per incident across epochs and hosts: a
	// fault that keeps recurring after resumes escalates instead.
	if verdict.Action == doctor.Resume {
		if resumes, err := s.DoctorResumes(ctx, code); err != nil || resumes >= doctor.MaxResumes {
			verdict.Action = doctor.Escalate
		}
	}
	action, outcome, repairID, applyErr := p.doctorApply(ctx, s, st, current, inc, verdict, record.ID, code, record.Repair, repairStage, record.Holds)
	if repairID != 0 {
		record.Repair, record.RepairStage = repairID, ""
	}
	if outcome == doctor.OutcomeResumed && applyErr != nil {
		outcome = doctor.OutcomeRefused
	}
	note := feedbackNote
	if applyErr != nil {
		note = doctor.ClampLine(applyErr.Error(), 300)
	} else if fault != "" && outcome == doctor.OutcomeEscalated {
		verdict.Code = fault
		note = hostNote(inc)
	}
	record.Mark(action, verdict.Code, outcome, note, now)
	// The Lead escalation path advances the epoch. The record and the marker
	// follow it, so neither this loop nor a competing one asks again about
	// the unchanged escalation. A call failure or refusal keeps the old
	// epoch: the occurrence did not change.
	if outcome == doctor.OutcomeEscalated && applyErr == nil {
		if after, err := doctorPreview(ctx, s, acting.ID); err == nil {
			record.Epoch = after.Epoch
		}
	}
	if err := p.publishDoctor(ctx, s, acting.ID, code, record, now); err != nil {
		return errors.Join(applyErr, err)
	}
	if errors.Is(applyErr, errDoctorDuplicate) || errors.Is(applyErr, errDoctorNoResume) || errors.Is(applyErr, errDoctorFeedbackBlocked) {
		return nil
	}
	return applyErr
}

// doctorEscalate reports an incident to the Lead and the operator through
// the authorized ledger paths, item by item: a parked or waiting item goes
// through the Lead's decision path, and every other doctor-owned item gets
// one visible 'escalated' Factory Doctor event. Items an existing Lead path
// owns are left to that path. Neither route approves work, changes evidence
// or bypasses a gate. ErrStale races are benign.
func (p Project) doctorEscalate(ctx context.Context, s *ledger.Store, st ledger.State, inc doctor.Incident, code string, now time.Time) error {
	if inc.HostFault() != "" {
		return p.escalateHost(ctx, s, st, inc, code, now)
	}
	var failures error
	for _, id := range inc.Affected {
		w, err := doctorPreview(ctx, s, id)
		if err != nil {
			failures = errors.Join(failures, err)
			continue
		}
		if p.doctorLeadOwned(w) {
			continue
		}
		if w.NeedsLead() {
			if err = s.LeadDecision(ctx, w, false); err != nil && !errors.Is(err, ledger.ErrStale) {
				failures = errors.Join(failures, fmt.Errorf("work %d: %w", id, err))
			}
			continue
		}
		if err = s.DoctorEscalate(ctx, w, code); err != nil && !errors.Is(err, ledger.ErrStale) {
			failures = errors.Join(failures, fmt.Errorf("work %d: %w", id, err))
		}
	}
	return failures
}

// publishDoctor records the safe cross-host marker for the record's wait:
// a closed record waits until its occurrence changes, an open one on its
// backoff or repair. The repair link and the verified repair state travel
// with it, so another loop adopts them instead of paying again. An
// escalation's decision is written as the checked state, so it suppresses
// unchanged repeat calls forever while its wait-until stays bounded.
func (p Project) publishDoctor(ctx context.Context, s *ledger.Store, work int64, code string, r *doctor.IncidentRecord, now time.Time) error {
	until := now
	checked := r.RepairChecked
	repair := r.Repair
	switch {
	case r.Outcome == doctor.OutcomeOperator && strings.Contains(r.Key, "|candidate-gate|"):
		until = now.Add(doctorClosedWait)
		checked = "closed"
		repair = 0
	case r.Resolved != nil && r.Outcome == doctor.OutcomeEscalated:
		until = now.Add(escalatedWait)
		checked = doctorEscalatedCheck
	case r.Resolved != nil && r.Outcome == doctor.OutcomeResumed:
		// The resume consumed its remediation: no loop adopts the repair
		// again and the marker counts toward the resume bound.
		until = now.Add(doctorClosedWait)
		checked, repair = doctorUsed(r.Repair), 0
	case r.Resolved != nil:
		until = now.Add(doctorClosedWait)
	case r.NextAt != nil:
		until = *r.NextAt
	}
	return s.DoctorSeen(ctx, work, code, ledger.DoctorMarker{Until: until, Repair: repair, Epoch: r.Epoch, Checked: checked})
}

// doctorRevision is the exact revision a verdict applies to. Failed work has
// no candidate, so its base binds.
func doctorRevision(w ledger.Work) string {
	if w.Candidate != "" {
		return w.Candidate
	}
	return w.Base
}

// doctorRequest scopes one incident: identity, attempts, the deterministic
// summary, bounded redacted failure excerpt, the typed cause, bounded wait
// details and evidence references.
func (p Project) doctorRequest(ctx context.Context, s *ledger.Store, inc doctor.Incident, acting ledger.Work, record *doctor.IncidentRecord) (doctor.Request, error) {
	req, err := p.DoctorRequestFor(ctx, s, acting, record.Attempts)
	if err != nil {
		return req, err
	}
	req.Trigger, req.Related, req.Actor, req.Cause, req.Incident = inc.Trigger, inc.Affected, inc.Actor, inc.Cause, record.ID
	if inc.Stage != "" {
		req.Stage = inc.Stage
	}
	if inc.Host != "" {
		req.Host = inc.Host
	}
	if inc.Revision != "" {
		req.Revision = inc.Revision
	}
	if inc.Trigger == doctor.TriggerRecurring {
		req.Excerpt = inc.Excerpts[acting.ID]
	} else {
		req.Excerpt = ""
	}
	// A retry replaces Work.Reason. Keep both recorded outcomes for the
	// acting item, which can differ from a Lead-owned primary.
	if stop, ok := inc.RetryStops[acting.ID]; ok {
		req.Summary = stop.Summary
	}
	if inc.Detail != "" {
		req.Summary += "\nWait: " + doctor.ClampLine(inc.Detail, 300)
	}
	if inc.Trigger == doctor.TriggerExpired || inc.Trigger == doctor.TriggerStalled {
		req.Summary += "\nOwner: " + acting.Owner
	}
	// The doctor learns of the repair already commissioned for this incident.
	if req.Repair == 0 && record.Repair != 0 {
		req.Repair, req.RepairStage = record.Repair, record.RepairStage
	}
	return req, nil
}

// DoctorRequestFor builds the private request for one work item. Evidence
// travels as references, with a bounded redacted failure excerpt for ordinary
// test and review failures. For a hold the summary keeps the actual reported
// block and earlier verdict reasons, which the QA summary alone drops.
func (p Project) DoctorRequestFor(ctx context.Context, s *ledger.Store, w ledger.Work, attempts int) (doctor.Request, error) {
	req := doctor.Request{Task: w.ID, Stage: w.Stage, Epoch: w.Epoch, Revision: doctorRevision(w),
		Attempts: attempts, Failures: w.Failures, Retries: w.Retries, Recoveries: w.Recoveries, Host: w.Machine,
		Summary: diagnose.Summary(w.Reason, 1024), Evidence: []string{fmt.Sprintf("events:work/%d", w.ID)}}
	if !w.Held() {
		req.Excerpt = diagnose.ExcerptFor("", w.Reason, 1024)
		return req, nil
	}
	block := doctor.HoldBlock(w.Reason)
	if block == "" {
		block = w.Attention
	}
	req.Summary += "\nReported block: " + doctor.ClampLine(block, 300)
	archive, files, err := s.HoldEvidence(ctx, w.ID)
	if err != nil {
		return req, err
	}
	if archive != "" {
		req.Evidence = append(req.Evidence, "archive:"+archive)
	}
	req.Evidence = append(req.Evidence, files...)
	req.Prior = append(req.Prior, doctor.ClampLine(fmt.Sprintf("epoch %d blocked: %s", w.Epoch, block), 300))
	prior, err := s.HoldPrior(ctx, w.ID)
	if err != nil {
		return req, err
	}
	for _, v := range prior {
		req.Prior = append(req.Prior, doctor.ClampLine(fmt.Sprintf("epoch %d %s: %s", v.Epoch, v.Verdict, v.Reason), 300))
	}
	if w.HoldRepair != 0 {
		req.Repair = w.HoldRepair
		if req.RepairStage, err = s.RepairStage(ctx, w.HoldRepair); err != nil {
			return req, err
		}
	}
	return req, nil
}

// parkedRemediationVerified reports ledger evidence that a parked item's
// fault was actually remediated after its latest failure: the incident's
// own linked repair passing its live check after that failure, or a
// passing run at the item's current revision recorded after it. A repair
// that went live before the failure was consumed by an earlier occurrence
// and never vouches for a recurrence. The doctor's claim alone is never
// evidence.
func parkedRemediationVerified(st ledger.State, w ledger.Work, linked int64, linkedStage string) bool {
	// An earlier pass — for instance a verify run that later failed a live
	// check while keeping its candidate — never remediates either.
	lastFailed, failed := latestFailure(st, w.ID)
	if !failed {
		return false
	}
	if live, verified := repairLiveAt(st, linked); linkedStage == "live" && verified && lastFailed.Before(live) {
		return true
	}
	revision := doctorRevision(w)
	if revision == "" {
		return false
	}
	for _, e := range st.Events {
		if e.WorkID == w.ID && e.Action == "passed" && e.Revision == revision && lastFailed.Before(e.At) {
			return true
		}
	}
	return false
}

// latestAt returns when work last recorded an event with action.
func latestAt(st ledger.State, work int64, action string) (time.Time, bool) {
	var at time.Time
	found := false
	for _, e := range st.Events {
		if e.WorkID == work && e.Action == action && (!found || e.At.After(at)) {
			at, found = e.At, true
		}
	}
	return at, found
}

// latestFailure returns when work last failed a check or conflicted with
// main. Both end an occurrence: a conflict records its own event, never a
// failed one, and a repair live before either never remediates it.
func latestFailure(st ledger.State, work int64) (time.Time, bool) {
	failed, okFailed := latestAt(st, work, "failed")
	conflict, okConflict := latestAt(st, work, "conflict")
	if okConflict && (!okFailed || conflict.After(failed)) {
		return conflict, true
	}
	return failed, okFailed
}

// repairLiveAt returns when a repair last passed its live check.
func repairLiveAt(st ledger.State, repair int64) (time.Time, bool) {
	var at time.Time
	found := false
	for _, e := range st.Events {
		if repair != 0 && e.WorkID == repair && e.Action == "passed" && e.Stage == "live" && (!found || e.At.After(at)) {
			at, found = e.At, true
		}
	}
	return at, found
}

// liveAfter reports a linked repair that passed its live check after the
// latest event of work with action: the failure it remediates or the hold
// it clears. A repair live before that event belongs to an earlier
// occurrence.
func liveAfter(st ledger.State, work int64, action string, repair int64) bool {
	since, ok := latestAt(st, work, action)
	live, verified := repairLiveAt(st, repair)
	return ok && verified && since.Before(live)
}

// doctorUsed is the marker state of a repair a resume consumed.
func doctorUsed(repair int64) string {
	return fmt.Sprintf("%s%d", doctorUsedPrefix, repair)
}

// doctorRepairStale reports a linked repair that passed its live check
// before the acting item's latest failure or hold: it went live and did not
// fix this occurrence, so it never blocks a new repair or Builder feedback
// and never vouches for a resume.
func doctorRepairStale(st ledger.State, work, repair int64) bool {
	live, ok := repairLiveAt(st, repair)
	if !ok {
		return false
	}
	if at, found := latestFailure(st, work); found && live.Before(at) {
		return true
	}
	if at, found := latestAt(st, work, "attention"); found && live.Before(at) {
		return true
	}
	return false
}

// doctorBrief commissions one ordinary linked brief for a repair or
// feedback verdict. It passes every gate like any other work.
func doctorBrief(ctx context.Context, s *ledger.Store, w ledger.Work, v doctor.Verdict, incident string) (int64, error) {
	created, err := s.CreateBrief(ctx, ledger.Brief{Title: v.RepairTitle, Feature: w.Feature,
		Criteria: fmt.Sprintf("Doctor incident %s (%s) for work %d. %s", incident, v.Code, w.ID, v.RepairCriteria)})
	return created.ID, err
}

// doctorApply routes a verdict through ledger paths that already exist:
// LeadHold and LinkHoldRepair for held work, LeadDecision for parked work
// the doctor owns, RecheckHold after verified remediation, DoctorEscalate
// and LeadDecision for escalations, and ordinary brief creation for linked
// repair or Builder feedback. Nothing approves, changes evidence, skips a
// gate or touches an active lease. A resume needs verified remediation in
// the ledger, never the model's claim alone.
func (p Project) doctorApply(ctx context.Context, s *ledger.Store, st ledger.State, w ledger.Work, inc doctor.Incident, v doctor.Verdict, incident, code string, linked int64, linkedStage string, bound map[int64]string) (string, string, int64, error) {
	v = routeDoctorVerdict(inc, v)
	// Before any repair item opens, recorded facts decide which failing
	// checks belong to the candidate itself, per check. A candidate-only
	// check is returned to its own Builder as a normal rework and is never
	// listed in any repair; a check whose base result is unknown or whose
	// failure also occurs on the base keeps the repair on main with its
	// own recorded evidence. An incident that already has a linked repair
	// keeps its duplicate refusal.
	if v.Action == doctor.Repair && linked == 0 {
		var note string
		var rework []doctorCheckFacts
		var onlyAll bool
		v, note, rework, onlyAll = p.doctorAttributeCandidate(ctx, s, w, v)
		if len(rework) > 0 {
			action, outcome, id, err, done := p.doctorReworkReturn(ctx, s, st, w, inc, code, v, note, onlyAll)
			if done {
				return action, outcome, id, err
			}
			// The candidate-only checks are back with their own Builder;
			// the remaining failing checks keep their repair below.
		}
	}
	switch v.Action {
	case doctor.None:
		return v.Action, doctor.OutcomeObserved, 0, nil
	case doctor.Escalate:
		if err := p.doctorEscalate(ctx, s, st, inc, code, time.Now()); err != nil {
			if errors.Is(err, ledger.ErrBusy) {
				return v.Action, doctor.OutcomeInvestigating, 0, err
			}
			return v.Action, doctor.OutcomeRefused, 0, err
		}
		return v.Action, doctor.OutcomeEscalated, 0, nil
	case doctor.Feedback:
		if linked != 0 {
			source, err := s.DoctorFeedbackSource(ctx, w.ID)
			if err != nil {
				return v.Action, doctor.OutcomeRefused, 0, err
			}
			if source != 0 {
				ids, err := s.Goal(ctx, doctorFeedbackGoal(w))
				if err != nil {
					return v.Action, doctor.OutcomeRefused, 0, err
				}
				if len(ids) != 1 || ids[0] != linked {
					return v.Action, doctor.OutcomeObserved, linked, nil
				}
			}
		}
		// Actionable Builder feedback stays commissionable, on held and
		// unheld work alike, but only once per source work, failed
		// submission and failure, across main movement, restarts,
		// relabeled diagnoses and concurrent calls. The affected item, its
		// hold and its lease never change here except through the Lead's
		// resume rules once the brief verifiably remediated it.
		outcome, id, err := doctorFeedbackApply(ctx, s, st, w, v, incident, code)
		return v.Action, outcome, id, err
	case doctor.Repair:
		if linked != 0 {
			return v.Action, doctor.OutcomeObserved, 0, fmt.Errorf("%w: incident already has linked repair #%d", errDoctorDuplicate, linked)
		}
		if !w.Held() {
			id, err := doctorBrief(ctx, s, w, v, incident)
			if err != nil {
				return v.Action, doctor.OutcomeRefused, 0, err
			}
			return v.Action, doctor.OutcomeRepairing, id, nil
		}
		claimed, err := s.ClaimHold(ctx, w.ID)
		if err != nil {
			return v.Action, doctor.OutcomeInvestigating, 0, err
		}
		decision := ledger.HoldDecision{Action: "repair", Diagnosis: doctor.ClampLine(v.Code+": "+v.Diagnosis, 1900), RepairTitle: v.RepairTitle, RepairCriteria: v.RepairCriteria}
		if err = s.LeadHold(ctx, claimed, decision); err != nil {
			if !errors.Is(err, ledger.ErrStale) {
				err = errors.Join(err, s.ReleaseHold(ctx, claimed.ID))
			}
			return v.Action, doctor.OutcomeRefused, 0, err
		}
		current, err := doctorPreview(ctx, s, w.ID)
		if err != nil {
			return v.Action, doctor.OutcomeRepairing, 0, err
		}
		if current.HoldRepair != 0 {
			bound[w.ID] = holdBinding(current)
		}
		// The same repair covers every other eligible hold of the incident.
		return v.Action, doctor.OutcomeRepairing, current.HoldRepair, doctorLinkHolds(ctx, s, st, inc.Affected, current.HoldRepair, decision.Diagnosis, bound)
	case doctor.Resume:
		note := fmt.Sprintf("Doctor incident %s verified remediation (%s).", incident, v.Code)
		if w.Held() {
			// Each hold rechecks independently against the verified live
			// repair; one stale hold never strands the others. A hold only
			// rechecks while it is bound to this incident's live repair and
			// still has the exact epoch, candidate and attention it was
			// linked with: a drifted sibling keeps waiting on its own gate.
			accepted := 0
			var first error
			for _, id := range inc.Affected {
				held, err := doctorPreview(ctx, s, id)
				if err != nil || !held.Held() {
					continue
				}
				if linked == 0 || linkedStage != "live" || held.HoldRepair != linked {
					continue
				}
				// The repair must have gone live after this hold blocked: a
				// repair consumed by an earlier hold never clears a new one.
				if !liveAfter(st, id, "attention", linked) {
					continue
				}
				if want, ok := bound[id]; !ok || want != holdBinding(held) {
					continue
				}
				if err = s.RecheckHold(ctx, held, note); err != nil {
					first = errors.Join(first, err)
					continue
				}
				accepted++
			}
			if accepted == 0 {
				return v.Action, doctor.OutcomeRefused, 0, errors.Join(errors.New("no affected hold could recheck"), first)
			}
			return v.Action, doctor.OutcomeResumed, 0, nil
		}
		// Parked work resumes through the Lead's retry authorization only,
		// and only with remediation the ledger can verify: a linked repair
		// that verified live, or a passing run at the current revision
		// after the latest failure. The doctor's word alone is never enough.
		if !w.Parked() {
			return v.Action, doctor.OutcomeRefused, 0, fmt.Errorf("%w: work that is not parked or held", errDoctorNoResume)
		}
		if !parkedRemediationVerified(st, w, linked, linkedStage) {
			return v.Action, doctor.OutcomeRefused, 0, fmt.Errorf("%w: a parked resume needs ledger-verified remediation, not the doctor's claim alone", errDoctorNoResume)
		}
		if err := s.LeadDecision(ctx, w, true); err != nil {
			return v.Action, doctor.OutcomeRefused, 0, err
		}
		return v.Action, doctor.OutcomeResumed, 0, nil
	}
	return v.Action, doctor.OutcomeRefused, 0, errors.New("unhandled doctor action")
}

// Keep the actionable findings in private history. The triaged assignment
// identifies the failing gate even when FailedGate fences a later queue stage.
func doctorFeedbackNote(source int64, w ledger.Work, inc doctor.Incident, v doctor.Verdict) string {
	gate := inc.Actor + " / " + inc.Stage
	if inc.Gate != nil {
		gate += " / " + inc.Gate.Label()
	}
	return fmt.Sprintf("Feedback #%d for source #%d stopped at %s. Review events:work/%d before authorizing a distinct repair. Finding: %s. Suggested fix: %s. Regression check: %s. Evidence: %s",
		w.ID, source, gate, w.ID, doctor.ClampLine(v.Diagnosis, 300),
		doctor.ClampLine(v.SuggestedFix, 300), doctor.ClampLine(v.RegressionCheck, 300),
		doctor.ClampLine(inc.Excerpts[w.ID], 300))
}

// doctorFeedback turns a feedback verdict into the linked repair brief that
// carries it, bounded inside the ledger's title, criteria and note limits.
func doctorFeedback(w ledger.Work, v doctor.Verdict) doctor.Verdict {
	criteria := v.Diagnosis
	if v.SuggestedFix != "" {
		criteria += " Suggested fix: " + v.SuggestedFix
	}
	if v.RegressionCheck != "" {
		criteria += " Regression check: " + v.RegressionCheck
	}
	title := doctor.ClampLine(fmt.Sprintf("Builder feedback for work %d: %s", w.ID, doctor.ClampLine(v.Diagnosis, 120)), doctor.MaxRepairTitle)
	return doctor.Verdict{Action: doctor.Repair, Code: v.Code, Diagnosis: v.Diagnosis,
		RepairCriteria: doctor.ClampLine(criteria, doctor.MaxCriteria), RepairTitle: title}
}

// doctorFeedbackGoal names one Builder feedback brief by its source work,
// the failed submission and the failure key, which ignores run headers,
// revisions, hex identifiers and numbers. Main moving under an unchanged
// submission and failure keeps the name, so restarts, competing loops and
// concurrent calls find the one brief already commissioned. A new
// submission or a materially different failure is a new name.
func doctorFeedbackGoal(w ledger.Work) string {
	sum := sha256.Sum256([]byte(fmt.Sprintf("%d\x00%s\x00%s", w.ID, w.Head, doctorFailureKey(w))))
	return fmt.Sprintf("Doctor feedback for work %d failure %x", w.ID, sum[:8])
}

// doctorFailureKey is the stable key of the failure feedback addresses: the
// signatures of the reason, the reported hold block and the attention text.
// A held or header-only failure can carry none of them, so distinct block
// text never collapses onto one key: the exact text binds instead, and work
// without any failure evidence binds its epoch.
func doctorFailureKey(w ledger.Work) string {
	var parts []string
	if sig := ledger.FailureSignature(w.Reason); sig != "" {
		parts = append(parts, "reason:"+sig)
	}
	if block := doctor.HoldBlock(w.Reason); block != "" {
		if sig := ledger.FailureSignature(block); sig != "" {
			parts = append(parts, "block:"+sig)
		}
	}
	if sig := ledger.FailureSignature(w.Attention); sig != "" {
		parts = append(parts, "attention:"+sig)
	}
	if len(parts) > 0 {
		return strings.Join(parts, "\x00")
	}
	if text := strings.TrimSpace(w.Reason + "\n" + w.Attention); text != "" {
		sum := sha256.Sum256([]byte(text))
		return fmt.Sprintf("text:%x", sum[:12])
	}
	return fmt.Sprintf("epoch:%d", w.Epoch)
}

// doctorFeedbackApply commissions actionable Builder feedback at most once
// per source work, failed submission and failure. The ledger goal is the
// dedup record: an existing brief is reused, never reissued. While it is in
// progress the incident waits on it. Once it is live, parked doctor-owned
// work resumes through the Lead decision only with ledger-verified
// remediation after its latest failure or conflict and within the resume
// bound; otherwise the specific blocker is recorded. Held and owned work,
// budgets and evidence never change here.
func doctorFeedbackApply(ctx context.Context, s *ledger.Store, st ledger.State, w ledger.Work, v doctor.Verdict, incident, code string) (string, int64, error) {
	goal := doctorFeedbackGoal(w)
	ids, err := s.Goal(ctx, goal)
	if err != nil {
		return doctor.OutcomeRefused, 0, err
	}
	if len(ids) == 0 {
		// Keep the creation boundary safe for direct callers too. Existing
		// plans above still follow the same verification path below.
		source, err := s.DoctorFeedbackSource(ctx, w.ID)
		if err != nil {
			return doctor.OutcomeRefused, 0, err
		}
		if source != 0 {
			return doctor.OutcomeRefused, 0, fmt.Errorf("%w: feedback #%d for source #%d requires operator review", errDoctorFeedbackBlocked, w.ID, source)
		}
		f := doctorFeedback(w, v)
		brief := ledger.Brief{Title: f.RepairTitle, Feature: w.Feature,
			Criteria: fmt.Sprintf("Doctor incident %s (%s) for work %d. %s", incident, f.Code, w.ID, f.RepairCriteria)}
		// Attribute the actual failed check from trusted ledger provenance
		// bound to this submission, never from FailedGate ordering state,
		// private prose or model text.
		if fp, ok := w.SubmissionFailure(); ok {
			if fp.Stage == "review" && fp.Actor == "Code Reviewer" {
				// A feedback worker starts from a fresh checkout. A diagnosis alone
				// can omit the exact assertion that the rejected change missed.
				brief.Criteria += fmt.Sprintf("\nReview rejected submission %s for %s. Fix the original failure and keep the checks enabled.", w.Head, w.Title)
				// Preserve literal paths and multiline inputs. Never pass a partial
				// requirement or copy private review output into another brief.
				if w.Criteria != "" && len(w.Criteria) <= doctor.MaxCriteria {
					brief.Criteria += "\nOriginal acceptance criteria\n" + w.Criteria
				}
			} else {
				brief.Criteria += fmt.Sprintf("\nFailed check: %s (%s) on submission %s.", fp.Actor, fp.Stage, w.Head)
			}
		}
		created, perr := s.Plan(ctx, goal, []ledger.Brief{brief})
		if perr == nil && len(created) > 0 {
			return doctor.OutcomeRepairing, created[0], nil
		}
		// A concurrent call committed the same goal first, possibly with
		// different wording: reuse its brief instead of a second one.
		again, gerr := s.Goal(ctx, goal)
		if gerr != nil || len(again) == 0 {
			if perr == nil {
				perr = errors.New("the feedback brief was not created")
			}
			return doctor.OutcomeRefused, 0, errors.Join(perr, gerr)
		}
		ids = again
	}
	id := ids[0]
	brief, err := doctorPreview(ctx, s, id)
	if err != nil {
		return doctor.OutcomeInvestigating, id, err
	}
	blocked := func(reason string) (string, int64, error) {
		return doctor.OutcomeObserved, id, fmt.Errorf("%w: feedback brief #%d for work %d %s", errDoctorFeedbackBlocked, id, w.ID, reason)
	}
	switch {
	case brief.Held():
		return blocked("is held for QA attention; the hold stays with its owner and the feedback is not reissued")
	case brief.Stage == "archived":
		return blocked("was archived without resolving the unchanged failure; it is not reissued")
	case brief.Parked():
		return blocked("failed its own checks and is parked; it is not reissued")
	case brief.Stage != "live":
		return doctor.OutcomeRepairing, id, nil
	}
	if !w.Parked() || w.Held() {
		return blocked("went live but the work still fails with the same submission and failure; no automatic recovery path applies")
	}
	if w.LeadPlan != nil || !parkedRemediationVerified(st, w, id, "live") {
		return blocked("went live but the ledger shows no remediation after the latest failure or conflict of the same submission")
	}
	resumes, err := s.DoctorResumes(ctx, code)
	if err != nil {
		return doctor.OutcomeInvestigating, id, err
	}
	if resumes >= doctor.MaxResumes {
		return blocked("went live but the incident reached its resume bound")
	}
	if err = s.LeadDecision(ctx, w, true); err != nil {
		return doctor.OutcomeRefused, id, err
	}
	return doctor.OutcomeResumed, id, nil
}

// doctorLinkHolds links one commissioned repair to every eligible hold of a
// shared incident that has none, each under its own claim and the unchanged
// epoch, candidate and text checks, and binds each linked hold to that exact
// state in bound. A changed hold keeps waiting.
func doctorLinkHolds(ctx context.Context, s *ledger.Store, st ledger.State, affected []int64, repair int64, note string, bound map[int64]string) error {
	if repair == 0 {
		return nil
	}
	var failures error
	for _, id := range affected {
		held, err := doctorPreview(ctx, s, id)
		if err != nil || !held.Held() {
			continue
		}
		// A repair that already went live before this hold blocked belongs
		// to an earlier occurrence and never covers the new hold.
		if _, live := repairLiveAt(st, repair); live && !liveAfter(st, id, "attention", repair) {
			continue
		}
		if held.HoldRepair == repair {
			// Already linked: bind it once, never re-bind a drifted hold.
			if _, ok := bound[id]; !ok {
				bound[id] = holdBinding(held)
			}
			continue
		}
		if held.HoldRepair != 0 {
			continue
		}
		claimed, err := s.ClaimHold(ctx, id)
		if errors.Is(err, ledger.ErrStale) {
			continue
		}
		if err == nil {
			err = s.LinkHoldRepair(ctx, claimed, repair, note)
			switch {
			case err == nil:
				bound[id] = holdBinding(claimed)
			case errors.Is(err, ledger.ErrStale):
				err = nil
			default:
				err = errors.Join(err, s.ReleaseHold(ctx, claimed.ID))
			}
		}
		if err != nil {
			failures = errors.Join(failures, fmt.Errorf("hold #%d: %w", id, err))
		}
	}
	return failures
}

// holdBinding is the exact state a hold was linked in: its epoch, candidate
// and a digest of its attention text. It stays in the private history.
func holdBinding(w ledger.Work) string {
	sum := sha256.Sum256([]byte(w.Attention))
	return fmt.Sprintf("%d:%s:%x", w.Epoch, w.Candidate, sum[:8])
}

// ResolveIncident closes a stuck incident on operator instruction and
// publishes the closed marker, so competing loops on other hosts stop too.
// Only a changed epoch or revision reopens it.
func (p Project) ResolveIncident(ctx context.Context, s *ledger.Store, id string) (bool, error) {
	dir := p.doctorDir()
	if dir == "" {
		return false, errors.New("doctor history directory is not set")
	}
	lock, err := doctor.Lock(ctx, dir)
	if err != nil {
		return false, err
	}
	defer lock.Close()
	h, err := doctor.Load(dir)
	if err != nil {
		return false, err
	}
	found := h.Find(id)
	if found == nil {
		return false, nil
	}
	// The operator closes the occurrence they saw. Work that moved to a new
	// epoch is a new question: the record stays open and nothing publishes.
	if s != nil && found.Task != 0 {
		current, err := doctorPreview(ctx, s, found.Task)
		if err != nil {
			return true, err
		}
		if current.Epoch != found.Epoch {
			return true, ledger.ErrStale
		}
	}
	now := time.Now()
	record := h.ResolveByID(id, now)
	if err = h.Save(dir); err != nil {
		return true, err
	}
	if s == nil || record.Task == 0 {
		return true, nil
	}
	return true, p.publishDoctor(ctx, s, record.Task, doctor.IncidentCode(record.Key), record, now)
}

// DoctorHistory reads the safe public incident view.
func (p Project) DoctorHistory() ([]doctor.Public, error) {
	dir := p.doctorDir()
	if dir == "" {
		return nil, nil
	}
	h, err := doctor.Load(dir)
	if err != nil {
		return nil, err
	}
	out := make([]doctor.Public, 0, len(h.Incidents))
	for _, r := range h.Incidents {
		out = append(out, r.Public())
	}
	return out, nil
}

// DoctorHome is where mw keeps the private doctor history: MW_DOCTOR_DIR or
// PROJECT.doctor beside the project file, never inside the repository.
func DoctorHome(project string) string {
	dir := os.Getenv("MW_DOCTOR_DIR")
	if dir == "" && project != "" {
		dir = project + ".doctor"
	}
	if dir == "" {
		return ""
	}
	abs, err := filepath.Abs(dir)
	if err != nil {
		return ""
	}
	return abs
}

// doctorAgent reserves the approved agent one doctor call runs on. With
// ReviewAccounts it is a configured Code Reviewer alias that did not build
// the work, admitted through the same reservation as code review: Factory
// Settings switches, registry health, host, role, credit, spending limit
// and session slot. The slot stays held until release. Only identity
// labels are returned, never a credential. Without account pools the
// doctor keeps the Coordinator's single identity. A non-empty wait means
// no approved agent is available now.
func (p Project) doctorAgent(w ledger.Work) ([]string, func(), string, error) {
	none := func() {}
	if len(p.ReviewAccounts) == 0 {
		return nil, none, "", nil
	}
	alias, slot, wait, err := p.reserve(ledger.Work{ID: w.ID, Retries: w.Retries, Stage: "review", Builders: w.Builders})
	if err != nil {
		return nil, none, "", err
	}
	if wait == "" && alias == "" {
		wait = "No approved Code Reviewer alias is available"
	}
	if wait != "" {
		if slot != nil {
			slot.Close()
		}
		return nil, none, wait, nil
	}
	env := []string{"MW_ACCOUNT=" + alias}
	if slot == nil {
		return env, none, "", nil
	}
	harness, model := slot.snapshot.Setup("reviewer")
	if harness != "" {
		env = append(env, "MW_HARNESS="+harness)
	}
	if model != "" {
		env = append(env, "MW_MODEL="+model)
	}
	if slot.snapshot.MaxCents > 0 {
		env = append(env, fmt.Sprintf("MW_MAX_CENTS=%d", slot.snapshot.MaxCents))
	}
	return env, func() { slot.Close() }, "", nil
}
