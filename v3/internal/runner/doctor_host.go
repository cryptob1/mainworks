package runner

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"mainworks.local/v3/internal/doctor"
	"mainworks.local/v3/internal/ledger"
)

// The Coordinator owns this decision even for custom Doctor executables.
// Drop all model-supplied brief fields before either commissioning path.
func routeDoctorVerdict(inc doctor.Incident, v doctor.Verdict) doctor.Verdict {
	if fault := inc.HostFault(); fault != "" {
		v.Code = fault
		switch v.Action {
		case doctor.Repair, doctor.Feedback, doctor.Escalate:
			return doctor.Verdict{Action: doctor.Escalate, Code: fault}
		}
	}
	return v
}

func hostAdvice(fault string) string {
	switch fault {
	case "infra-namespace":
		return "Check user namespace availability, nesting depth and host limits."
	case "infra-network":
		return "Check DNS resolution and permitted connectivity from the runner."
	case "infra-disk":
		return "Check free disk space, inodes and workspace quotas."
	case "infra-oom":
		return "The kernel killed a process in the job cgroup. Check host memory pressure and the configured -memory limit."
	}
	return ""
}

// Only the private history contains the host and evidence reference.
func hostNote(inc doctor.Incident) string {
	return fmt.Sprintf("Operator: %s Verify the failed check under normal isolation before retrying. Host %q. Evidence: events:work/%d and the affected work events.",
		hostAdvice(inc.HostFault()), doctor.ClampLine(inc.Host, 100), inc.Primary.ID)
}

// DoctorLast returns just the newest marker for a shared incident. Inspect
// the snapshot's individual markers so a recovered primary cannot obscure
// the decision for a sibling. Only Coordinator-written markers count.
func hostMarked(st ledger.State, w ledger.Work, code string) bool {
	prefix := fmt.Sprintf("incident %s epoch %d checked %s until ", code, w.Epoch, doctorEscalatedCheck)
	for _, e := range st.Events {
		if e.WorkID == w.ID && e.Actor == "Factory Doctor" && e.Action == "doctor "+code && strings.HasPrefix(e.Detail, prefix) {
			return true
		}
	}
	return false
}

func hostDecision(st ledger.State, inc doctor.Incident, code string) bool {
	for _, w := range st.Work {
		if slices.Contains(inc.Affected, w.ID) && hostMarked(st, w, code) {
			return true
		}
	}
	return false
}

// Bind every action to the triaged snapshot. A sibling that moved while
// the Doctor ran must be triaged again. The ledger checks the epoch under
// lock and preserves any existing Lead escalation at that epoch.
func (p Project) escalateHost(ctx context.Context, s *ledger.Store, st ledger.State, inc doctor.Incident, code string, now time.Time) error {
	var failures error
	fault := inc.HostFault()
	for _, w := range st.Work {
		if !slices.Contains(inc.Affected, w.ID) || p.doctorLeadOwned(w) || hostMarked(st, w, code) {
			continue
		}
		var err error
		epoch := w.Epoch
		if w.NeedsLead() {
			_, err = s.LeadFollowUp(ctx, w, ledger.FollowUpAnswer{Action: "escalate", Reason: fault + ". " + hostAdvice(fault)})
			// A successful Lead decision advances the epoch exactly once.
			epoch++
		} else {
			err = s.DoctorEscalate(ctx, w, code+"-"+fault)
		}
		if errors.Is(err, ledger.ErrStale) {
			continue
		}
		if err == nil {
			err = s.DoctorSeen(ctx, w.ID, code, ledger.DoctorMarker{
				Epoch: epoch, Checked: doctorEscalatedCheck, Until: now.Add(escalatedWait),
			})
		}
		if err != nil {
			failures = errors.Join(failures, fmt.Errorf("work %d: %w", w.ID, err))
		}
	}
	return failures
}
