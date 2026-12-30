package ledger

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

// HoldPublic is the safe, structured view of one unresolved QA hold on the
// shared dashboard. It carries only trusted runner wording and safe facts:
// never the raw attention text, private logs, model output, credentials,
// operator commands or epoch numbers.
type HoldPublic struct {
	// State distinguishes a pending investigation, the Lead investigating
	// now, a linked repair in progress and a confirmed replacement whose
	// repair verified live. waiting means the Lead decided a person resolves
	// the hold.
	State    string `json:"state"`
	Detail   string `json:"detail"`
	Repair   int64  `json:"repair,omitempty"`
	Evidence string `json:"evidence,omitempty"`
	// Code is the trusted bounded reason the runner derived from the
	// shipped wrapper's fixed stop wording, if any. It carries only
	// validated operator names, never model output or log text.
	Code string `json:"code,omitempty"`
	// Actor names who acts next on the hold, read from the trusted current
	// setup (Lead QA adapter, Factory Doctor) and the hold state: "lead",
	// "doctor", "operator" or "owner". It never comes from hold text.
	Actor string `json:"actor,omitempty"`
}

// Hold states as recorded on shared views.
const (
	HoldPending       = "pending"
	HoldInvestigating = "investigating"
	HoldRepairing     = "repair"
	HoldRecheck       = "recheck"
	HoldWaiting       = "waiting"
	// HoldOwnerRequested marks a hold on which the owner explicitly asked
	// for a decision. It is only set after such a request exists.
	HoldOwnerRequested = "owner-request"
)

// holdLeadSentence is the exact extra sentence the runner's holdForPerson
// appends to a raw attention hold only when the project has Lead QA
// configured. It is a trusted fixed sentence, never model output, so its
// presence (or absence) is the safe fact shared views use to name who acts
// next on an undecided hold: a real Lead investigation, or the operator.
const holdLeadSentence = " The Coordinator asks the Lead to investigate this hold and may commission a repair."

// holdApprovedMark separates the trusted hold kind from the recovery
// guidance the runner appends for operators. Everything after it stays
// private: the operator log advice and the exact retry command and epoch.
const holdApprovedMark = ". Nothing was approved."

// proofCodePrefix begins the safe sentence HoldCode produces for missing or
// stale automated proof. Only the receipt-validated flow and suite pairs
// follow it; the read-path guard rejects anything else behind it.
const proofCodePrefix = "the automated proof for the mapped fixture checks is "

// fixtureKindPrefix begins the one hold kind that carries a scenario label.
// Only labels the runner's own fixture check accepts may pass through.
const fixtureKindPrefix = "stopped on a fixture setup failure for scenario "

// safeScenario matches the scenario labels the trusted wrapper's fixture
// check produces, so no page text or log line can ride along.
var safeScenario = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,63}$`)

// holdKinds maps the fixed hold kinds the runner records to one safe
// sentence about what the browser check could not verify. Unknown kinds
// fall back to the generic sentence; nothing unverifiable is published.
var holdKinds = map[string]string{
	"was unavailable": "the browser check could not run",
	"timed out":       "the browser check ran out of its time limit",
	"could not prepare the isolated candidate":      "the isolated candidate checkout failed",
	"could not compare the candidate with its base": "the changed paths could not be compared with the base",
	"could not read the approved guidance":          "the approved guidance could not be read",
	"returned missing or invalid screenshots":       "the run returned missing or invalid screenshots",
	"did not confirm the candidate revision":        "the preview did not report the assigned revision identifier",
	"reported a different revision":                 "the verdict named a different revision",
	"returned an incomplete verdict":                "the run returned no complete verdict",
	"returned an unknown verdict":                   "the verdict was not pass, fail or blocked",
	"was blocked":                                   "the check asked for more evidence",
}

// holdProofReason matches the shipped driver's fixed stop wording for
// missing or stale automated proof. After the prefix, the names are the
// mapped fixture assertion triples "flow suite assertion" separated by
// ", ", exactly as the shipped driver renders them.
var holdProofReason = regexp.MustCompile(`^Automated proof is (missing|stale) for mapped fixture assertions: (.+)$`)

// The trusted wrapper (scripts/qa-interactive.cjs) validates every scenario
// assert name against exactly these bounds before the driver ever runs, so
// a name is free of spaces and commas. Prose can therefore only enter a
// reason by breaking the triple shape, which proofPairs rejects.
var (
	holdProofFlow   = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_.-]{0,63}$`)
	holdProofSuite  = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_./:@+-]{0,127}$`)
	holdProofAssert = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_.:@/+-]{0,127}$`)
)

// proofPairs parses the reason's assertion list. Every entry must be three
// bounded names, and every journey and suite must be one the trusted Test
// Runner receipts (TestFlows) already hold for this work item. The returned
// sentence facts carry only the receipt-validated "flow suite" pairs, each
// once, in first-seen order: the third word of a reason is model-supplied
// wording, never proof of an assertion's identity — a genuinely missing
// assertion may not appear in any executed receipt — so it is never
// published.
func proofPairs(list string, trusted map[string]map[string]SuiteProof) ([]string, bool) {
	if list == "" || len(list) > 4096 || trusted == nil {
		return nil, false
	}
	parts := strings.Split(list, ", ")
	if len(parts) > 64 {
		return nil, false
	}
	out := make([]string, 0, len(parts))
	seen := make(map[string]bool, len(parts))
	for _, part := range parts {
		names := strings.Split(part, " ")
		if len(names) != 3 {
			return nil, false
		}
		flow, suite, assertion := names[0], names[1], names[2]
		if !holdProofFlow.MatchString(flow) || !holdProofSuite.MatchString(suite) || !holdProofAssert.MatchString(assertion) {
			return nil, false
		}
		if _, ok := trusted[flow]; !ok {
			return nil, false
		}
		if _, ok := trusted[flow][suite]; !ok {
			return nil, false
		}
		pair := flow + " " + suite
		if !seen[pair] {
			seen[pair] = true
			out = append(out, pair)
		}
	}
	return out, len(out) > 0
}

// safeHoldCode accepts only the fixed sentences HoldCode can produce, so a
// tampered ledger value can never publish prose on a shared view.
func safeHoldCode(code string) bool {
	switch code {
	case "the preview did not report the assigned revision identifier",
		"the preview stopped during the browser run":
		return true
	}
	state, ok := strings.CutPrefix(code, proofCodePrefix)
	if !ok {
		return false
	}
	kind, list, ok := strings.Cut(state, ": ")
	if !ok || kind != "missing" && kind != "stale" {
		return false
	}
	// The published pairs are receipt facts: each entry is exactly two
	// bounded names, and no third word can ride along.
	parts := strings.Split(list, ", ")
	if list == "" || len(parts) > 64 {
		return false
	}
	for _, part := range parts {
		names := strings.Split(part, " ")
		if len(names) != 2 || !holdProofFlow.MatchString(names[0]) || !holdProofSuite.MatchString(names[1]) {
			return false
		}
	}
	return true
}

// HoldCode turns a trusted fixed blocked reason from the shipped wrapper
// or driver into one safe public sentence about what the browser run
// could not verify. The proof wording passes only when every named journey
// and suite is one the assignment's trusted Test Runner receipts (TestFlows)
// already hold. The reason's own assertion names are model-supplied wording,
// so they never pass through: only the receipt-validated flow and suite
// pairs are published, and the sentence stays useful without them. Model
// output, page text and prose never pass. Anything else returns empty.
func HoldCode(reason string, trusted map[string]map[string]SuiteProof) string {
	reason = strings.TrimSpace(reason)
	if m := holdProofReason.FindStringSubmatch(reason); m != nil {
		if pairs, ok := proofPairs(m[2], trusted); ok {
			return proofCodePrefix + m[1] + ": " + strings.Join(pairs, ", ")
		}
		return ""
	}
	switch reason {
	case "Wrong version":
		return "the preview did not report the assigned revision identifier"
	case "The preview stopped during the run":
		return "the preview stopped during the browser run"
	}
	return ""
}

// holdDetail turns the trusted fixed hold kind in an attention hold into one
// safe sentence about what QA could not verify. Any other wording collapses
// to the generic sentence, so private logs or page text never pass through.
func holdDetail(attention string) string {
	kind, ok := strings.CutPrefix(strings.TrimSpace(attention), "Interactive QA ")
	if !ok {
		return "the browser check could not finish"
	}
	if i := strings.Index(kind, holdApprovedMark); i >= 0 {
		kind = kind[:i]
	}
	if scenario, found := strings.CutPrefix(kind, fixtureKindPrefix); found && safeScenario.MatchString(scenario) {
		return "the fixture for scenario " + scenario + " did not set up its expected state"
	}
	if detail, ok := holdKinds[kind]; ok {
		return detail
	}
	return "the browser check could not finish"
}

// holdFacts reads one hold's investigation markers on the caller's snapshot
// transaction: the seen key, an undecided claim and the linked repair. Shared
// views strip these fields from the work body, so the public hold view reads
// them here. Using tx keeps every read on one connection, so a shared
// snapshot cannot wait on a second pool connection it holds itself.
func holdFacts(ctx context.Context, tx pgx.Tx, project string, id int64) (seen string, at *time.Time, repair int64, err error) {
	err = tx.QueryRow(ctx, `SELECT coalesce(body->>'hold_seen',''),body->'hold_at',
 coalesce((body->>'hold_repair')::bigint,0) FROM mw3_work WHERE project=$1 AND id=$2`, project, id).Scan(&seen, &at, &repair)
	return seen, at, repair, err
}

// repairStageTx reads the recorded stage of a linked repair on the caller's
// transaction. Missing reads empty.
func repairStageTx(ctx context.Context, tx pgx.Tx, project string, id int64) (string, error) {
	var stage string
	err := tx.QueryRow(ctx, "SELECT body->>'stage' FROM mw3_work WHERE project=$1 AND id=$2", project, id).Scan(&stage)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", nil
	}
	return stage, err
}

// holdEvidenceTx returns the QA media references of the held attempt on the
// caller's transaction: the archive folder and the stored names. Binding to
// the held epoch keeps media from an earlier attempt from being attributed
// to a later blocked attempt that archived no files.
func holdEvidenceTx(ctx context.Context, tx pgx.Tx, project string, id, epoch int64) (string, []string, error) {
	var path string
	var files []string
	err := tx.QueryRow(ctx, `SELECT e.result->>'qa_path',ARRAY(SELECT jsonb_array_elements_text(
 coalesce(e.result->'qa_interactive'->'qa_files','[]'::jsonb)||coalesce(e.result->'qa'->'qa_files','[]'::jsonb)))
 FROM mw3_events e JOIN mw3_work w ON w.id=e.work_id
 WHERE w.project=$1 AND e.work_id=$2 AND e.epoch=$3 AND coalesce(e.result->>'qa_path','')<>''
 ORDER BY e.id DESC LIMIT 1`, project, id, epoch).Scan(&path, &files)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", nil, nil
	}
	return path, files, err
}

// ownerRequestTx reports whether the owner explicitly asked for a decision
// on this hold: a hold-owner-request event recorded by the Owner on the
// held epoch. The note itself stays private.
func ownerRequestTx(ctx context.Context, tx pgx.Tx, project string, id, epoch int64) (bool, error) {
	var asked bool
	err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM mw3_events e JOIN mw3_work w ON w.id=e.work_id
 WHERE w.project=$1 AND e.work_id=$2 AND e.epoch=$3 AND e.actor='Owner' AND e.action='hold-owner-request')`, project, id, epoch).Scan(&asked)
	return asked, err
}

// holdCodeTx reads the trusted bounded reason code the runner recorded on
// the held attempt, if any. Empty means no trusted code exists and the
// generic kind sentence stays.
func holdCodeTx(ctx context.Context, tx pgx.Tx, project string, id, epoch int64) (string, error) {
	var code string
	err := tx.QueryRow(ctx, `SELECT coalesce(e.result->'qa_interactive'->>'qa_code','') FROM mw3_events e
 JOIN mw3_work w ON w.id=e.work_id WHERE w.project=$1 AND e.work_id=$2 AND e.epoch=$3
 AND e.action='attention' ORDER BY e.id DESC LIMIT 1`, project, id, epoch).Scan(&code)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", nil
	}
	return code, err
}

// publicHolds replaces every unresolved hold's raw attention on a shared
// view with one concise public-safe explanation: what the browser check
// could not verify, who acts next, the concrete next step and whether QA
// archived any evidence. Operator and CLI views keep the raw hold text,
// its recovery command and the exact epoch. No state or status changes.
// Every read runs on the snapshot's own transaction: with a one-connection
// pool the snapshot must never wait on a second connection it already holds.
func (s *Store) publicHolds(ctx context.Context, tx pgx.Tx, state *State) error {
	for i := range state.Work {
		w := &state.Work[i]
		if w.Attention == "" {
			continue
		}
		if w.Stage != "validation" && w.Stage != "queued" {
			// Attention holds outside the QA stages (live, merged, deploy,
			// …) are not browser QA holds: they get no qa_hold view and no
			// raw attention on a shared view. The private and CLI views keep
			// the raw text. State and status are unchanged.
			w.Attention = "A hold on this item needs human attention. Its details are not published on this shared view."
			continue
		}
		seen, at, repair, err := holdFacts(ctx, tx, s.project, w.ID)
		if err != nil {
			return err
		}
		// The trusted current setup decides who investigates an unresolved
		// hold: a configured Lead QA adapter, else a configured Factory
		// Doctor, else nobody automatic and the operator acts. This is read
		// from the store, never guessed from the hold text: the runner's
		// private attention suffix only ever distinguishes Lead from not,
		// and a Doctor-only project records holds without it.
		leadConfigured, doctorConfigured := s.LeadQA, !s.LeadQA && s.Doctor
		now := time.Now()
		hv := HoldPublic{Detail: holdDetail(w.Attention)}
		// The shared waiting explanation: the operator acts next, the exact
		// missing checks are named only by a trusted code, and an owner
		// decision happens only on an explicit owner request.
		waitingNext := func(prefix string) string {
			next := prefix + " Next: the factory operator compares the private QA record with this item's checks and investigates the preview."
			if hv.Code == "" {
				next += " The exact missing checks are not listed on this shared view."
			}
			return next + " An owner decision is made only if an owner explicitly requests one."
		}
		// A trusted reason code from the held attempt says exactly what the
		// browser run could not verify; it wins over the generic kind sentence.
		// safeHoldCode re-checks the fixed sentence shape, so a tampered
		// ledger value can never publish prose.
		if code, err := holdCodeTx(ctx, tx, s.project, w.ID, w.Epoch); err != nil {
			return err
		} else if code != "" && safeHoldCode(code) {
			hv.Code, hv.Detail = code, code
		}
		var next string
		switch {
		case at != nil && seen == w.HoldKey() && now.Sub(*at) < holdClaim:
			hv.State = HoldInvestigating
			// The investigating actor follows the trusted setup: in a
			// Doctor-only project the Factory Doctor claims and investigates
			// holds, so the view must not name a Lead QA that does not exist.
			if doctorConfigured {
				hv.Actor = "doctor"
				next = "The Factory Doctor is investigating this hold now."
			} else {
				hv.Actor = "lead"
				next = "The Lead QA is investigating this hold now."
			}
		case repair != 0 && seen == w.HoldKey():
			stage, err := repairStageTx(ctx, tx, s.project, repair)
			if err != nil {
				return err
			}
			hv.Repair = repair
			switch {
			case stage == "live":
				hv.State = HoldRecheck
				next = fmt.Sprintf("The linked repair #%d verified live. Every held check reruns automatically on the next pass.", repair)
			case stage == "" || stage == "archived":
				// A missing or archived repair will not verify live or trigger
				// the automatic rerun, so the hold is pending again: the Lead
				// must re-link a live repair. Never call this in progress.
				hv.State = HoldPending
				next = fmt.Sprintf("The linked repair #%d is missing or archived, so the held checks cannot rerun automatically yet.", repair)
				if leadConfigured {
					hv.Actor = "lead"
					next += " The Lead QA investigation runs on its own pass."
				} else if doctorConfigured {
					// Honest escalation: the Doctor's own pass cannot relink a dead
					// link or commission a successor for an already decided hold,
					// so the view must never promise that it will. With no Lead QA
					// configured, the operator acts.
					hv.Actor = "operator"
					next += " The Factory Doctor cannot relink a missing or archived repair, and no Lead QA is configured, so the factory operator relinks a live repair or resolves this hold."
				} else {
					hv.Actor = "operator"
					next += " No Lead QA or Factory Doctor is configured, so the factory operator relinks a live repair or resolves this hold."
				}
			default:
				hv.State = HoldRepairing
				next = fmt.Sprintf("A linked repair (#%d) is in progress. The held checks rerun automatically once the repair verifies live.", repair)
			}
		case seen != w.HoldKey():
			if leadConfigured {
				hv.State, hv.Actor = HoldPending, "lead"
				next = "No decision has been recorded yet. The Lead QA investigation runs on its own pass."
			} else if doctorConfigured {
				// A configured Factory Doctor investigates undecided holds on
				// its own pass: the view names the Doctor, never a Lead QA that
				// does not exist and never an operator who need not act.
				hv.State, hv.Actor = HoldPending, "doctor"
				next = "No decision has been recorded yet. The Factory Doctor investigates this hold on its own pass."
			} else {
				// No Lead QA or Factory Doctor is configured: nothing will ever
				// investigate this hold automatically, so the operator acts
				// next, exactly as the runner told the operators privately when
				// it recorded the hold.
				hv.State, hv.Actor = HoldWaiting, "operator"
				next = waitingNext("No decision has been recorded yet. No Lead QA or Factory Doctor is configured for this project.")
			}
		case at != nil:
			// An undecided claim whose time ran out: like NeedsHoldReview, the
			// hold asks its eligible investigator again instead of waiting on
			// a person who was never asked. The actor follows the trusted
			// setup: a Doctor-only project never names a Lead QA that does
			// not exist, and with neither investigator configured nothing
			// automatic will ever run, so the operator acts next.
			if doctorConfigured {
				hv.State, hv.Actor = HoldPending, "doctor"
				next = "The Factory Doctor's earlier investigation ran out of time without a decision. It investigates this hold again on its own pass."
			} else if leadConfigured {
				hv.State, hv.Actor = HoldPending, "lead"
				next = "The Lead's earlier investigation ran out of time without a decision. The Lead QA investigation runs again on its own pass."
			} else {
				hv.State, hv.Actor = HoldWaiting, "operator"
				next = waitingNext("The earlier claim on this hold ran out without a decision. No Lead QA or Factory Doctor is configured for this project.")
			}
		default:
			// The ordinary case: the Lead asked a person to resolve the hold
			// and no owner decision was requested. The factory operator acts
			// next; an owner decision is named only after an owner asks for
			// one, and this shared view never claims such a request exists.
			hv.State, hv.Actor = HoldWaiting, "operator"
			next = waitingNext("")
		}
		// A genuine owner request changes who acts next: the owner decides,
		// the Lead QA and the operator wait on that decision. It is honored
		// only while the hold waits on a person; pending and repair paths
		// keep their concrete automatic next step.
		if hv.State == HoldWaiting {
			asked, err := ownerRequestTx(ctx, tx, s.project, w.ID, w.Epoch)
			if err != nil {
				return err
			}
			if asked {
				hv.State, hv.Actor = HoldOwnerRequested, "owner"
				next = "The owner asked for a decision on this hold. Next: the owner reviews the recorded evidence and decides; the Lead QA and the factory operator wait on that decision."
			}
		}
		// Evidence availability is stated, never guessed. Only a count of
		// validated media names of the held attempt passes through; contents
		// stay in the archive.
		_, files, err := holdEvidenceTx(ctx, tx, s.project, w.ID, w.Epoch)
		if err != nil {
			return err
		}
		shots, recordings := 0, 0
		for _, name := range files {
			switch {
			case strings.HasSuffix(name, ".png"):
				shots++
			case strings.HasSuffix(name, ".webm"):
				recordings++
			}
		}
		hv.Evidence = holdPublicEvidence(shots, recordings)
		w.Hold = &hv
		w.Attention = fmt.Sprintf("Interactive QA hold: %s. Nothing was approved. %s %s", hv.Detail, hv.Evidence, next)
	}
	return nil
}

// holdPublicEvidence states what QA media exists for the held attempt.
func holdPublicEvidence(shots, recordings int) string {
	if shots == 0 && recordings == 0 {
		return "No QA media was archived for this attempt."
	}
	parts := make([]string, 0, 2)
	if shots > 0 {
		parts = append(parts, fmt.Sprintf("%d screenshot%s", shots, holdPublicPlural(shots)))
	}
	if recordings > 0 {
		parts = append(parts, fmt.Sprintf("%d recording%s", recordings, holdPublicPlural(recordings)))
	}
	verb := "stay"
	if shots+recordings == 1 {
		verb = "stays"
	}
	return strings.Join(parts, " and ") + " of this attempt " + verb + " in the private archive."
}

func holdPublicPlural(n int) string {
	if n == 1 {
		return ""
	}
	return "s"
}
