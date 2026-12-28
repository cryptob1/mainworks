package doctor

import (
	"fmt"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"mainworks.local/v3/internal/diagnose"
	"mainworks.local/v3/internal/ledger"
)

// Trigger names, fixed strings safe for records and labels.
const (
	TriggerRecurring = "recurring-failure"
	TriggerQABlock   = "qa-block"
	TriggerExpired   = "expired-assignment"
	TriggerStalled   = "stalled-assignment"
	TriggerAgent     = "agent-unavailable"
	TriggerQueue     = "queue-stalled"
	TriggerExplicit  = "explicit-request"
)

const (
	// StallAfter is how long unleased claimed or dispatchable work may sit
	// unchanged. A live lease is never aged: only its expiry is a signal.
	StallAfter = 30 * time.Minute
	// AgentGrace matches the Lead's wait before an account wait needs help.
	AgentGrace = 15 * time.Minute
)

// Occurrence is one flagged work item. For a failure, actor, stage, host,
// epoch and revision come from the authoritative latest failing event and
// the assignment that preceded it, never from prose quoted inside another
// role's verdict and never from the work's current position.
type Occurrence struct {
	Work                                   ledger.Work
	Trigger, Actor, Stage                  string
	Epoch                                  int64
	Host, Revision, Reason, Cause, Excerpt string
	RetryStop                              *RetryStop
}

// RetryStop describes why one item stopped dispatching. Only recorded
// identifiers, the retry role and the counter reach operator inspection.
// The private summary stays out of the incident key and shared history.
type RetryStop struct {
	Task        int64  `json:"task"`
	FailedEvent int64  `json:"failed_event,omitempty"`
	RetryEvent  int64  `json:"retry_event"`
	Actor       string `json:"actor"`
	Retries     int    `json:"retries"`
	Summary     string `json:"-"`
}

// Incident groups occurrences that share actor, stage and cause. Detail is
// the bounded private wait description of the primary item.
type Incident struct {
	Gate                       *GateIncident
	Key, Trigger, Stage, Actor string
	Epoch                      int64
	Host, Revision, Cause      string
	Detail                     string
	Affected                   []int64
	Primary                    ledger.Work
	RetryStops                 map[int64]RetryStop `json:"-"`
	Excerpts                   map[int64]string    `json:"-"`
}

// HostFault returns a fixed operator code only for a provisioning fault
// identified by triage. Verdict text, retry summaries and generic sandbox
// errors cannot establish that the host needs intervention.
func (inc Incident) HostFault() string {
	if inc.Trigger != TriggerRecurring || verdictActor(inc.Actor, inc.Detail) {
		return ""
	}
	cause := inc.Cause
	if inc.Host != "" {
		cause = strings.TrimSuffix(cause, "@"+inc.Host)
	}
	switch cause {
	case "infra:namespace":
		return "infra-namespace"
	case "infra:network":
		return "infra-network"
	case "infra:disk":
		return "infra-disk"
	case "infra:oom":
		return "infra-oom"
	default:
		return ""
	}
}

// Triage flags work that needs investigation and groups it into incidents.
// Healthy work, paused projects and normal waits produce nothing. workers is
// the configured worker count: dispatchable queue work is only a candidate
// stall while a configured worker is free.
func Triage(state ledger.State, now time.Time, workers int) []Incident {
	if state.Paused {
		return nil
	}
	gates, covered := gateIncidents(state, now)
	grouped := map[string]*Incident{}
	var order []string
	for _, o := range occurrences(state, now, workers) {
		if covered[o.Work.ID] && o.Trigger == TriggerRecurring {
			continue
		}
		key := Signature(o)
		g, ok := grouped[key]
		if !ok {
			g = &Incident{Key: key, Trigger: o.Trigger, Stage: o.Stage, Actor: o.Actor, Cause: o.Cause}
			grouped[key] = g
			order = append(order, key)
		}
		g.Affected = append(g.Affected, o.Work.ID)
		if o.RetryStop != nil {
			if g.RetryStops == nil {
				g.RetryStops = make(map[int64]RetryStop)
			}
			g.RetryStops[o.Work.ID] = *o.RetryStop
		}
		if o.Excerpt != "" {
			if g.Excerpts == nil {
				g.Excerpts = make(map[int64]string)
			}
			g.Excerpts[o.Work.ID] = o.Excerpt
		}
		if g.Primary.ID == 0 || o.Work.ID < g.Primary.ID {
			g.Primary, g.Epoch, g.Host = o.Work, o.Epoch, o.Host
			if o.Revision != "" {
				g.Revision = o.Revision
			}
			if o.Trigger != TriggerRecurring && o.Trigger != TriggerQABlock {
				g.Detail = o.Reason
			}
		}
		if triggerRank(o.Trigger) < triggerRank(g.Trigger) {
			g.Trigger = o.Trigger
		}
	}
	out := make([]Incident, 0, len(order))
	for _, key := range order {
		g := grouped[key]
		sort.Slice(g.Affected, func(i, j int) bool { return g.Affected[i] < g.Affected[j] })
		out = append(out, *g)
	}
	return append(gates, out...)
}

// Signature is the incident identity of an occurrence.
func Signature(o Occurrence) string {
	cause := o.Cause
	if cause == "" {
		cause = "no-reason"
	}
	return o.Actor + "|" + o.Stage + "|" + cause
}

// failureContext is the stage and host of the assignment that preceded a
// failing event.
type failureContext struct {
	stage, host string
}

// supervisory reports events that are Coordinator bookkeeping, never the
// latest thing that happened to the work: doctor markers, hold linkage and
// escalation signals must not hide the authoritative failing event.
func supervisory(action string) bool {
	return strings.HasPrefix(action, "doctor ") || strings.HasPrefix(action, "hold") || action == "escalated"
}

func occurrences(state ledger.State, now time.Time, workers int) []Occurrence {
	if state.Paused {
		return nil
	}
	queue := map[int64]ledger.QueueReason{}
	for _, q := range state.Queue {
		queue[q.WorkID] = q
	}
	// A failing event is recorded at the post-transition stage, so the
	// assignment immediately before it names the stage and host the fault
	// happened on. Authoritative verdicts are never overwritten by older
	// operational faults: the latest failing event of the work always wins.
	lastFailed := map[int64]ledger.Event{}
	failCtx := map[int64]failureContext{}
	pending := map[int64]failureContext{}
	latest := map[int64]ledger.Event{}
	for _, e := range state.Events {
		switch {
		case e.Action == "assigned" || e.Action == "recovered":
			pending[e.WorkID] = failureContext{stage: e.Stage, host: detailHost(e.Detail)}
		case e.Action == "failed":
			lastFailed[e.WorkID] = e
			failCtx[e.WorkID] = pending[e.WorkID]
		}
		if !supervisory(e.Action) {
			latest[e.WorkID] = e
		}
	}
	leases := 0
	done := map[int64]bool{}
	for _, w := range state.Work {
		if w.Owner != "" && w.Expires != nil && now.Before(*w.Expires) {
			leases++
		}
		done[w.ID] = w.Stage == "live" || w.Stage == "archived"
	}
	// With every configured worker holding a live lease, a queue wait is the
	// healthy steady state of a loaded loop.
	idle := workers < 1 || leases < workers
	var occs []Occurrence
	for _, w := range state.Work {
		if done[w.ID] {
			continue
		}
		leased := w.Expires != nil && now.Before(*w.Expires)
		last, ok := latest[w.ID]
		failed := ok && last.Action == "failed"
		base := Occurrence{Work: w, Actor: ledger.StageActor(w.Stage), Stage: w.Stage, Epoch: w.Epoch, Host: w.Machine}
		switch {
		case w.Held():
			cause := holdCause(w)
			base.Trigger, base.Actor, base.Stage, base.Revision, base.Reason, base.Cause = TriggerQABlock, "Validator", "validation", w.Candidate, cause, cause
			occs = append(occs, base)
		case w.Waiting != "":
			if now.Sub(w.Updated) > AgentGrace {
				base.Trigger, base.Reason, base.Cause = TriggerAgent, "waiting on "+w.Waiting, "agent:"+slug(w.Waiting, 60)
				occs = append(occs, base)
			}
		case leased:
			// A live lease waits: only its expiry is a signal.
		case w.Expires != nil && w.Owner != "":
			base.Trigger, base.Reason, base.Cause = TriggerExpired, "lease expired", "lease-expired"
			occs = append(occs, base)
		case w.Owner != "" && now.Sub(w.Updated) > StallAfter:
			base.Trigger, base.Reason, base.Cause = TriggerStalled, "no progress under an owner", "stalled"
			occs = append(occs, base)
		case failed && w.RetryAt != nil && w.RetryAt.After(now):
			// Still backing off: a normal wait.
		case failed && (w.Failures+w.Retries >= 2 || w.Parked() || infraFault(last)):
			occs = append(occs, failureOf(w, last, failCtx[w.ID]))
		case w.Parked():
			// Parked work keeps the identity of its latest failing event even
			// after newer supervisory events.
			fl, hasFailure := lastFailed[w.ID]
			if hasFailure {
				base = failureOf(w, fl, failCtx[w.ID])
			} else if last.Action == "retry" && w.Retries >= 3 && infraFault(last) {
				// With no earlier verdict, use the exhausted retry's own
				// role and assignment, including its host for grouping.
				base = failureOf(w, last, pending[w.ID])
			} else {
				base.Trigger, base.Reason = TriggerRecurring, w.Reason
				base.Cause, _ = classify(base.Actor, w.Reason, w.ID)
				base.Excerpt = diagnose.ExcerptFor(base.Actor, w.Reason, 1024)
			}
			// A pass, new assignment or later verdict supersedes a retry.
			// RetryAt is also set on the retry that exhausts the budget.
			if last.Action == "retry" && w.Retries >= 3 {
				base.RetryStop = retryStop(w, fl, last)
			}
			occs = append(occs, base)
		case idle && w.Owner == "" && (w.Stage == "queued" || w.Stage == "ready") && queueStalled(queue[w.ID], w, done, now):
			q := queue[w.ID]
			base.Trigger, base.Reason, base.Cause = TriggerQueue, queueDetail(q, w), "queue:"+slug(queueReason(q, w), 60)
			occs = append(occs, base)
		}
	}
	return occs
}

func retryStop(w ledger.Work, failed, retry ledger.Event) *RetryStop {
	actor := retry.Actor
	if actor == "" {
		actor = ledger.StageActor(retry.Stage)
	}
	stop := &RetryStop{Task: w.ID, FailedEvent: failed.ID, RetryEvent: retry.ID, Actor: actor, Retries: w.Retries}
	if failed.Action == "failed" {
		stop.Summary = fmt.Sprintf("Authoritative failure (event %d, %s)\n%s\n",
			failed.ID, clamp(failed.Actor, 60), diagnose.SummaryFor(failed.Actor, failed.Detail, 400))
	}
	stop.Summary += fmt.Sprintf("Parked after %d infrastructure retries. Latest retry (event %d, %s).",
		w.Retries, retry.ID, clamp(actor, 60))
	if fault := diagnose.Parse(actor, retry.Detail); fault.Kind == diagnose.Infrastructure {
		stop.Summary += "\nInfrastructure: " + fault.Infrastructure
	}
	return stop
}

// failureOf builds the occurrence of the authoritative failing event: the
// event's own actor, the stage of the assignment that preceded it, and the
// host of the event's own role line, then the preceding assignment, then
// the work record. Quoted prose from another role never renames the host.
func failureOf(w ledger.Work, e ledger.Event, ctx failureContext) Occurrence {
	actor, eventStage, host := eventRole(e, ctx.stage)
	if host == "" {
		host = ctx.host
	}
	if host == "" {
		host = w.Machine
	}
	revision := w.Candidate
	if revision == "" {
		revision = e.Revision
	}
	cause, infra := classify(actor, e.Detail, w.ID)
	if infra && host != "" {
		cause += "@" + host
	}
	return Occurrence{Work: w, Trigger: TriggerRecurring, Actor: actor, Stage: eventStage, Epoch: w.Epoch,
		Host: host, Revision: revision, Reason: e.Detail, Cause: cause,
		Excerpt: diagnose.ExcerptFor(actor, e.Detail, 1024)}
}

// roleHeader is the role line the runner writes at the top of a result:
// "Owner · host · elapsed · base …". It is read for the host only when it
// names the event's own role, so quoted output never renames a verdict.
var roleHeader = regexp.MustCompile(`(?m)^(Builder|Verifier|Test Runner|Code Reviewer|Validator|Merge writer|Deployer) · ([^\n·]+?) · `)

func eventRole(e ledger.Event, assigned string) (actor, stage, host string) {
	actor, stage = e.Actor, e.Stage
	if actor == "" {
		actor = ledger.StageActor(e.Stage)
	}
	if assigned != "" {
		stage = assigned
	}
	for _, m := range roleHeader.FindAllStringSubmatch(e.Detail, -1) {
		if m[1] == actor {
			return actor, stage, strings.TrimSpace(m[2])
		}
	}
	return actor, stage, ""
}

// holdCause is the bounded reported block of a hold. The attention text is
// identical boilerplate for every hold; the cause follows the blocked marker
// in the reason. A hold without one stays distinct per item, so ambiguous
// holds never merge under a shared bucket and suppress each other.
func holdCause(w ledger.Work) string {
	if block := HoldBlock(w.Reason); block != "" {
		return "block:" + slug(block, 120)
	}
	return "hold:item-" + strconv.FormatInt(w.ID, 10)
}

// HoldBlock extracts the reported block after the interactive QA marker.
func HoldBlock(reason string) string {
	for _, line := range strings.Split(reason, "\n") {
		if _, rest, ok := strings.Cut(line, "Interactive QA · blocked · "); ok {
			return strings.TrimSpace(rest)
		}
	}
	return ""
}

// queueStalled reports queued or ready work the Coordinator itself would
// dispatch that has not moved. Blocked, dependent, backing-off, leased,
// parked and held items are normal queue states.
func queueStalled(q ledger.QueueReason, w ledger.Work, done map[int64]bool, now time.Time) bool {
	if w.Parked() || w.Attention != "" || w.Waiting != "" || (w.RetryAt != nil && w.RetryAt.After(now)) {
		return false
	}
	for _, id := range append(append([]int64{}, w.Needs...), w.After) {
		if id != 0 && !done[id] {
			return false
		}
	}
	switch q.Reason {
	case "retry", "assigned", "lane", "dependency", "attention", "parked", "paused", "unknown":
		return false
	}
	return q.Blocker == 0 && len(q.Needs) == 0 && now.Sub(w.Updated) > StallAfter
}

func triggerRank(t string) int {
	switch t {
	case TriggerQABlock:
		return 0
	case TriggerRecurring:
		return 1
	case TriggerExpired:
		return 2
	case TriggerStalled:
		return 3
	case TriggerAgent:
		return 4
	}
	return 5
}

// verdictActors record legitimate verdicts. Their quoted prose is never an
// operational fault of their own, and their verdict is always the
// authoritative incident of the work it rejected.
var verdictActors = map[string]bool{"Code Reviewer": true, "Validator": true}

// verdictActor reports whether the actor's detail is its own verdict prose.
// The Coordinator's typed verified-OOM line is not prose: it is minted by
// the trusted runner after the run, so a Validator or Code Reviewer stage
// killed by a verified kernel OOM still triages as the host fault it is.
// The runner quotes every captured claim that starts the typed sentence, so
// candidate text can never open a detail with the trusted line.
func verdictActor(actor, detail string) bool {
	trustedOOM := diagnose.VerifiedOOMAnchored(detail) || strings.HasPrefix(detail, diagnose.VerifiedOOMLine)
	return verdictActors[actor] && !trustedOOM
}

// infraFault reports one failure an operational role classified as
// infrastructure.
func infraFault(e ledger.Event) bool {
	actor, _, _ := eventRole(e, "")
	return !verdictActor(actor, e.Detail) && diagnose.Parse(actor, e.Detail).Kind == diagnose.Infrastructure
}

// classify reduces a failure to its deterministic cause with the existing
// classifier. Review rejections discriminate by their redacted concrete
// finding, and unrecognized failures without a failing test or location stay
// distinct per item so unrelated failures never merge under a shared bucket.
func classify(actor, reason string, workID int64) (string, bool) {
	f := diagnose.Parse(actor, reason)
	switch {
	case f.Kind == diagnose.Infrastructure && !verdictActor(actor, reason):
		// The fixed code keeps a sandbox namespace fault apart from a
		// network or disk fault on the same host.
		code := f.InfraCode
		if code == "" {
			code = "host"
		}
		return "infra:" + code, true
	case f.Kind == diagnose.Infrastructure:
		if key := slug(diagnose.ReviewFinding(reason), 120); key != "" {
			return "verdict|" + key, false
		}
		return "verdict|item-" + strconv.FormatInt(workID, 10), false
	case f.Kind == diagnose.Review:
		if key := slug(diagnose.ReviewFinding(reason), 120); key != "" {
			return f.Kind.String() + "|" + key, false
		}
		return f.Kind.String() + "|item-" + strconv.FormatInt(workID, 10), false
	case f.Test != "":
		return f.Kind.String() + "|test:" + f.Test, false
	case f.Location != "":
		return f.Kind.String() + "|loc:" + f.Location, false
	case f.Kind == diagnose.Timeout:
		return f.Kind.String() + "|item-" + strconv.FormatInt(workID, 10), false
	case f.Kind != diagnose.Unrecognized:
		return f.Kind.String(), false
	}
	return f.Kind.String() + "|item-" + strconv.FormatInt(workID, 10), false
}

// detailHost reads the host from an assigned event detail
// ("Assignment 7 · build-1 · Reserved alias x").
func detailHost(detail string) string {
	for _, part := range strings.Split(detail, "·") {
		part = strings.TrimSpace(part)
		if part != "" && !strings.HasPrefix(part, "Assignment ") && !strings.HasPrefix(part, "Reserved alias ") {
			return part
		}
	}
	return ""
}

// slug reduces text to a bounded comparable form without splitting a
// character. It stays in the private history.
func slug(s string, n int) string {
	s = strings.Join(strings.Fields(strings.ToLower(s)), " ")
	if len(s) > n {
		for n > 0 && !utf8.RuneStart(s[n]) {
			n--
		}
		s = s[:n]
	}
	return strings.Map(func(r rune) rune {
		if unicode.IsLetter(r) || unicode.IsNumber(r) || r == ' ' {
			return r
		}
		return -1
	}, s)
}

func queueReason(q ledger.QueueReason, w ledger.Work) string {
	if q.Reason != "" {
		return q.Reason
	}
	return w.Stage
}

// queueDetail is the bounded wait description sent privately to the doctor.
func queueDetail(q ledger.QueueReason, w ledger.Work) string {
	parts := []string{"Queue wait", "stage " + w.Stage, "reason " + queueReason(q, w)}
	if q.Blocker != 0 {
		parts = append(parts, fmt.Sprintf("blocker #%d (%s)", q.Blocker, q.BlockerStage))
	}
	return strings.Join(parts, " · ")
}
