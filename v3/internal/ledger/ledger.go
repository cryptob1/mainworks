// Package ledger owns the local pilot's transitions. Only the trusted Coordinator
// calls it. Workers receive a checkout and a brief, never this database handle.
package ledger

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"mainworks.local/v3/internal/design"
	"mainworks.local/v3/internal/diagnose"
)

const SessionsBusy = "All eligible sessions busy"

// Fixed notes a launch-classified retry records for Factory. Only these
// exact sentences are kept, and only beside a validated launch code.
const (
	AlternateNote   = "An eligible alternate account can proceed on the retry."
	NoAlternateNote = "No other eligible account is available right now. The retry may reuse this account."
)

type Work struct {
	// Only FirstCandidate fills this private lease snapshot. It never enters
	// the stored body, assignment payload or dashboard.
	scanPrincipal    string
	RetestFirst      bool               `json:"retest_first,omitempty"`
	HoldReviewLane   bool               `json:"hold_review_lane,omitempty"`
	Solo             bool               `json:"solo,omitempty"`
	NeedsTestedBase  bool               `json:"needs_tested_base,omitempty"`
	Isolated         bool               `json:"isolated,omitempty"`
	Suspect          string             `json:"suspect,omitempty"`
	FailedGate       string             `json:"failed_gate,omitempty"`
	LastFailure      *FailureProvenance `json:"last_failure,omitempty"`
	NoBatchCredit    bool               `json:"no_batch_credit,omitempty"`
	Group            string             `json:"group,omitempty"`
	LeadReviewed     bool               `json:"lead_reviewed,omitempty"`
	Machine          string             `json:"machine,omitempty"`
	ResumedFrom      string             `json:"resumed_from,omitempty"`
	SourceChecks     []string           `json:"source_checks,omitempty"`
	CheckedRevision  string             `json:"checked_revision,omitempty"`
	PublishOrder     int64              `json:"publish_order,omitempty"`
	FailedRelease    string             `json:"failed_release,omitempty"`
	IncludedRevision string             `json:"included_revision,omitempty"`
	Repairs          int                `json:"repairs,omitempty"`
	Recheck          bool               `json:"recheck,omitempty"`
	Account          string             `json:"account,omitempty"`
	Harness          string             `json:"harness,omitempty"`
	Model            string             `json:"model,omitempty"`
	Builders         []string           `json:"builders,omitempty"`
	// RetryBuilders lists, oldest first, the Builder aliases whose latest
	// launched attempt on this item ended in an infrastructure retry. Only
	// Finish writes it from the trusted assignment. Any other Builder outcome
	// clears it. Private, never shown in shared views.
	RetryBuilders []string `json:"retry_builders,omitempty"`
	// Launches lists, oldest first, the aliases whose latest attempt failed
	// to launch before any model request, from a validated launch code.
	Launches []string `json:"launches,omitempty"`
	// LaunchNote is the fixed public note of the latest launch failure.
	LaunchNote string `json:"launch_note,omitempty"`
	Waiting    string `json:"waiting,omitempty"`
	Attention  string `json:"attention,omitempty"`

	// WaitingSince marks when the current reviewer wait began. It bounds how
	// long a waiting review keeps its lane and descendants, see retainsWait.
	WaitingSince *time.Time `json:"waiting_since,omitempty"`

	// LeadPlan is the Lead's repair plan for parked Builder rework. The next
	// Builder receives it beside the original failure. It stays private.
	LeadPlan *LeadPlan `json:"lead_plan,omitempty"`

	// Rejection points at the latest actionable test, review or validation
	// rejection of the current submission head. The next Builder receives it
	// beside the current retry diagnostics while only infrastructure retries
	// followed. Private, never shown in shared views. See rejection.go.
	Rejection *Rejection `json:"rejection,omitempty"`

	// Reopening after an accepted plan. LeadInterventions counts the Lead
	// decisions, LeadSeen keeps stable failure signatures already decided
	// and LeadEscalated ends automatic reopening. All stay private.
	LeadInterventions int      `json:"lead_interventions,omitempty"`
	LeadSeen          []string `json:"lead_seen,omitempty"`
	LeadEscalated     bool     `json:"lead_escalated,omitempty"`

	// QA attention hold investigation. HoldSeen is the key of the hold the
	// Lead last handled, HoldAt marks an undecided claim and HoldRepair links
	// the commissioned repair. HoldIssue is a fixed reason the Lead could not
	// answer, HoldFailures and HoldRetryAt back off a failing adapter.
	// HoldNote is only filled for mw attention. None reach shared views.
	HoldSeen     string     `json:"hold_seen,omitempty"`
	HoldAt       *time.Time `json:"hold_at,omitempty"`
	HoldRepair   int64      `json:"hold_repair,omitempty"`
	HoldIssue    string     `json:"hold_issue,omitempty"`
	HoldFailures int        `json:"hold_failures,omitempty"`
	HoldRetryAt  *time.Time `json:"hold_retry_at,omitempty"`
	HoldNote     string     `json:"hold_note,omitempty"`

	// Hold is the safe public view of an unresolved QA hold on shared
	// dashboard views: what the check could not verify, who acts next and
	// whether evidence was archived. The raw attention text above stays
	// private there. The JSON key avoids the client's own `hold` stage
	// string. See publicHolds.
	Hold *HoldPublic `json:"qa_hold,omitempty"`

	// Ordered merge queue. Lane records entry order, QueueAfter binds the
	// item to its expected predecessor work and QueueBase is that
	// predecessor's proven candidate commit. See queue.go.
	Lane             int64  `json:"lane,omitempty"`
	QueueAfter       int64  `json:"queue_after,omitempty"`
	QueueBase        string `json:"queue_base,omitempty"`
	StalePredecessor string `json:"stale_predecessor,omitempty"`
	CostWait         string `json:"cost_wait,omitempty"`
	CostBlocker      int64  `json:"cost_blocker,omitempty"`
	// QueuedSince marks when the current Builder submission joined the test
	// queue. Predecessor losses, infrastructure retries, deferred and
	// isolated retests keep it. Only a new Builder head resets it. Rows
	// without it rank as oldest so an older ledger drains in ID order.
	// See docs/queue-fairness.md.
	QueuedSince *time.Time `json:"queued_since,omitempty"`

	Needs  []int64  `json:"needs,omitempty"`
	Proofs []string `json:"proofs,omitempty"`
	// Deployment identifies the exact staging release attempt that installed
	// Candidate. The Coordinator mints it once when the item advances from
	// merged to released, and every member of a combined release shares it.
	// Acceptance evidence and receipts bind to it, so a redeployed revision
	// can never reuse a receipt from an earlier deployment.
	Deployment string          `json:"deployment,omitempty"`
	Expires    *time.Time      `json:"expires,omitempty"`
	Legacy     json.RawMessage `json:"legacy,omitempty"`
	Goal       string          `json:"goal,omitempty"`
	After      int64           `json:"after,omitempty"`
	Failures   int             `json:"failures,omitempty"`
	Retries    int             `json:"retries,omitempty"`
	Recoveries int             `json:"recoveries,omitempty"`
	// Conflicts counts early conflict returns. It stays separate from
	// Failures: a conflict caused by a new base is not a failed check.
	Conflicts int `json:"conflicts,omitempty"`
	// ConflictSeen is "base:head" of the latest early conflict check, so a
	// submission is inspected once per main revision. It never approves.
	ConflictSeen string `json:"conflict_seen,omitempty"`
	TestWaitMS   int64  `json:"test_wait_ms,omitempty"`
	// TestAdmitted records that the trusted test adapter has admitted this
	// candidate into a real test attempt. Absent means unknown: adapters
	// without a trusted signal never gate speculative successors. Written
	// only by the Coordinator from the trusted progress report, fenced by
	// the current assignment. See TestAdmission below.
	TestAdmitted *bool `json:"test_admitted,omitempty"`
	// TestStarted records when the current Test Runner assignment was
	// claimed, persisted on the row for verifying claims so an early review
	// knows the elapsed seconds of the running test. Finish stores the
	// attempt's observed runtime in LastTestSeconds; an early review
	// rejection estimates the remaining test runtime it avoids from that
	// recorded duration. Set by claim for verifying, cleared for every
	// other stage and stripped from shared views. See earlyreview.go.
	TestStarted *time.Time `json:"test_started,omitempty"`
	// LastTestSeconds is the observed runtime of this item's most recent
	// completed Test Runner attempt (verifying passed or failed), recorded
	// by Finish. It is the per-item duration an early review rejection
	// uses to estimate the remaining test seconds it avoids, independent
	// of the command timeout lease. See earlyreview.go.
	LastTestSeconds float64    `json:"last_test_seconds,omitempty"`
	Slot            bool       `json:"slot,omitempty"`
	RetryAt         *time.Time `json:"retry_at,omitempty"`
	ID              int64      `json:"id"`
	Title           string     `json:"title"`
	Criteria        string     `json:"criteria"`
	Feature         int        `json:"feature"`
	Priority        int        `json:"priority"`
	Stage           string     `json:"stage"`
	RehearsalBase   string     `json:"rehearsal_base,omitempty"`
	Base            string     `json:"base"`
	Head            string     `json:"head"`
	Candidate       string     `json:"candidate"`

	// Early review state for the current candidate, written only when the
	// Coordinator enabled early review (SetEarlyReview). See earlyreview.go
	// and docs/early-review.md. EarlyReview holds the per-candidate state:
	// approved (pending, consumed by a passed test of the same candidate),
	// rejected, deferred (reviewer asked for the test evidence), skipped
	// (attempt bound) or consumed. EarlySavedSeconds is the test time
	// saved: the estimated remaining Test Runner runtime an early rejection
	// avoided, taken from the item's recorded last test duration, or on a
	// first test run from the recent recorded test durations of the
	// project, minus the elapsed seconds and bounded by the unexpired
	// test lease (with no recorded duration anywhere it is the lease
	// remainder, an explicit upper bound; the rejection event records the
	// source).
	// EarlyWastedSeconds is review time
	// spent on candidates whose test then failed. Recorded per item,
	// reported in state output.
	EarlyReview    string     `json:"early_review,omitempty"`
	EarlyCandidate string     `json:"early_candidate,omitempty"`
	EarlyBase      string     `json:"early_base,omitempty"`
	EarlyLease     string     `json:"early_lease,omitempty"`
	EarlyOwner     string     `json:"early_owner,omitempty"`
	EarlyExpires   *time.Time `json:"early_expires,omitempty"`
	EarlyStarted   *time.Time `json:"early_started,omitempty"`
	EarlyAttempts  int        `json:"early_attempts,omitempty"`
	// EarlyClaims counts every early review claim of this candidate and is
	// never refunded, so claim and fault event actions stay unique per
	// epoch even after a released wait (events are unique per work, epoch
	// and action). Only EarlyAttempts feeds the attempt bound.
	EarlyClaims        int       `json:"early_claims,omitempty"`
	EarlySeconds       float64   `json:"early_seconds,omitempty"`
	EarlySavedSeconds  float64   `json:"early_saved_seconds,omitempty"`
	EarlyWastedSeconds float64   `json:"early_wasted_seconds,omitempty"`
	Owner              string    `json:"owner"`
	Epoch              int64     `json:"epoch"`
	Updated            time.Time `json:"updated_at"`
	Reason             string    `json:"reason"`
}

// FailureProvenance records the trusted ledger stage and actor of the latest
// actual check failure, bound to the submission head that failed. Unlike
// FailedGate (merge-queue ordering state), it is written only by Finish from
// the active assignment and cleared when a check passes, conflicts, or a new
// submission is accepted.
type FailureProvenance struct {
	Stage string `json:"stage,omitempty"`
	Actor string `json:"actor,omitempty"`
	Head  string `json:"head,omitempty"`
}

// SubmissionFailure returns the trusted failure provenance bound to w.Head,
// or false when provenance is absent, incomplete or stale for the current
// submission. Ordering state such as FailedGate never implies a failure.
func (w Work) SubmissionFailure() (FailureProvenance, bool) {
	if w.Head == "" || w.LastFailure == nil {
		return FailureProvenance{}, false
	}
	fp := *w.LastFailure
	if fp.Head != w.Head || fp.Stage == "" || fp.Actor == "" {
		return FailureProvenance{}, false
	}
	step, ok := steps[fp.Stage]
	if !ok || step.active != fp.Stage || (fp.Actor != step.actor && !(fp.Stage == "merged" && fp.Actor == "Test Runner")) {
		return FailureProvenance{}, false
	}
	return fp, true
}

type QARecord struct {
	Files   []string `json:"qa_files,omitempty"`
	Verdict string   `json:"qa_verdict,omitempty"`
	Reason  string   `json:"qa_reason,omitempty"`
	// Code is the safe bounded reason derived from the shipped wrapper's
	// fixed stop wording for a blocked run. It carries only validated
	// operator names; the raw Reason above stays private. See holdCode.
	Code string `json:"qa_code,omitempty"`
}
type Event struct {
	QARecord
	Summary     string    `json:"summary,omitempty"`
	Tests       int       `json:"tests,omitempty"`
	Screenshot  string    `json:"screenshot,omitempty"`
	Observed    string    `json:"observed_revision,omitempty"`
	Environment string    `json:"environment,omitempty"`
	Revision    string    `json:"revision,omitempty"`
	Evidence    *Evidence `json:"evidence,omitempty"`
	Interactive *QARecord `json:"interactive_qa,omitempty"`
	ID          int64     `json:"id"`
	WorkID      int64     `json:"work_id"`
	At          time.Time `json:"at"`
	Actor       string    `json:"actor"`
	Action      string    `json:"action"`
	Stage       string    `json:"stage"`
	Detail      string    `json:"detail"`

	// PrivateQA marks an event whose recorded QA verdicts were withheld by the
	// privacy policy. The dashboard uses it to say what is known without
	// claiming a browser walkthrough never happened.
	PrivateQA bool `json:"private_qa,omitempty"`

	// Harness and model selected for a Builder or Code Reviewer assignment.
	Agent *AgentRecord `json:"agent,omitempty"`

	// TestTiming separates a Test Runner slot wait from its execution.
	TestTiming *TestTiming `json:"test_timing,omitempty"`

	// launch is the validated launch code of the event's result. It only
	// selects the fixed public summary and is never serialized.
	launch string
}

// AgentRecord is recorded once per assignment from trusted operator
// registry metadata. Empty means unknown. It never holds credentials, hosts
// or paths, and later configuration never rewrites it.
type AgentRecord struct {
	Harness string `json:"harness,omitempty"`
	Model   string `json:"model,omitempty"`
}

var (
	agentLabel  = regexp.MustCompile(`^[A-Za-z0-9](?:[A-Za-z0-9._-]{0,46}[A-Za-z0-9])?$`)
	opaqueAgent = regexp.MustCompile(`^(?:[0-9a-fA-F]{16,}|[A-Za-z0-9_-]{32,})$`)
)

// AgentLabel returns s when it is a short plain identifier such as
// claude-code or gpt-5.1. Paths, URLs, emails, tokens and anything else
// become empty, which reads as unknown.
func AgentLabel(s string) string {
	if agentLabel.MatchString(s) && !opaqueAgent.MatchString(s) && !strings.Contains(s, "..") {
		return s
	}
	return ""
}

func (r *AgentRecord) clean() *AgentRecord {
	if r == nil {
		return nil
	}
	c := AgentRecord{Harness: AgentLabel(r.Harness), Model: AgentLabel(r.Model)}
	if c == (AgentRecord{}) {
		return nil
	}
	return &c
}

type State struct {
	DoctorScope string        `json:"-"`
	QAEnabled   bool          `json:"qa_enabled"`
	Paused      bool          `json:"paused"`
	Work        []Work        `json:"work"`
	Events      []Event       `json:"events"`
	Queue       []QueueReason `json:"queue"`
	Builds      *BuildQuality `json:"builds,omitempty"`
}

type Store struct {
	Prepared       chan struct{}
	ShareQA        bool
	RequiredProofs []string
	RepairLive     bool
	PostMerge      bool
	// LeadQA and Doctor record the trusted current setup: whether an
	// automatic Lead QA adapter and a Factory Doctor are configured. They
	// decide who investigates an unresolved hold, so shared views must
	// read them from here, never guess from hold text. Set after Open;
	// not part of any stored or shared body.
	LeadQA bool
	Doctor bool

	repo    string
	db      *pgxpool.Pool
	project string
	policy  string
	// lanes is the ordered merge queue capacity. The default of one keeps
	// the single-lane behavior. SetLanes configures it after Open.
	lanes int
	// LimitUnreviewed is a Coordinator scheduling option, set before dispatch.
	// It is independent of the project's policy and persisted work.
	LimitUnreviewed bool
	// CostlyPath is a literal repository path selected by the Coordinator.
	CostlyPath string
	// CostlyReviewPaths opts automatic verification into the review wait.
	CostlyReviewPaths []string
	// LimitThroughReviewed is the reversible pilot, MW_LIMIT_UNREVIEWED=gaps.
	// With LimitUnreviewed it keeps counting through reviewed candidates.
	LimitThroughReviewed bool
	// HoldSharedReview records a review gate for the member whose shared
	// review failed. The Coordinator opts in before dispatch.
	HoldSharedReview bool
	// EarlyReview starts the independent Code Reviewer on the prepared
	// candidate while the Test Runner runs. Off by default; SetEarlyReview
	// configures it after Open. See earlyreview.go.
	earlyReview bool

	// Inconclusive early dispatches (no eligible reviewer account, role
	// lookup failure) defer the next attempt by earlyBackoff, so a busy
	// reviewer pool is not polled on every idle tick. Guarded by earlyMu.
	earlyMu        sync.Mutex
	earlyNotBefore time.Time
	earlyBackoff   time.Duration
}
type Assignment struct {
	manual                                                                   bool
	previouslyWaiting                                                        bool
	previousFailures, previousRetries, previousRecoveries, previousConflicts int
	Members                                                                  []Work
	Work
	LastLive       string
	TestReport     string
	PreviousReview string
	// BuilderNotes is the Builder's untrusted self-check for a review claim.
	BuilderNotes string `json:"-"`
	// Early marks an early review assignment: the Code Reviewer runs on the
	// prepared candidate while its Test Runner is still running, so no test
	// report exists yet and the reviewer may ask for the test evidence
	// (runner earlyEvidenceExit). See earlyreview.go.
	Early bool
	// PriorRejection is the recorded detail of Work.Rejection, loaded only
	// for a Builder claim on the same head. Never stored in the body.
	PriorRejection string `json:"-"`
	SubmissionBase string // Base of the accepted Builder head, before any integration attempts.
	// Preflight is private feedback from a completed Builder assignment.
	// It is never part of the work body or a shared status projection.
	Preflight *PreflightFailure `json:"-"`
	// ReviewPreflight is private context for the exact tested submission.
	ReviewPreflight *PreflightSuccess `json:"-"`
	// TestFlows holds the trusted Test Runner receipts for this work item and
	// exact candidate, loaded at a validation claim. TestMatch is matched,
	// stale or missing, and receipts are loaded only when matched.
	TestFlows map[string]map[string]SuiteProof
	TestMatch string
	// PriorRetries mirrors Work.Retries at a claim, so the runner can cap free
	// retries itself — an interactive QA environment fault releases as a plain
	// retry only while the count stays low. Scratch state, never stored.
	PriorRetries int
	// SuiteProof is the latest trusted Test Runner suite record for this
	// candidate and base. The ledger loads it only when validation is claimed.
	SuiteProof      *SuiteRecord
	SuiteProofEvent int64
	principal       string
	reservedStage   string
	newBuilder      bool

	// previousWaitingSince carries a reviewer wait across a reserved claim,
	// so a release before launch keeps counting toward the stall bound.
	previousWaitingSince *time.Time
	// LateFindings are the handed-off review findings this Builder or Code
	// Reviewer request receives. See findings.go.
	LateFindings []Finding
	project      string
}
type Evidence struct {
	Revision    string            `json:"revision"`
	Environment string            `json:"environment"`
	Passed      map[string]string `json:"passed"`
	// Deployment names the deployed staging release the evidence was bound
	// to. The trusted Coordinator writes it from the assignment, never a
	// producer or gate. Empty on candidate (validation) evidence and on
	// rows recorded before this binding existed.
	Deployment string `json:"deployment,omitempty"`
}

// skippedObservation reports producer values that explicitly mean the proof
// did not actually execute or reach a verdict. Such a value never counts as
// an observation: it is missing evidence.
//
// Producer skip/no-verdict contract: a protected scenario producer reports
// a genuine observation for every case it really ran, as a short non-verdict
// value (for example an HTTP status or "present"). When a case did not run
// or reached no verdict, the producer must report an explicit marker —
// "skipped", "NOT RUN", "SKIPPED: fixture unavailable", "blocked: missing
// test business", "no-verdict" or "inconclusive". No-run and no-verdict
// phrases ("not run", "no verdict", "did not run" ...) and the unambiguous
// marker words "skipped", "skipping", "notrun" and "inconclusive" are
// matched on word boundaries anywhere in the reason, so trailing and
// embedded markers ("case skipped: fixture unavailable", "result
// inconclusive") also mean missing evidence. The marker word "blocked" is
// ambiguous — a genuine concrete denial like "access blocked with HTTP
// 403" contains it — so it counts only as a leading marker ("blocked:
// missing test business") or as the whole value ("BLOCKED"). Bare common
// denial words such as "not" or "unknown" alone never classify, and
// word-boundary matching keeps "cannot run" from matching "not run", so
// genuine denials like "required case not found", "403 not shared",
// "access blocked with HTTP 403" or "guest cannot run admin export" count
// as evidence. Migrating producers that relied on such bare words should
// switch to the explicit markers above.
func skippedObservation(v string) bool {
	norm := strings.ToLower(strings.TrimSpace(v))
	if norm == "" {
		return false // blank values are missing evidence, handled separately
	}
	fields := strings.FieldsFunc(norm, func(r rune) bool {
		if r >= 'a' && r <= 'z' || r >= '0' && r <= '9' {
			return false
		}
		return true
	})
	// Explicit no-run / no-verdict phrases ("not run", "no verdict",
	// "no-verdict" ...) matched on word boundaries: consecutive fields, so
	// a substring inside a word ("cannot run") never matches.
	phrase := func(words ...string) bool {
		for i := 0; i+len(words) <= len(fields); i++ {
			match := true
			for j, w := range words {
				if fields[i+j] != w {
					match = false
					break
				}
			}
			if match {
				return true
			}
		}
		return false
	}
	if phrase("not", "run") || phrase("not", "executed") || phrase("not", "applicable") || phrase("no", "verdict") || phrase("did", "not", "run") {
		return true
	}
	if len(fields) == 0 {
		return false
	}
	// Unambiguous marker words anywhere in the reason (word boundaries via
	// fields, so an embedded word counts and a substring never does).
	for _, f := range fields {
		switch f {
		case "skipped", "skipping", "notrun", "inconclusive":
			return true
		}
	}
	// The ambiguous marker "blocked" only as a leading marker or the whole
	// value; embedded occurrences are genuine denials.
	switch {
	case fields[0] == "blocked", len(fields) == 1 && fields[0] == "blocked":
		return true
	}
	return false
}

// SuiteProof is the receipt of one suite inside one journey on one
// candidate: its status, case count and the assertion IDs it reported. Only
// the trusted flow check writes it. Interactive QA accepts a mapped
// fixture-only assertion only when it is listed here.
type SuiteProof struct {
	Status     string   `json:"status"`
	Cases      int      `json:"cases"`
	Assertions []string `json:"assertions,omitempty"`
}

// SuiteRecord attributes suite executions and reuse to one stage. The
// Coordinator writes it from trusted runner results, never from a Builder.
type SuiteRecord struct {
	Stage     string       `json:"stage"`
	Candidate string       `json:"candidate"`
	Base      string       `json:"base"`
	Seconds   float64      `json:"seconds,omitempty"`
	Executed  []SuiteRun   `json:"executed,omitempty"`
	Reused    []SuiteReuse `json:"reused,omitempty"`
}

// SuiteRun is one suite that actually executed.
type SuiteRun struct {
	ID      string  `json:"id"`
	Cases   int     `json:"cases"`
	Seconds float64 `json:"seconds,omitempty"`
	Digest  string  `json:"digest"`
	Runner  string  `json:"runner"`
}

// SuiteReuse is one suite a stage took from an earlier Test Runner event
// instead of executing it again.
type SuiteReuse struct {
	ID        string  `json:"id"`
	Event     int64   `json:"event"`
	Candidate string  `json:"candidate"`
	Base      string  `json:"base"`
	Digest    string  `json:"digest"`
	Runner    string  `json:"runner"`
	Cases     int     `json:"cases"`
	Seconds   float64 `json:"seconds,omitempty"`
}

func (w Work) CheckEvidence(e *Evidence) error {
	if len(w.Proofs) == 0 || w.Stage != "validation" && w.Stage != "released" {
		return nil
	}
	environment := "candidate"
	if w.Stage == "released" {
		environment = "live"
	}
	if e == nil || e.Revision != w.Candidate || e.Environment != environment {
		return errors.New("missing evidence for the required revision and environment")
	}
	// Declared staging evidence binds to the exact deployed release. Rows
	// that advanced before this field existed keep their recorded evidence.
	if w.Stage == "released" && w.Deployment != "" && e.Deployment != w.Deployment {
		return errors.New("staging evidence belongs to another deployment of " + w.Candidate)
	}
	for _, name := range w.Proofs {
		if skippedObservation(e.Passed[name]) {
			return fmt.Errorf("proof %q was skipped or reached no verdict, so it is not evidence", name)
		}
		if strings.TrimSpace(e.Passed[name]) == "" {
			return fmt.Errorf("missing observation for %q", name)
		}
	}
	return nil
}

// TestTiming separates the Test Runner's slot wait from its final execution
// attempt. A nil execution time means no execution attempt was observed.
type TestTiming struct {
	Cause       string `json:"cause,omitempty"`
	WaitMS      int64  `json:"wait_ms"`
	ExecutionMS *int64 `json:"execution_ms,omitempty"`
}

// PreflightFailure records only the configured check's bounded feedback.
// Revision identifies the rejected submission, never a recovery source.
type PreflightFailure struct {
	Brief    string `json:"brief"`
	Previous string `json:"previous"`
	Revision string `json:"revision"`
	Excerpt  string `json:"excerpt"`
}

// PreflightSuccess is recorded only by the Coordinator after the configured
// snapshot check finishes successfully. It grants no suite or gate credit.
type PreflightSuccess struct {
	Policy   string `json:"policy"`
	Base     string `json:"base"`
	Revision string `json:"revision"`
	Summary  string `json:"summary,omitempty"`
	Excerpt  string `json:"excerpt,omitempty"`
}

type Result struct {
	// Flows holds the per-journey suite receipts the flow check recorded for
	// this candidate. See SuiteProof.
	Flows       map[string]map[string]SuiteProof `json:"flows,omitempty"`
	QA          *QARecord                        `json:"qa,omitempty"`
	Interactive *QARecord                        `json:"qa_interactive,omitempty"`
	Attention   string                           `json:"attention,omitempty"`
	QAPath      string                           `json:"qa_path,omitempty"`
	Observed    string                           `json:"observed_revision,omitempty"`
	Environment string                           `json:"environment,omitempty"`
	Evidence    *Evidence                        `json:"evidence,omitempty"`
	RolledBack  bool                             `json:"rolled_back,omitempty"`
	Suites      *SuiteRecord                     `json:"suites,omitempty"`
	Split       bool                             `json:"split,omitempty"`
	Launch      string                           `json:"launch,omitempty"`
	LaunchNote  string                           `json:"launch_note,omitempty"`
	Outcome     string
	Detail      string
	Base        string
	Head        string
	Candidate   string

	// FullRun is recorded only by a Test Runner pass whose run had no test
	// selection and no skipped check: every check ran its complete suite.
	// A pass without this mark is selection-scoped or path-gated and is
	// never evidence that a check it did not run passed. See DoctorBaseResult.
	FullRun bool `json:"full_run,omitempty"`

	// WantsTestEvidence is recorded only by an early review: the Code
	// Reviewer asks for the Test Runner result of this candidate, so the
	// ledger keeps today's order for it. See earlyreview.go.
	WantsTestEvidence bool `json:"wants_test_evidence,omitempty"`

	// TestTiming is reported only by a trusted mw-test adapter.
	TestTiming *TestTiming `json:"test_timing,omitempty"`

	// Findings is the late findings delivery this request received. It is
	// recorded privately in the findings tables, never in event results.
	Findings *FindingsDelivery `json:"-"`
	// Only a failed Builder preflight supplies this private event field.
	// The normal Finish transaction fences it with the assignment verdict.
	Preflight *PreflightFailure `json:"preflight,omitempty"`
	// Private event fields, never copied into Work or dashboard projections.
	SuccessfulPreflight *PreflightSuccess `json:"successful_preflight,omitempty"`
	TestPolicy          string            `json:"test_policy,omitempty"`

	// SelfCheck holds the Builder's bounded self-check notes: untrusted,
	// never proof and never a verdict. Only the Code Reviewer receives them.
	SelfCheck string `json:"self_check,omitempty"`

	// DesignObservations are Presidential UX rule violations a Code Reviewer
	// or QA run saw on screens this change did not touch. They never change
	// the verdict; after Finish the Coordinator files each once as its own
	// work item, deduplicated by screen and rule. See design.ScopeRule.
	DesignObservations []design.Observation `json:"design_observations,omitempty"`
}

var ErrBusy = errors.New("no available assignment")
var ErrStale = errors.New("expired or superseded assignment")
var ErrConflict = errors.New("conflicting verdict replay")

// testTotalsPattern keeps only the Node test runner summary lines and the full
// suite shard markers from an event's recorded output. It mirrors the patterns
// in diagnose.PassedTests; TestTestTotalsPattern checks it against realistic
// logs so the reduction never keeps anything else.
const testTotalsPattern = `((?:^|\n)(?:# |ℹ )(?:tests|pass|fail) [0-9]+(?=\r?\n|$)|Full suite shard [0-9]+/[0-9]+ \(exit -?[0-9]+\))`

const schema = `
CREATE TABLE IF NOT EXISTS mw3_projects(repo text PRIMARY KEY, project text UNIQUE NOT NULL, policy text NOT NULL);
CREATE TABLE IF NOT EXISTS mw3_policy_history(id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY, project text NOT NULL, repo text NOT NULL, old_policy text NOT NULL, new_policy text NOT NULL, note text NOT NULL, actor text DEFAULT session_user, at timestamptz DEFAULT clock_timestamp());
CREATE TABLE IF NOT EXISTS mw3_suite_fence(project text PRIMARY KEY, event_id bigint NOT NULL);
CREATE TABLE IF NOT EXISTS mw3_staging_acceptance(project text NOT NULL, target text NOT NULL, deployment text NOT NULL, revision text NOT NULL, state text NOT NULL CHECK (state IN ('running','passed','failed')), owner text NOT NULL DEFAULT '', attempts int NOT NULL DEFAULT 0, evidence jsonb, detail text NOT NULL DEFAULT '', observed_pre text NOT NULL DEFAULT '', observed_post text NOT NULL DEFAULT '', updated timestamptz NOT NULL DEFAULT clock_timestamp(), expires timestamptz NOT NULL DEFAULT clock_timestamp(), PRIMARY KEY(project,target,deployment,revision));
CREATE TABLE IF NOT EXISTS mw3_changes(project text PRIMARY KEY, stamp text NOT NULL);
CREATE TABLE IF NOT EXISTS mw3_control(id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,project text NOT NULL,paused boolean NOT NULL,at timestamptz DEFAULT clock_timestamp(),actor text DEFAULT 'Lead');
CREATE TABLE IF NOT EXISTS mw3_goals(project text, goal text, plan jsonb NOT NULL, ids bigint[] DEFAULT '{}', PRIMARY KEY(project,goal));
CREATE TABLE IF NOT EXISTS mw3_work (
 id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
 project text NOT NULL, body jsonb NOT NULL, principal text, expires timestamptz
);
CREATE TABLE IF NOT EXISTS mw3_builder_watch (
 work_id bigint PRIMARY KEY REFERENCES mw3_work ON DELETE CASCADE,
 epoch bigint NOT NULL, principal text NOT NULL, host text NOT NULL, generation text NOT NULL,
 heartbeat_until timestamptz NOT NULL
);
CREATE TABLE IF NOT EXISTS mw3_events (
 id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY, work_id bigint NOT NULL REFERENCES mw3_work,
 at timestamptz NOT NULL, actor text NOT NULL, action text NOT NULL, stage text NOT NULL,
 detail text NOT NULL, epoch bigint NOT NULL, principal text, result jsonb,
 UNIQUE(work_id,epoch,action)
);
CREATE TABLE IF NOT EXISTS mw3_batch_attempt(project text NOT NULL, grp text NOT NULL, at timestamptz NOT NULL DEFAULT clock_timestamp(), PRIMARY KEY(project,grp));
CREATE TABLE IF NOT EXISTS mw3_design_optout(project text PRIMARY KEY, note text NOT NULL, at timestamptz NOT NULL DEFAULT clock_timestamp());
CREATE TABLE IF NOT EXISTS mw3_batch(project text PRIMARY KEY, splits int NOT NULL DEFAULT 0, good int NOT NULL DEFAULT 0, size int NOT NULL, ceiling int NOT NULL, reason text NOT NULL DEFAULT '', at timestamptz NOT NULL DEFAULT clock_timestamp());
CREATE TABLE IF NOT EXISTS mw3_role_settings(id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY, project text NOT NULL, alias text NOT NULL, role text NOT NULL CHECK (role IN ('build','review')), enabled boolean NOT NULL, note text NOT NULL DEFAULT '', actor text DEFAULT session_user, at timestamptz DEFAULT clock_timestamp());
CREATE INDEX IF NOT EXISTS mw3_role_settings_latest ON mw3_role_settings(project,alias,role,id);
CREATE TABLE IF NOT EXISTS mw3_promotion_approvals(id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY, project text NOT NULL, target text NOT NULL, kind text NOT NULL CHECK (kind IN ('promote','baseline')), revision text NOT NULL, decided_by text NOT NULL, relayed_by text NOT NULL, words text NOT NULL, nonce text NOT NULL, decided_at timestamptz NOT NULL, used boolean NOT NULL DEFAULT false, actor text DEFAULT session_user, at timestamptz NOT NULL DEFAULT clock_timestamp(), UNIQUE(project,relayed_by,nonce));
CREATE TABLE IF NOT EXISTS mw3_promotions(id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY, project text NOT NULL, target text NOT NULL, kind text NOT NULL CHECK (kind IN ('promote','baseline')), revision text NOT NULL, prior text NOT NULL DEFAULT '', state text NOT NULL, approval_id bigint NOT NULL UNIQUE REFERENCES mw3_promotion_approvals, attempts int NOT NULL DEFAULT 0, confirmed boolean NOT NULL DEFAULT false, updated timestamptz NOT NULL DEFAULT clock_timestamp(), UNIQUE(project,target,revision));
CREATE TABLE IF NOT EXISTS mw3_promotion_events(id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY, project text NOT NULL, target text NOT NULL, revision text NOT NULL, actor text NOT NULL, action text NOT NULL, detail text NOT NULL, session_actor text DEFAULT session_user, at timestamptz NOT NULL DEFAULT clock_timestamp());
DO $$ BEGIN
 IF NOT EXISTS (SELECT FROM information_schema.columns WHERE table_schema=current_schema() AND table_name='mw3_events' AND column_name='agent') THEN
  ALTER TABLE mw3_events ADD COLUMN agent jsonb;
 END IF;
END $$;`

func Open(ctx context.Context, url, project string) (*Store, error) {
	if url == "" || project == "" {
		return nil, errors.New("a dedicated V3 database and project are required")
	}
	prefix := strings.TrimSuffix(os.Getenv("MW_COSTLY_TEST_PATH"), "/")
	if prefix != "" && (prefix == "." || !filepath.IsLocal(prefix) || filepath.Clean(prefix) != prefix) {
		return nil, errors.New("MW_COSTLY_TEST_PATH must be a repository-relative file or directory")
	}
	var reviewPaths []string
	if raw := os.Getenv("MW_COSTLY_REVIEW_PATHS"); raw != "" {
		if err := json.Unmarshal([]byte(raw), &reviewPaths); err != nil || len(reviewPaths) == 0 {
			return nil, errors.New("MW_COSTLY_REVIEW_PATHS must be a nonempty JSON array of repository paths")
		}
		for i, path := range reviewPaths {
			path = strings.TrimSuffix(path, "/")
			if path == "." || !filepath.IsLocal(path) || filepath.Clean(path) != path || strings.ContainsRune(path, '\x00') {
				return nil, errors.New("MW_COSTLY_REVIEW_PATHS must contain repository-relative files or directories")
			}
			reviewPaths[i] = path
		}
		slices.Sort(reviewPaths)
		reviewPaths = slices.Compact(reviewPaths)
	}
	db, err := pgxpool.New(ctx, url)
	if err != nil {
		return nil, err
	}
	// Concurrent first starts can race in the PostgreSQL type catalog even
	// with CREATE TABLE IF NOT EXISTS. Serialize only schema setup.
	err = pgx.BeginFunc(ctx, db, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, "SELECT pg_advisory_xact_lock(hashtext('mw3-schema'),1)"); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, schema+findingsSchema)
		return err
	})
	if err != nil {
		db.Close()
		return nil, err
	}
	return &Store{db: db, project: project, Prepared: make(chan struct{}, 1), CostlyPath: prefix, CostlyReviewPaths: reviewPaths}, nil
}
func (s *Store) Close() { s.db.Close() }

// Write the dashboard stamp in the same transaction as the visible change.
// Sequence IDs alone miss concurrent transactions that commit out of order.
func (s *Store) changed(ctx context.Context, tx pgx.Tx) error {
	_, err := tx.Exec(ctx, "INSERT INTO mw3_changes VALUES($1,$2) ON CONFLICT(project) DO UPDATE SET stamp=excluded.stamp", s.project, rand.Text())
	return err
}

func (s *Store) save(ctx context.Context, tx pgx.Tx, w Work, actor, action, detail, principal string, r *Result) error {
	if _, err := tx.Exec(ctx, "UPDATE mw3_work SET body=$1 WHERE id=$2", w, w.ID); err != nil {
		return err
	}
	_, err := tx.Exec(ctx, `INSERT INTO mw3_events(work_id,at,actor,action,stage,detail,epoch,principal,result)
 VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9)`, w.ID, w.Updated, actor, action, w.Stage, detail, w.Epoch, principal, r)
	if err != nil {
		return err
	}
	return s.changed(ctx, tx)
}
func (s *Store) Create(ctx context.Context, title, criteria string, feature, priority int) (Work, error) {
	var w Work
	err := pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error {
		var err error
		w, err = s.insert(ctx, tx, Brief{Title: title, Criteria: criteria, Priority: priority, Feature: feature}, "", nil)
		return err
	})
	return w, err
}

type step struct{ active, actor, next string }

var steps = map[string]step{
	"ready":      {"building", "Builder", "queued"},
	"rework":     {"building", "Builder", "queued"},
	"building":   {"building", "Builder", "queued"},
	"queued":     {"verifying", "Test Runner", "review"},
	"verifying":  {"verifying", "Test Runner", "review"},
	"review":     {"review", "Code Reviewer", "validation"},
	"validation": {"validation", "Validator", "approved"},
	"approved":   {"approved", "Merge writer", "merged"},
	"merged":     {"merged", "Deployer", "released"},
	"released":   {"released", "Validator", "live"},
}

func ActiveStage(stage string) string { return steps[stage].active }

// StageActor names the role that owns a stage.
func StageActor(stage string) string { return steps[stage].actor }

// Stages lists every stage the ledger dispatches, sorted. Callers that need
// the lifecycle read it here instead of keeping a duplicate copy of the
// steps map, so ActiveStage and its callers always agree.
func Stages() []string {
	return slices.Sorted(maps.Keys(steps))
}

func (s *Store) Claim(ctx context.Context, id int64, ttl time.Duration) (Assignment, error) {
	return s.claim(ctx, id, ttl, "", nil)
}
func (s *Store) ClaimAutomatic(ctx context.Context, id int64, ttl time.Duration) (Assignment, error) {
	return s.claim(ctx, id, ttl, s.automaticFilter(), nil)
}

// SetLanes configures the ordered merge queue capacity. It must be called
// right after Open, before any dispatch. One keeps the single-lane behavior.
func (s *Store) SetLanes(lanes int) {
	if lanes < 1 {
		lanes = 1
	}
	s.lanes = lanes
}

// Lanes reports the configured ordered queue capacity.
func (s *Store) Lanes() int { return s.lanes }

// Select a slot outside the transaction, then compare the work under lock.
func (s *Store) Preview(ctx context.Context, id int64) (Work, error) {
	var w Work
	err := s.db.QueryRow(ctx, "SELECT body FROM mw3_work WHERE project=$1 AND id=$2", s.project, id).Scan(&w)
	if errors.Is(err, pgx.ErrNoRows) {
		err = ErrBusy
	}
	return w, err
}
func (s *Store) ClaimReserved(ctx context.Context, w Work, ttl time.Duration, auto bool) (Assignment, error) {
	filter := ""
	if auto {
		filter = s.automaticFilter()
	}
	return s.claim(ctx, w.ID, ttl, filter, &w)
}
func (s *Store) claim(ctx context.Context, id int64, ttl time.Duration, filter string, selected *Work) (Assignment, error) {
	if ttl <= 0 {
		return Assignment{}, ErrBusy
	}
	var a Assignment
	err := pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error {
		if err := s.lockDispatch(ctx, tx); err != nil {
			return err
		}
		if err := s.checkPolicy(ctx, tx); err != nil {
			return err
		}
		manual := filter == ""
		a.manual = manual
		if s.lanes > 1 && manual && id != 0 {
			// Manual steps must respect ordering, including the audited base.
			filter = orderedGate(s.lanes) + laneWriter + s.sharedCostGate()
		}
		err := tx.QueryRow(ctx, `SELECT body`+s.eligible()+filter+` AND id=$2 FOR UPDATE OF w SKIP LOCKED`, s.project, id).Scan(&a.Work)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrBusy
		}
		if err != nil {
			return err
		}
		step, ok := steps[a.Stage]
		if a.Stage == "merged" && s.PostMerge && a.CheckedRevision != a.Candidate {
			step.actor = "Test Runner"
		}
		if !ok {
			return ErrBusy
		}
		a.CostWait, a.CostBlocker = "", 0
		// Mirror the retry count on every claim path, not only a reserved
		// claim: the runner caps free interactive-QA environment-fault
		// retries by it on ClaimAutomatic and Claim too.
		a.PriorRetries = a.Retries
		if s.lanes > 1 && a.Stage == "queued" {
			if err = s.bindQueue(ctx, tx, &a); err != nil {
				return err
			}
		}
		if selected != nil {
			if selected.Epoch != a.Epoch || selected.Stage != a.Stage {
				return ErrBusy
			}
			if selected.Waiting != "" {
				// A recoverable reviewer wait keeps the unchanged candidate,
				// its lane and the work bound to it until stalledReview,
				// retrying reservation on each poll. Repeated polls record
				// nothing until the reason changes or the wait stalls.
				var now time.Time
				if err := tx.QueryRow(ctx, "SELECT clock_timestamp()").Scan(&now); err != nil {
					return err
				}
				started := a.Waiting != "" && a.WaitingSince != nil
				if !started {
					a.WaitingSince = &now
				}
				hold := s.retainsWait(a.Work, now)
				if started && a.Waiting == selected.Waiting && a.HoldReviewLane == hold {
					return ErrBusy
				}
				a.HoldReviewLane = hold
				if a.Stage == "review" && a.Candidate != "" && !hold {
					if err := s.invalidateDescendants(ctx, tx, a.Work, a.Candidate, waitDetail(a.ID)); err != nil {
						return err
					}
				}
				a.Waiting = selected.Waiting
				a.Epoch++
				a.Updated = now
				return s.save(ctx, tx, a.Work, "Coordinator", "waiting", a.Waiting, "", nil)
			}
			a.previousFailures, a.previousRetries, a.previousRecoveries, a.previousConflicts = a.Failures, a.Retries, a.Recoveries, a.Conflicts
			a.previouslyWaiting = a.Waiting != ""
			if a.Waiting != "" {
				a.previousWaitingSince = a.WaitingSince
			}
			a.reservedStage = a.Stage
			a.Machine = selected.Machine
			a.Account = selected.Account
			// Keep only bounded labels selected with this Builder or reviewer slot.
			a.Harness, a.Model = AgentLabel(selected.Harness), AgentLabel(selected.Model)
			if a.Account == "" || (step.active != "building" && step.active != "review") {
				a.Harness, a.Model = "", ""
			}
			// Build and Review switches from Factory Settings, read under the
			// dispatch lock so a switch and a claim never interleave.
			if a.Account != "" && (step.active == "building" || step.active == "review") {
				off, err := s.roleOff(ctx, tx, a.Account, step.active)
				if err != nil {
					return err
				}
				if off {
					return ErrBusy
				}
			}
			if a.Account != "" {
				if step.active == "review" && slices.Contains(a.Builders, a.Account) {
					return ErrBusy
				}
				if step.active == "building" && !slices.Contains(a.Builders, a.Account) {
					a.newBuilder = true
					a.Builders = append(a.Builders, a.Account)
				}
			}
		}
		a.Waiting, a.HoldReviewLane = "", false
		a.LaunchNote = ""
		a.WaitingSince = nil
		if selected == nil {
			a.Machine = ""
			a.Harness, a.Model = "", ""
		}
		// A combined run that lost its process recovers as individual runs.
		// The other members lose the shared candidate, without blame.
		lostGroup := ""
		if a.Stage == "verifying" && a.Group != "" {
			lostGroup, a.Group = a.Group, ""
		}
		if step.active == "building" && a.Head != "" {
			// Verification can replace Work.Base with a newer integration base.
			// Only the accepted handoff knows what this Builder actually changed.
			err = tx.QueryRow(ctx, `SELECT COALESCE((
                SELECT result->>'Base' FROM mw3_events
                WHERE work_id=$1 AND actor='Builder' AND action IN ('passed','conflict') AND result->>'Head'=$2
                ORDER BY epoch DESC, id DESC LIMIT 1
            ), '')`, id, a.Head).Scan(&a.SubmissionBase)
			if err != nil {
				return fmt.Errorf("load accepted submission base: %w", err)
			}
		}
		if step.active == "building" && a.Epoch > 0 {
			// A passed handoff or early conflict starts a new repair, even if
			// the same commit is submitted again. Interruptions and reservation
			// releases do not supersede a completed preflight verdict.
			err = tx.QueryRow(ctx, `SELECT (
                SELECT CASE WHEN action='failed' THEN result->'preflight' END
                FROM mw3_events WHERE work_id=$1 AND actor='Builder' AND epoch<=$2
                  AND (action IN ('passed','conflict') OR
                       (action='failed' AND result->'preflight' IS NOT NULL))
                ORDER BY epoch DESC, id DESC LIMIT 1
            )`, id, a.Epoch).Scan(&a.Preflight)
			if err != nil {
				return fmt.Errorf("load Builder preflight feedback: %w", err)
			}
			if a.Preflight != nil && a.Preflight.Previous != a.Head {
				a.Preflight = nil
			}
		}
		if step.active == "building" {
			if err = s.loadRejection(ctx, tx, &a); err != nil {
				return err
			}
		}
		if a.Stage == "merged" || a.Stage == "released" {
			// Never restore a revision that some item on it has not verified live.
			err = tx.QueryRow(ctx, lastLiveQuery, s.project, a.Candidate).Scan(&a.LastLive)
			if err != nil {
				return err
			}
		}
		if a.Stage == "merged" && a.Group != "" {
			if a.Members, err = s.groupAt(ctx, tx, a.Work, "merged"); err != nil {
				return err
			}
		}
		if a.Stage == "review" {
			var preflight []byte
			err = tx.QueryRow(ctx, `SELECT t.detail, COALESCE((
               SELECT detail FROM mw3_events
               WHERE work_id=$1 AND actor=$3 AND action='failed'
               ORDER BY epoch DESC LIMIT 1
           ), ''), CASE WHEN t.actor='Test Runner' AND t.result->>'Base'=$4
               AND t.result->>'Head'=$5 AND t.result->>'test_policy'=$6
               AND b.action='passed' AND b.stage='queued' AND b.epoch<t.epoch
               AND b.result->>'Base'=$4 AND b.result->>'Head'=$5
               THEN b.result->'successful_preflight' END
           FROM mw3_events t LEFT JOIN LATERAL (
               SELECT action, stage, epoch, result FROM mw3_events
               WHERE work_id=t.work_id AND actor='Builder' AND result IS NOT NULL
               ORDER BY epoch DESC, id DESC LIMIT 1
           ) b ON true
           WHERE t.work_id=$1 AND t.stage='review' AND t.action='passed' AND t.result->>'Candidate'=$2
           ORDER BY t.epoch DESC LIMIT 1`, id, a.Candidate, step.actor, a.Base, a.Head,
				s.policyForReport()).Scan(&a.TestReport, &a.PreviousReview, &preflight)
			if err != nil {
				return fmt.Errorf("load candidate test report: %w", err)
			}
			// Select the latest handoff before checking identity. Never search
			// backwards for a more convenient pass on an older submission.
			if a.Group == "" && a.Base != "" && a.Head != "" && a.Head == a.Candidate && len(preflight) > 0 {
				var success PreflightSuccess
				if json.Unmarshal(preflight, &success) == nil && success.Policy == s.policyForReport() &&
					success.Base == a.Base && success.Revision == a.Head &&
					len(success.Summary) <= 2048 && len(success.Excerpt) <= 1536 {
					a.ReviewPreflight = &success
				}
			}
		}
		if a.Stage == "review" && a.Head != "" {
			// The Builder's untrusted self-check for this exact submission, a
			// map for the Code Reviewer. It is never proof and never reaches
			// the Test Runner.
			err = tx.QueryRow(ctx, `SELECT COALESCE((SELECT result->>'self_check' FROM mw3_events
               WHERE work_id=$1 AND actor='Builder' AND action='passed' AND result->>'Head'=$2
               ORDER BY epoch DESC, id DESC LIMIT 1), '')`, id, a.Head).Scan(&a.BuilderNotes)
			if err != nil {
				return fmt.Errorf("load Builder self-check notes: %w", err)
			}
		}
		if a.Stage == "validation" {
			// Interactive QA receives the trusted Test Runner receipts for this
			// work item and exact candidate. A latest pass for another candidate
			// is stale. Output text never travels.
			var latest string
			var flows []byte
			var floor int64
			if err = tx.QueryRow(ctx, `SELECT coalesce((SELECT event_id FROM mw3_suite_fence WHERE project=$1),0)`, s.project).Scan(&floor); err != nil {
				return fmt.Errorf("load suite policy boundary: %w", err)
			}
			err = tx.QueryRow(ctx, `SELECT COALESCE((SELECT result->>'Candidate' FROM mw3_events
               WHERE work_id=$1 AND id>$3 AND actor='Test Runner' AND action='passed' ORDER BY epoch DESC, id DESC LIMIT 1), ''),
           COALESCE((SELECT result->'flows' FROM mw3_events
               WHERE work_id=$1 AND id>$3 AND actor='Test Runner' AND action='passed' AND result->>'Candidate'=$2
               ORDER BY epoch DESC, id DESC LIMIT 1), '{}'::jsonb)`, id, a.Candidate, floor).Scan(&latest, &flows)
			if err != nil {
				return fmt.Errorf("load candidate test evidence: %w", err)
			}
			switch {
			case a.Candidate != "" && latest == a.Candidate:
				a.TestMatch = "matched"
				if err = json.Unmarshal(flows, &a.TestFlows); err != nil {
					return fmt.Errorf("load candidate test evidence: %w", err)
				}
			case latest != "":
				a.TestMatch = "stale"
			default:
				a.TestMatch = "missing"
			}
			// Validation may also reuse suites only from this work item's own
			// latest Test Runner run on the same candidate and base, and only
			// when that latest run passed. Builder output is never read as
			// proof, and a later failed run invalidates an earlier pass.
			a.SuiteProofEvent, a.SuiteProof = 0, nil
			var proofAction string
			var proofEvent int64
			var proofJSON []byte
			err = tx.QueryRow(ctx, `SELECT id, action, result->'suites' FROM mw3_events
 WHERE work_id=$1 AND id>$4 AND actor='Test Runner' AND result->>'Candidate'=$2 AND result->>'Base'=$3
 ORDER BY epoch DESC, id DESC LIMIT 1`, id, a.Candidate, a.Base, floor).Scan(&proofEvent, &proofAction, &proofJSON)
			if errors.Is(err, pgx.ErrNoRows) {
				err, proofAction = nil, ""
			}
			if err != nil {
				return fmt.Errorf("load suite proof: %w", err)
			}
			if proofAction == "passed" && len(proofJSON) > 0 && string(proofJSON) != "null" {
				var proof SuiteRecord
				if json.Unmarshal(proofJSON, &proof) == nil {
					a.SuiteProof, a.SuiteProofEvent = &proof, proofEvent
				}
			}
		}
		parked := a.Parked()
		action := "assigned"
		if a.Owner != "" {
			action = "recovered"
			a.Recoveries++
		}
		// A manual claim of a parked item starts a fresh automatic budget.
		// Never reset on intermediate passes between repeated review failures.
		if manual && parked {
			a.Failures, a.Recoveries, a.Retries, a.Conflicts = 0, 0, 0, 0
		}
		a.Epoch++
		a.TestWaitMS = 0
		// Lease recovery must not leave the recovered candidate bindable in the
		// window before the replacement re-fences: carry an existing fence into
		// the next verifying epoch. Only a false mark carries; absent stays
		// absent, so adapters without a trusted signal keep binding. The fresh
		// principal fences the carried mark, so a stale signal from the lost
		// epoch can never release it.
		carriedFence := a.Stage == "verifying" && a.Candidate != "" && step.active == "verifying" &&
			a.TestAdmitted != nil && !*a.TestAdmitted
		a.TestAdmitted = nil
		if carriedFence {
			fenced := false
			a.TestAdmitted = &fenced
		}
		a.Owner, a.Stage = step.actor, step.active
		// Late review findings travel with the next Builder and Code Reviewer requests.
		if step.active == "building" || step.active == "review" {
			a.project = s.project
			if a.LateFindings, err = s.pendingFindings(ctx, tx, id, step.actor); err != nil {
				return err
			}
		}
		a.principal = rand.Text()
		err = tx.QueryRow(ctx, `UPDATE mw3_work SET principal=$2,expires=clock_timestamp()+$3::interval
    WHERE id=$1 RETURNING clock_timestamp()`, id, a.principal, ttl).Scan(&a.Updated)
		if err != nil {
			return err
		}
		// A verifying claim starts the Test Runner run whose elapsed seconds
		// an early review rejection needs to estimate the remaining test
		// runtime it avoids; the estimate itself comes from the recorded
		// LastTestSeconds of the item's previous completed run.
		if step.active == "verifying" {
			started := a.Updated
			a.TestStarted = &started
			a.Work.TestStarted = &started
		} else {
			a.TestStarted, a.Work.TestStarted = nil, nil
		}
		if lostGroup != "" {
			lost := a.Work
			lost.Group = lostGroup
			if a.Candidate != "" {
				if err = s.invalidateDescendants(ctx, tx, lost, a.Candidate, "Shared verification interrupted. Requeued for fresh verification."); err != nil {
					return err
				}
				a.Candidate = ""
			}
			if _, err = s.dissolve(ctx, tx, lost, false, "A shared run was lost before every member finished. Requeued for a fresh candidate."); err != nil {
				return err
			}
		}
		// Lease every member while one runs the group's deployment.
		if len(a.Members) > 0 {
			ids := make([]int64, len(a.Members))
			for i, m := range a.Members {
				ids[i] = m.ID
			}
			if _, err = tx.Exec(ctx, "UPDATE mw3_work SET expires=clock_timestamp()+$2::interval WHERE id=ANY($1) AND principal IS NULL", ids, ttl); err != nil {
				return err
			}
		}
		detail := fmt.Sprintf("Assignment %d", a.Epoch)
		if a.Machine != "" {
			detail += " · " + a.Machine
		}
		if a.Account != "" {
			detail += " · Reserved alias " + a.Account
		}
		if err = s.save(ctx, tx, a.Work, a.Owner, action, detail, a.principal, nil); err != nil {
			return err
		}
		// One durable record per assignment, including retries and recoveries.
		if a.Harness != "" || a.Model != "" {
			_, err = tx.Exec(ctx, "UPDATE mw3_events SET agent=$4 WHERE work_id=$1 AND epoch=$2 AND action=$3", a.ID, a.Epoch, action, AgentRecord{Harness: a.Harness, Model: a.Model})
		}
		return err
	})
	if err == nil && a.Waiting != "" {
		return Assignment{}, fmt.Errorf("%w: %s", ErrBusy, a.Waiting)
	}
	return a, err
}

// Open uses the policy digest as the initial project key. Bind preserves
// that project identity across later policy changes.
func (s *Store) policyForReport() string {
	if s.policy != "" {
		return s.policy
	}
	return s.project
}

// TestWait records when an all-busy Test Runner wait began, for display
// only, fenced by the current assignment. It never changes dispatch
// eligibility, the lease or the event sequence. Zero clears it.
func (s *Store) TestWait(ctx context.Context, a Assignment, since int64) error {
	if a.Stage != "verifying" || a.principal == "" || since < 0 {
		return ErrStale
	}
	return pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `UPDATE mw3_work SET body=jsonb_set(body,'{test_wait_ms}',to_jsonb($5::bigint))
 WHERE project=$1 AND id=$2 AND principal=$3 AND (body->>'epoch')::bigint=$4
 AND body->>'stage'='verifying' AND expires>clock_timestamp()`, s.project, a.ID, a.principal, a.Epoch, since)
		if err != nil {
			return err
		}
		if tag.RowsAffected() != 1 {
			return ErrStale
		}
		return s.changed(ctx, tx)
	})
}

// TestAdmission records whether the trusted test adapter has admitted this
// assignment's candidate into a real test attempt. admitted=false fences
// speculative successors while the candidate still waits for test capacity,
// including the interval before the adapter's first wait sample; admitted=true
// restores the ordinary overlap once execution begins. One fenced admission
// covers a shared candidate: every leased verifier of the same group and
// candidate is released together. The update is fenced by the current
// assignment principal and epoch, so a stale signal can never release
// another epoch. Adapters without a trusted progress report never call it,
// and a cleared field keeps their followers ungated.
func (s *Store) TestAdmission(ctx context.Context, a Assignment, admitted bool) error {
	if a.Stage != "verifying" || a.principal == "" {
		return ErrStale
	}
	return pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error {
		// storedGroup comes from the fenced row itself: the runner overwrites
		// the assignment's Group with a comma-separated work list for the test
		// command environment, so the parameter can never identify the batch
		// group. Only the trusted stored identity releases siblings.
		var storedGroup string
		err := tx.QueryRow(ctx, `UPDATE mw3_work SET body=jsonb_set(body,'{test_admitted}',to_jsonb($5::boolean))
 WHERE project=$1 AND id=$2 AND principal=$3 AND (body->>'epoch')::bigint=$4
 AND body->>'stage'='verifying' AND expires>clock_timestamp()
 RETURNING coalesce(body->>'group','')`, s.project, a.ID, a.principal, a.Epoch, admitted).Scan(&storedGroup)
		if err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return ErrStale
			}
			return err
		}
		// One fenced admission covers a shared candidate in both directions:
		// a release admits every leased verifier of the same group and
		// candidate, and a re-arm re-fences them all. Propagating only the
		// release would leave higher-ranked batch siblings admitted after a
		// decline, and bindQueue would bind followers to the shared
		// still-unadmitted candidate.
		if storedGroup != "" && a.Candidate != "" {
			if _, err = tx.Exec(ctx, `UPDATE mw3_work SET body=jsonb_set(body,'{test_admitted}',to_jsonb($4::boolean))
 WHERE project=$1 AND body->>'group'=$2 AND body->>'candidate'=$3 AND body->>'stage'='verifying'`, s.project, storedGroup, a.Candidate, admitted); err != nil {
				return err
			}
		}
		return s.changed(ctx, tx)
	})
}

// Finish binds a result to the assignment capability under a row lock.
// Retry of an already committed result acknowledges it without another event.
func (s *Store) Finish(ctx context.Context, a Assignment, r Result) error {
	return pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error {
		// Group outcomes update sibling rows. Take locks in dispatch order.
		if err := s.lockDispatch(ctx, tx); err != nil {
			return err
		}
		var w Work
		var principal string
		var expires *time.Time
		err := tx.QueryRow(ctx, `SELECT body,coalesce(principal,''),expires FROM mw3_work WHERE id=$1 AND project=$2 FOR UPDATE`, a.ID, s.project).Scan(&w, &principal, &expires)
		if err != nil {
			return err
		}
		if a.principal == "" {
			return ErrStale
		}
		if principal != a.principal || w.Epoch != a.Epoch || expires == nil {
			var same bool
			err := tx.QueryRow(ctx, `SELECT result=$4::jsonb FROM mw3_events WHERE work_id=$1 AND epoch=$2 AND principal=$3 AND result IS NOT NULL`, a.ID, a.Epoch, a.principal, r).Scan(&same)
			if errors.Is(err, pgx.ErrNoRows) {
				return ErrStale
			}
			if err != nil {
				return err
			}
			if !same {
				return ErrConflict
			}
			return nil
		}
		if err = tx.QueryRow(ctx, "SELECT clock_timestamp()").Scan(&w.Updated); err != nil {
			return err
		}
		if !w.Updated.Before(*expires) {
			return ErrStale
		}
		actor := w.Owner
		step := steps[w.Stage]
		from := w.Stage
		// The observed runtime of this completed Test Runner attempt: the
		// per-item duration an early review rejection later uses to estimate
		// the remaining test runtime it avoids. Recorded only for a verdict
		// (passed or failed), never for a retry, slot or wait outcome, so a
		// run that never judged anything cannot pollute the estimate.
		if from == "verifying" && a.TestStarted != nil && (r.Outcome == "passed" || r.Outcome == "failed") {
			if d := w.Updated.Sub(*a.TestStarted).Seconds(); d > 0 {
				w.LastTestSeconds = d
			}
		}
		discarded, leasedGroup := w.Candidate, w.Group
		if w.Owner != a.Owner || w.Stage != a.Stage || w.Head != a.Head || w.Base != a.Base || w.Candidate != a.Candidate {
			return ErrStale
		}
		w.Owner, w.Reason, w.Account, w.Machine = "", r.Detail, "", ""
		w.TestWaitMS = 0
		w.TestAdmitted = nil
		w.Harness, w.Model = "", ""
		// Only a validated launch code on a building or review retry is kept,
		// with one of the fixed notes. Raw output never classifies anything.
		if r.Outcome != "retry" || (from != "building" && from != "review") || !diagnose.ValidLaunchCode(r.Launch) {
			r.Launch = ""
		}
		if r.Launch == "" || (r.LaunchNote != AlternateNote && r.LaunchNote != NoAlternateNote) {
			r.LaunchNote = ""
		}
		w.LaunchNote = r.LaunchNote
		// A failure can come from the untested change underneath this one.
		// Keep the exact failed result for replay, but wait for a tested base
		// before assigning blame to this submission.
		action := r.Outcome
		checking := from == "merged" && s.PostMerge && w.CheckedRevision != w.Candidate
		if checking && (action == "passed" || w.Candidate == "" || r.Candidate != w.Candidate) {
			return errors.New("missing post-merge check for this revision")
		}
		if action == "failed" && from == "verifying" && w.Group == "" && w.QueueBase != "" && w.Candidate != "" {
			var testing bool
			if err = tx.QueryRow(ctx, `SELECT EXISTS (SELECT FROM mw3_work WHERE project=$1 AND id=$2 AND body->>'stage'='verifying' AND body->>'candidate'=$3)`, s.project, w.QueueAfter, w.QueueBase).Scan(&testing); err != nil {
				return err
			}
			if testing {
				action = "deferred"
				w.Candidate = ""
				if from == "verifying" {
					clearEarlyReview(&w, false)
				}
				w.Reason = fmt.Sprintf("Waiting for a tested base. #%d was still in testing when this check failed.\n%s", w.QueueAfter, r.Detail)
			}
		}
		if action != "waiting" && action != "isolate" && action != "deferred" && action != "conflict" {
			w.record(action)
		}
		switch action {
		case "waiting":
			if a.Account == "" || a.reservedStage == "" || (w.Stage != "building" && w.Stage != "review") {
				return ErrConflict
			}
			if a.newBuilder {
				w.Builders = slices.DeleteFunc(w.Builders, func(alias string) bool { return alias == a.Account })
			}
			w.Stage, w.Waiting = a.reservedStage, "Waiting for account or workspace before launch"
			w.Failures, w.Retries, w.Recoveries, w.Conflicts = a.previousFailures, a.previousRetries, a.previousRecoveries, a.previousConflicts
			w.Reason = a.Reason
			// A reviewer can lose eligibility between reservation and launch.
			// The wait keeps counting from its first start, so repeated
			// releases from a broken launcher free the lane at stalledReview.
			w.WaitingSince = a.previousWaitingSince
			if w.WaitingSince == nil {
				since := w.Updated
				w.WaitingSince = &since
			}
			w.HoldReviewLane = s.retainsWait(w, w.Updated)
			r.Detail = "Reservation released before launch"
		case "checked":
			if !checking || actor != "Test Runner" {
				return errors.New("unexpected post-merge check")
			}
			w.CheckedRevision, w.Reason, w.LastFailure = w.Candidate, "", nil
			if w.Group != "" {
				members, e := s.groupAt(ctx, tx, w, "merged")
				if e != nil {
					return e
				}
				if err = s.moveGroup(ctx, tx, w, members, func(m *Work) { m.CheckedRevision = w.Candidate; m.LastFailure = nil }, actor, action, r.Detail, &r); err != nil {
					return err
				}
			}
		case "passed":
			if err = w.CheckEvidence(r.Evidence); err != nil {
				return err
			}
			if w.Stage == "building" {
				if r.Head == "" || r.Base == "" {
					return errors.New("missing submission")
				}
				// A new Builder head joins the queue at the back. Returning the
				// same head keeps its place. See docs/queue-fairness.md.
				if w.QueuedSince == nil || w.Head != r.Head {
					since := w.Updated
					w.QueuedSince = &since
				}
				w.RetestFirst = false
				w.Head, w.Base, w.Candidate = r.Head, r.Base, ""
				w.Isolated, w.NeedsTestedBase = false, false
				w.NoBatchCredit = false
				w.Suspect = ""
			}
			if w.Stage == "verifying" {
				if r.Candidate == "" || r.Base == "" {
					return errors.New("missing candidate")
				}
				w.NeedsTestedBase, w.RetestFirst = false, false
				w.Candidate, w.Base = r.Candidate, r.Base
				w.Suspect = ""
			}
			// Consume an early review approval only for this exact candidate
			// and base, and only now that the required Test Runner result for
			// the same candidate passed. The verdict was already recorded as
			// review evidence; advance straight to validation. A stale approval
			// for another candidate is never reused.
			if from == "verifying" && s.earlyReview {
				if w.EarlyReview == earlyApproved && w.EarlyCandidate == r.Candidate && w.EarlyBase == r.Base {
					reviewer := w.EarlySeconds
					saved := earlyReviewMinutes(reviewer)
					// The verdict event recorded at approval time (actor Code
					// Reviewer, action early-approved, keyed by this exact
					// candidate) is the review evidence for this item. The
					// recovery predicates in retire accept it in place of a
					// review stage passed event; inserting a second passed
					// event here would collide with the Test Runner's own
					// passed event for this epoch.
					clearEarlyReview(&w, false)
					w.EarlyReview = earlyConsumed
					// The reviewer's own minutes stay recorded (not counted
					// as saved test minutes): if this candidate's test then
					// fails, the failure moves them into EarlyWastedSeconds.
					w.EarlySeconds = reviewer
					r.Detail += fmt.Sprintf("\nEarly review approved candidate %s and the Test Runner passed the same candidate; the %s review ran during the test, so validation follows without a second review run.", r.Candidate, saved)
					// The review passed for this candidate: lift the review gate
					// hold a prior review rejection (or a charged second failure)
					// left on the item, exactly as an ordinary review pass does, or
					// queued followers would stay held under the option only. A
					// validation gate is never lifted here.
					if w.FailedGate == "review" {
						w.FailedGate = ""
					}
					step.next = "validation"
				}
			}
			// Passing the gate it failed, or validation, lifts the hold on
			// queued entrants. See unstableClear in queue.go.
			if from == "validation" || from == w.FailedGate {
				w.FailedGate = ""
			}
			if from == "approved" && s.lanes > 1 {
				if err = s.recordPublication(ctx, tx, &w); err != nil {
					return err
				}
			}
			if from == "released" {
				w.FailedRelease = ""
			}
			if from == "merged" && len(w.Proofs) > 0 {
				// Mint one deployment identity for this exact installed staging
				// release. Members of a combined release copy it in advanceGroup,
				// and a repair or redeploy of the same revision mints a fresh one,
				// so no acceptance receipt can cross deployments. Undeclared work
				// (no proofs) never mints a binding.
				w.Deployment = rand.Text()
			}
			w.Stage = step.next
			w.Reason = ""
			w.LastFailure = nil
		case "deferred":
			if w.Stage != "verifying" || w.Group != "" || w.Candidate != "" || w.QueueBase == "" {
				return errors.New("unexpected speculative conflict")
			}
			// A merge conflict waits for one specific revision. A failed
			// check must avoid *any* untested replacement base on retry.
			if r.Outcome == "failed" {
				w.NeedsTestedBase, w.Isolated = true, true
				w.QueueBase, w.QueueAfter = "", 0
			}
			w.Stage, w.Lane = "queued", 0
			w.LastFailure = nil
		case "execution-timeout":
			if from != "verifying" || r.Candidate == "" || r.Base == "" || r.Head != w.Head ||
				w.Candidate != "" && (r.Candidate != w.Candidate || r.Base != w.Base) ||
				r.TestTiming == nil || r.TestTiming.Cause != action || r.TestTiming.ExecutionMS == nil || *r.TestTiming.ExecutionMS <= 0 ||
				r.Suites != nil || r.Flows != nil {
				return errors.New("invalid Test Runner execution timeout")
			}
			w.Isolated = true
			fallthrough
		case "retry", "slot":
			if r.Outcome == "slot" && w.Stage != "verifying" {
				return errors.New("unexpected slot refusal")
			}
			switch w.Stage {
			case "building":
				w.Stage = "rework"
			case "verifying":
				// Members that already passed on this shared candidate start over.
				if _, err = s.dissolve(ctx, tx, w, false, "A shared run needs a retry. Requeued for a fresh candidate.", "review", "validation", "approved"); err != nil {
					return err
				}
				w.Stage, w.Group = "queued", ""
				w.Candidate, w.QueueBase, w.QueueAfter, w.Lane = "", "", 0, 0
				if from == "verifying" {
					// The candidate is discarded for a fresh run; any early
					// review verdict bound to it is never reused. The test did
					// not fail, so the minutes are not counted as wasted.
					clearEarlyReview(&w, false)
				}
			}
		case "failed":
			switch w.Stage {
			case "building", "verifying", "review", "validation":
				individual := w.Group == ""
				w.Stage = "rework"
				w.Candidate = ""
				w.Suspect = ""
				if from == "verifying" {
					// Review minutes spent on this candidate's early review are
					// recorded as wasted: the candidate's test failed.
					clearEarlyReview(&w, true)
				}
				// A rebuilt candidate verifies fresh: keep no binding to the
				// failed predecessor, or queue ordering would exclude the row
				// while that predecessor is in flight.
				w.QueueBase, w.QueueAfter, w.Lane, w.StalePredecessor = "", 0, 0, ""
				// A shared candidate cannot show which member broke it.
				if n, err := s.dissolve(ctx, tx, w, true, "Another member failed a check on the shared candidate. Requeued for an individual run."); err != nil {
					return err
				} else if n > 0 {
					w.Stage, w.Isolated = "queued", true
					w.Failures--
					w.LastFailure = nil
					w.Reason = "The shared candidate failed a check. Requeued for an individual run.\n" + r.Detail
				} else if w.Head != "" {
					w.LastFailure = &FailureProvenance{Stage: from, Actor: actor, Head: w.Head}
				} else {
					w.LastFailure = nil
				}
				// Hold only through the furthest failed gate. A test failure
				// earns this hold only if it discarded another item's work,
				// or if it is the second charged failure: then the repair
				// holds followers through its next passed review, even when
				// its test passes. A recorded validation hold stays.
				// The shared review trial changes only this member's ordering.
				// Isolation still leaves every member uncharged.
				if individual || (s.HoldSharedReview && from == "review") {
					switch {
					case from == "validation", from == "review" && w.FailedGate != "validation":
						w.FailedGate = from
					case from == "verifying" && w.Failures >= 2 && w.FailedGate != "validation":
						w.FailedGate = "review"
					case from == "verifying" && discarded != "" && w.FailedGate == "":
						var followers bool
						err = tx.QueryRow(ctx, `SELECT EXISTS (SELECT FROM mw3_work WHERE project=$1 AND id<>$2
 AND body->>'queue_base'=$3 AND body->>'stage' IN ('verifying','review','validation','approved','queued'))`,
							s.project, w.ID, discarded).Scan(&followers)
						if err != nil {
							return err
						}
						if followers {
							w.FailedGate = from
						}
					}
				}
				w.Group = ""
			case "merged":
				// The environment was never touched. Fence later releases until
				// recordPublication folds the outstanding merges into a tested repair.
				if !checking || actor != "Test Runner" || s.lanes < 2 || !s.RepairLive {
					return errors.New("invalid post-merge failure")
				}
				if err = s.endBatchAttempt(ctx, tx, w.Group); err != nil {
					return err
				}
				w.NoBatchCredit = true
				w.FailedRelease = w.Candidate
				w.Repairs++
				w.Group = ""
				w.Stage = "rework"
				w.Reason = "Post-merge checks failed before deployment for " + w.Candidate + ". Repair on current main.\n" + r.Detail
				if w.Head != "" {
					w.LastFailure = &FailureProvenance{Stage: from, Actor: actor, Head: w.Head}
				} else {
					w.LastFailure = nil
				}
			case "released":
				// A failed live check never earns a delivery, for the item or
				// its shared attempt, even when a later check passes.
				w.NoBatchCredit = true
				if err = s.endBatchAttempt(ctx, tx, w.Group); err != nil {
					return err
				}
				// Repair on current main with the same criteria, proofs and dependencies.
				if s.RepairLive {
					// The restored deployment no longer runs this revision.
					if r.RolledBack || s.lanes > 1 {
						if err = s.rollBackShared(ctx, tx, w); err != nil {
							return err
						}
					}
					if w.RehearsalBase != "" {
						w.RehearsalBase = w.Candidate
					}
					if s.lanes > 1 {
						w.FailedRelease = w.Candidate
					}
					w.Repairs++
					w.Stage = "rework"
					w.Group = ""
					w.Reason = "Live check failed for " + w.Candidate + ". Repair on current main.\n" + r.Detail
				}
				if w.Head != "" {
					w.LastFailure = &FailureProvenance{Stage: from, Actor: actor, Head: w.Head}
				} else {
					w.LastFailure = nil
				}
			default:
				return errors.New("invalid failure transition")
			}
		case "base-moved":
			switch w.Stage {
			case "verifying", "review", "validation":
				// Trusted main moved past the tested base before review or
				// validation ran. Requeue for verification on the new base in
				// this same transaction, preserving work and attention state.
				// Base movement is never counted as a defect.
				w.Reason = "Main moved past the tested base. Requeued for verification on the new base.\n" + r.Detail
			case "approved":
			default:
				return errors.New("unexpected base change")
			}
			// An outside push can invalidate an in-flight predecessor while
			// its test is still running. Do not build more work on that commit.
			w.StalePredecessor = w.QueueBase
			w.Stage, w.Candidate = "queued", ""
			w.QueueAfter, w.QueueBase, w.Lane = 0, "", 0
			if from == "verifying" {
				clearEarlyReview(&w, false)
			}
			if _, err = s.dissolve(ctx, tx, w, false, "Main moved before the shared candidate merged. Requeued for a fresh candidate."); err != nil {
				return err
			}
			w.LastFailure = nil
			w.Group = ""
		case "attention":
			// Interactive QA could not decide. Hold the item for a person.
			if w.Stage != "validation" || strings.TrimSpace(r.Attention) == "" {
				return errors.New("unexpected attention")
			}
			w.Attention = r.Attention
			w.LastFailure = nil
			// A shared candidate cannot merge while one member is held. Requeue
			// the others, and run this item alone once a person resolves it.
			if w.Group != "" {
				if _, err = s.dissolve(ctx, tx, w, false, "Another member of the shared candidate needs human attention. Requeued for a fresh candidate."); err != nil {
					return err
				}
				w.Stage, w.Candidate, w.Group, w.Isolated = "queued", "", "", true
			}
		case "isolate":
			if w.Group == "" || w.Stage != "verifying" {
				return errors.New("unexpected isolation")
			}
			// A failed shared candidate is one split for its group, counted by
			// the first member to finish. A conflict exclusion ends the attempt
			// uncounted once no member is left.
			if err = s.isolateAttempt(ctx, tx, w, r.Split); err != nil {
				return err
			}
			// Members of a failed shared test stay suspects until each verifies
			// alone. See suspectClear in queue.go.
			if r.Split {
				w.Suspect = w.Group
			}
			w.Stage, w.Candidate, w.Group, w.Isolated = "queued", "", "", true
			w.LastFailure = nil
		case "conflict":
			// Trusted typed evidence from gitops at candidate creation, before
			// the Test Runner ran. Never a parsed test verdict. Return the
			// submission for Builder conflict resolution with its genuine
			// failure count intact; repeated unresolved conflicts park through
			// Conflicts instead of retrying forever.
			if w.Stage == "building" && r.Head != "" && r.Base != "" {
				// The Builder preflight found a genuine conflict with current
				// main before any check ran. Return this exact submission with
				// its original base for conflict resolution: one conflict, no
				// failure, the same park limit and no accepted build.
				// Any Candidate left from an earlier failed merge or release
				// is stale for this submission and is cleared.
				w.Conflicts++
				w.RetryAt = nil
				w.Head, w.Base, w.Candidate = r.Head, r.Base, ""
				w.Stage, w.Group = "rework", ""
				w.Reason = r.Detail
				w.QueueBase, w.QueueAfter, w.Lane, w.StalePredecessor = "", 0, 0, ""
				w.LastFailure = nil
				break
			}
			if w.Stage != "verifying" {
				return errors.New("unexpected conflict")
			}
			w.Conflicts++
			w.RetryAt = nil
			if _, err = s.dissolve(ctx, tx, w, false, "Main conflicts with the shared candidate. Requeued for a fresh candidate."); err != nil {
				return err
			}
			w.Stage, w.Candidate, w.Group = "rework", "", ""
			if from == "verifying" {
				clearEarlyReview(&w, false)
			}
			w.Reason = "Main conflicts with the submission. Requeued for Builder conflict resolution on the new base.\n" + r.Detail
			w.QueueBase, w.QueueAfter, w.Lane, w.StalePredecessor = "", 0, 0, ""
			w.LastFailure = nil
		default:
			return errors.New("unknown outcome")
		}
		// A retry that reaches the limit parks the item with no automatic
		// retry, so it never advertises an alternate account.
		if w.Parked() {
			w.LaunchNote = ""
		}
		// A launched request records what it did with the late findings it was
		// offered. Only an acknowledgement of the exact receipt confirms the
		// findings it names as delivered; a forged or mismatched receipt
		// records nothing and never changes the verdict.
		if r.Outcome != "waiting" {
			if err = s.storeDelivery(ctx, tx, a, actor, r.Findings); err != nil {
				return err
			}
		}
		// Keep the latest actionable rejection across infrastructure retries
		// on the same head. See rejection.go.
		w.noteRejection(from, action, a.Head)
		// Builder failover memory from the trusted assignment, never from
		// provider output. An infrastructure retry moves the alias to the end
		// of RetryBuilders. A release before launch changes nothing. Any
		// verdict ends the streak so defect repair keeps its affinity.
		if from == "building" && a.Account != "" && action != "waiting" {
			w.RetryBuilders = slices.DeleteFunc(w.RetryBuilders, func(alias string) bool { return alias == a.Account })
			if action == "retry" {
				w.RetryBuilders = append(w.RetryBuilders, a.Account)
			} else {
				w.RetryBuilders = nil
			}
		}
		// Launch failure memory from the validated structured code only. A
		// passed attempt clears it, any other launched outcome clears that alias.
		if action == "passed" {
			w.Launches = nil
		} else if (from == "building" || from == "review") && a.Account != "" && action != "waiting" {
			w.Launches = slices.DeleteFunc(w.Launches, func(alias string) bool { return alias == a.Account })
			if r.Launch != "" {
				w.Launches = append(w.Launches, a.Account)
				if len(w.Launches) > 8 {
					w.Launches = w.Launches[len(w.Launches)-8:]
				}
			}
		}
		if _, err = tx.Exec(ctx, "UPDATE mw3_work SET principal=NULL,expires=NULL WHERE id=$1", w.ID); err != nil {
			return err
		}
		if err = s.save(ctx, tx, w, actor, action, r.Detail, a.principal, &r); err != nil {
			return err
		}
		// A predecessor that did not land invalidates every descendant bound
		// to its expected candidate: requeued once on the new base, leases
		// and reservations released, never charged as a defect. The rebuilt
		// candidates are rechecked from verification. It runs after this
		// outcome is recorded so the event log keeps the causal order.
		// See dropsDescendants for what counts as a lost candidate.
		if dropsDescendants(from, r, w) {
			detail := fmt.Sprintf("Expected predecessor work %d did not land. Requeued for verification on the new base; not a defect.", w.ID)
			if r.Outcome == "waiting" {
				detail = waitDetail(w.ID)
			}
			if err = s.invalidateDescendants(ctx, tx, w, discarded, detail); err != nil {
				return err
			}
		}
		// A repaired release lets the items it rolled back recheck live.
		if r.Outcome == "passed" && from == "released" {
			if err = s.recheck(ctx, tx, w); err != nil {
				return err
			}
			// Only a passed live check is a delivery. See batchLive.
			if err = s.batchLive(ctx, tx, w); err != nil {
				return err
			}
		}
		// Publish and deploy once for the whole group.
		if r.Outcome == "passed" && w.Group != "" && (from == "approved" || from == "merged") {
			return s.advanceGroup(ctx, tx, w, from, actor, r)
		}
		// An unfinished deployment releases the members it leased.
		if from == "merged" && leasedGroup != "" {
			_, err = tx.Exec(ctx, `UPDATE mw3_work SET expires=NULL WHERE project=$1 AND body->>'group'=$2 AND id<>$3 AND principal IS NULL AND body->>'stage'='merged'`, s.project, leasedGroup, w.ID)
			return err
		}
		return nil
	})
}

func (s *Store) State(ctx context.Context) (State, error) {
	state, _, err := s.snapshot(ctx, false, false, "")
	state.DoctorScope = fmt.Sprintf("%x", sha256.Sum256([]byte(s.project)))
	if err == nil {
		builds := MeasureBuilds(state.Events, time.Now())
		state.Builds = &builds
	}
	return state, err
}

// Dashboard omits raw runner logs. The CLI still exposes the full audit trail.
func (s *Store) Dashboard(ctx context.Context, compact bool, known string, public ...string) (State, string, error) {
	return s.snapshot(ctx, true, compact, known, public...)
}

func (s *Store) snapshot(ctx context.Context, shared, compact bool, known string, public ...string) (State, string, error) {
	var tag string
	state := State{Work: []Work{}, Events: []Event{}, Queue: []QueueReason{}}
	err := pgx.BeginTxFunc(ctx, s.db, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}, func(tx pgx.Tx) error {
		if shared {
			var stamp string
			if err := tx.QueryRow(ctx, "SELECT coalesce((SELECT stamp FROM mw3_changes WHERE project=$1),'initial')", s.project).Scan(&stamp); err != nil {
				return err
			}
			// The held claim count changes exactly when a claimed hold's investigation
			// window expires, so the time-based investigating-to-pending flip in
			// publicHolds always produces a new tag instead of a stale 304.
			var claims int
			if err := tx.QueryRow(ctx, `SELECT count(*) FROM mw3_work
 WHERE project=$1 AND coalesce(body->>'attention','')<>'' AND body->'hold_at' IS NOT NULL
 AND (body->>'hold_at')::timestamptz + make_interval(secs => $2::double precision) > now()`,
				s.project, holdClaim.Seconds()).Scan(&claims); err != nil {
				return err
			}
			tag = fmt.Sprintf(`"summary-13-%t-%t-%d-%s-%s-%s-%x"`, compact, s.ShareQA, claims, s.project, s.policy, stamp, sha256.Sum256([]byte(strings.Join(public, "\x00"))))
			if s.LimitUnreviewed {
				tag = strings.TrimSuffix(tag, `"`) + `-limited"`
				if s.LimitThroughReviewed {
					tag = strings.TrimSuffix(tag, `"`) + `-gaps"`
				}
			}
			if s.CostlyPath != "" {
				tag = strings.TrimSuffix(tag, `"`) + fmt.Sprintf(`-cost-%x"`, sha256.Sum256([]byte(s.CostlyPath)))
			}
			if len(s.CostlyReviewPaths) != 0 {
				tag = strings.TrimSuffix(tag, `"`) + "-" + s.reviewCostScope() + `"`
			}
			if known == tag {
				return nil
			}
		}
		if err := tx.QueryRow(ctx, pausedSQL, s.project).Scan(&state.Paused); err != nil {
			return err
		}
		rows, err := tx.Query(ctx, `SELECT CASE
 WHEN $3 AND body->>'stage'='live' THEN jsonb_build_object('id',id,'goal',body->>'goal','stage','live','title',body->>'title','feature',body->'feature','updated_at',body->'updated_at')
 WHEN $2 THEN body-'reason'-'builders'-'retry_builders'-'rejection'-'launches'-'account'-'source_checks'-'hold_seen'-'hold_at'-'hold_repair'-'hold_issue'-'hold_failures'-'hold_retry_at'-'hold_note'-'lead_plan'-'lead_seen'-'lead_interventions'-'lead_escalated'-'last_failure'-'early_lease'-'early_owner'-'early_expires'-'early_started'-'test_started' ELSE body END, expires FROM mw3_work WHERE project=$1 ORDER BY (body->>'priority')::int,id`, s.project, shared, compact)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var w Work
			if err := rows.Scan(&w, &w.Expires); err != nil {
				return err
			}
			state.Work = append(state.Work, w)
		}
		if err = rows.Err(); err != nil {
			return err
		}
		if state.Queue, err = s.queueReasons(ctx, tx, state); err != nil {
			return err
		}
		required := make(map[int64][]string)
		for _, w := range state.Work {
			if len(w.Proofs) > 0 {
				required[w.ID] = w.Proofs
			}
		}
		// Failure output is read only to derive a fixed diagnosis. A passing Test Runner run is
		// reduced to its shard markers and Node summary lines in the database. Shared views drop both below.
		events := `SELECT e.id,work_id,at,actor,action,stage,CASE WHEN $2 AND action NOT IN ('failed','retry','conflict') THEN '' ELSE detail END,
 CASE WHEN e.actor='Validator' AND e.action='passed' AND e.stage IN ('approved','live') THEN e.result->'evidence' END,
 coalesce(e.result->>'Candidate',''),coalesce(e.result->>'environment',''),coalesce(e.result->>'observed_revision',''),coalesce(e.result->'qa','{}'::jsonb),e.result->'qa_interactive',e.agent,
 e.result->'test_timing',
 CASE WHEN e.actor IN ('Test Runner','Verifier') AND e.action='passed' THEN array_to_string(ARRAY(SELECT t.m[1] FROM regexp_matches(e.detail,'` + testTotalsPattern + `','g') AS t(m)),E'\n') ELSE '' END,
 coalesce(e.result->>'launch','')
 FROM mw3_events e JOIN mw3_work w ON w.id=e.work_id WHERE w.project=$1 ORDER BY e.id`
		if compact {
			// The overview needs only the latest activity and the last verdict on each open item.
			events = `WITH recent AS (
 SELECT e.id FROM mw3_events e JOIN mw3_work w ON e.work_id=w.id
 WHERE w.project=$1 AND e.action NOT LIKE 'doctor %' ORDER BY e.id DESC LIMIT 8
 ), wanted AS (
 SELECT id FROM recent UNION
 SELECT (SELECT id FROM mw3_events WHERE work_id=w.id AND action NOT LIKE 'doctor %' ORDER BY epoch DESC,id DESC LIMIT 1)
 FROM mw3_work w WHERE project=$1 AND body->>'stage'<>'live')
 SELECT e.id,work_id,at,actor,action,stage,CASE WHEN $2 AND action NOT IN ('failed','retry','conflict') THEN '' ELSE detail END, NULL::jsonb, ''::text, ''::text, ''::text,'{}'::jsonb,NULL::jsonb,e.agent,e.result->'test_timing',''::text,coalesce(e.result->>'launch','')
 FROM wanted JOIN mw3_events e USING(id) ORDER BY e.id`
		}
		rows, err = tx.Query(ctx, events, s.project, shared)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var e Event
			var totals string
			if err := rows.Scan(&e.ID, &e.WorkID, &e.At, &e.Actor, &e.Action, &e.Stage, &e.Detail, &e.Evidence, &e.Revision, &e.Environment, &e.Observed, &e.QARecord, &e.Interactive, &e.Agent, &e.TestTiming, &totals, &e.launch); err != nil {
				return err
			}
			e.Agent = e.Agent.clean()
			// Only a validated Node test total leaves the summary lines.
			if totals != "" {
				e.Tests = diagnose.PassedTests(totals)
			}
			// Fixed wording and a validated count reach the dashboard. The CLI
			// audit trail keeps its raw output; the additive tests and private_qa
			// fields only appear on shared dashboard views.
			// Shared views derive the summary and drop the detail after the
			// read transaction ends, see summarize. The raw detail never
			// leaves this function.
			if shared && !s.ShareQA {
				e.PrivateQA = len(e.QARecord.Files) > 0 || e.QARecord.Verdict != "" || e.QARecord.Reason != "" || e.Interactive != nil
				e.QARecord = QARecord{}
				e.Interactive = nil
			}
			// Expose only required checks, never arbitrary producer fields. Empty
			// values mean the result passed but its observation is private.
			if receipt := e.Evidence; receipt != nil {
				passed := map[string]string{}
				for _, name := range required[e.WorkID] {
					if value := receipt.Passed[name]; strings.TrimSpace(value) != "" {
						passed[name] = ""
						if slices.Contains(public, fmt.Sprintf("%d:%s:%s", e.ID, receipt.Revision, url.QueryEscape(name))) {
							passed[name] = value
						}
					}
				}
				if len(passed) == 0 {
					e.Evidence = nil
				} else {
					receipt.Passed = passed
				}
			}
			state.Events = append(state.Events, e)
		}
		if err := rows.Err(); err != nil {
			return err
		}
		// Shared views replace every unresolved hold's raw attention with the
		// safe public explanation and structured facts. The raw text, its
		// recovery command and the epoch stay on private and CLI views.
		if shared {
			if err = s.publicHolds(ctx, tx, &state); err != nil {
				return err
			}
		}
		return rows.Err()
	})
	if shared {
		// Always runs, even on error, so no raw detail can leave a shared read.
		summarize(state.Events, min(summaryWorkers, runtime.NumCPU()))
	}
	return state, tag, err
}

// summaryWorkers bounds the goroutines one shared snapshot uses to derive
// public failure summaries. Large histories hold thousands of failed and
// retried attempts with megabytes of runner output, and diagnose.Sentence
// over all of them serially outlasted the dashboard read timeout.
const summaryWorkers = 6

// summarize sets the fixed public sentence on every failed or retried event
// and clears every detail, exactly as a serial diagnose.Sentence per event
// would. It runs outside the read transaction. Identical inputs are
// diagnosed once, and distinct ones are spread over at most workers
// goroutines. Event order never changes and nothing is cached across calls.
func summarize(events []Event, workers int) {
	type key struct{ actor, action, stage, detail, launch string }
	index := map[key]int{}
	var jobs []key
	owners := make([]int, len(events))
	for i := range events {
		e := &events[i]
		owners[i] = -1
		if e.Actor == "Test Runner" && e.Action == "execution-timeout" {
			e.Summary = "Test execution timed out. Unfinished cases are unjudged."
			continue
		}
		if e.Actor == "Test Runner" && e.Action == "retry" && e.TestTiming != nil {
			switch e.TestTiming.Cause {
			case "memory-shortage":
				e.Summary = "Insufficient host memory before launch. No test verdict."
				continue
			case "oom":
				e.Summary = "The test container ran out of memory. Unfinished cases are unjudged."
				continue
			}
		}
		if e.Action != "failed" && e.Action != "retry" && e.Action != "conflict" {
			// Sentence returns nothing for other actions.
			e.Summary = ""
			continue
		}
		k := key{e.Actor, e.Action, e.Stage, e.Detail, e.launch}
		j, ok := index[k]
		if !ok {
			j = len(jobs)
			index[k] = j
			jobs = append(jobs, k)
		}
		owners[i] = j
	}
	results := make([]string, len(jobs))
	workers = min(workers, len(jobs))
	if workers <= 1 {
		for j, k := range jobs {
			results[j] = publicSentence(k.actor, k.action, k.stage, k.detail, k.launch)
		}
	} else {
		var mu sync.Mutex
		next := 0
		var wg sync.WaitGroup
		for w := 0; w < workers; w++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				for {
					mu.Lock()
					j := next
					next++
					mu.Unlock()
					if j >= len(jobs) {
						return
					}
					k := jobs[j]
					results[j] = publicSentence(k.actor, k.action, k.stage, k.detail, k.launch)
				}
			}()
		}
		wg.Wait()
	}
	for i := range events {
		if owners[i] >= 0 {
			events[i].Summary = results[owners[i]]
		}
		events[i].Detail = ""
	}
}

// publicSentence prefers the fixed launch summary for a retry with a validated
// launch code, and otherwise keeps the ordinary diagnosis.
func publicSentence(actor, action, stage, detail, launch string) string {
	if action == "retry" {
		if verdict := diagnose.LaunchVerdict(actor, launch); verdict != "" {
			return verdict
		}
	}
	return diagnose.Sentence(actor, action, stage, detail)
}

// QAPath only resolves files attached to a completed attempt in this project.
func (s *Store) QAPath(ctx context.Context, id int64, name string) (string, error) {
	var dir string
	err := s.db.QueryRow(ctx, `SELECT e.result->>'qa_path' FROM mw3_events e JOIN mw3_work w ON w.id=e.work_id
 WHERE w.project=$1 AND e.id=$2 AND ((e.result->'qa'->'qa_files') ? $3 OR (e.result->'qa_interactive'->'qa_files') ? $3)`, s.project, id, name).Scan(&dir)
	return dir, err
}
