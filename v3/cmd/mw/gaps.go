package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"mainworks.local/v3/internal/gitops"
	"mainworks.local/v3/internal/ledger"
	"mainworks.local/v3/internal/runner"
)

// Gap review compares the operator-selected approved product scope with the
// delivered behavior on approved main. The configured Lead reads a disposable
// checkout of main, the spec, guidance, the project feature map with its
// linked tests and the live and unfinished work, and reports per requirement
// whether it is missing, unverified, blocked, underway or complete.
// Reporting never creates work. Only when the operator explicitly enables
// building from that scope does a bounded number of missing requirements
// become goals through the same planning path as mw goal, with the
// requirement text as the goal. No goal is ever invented and priorities
// never change.
const gapNote = "Gap review reports the approved product scope against delivered behavior. Reports stay in a private operator file. Building from the scope stays off until the operator enables it, and commissioned work passes every usual gate."

const gapInstruction = "Read the approved product scope below, the repository guidance, code and tests on this revision, the feature map and the open and live work. For every requirement report the concrete delivered behavior. status is missing when no delivered behavior covers it, unverified when behavior exists without test evidence, blocked when behavior exists but is blocked, underway when open work covers it and complete when it is delivered and verified. Cite only test files and case ids that exist on this revision. For missing, unverified and blocked, note names the concrete gap. Never invent a requirement, change priority or propose work."

const gapOutput = `Print exactly one JSON object and nothing else: {"findings":[{"id":"requirement id from the scope","status":"missing|unverified|blocked|underway|complete","evidence":["path or case id"],"note":"concrete observed behavior or gap"}]}. Report every requirement exactly once.`

// Generic guidance files. Nothing here names a product.
var gapGuidance = []string{"AGENTS.md", "CLAUDE.md", "README.md", "CONTRIBUTING.md", "docs"}

var gapStatuses = []string{"missing", "unverified", "blocked", "underway", "complete"}

type gapSettings struct {
	Enabled  bool
	Build    bool
	MaxBuild int
}

type gapRequirement struct {
	ID         string   `json:"id"`
	Title      string   `json:"title"`
	Detail     string   `json:"detail,omitempty"`
	References []string `json:"references,omitempty"`
}

// gapSpec is the operator-selected approved product scope. gapReview is the
// only Mainworks section and everything else is scope content kept verbatim
// for the Lead.
type gapSpec struct {
	Requirements []gapRequirement `json:"requirements"`
	GapReview    gapSettings
}

type gapLeadFinding struct {
	ID       string   `json:"id"`
	Status   string   `json:"status"`
	Evidence []string `json:"evidence,omitempty"`
	Note     string   `json:"note"`
}

type gapLeadResult struct {
	Findings []gapLeadFinding `json:"findings"`
}

type gapWorkRef struct {
	ID     int64  `json:"id"`
	Title  string `json:"title"`
	Stage  string `json:"stage"`
	Goal   string `json:"goal,omitempty"`
	Parked bool   `json:"parked,omitempty"`
	Live   bool   `json:"live,omitempty"`
}

type gapRequest struct {
	Mode             string            `json:"mode"`
	Revision         string            `json:"revision"`
	PreviousRevision string            `json:"previous_revision,omitempty"`
	ChangedPaths     []string          `json:"changed_paths"`
	Guidance         []string          `json:"guidance"`
	Requirements     []gapRequirement  `json:"requirements"`
	FeatureMap       []discoverFeature `json:"feature_map"`
	OpenWork         []gapWorkRef      `json:"open_work"`
	LiveWork         int               `json:"live_work"`
	Instruction      string            `json:"instruction"`
	Output           string            `json:"output"`
}

type gapFinding struct {
	ID         string   `json:"id"`
	Status     string   `json:"status"`
	Note       string   `json:"note,omitempty"`
	Evidence   []string `json:"evidence,omitempty"`
	References []string `json:"references,omitempty"`
	Work       []int64  `json:"work,omitempty"`
}

type gapReqState struct {
	Hash     string   `json:"hash,omitempty"`
	Status   string   `json:"status,omitempty"`
	Revision string   `json:"revision,omitempty"`
	Work     []int64  `json:"work,omitempty"`
	Evidence []string `json:"evidence,omitempty"`
}

// gapState is the private report file. It survives restarts so a requirement
// is never reported or commissioned twice for the same content.
type gapState struct {
	Revision     string                 `json:"revision,omitempty"`
	SpecDigest   string                 `json:"spec_digest,omitempty"`
	Failed       string                 `json:"failed_revision,omitempty"`
	LastRunAt    string                 `json:"last_run_at,omitempty"`
	Idle         string                 `json:"idle,omitempty"`
	Result       string                 `json:"last_result,omitempty"`
	Findings     []gapFinding           `json:"findings,omitempty"`
	Commissions  []int64                `json:"commissions,omitempty"`
	Requirements map[string]gapReqState `json:"requirements,omitempty"`
}

type gapReport struct {
	gapState
	Note   string `json:"note"`
	Paused bool   `json:"paused,omitempty"`
	Asked  bool   `json:"asked_lead"`
	// Deferred reports that a startup review is waiting for low ready work;
	// every other skip is final for this pass.
	Deferred     bool    `json:"deferred,omitempty"`
	Skipped      string  `json:"skipped,omitempty"`
	Commissioned []int64 `json:"commissioned,omitempty"`
}

func (st gapState) normal() gapState {
	if st.Findings == nil {
		st.Findings = []gapFinding{}
	}
	if st.Commissions == nil {
		st.Commissions = []int64{}
	}
	if st.Requirements == nil {
		st.Requirements = map[string]gapReqState{}
	}
	return st
}

func gapPaths() (string, string, error) {
	specFile := os.Getenv("MW_PRODUCT_SPEC")
	if !filepath.IsAbs(specFile) {
		return "", "", errors.New("set MW_PRODUCT_SPEC to an absolute path of the approved product scope")
	}
	stateFile := os.Getenv("MW_GAP_STATE")
	if stateFile == "" {
		stateFile = specFile + ".gaps.json"
	}
	if !filepath.IsAbs(stateFile) {
		return "", "", errors.New("MW_GAP_STATE must be an absolute path")
	}
	return specFile, stateFile, nil
}

// gapRequirementHash pins dedup to the requirement content, so an edited
// requirement is treated as new and an unchanged one never repeats.
func gapRequirementHash(r gapRequirement) string {
	data, _ := json.Marshal(r)
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:8])
}

// gapGoal builds the deterministic goal text from the approved requirement
// alone. Identical text across restarts lets the ledger deduplicate.
func gapGoal(r gapRequirement) string {
	text := "Requirement " + r.ID + ": " + r.Title
	if r.Detail != "" {
		text += ". " + r.Detail
	}
	if len(r.References) > 0 {
		text += "\nSpec references: " + strings.Join(r.References, ", ")
	}
	return text
}

func readGapSpec(path string) (gapSpec, []byte, os.FileMode, string, error) {
	var spec gapSpec
	mode := os.FileMode(0o600)
	data, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return spec, nil, 0, "", errors.New("the approved product scope " + path + " is missing")
		}
		return spec, nil, 0, "", err
	}
	if info, err := os.Stat(path); err == nil {
		mode = info.Mode().Perm()
	}
	if err := json.Unmarshal(data, &spec); err != nil {
		return spec, nil, 0, "", fmt.Errorf("MW_PRODUCT_SPEC: %w", err)
	}
	if len(spec.Requirements) == 0 || len(spec.Requirements) > 200 {
		return spec, nil, 0, "", errors.New("MW_PRODUCT_SPEC needs 1 to 200 requirements")
	}
	seen := map[string]bool{}
	for _, r := range spec.Requirements {
		switch {
		case !flowText(r.ID, 100):
			return spec, nil, 0, "", fmt.Errorf("requirement id %q is empty or too long", r.ID)
		case seen[r.ID]:
			return spec, nil, 0, "", fmt.Errorf("duplicate requirement id %q", r.ID)
		case !flowText(r.Title, 500):
			return spec, nil, 0, "", fmt.Errorf("requirement %s needs a title", r.ID)
		case !flowText(r.Detail, 8000):
			return spec, nil, 0, "", fmt.Errorf("requirement %s has an invalid detail", r.ID)
		case len(r.References) > 20:
			return spec, nil, 0, "", fmt.Errorf("requirement %s cites more than 20 references", r.ID)
		}
		for _, ref := range r.References {
			if !flowText(ref, 500) {
				return spec, nil, 0, "", fmt.Errorf("requirement %s has an invalid reference", r.ID)
			}
		}
		seen[r.ID] = true
	}
	if spec.GapReview.MaxBuild == 0 {
		spec.GapReview.MaxBuild = 1
	}
	if spec.GapReview.MaxBuild < 1 || spec.GapReview.MaxBuild > 10 {
		return spec, nil, 0, "", errors.New("gapReview.maxBuild must be 1 to 10")
	}
	sum := sha256.Sum256(data)
	return spec, data, mode, hex.EncodeToString(sum[:]), nil
}

func readGapState(path string) (gapState, error) {
	var st gapState
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return st.normal(), nil
	}
	if err != nil {
		return st.normal(), err
	}
	if err = json.Unmarshal(data, &st); err != nil {
		return gapState{}.normal(), fmt.Errorf("gap review state: %w", err)
	}
	return st.normal(), nil
}

func writeGapState(path string, st gapState) error {
	data, err := json.MarshalIndent(st.normal(), "", "  ")
	if err != nil {
		return err
	}
	data = append(data, '\n')
	if old, err := os.ReadFile(path); err == nil && bytes.Equal(old, data) {
		return nil
	}
	return discoverWrite(path, data, 0o600)
}

func gapCommand(ctx context.Context, s *ledger.Store, p runner.Project, w io.Writer, args []string) error {
	specFile, stateFile, err := gapPaths()
	if err != nil {
		return err
	}
	var r gapReport
	switch {
	case len(args) == 0 || len(args) == 1 && args[0] == "run":
		r, err = runGapReview(ctx, s, p, specFile, stateFile, "run")
	case len(args) == 1 && args[0] == "show":
		r, err = showGapReview(specFile, stateFile)
	default:
		return errors.New("mw gaps [run|show]")
	}
	if r.Paused {
		fmt.Fprintln(os.Stderr, "Project is paused. The Lead was not asked and nothing changed.")
	}
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	if e := enc.Encode(r); e != nil {
		return errors.Join(err, e)
	}
	return err
}

func showGapReview(specFile, stateFile string) (gapReport, error) {
	r := gapReport{Note: gapNote}
	_, _, _, digest, err := readGapSpec(specFile)
	if err != nil {
		return r, err
	}
	st, err := readGapState(stateFile)
	r.gapState = st
	if st.Revision != "" && st.SpecDigest != digest {
		r.Skipped = "The approved scope changed since the last review. Run mw gaps to review it."
	}
	return r, err
}

// gapOpenWork lists unfinished and live work. A parked item of one
// requirement is never a global stop: only work whose goal names the same
// requirement counts against that requirement.
func gapOpenWork(ctx context.Context, s *ledger.Store) (open []gapWorkRef, live int, err error) {
	st, err := s.State(ctx)
	if err != nil {
		return nil, 0, err
	}
	open = []gapWorkRef{}
	for _, wk := range st.Work {
		// Archived work is terminal: an operator-superseded commission must
		// not hold its requirement underway or block recommissioning. Only
		// live work is terminal and still delivered, so it stays in the list
		// with its Live flag for reconciliation.
		if wk.Stage != "live" && ledger.ActiveStage(wk.Stage) == "" {
			continue
		}
		ref := gapWorkRef{ID: wk.ID, Title: wk.Title, Stage: wk.Stage, Goal: wk.Goal, Parked: wk.Parked()}
		if wk.Stage == "live" {
			ref.Live = true
			live++
		}
		open = append(open, ref)
	}
	return open, live, nil
}

// gapWorkFor finds work whose goal text carries the requirement marker, in
// any stage including live and parked items.
func gapWorkFor(req gapRequirement, open []gapWorkRef) []gapWorkRef {
	return gapWorkMatching(req, open, func(wk gapWorkRef) bool { return true })
}

// gapOpenFor finds non-live work whose goal carries the requirement marker:
// open work that genuinely covers the requirement while it is being built.
func gapOpenFor(req gapRequirement, open []gapWorkRef) []gapWorkRef {
	return gapWorkMatching(req, open, func(wk gapWorkRef) bool { return !wk.Live })
}

func gapWorkMatching(req gapRequirement, open []gapWorkRef, keep func(gapWorkRef) bool) []gapWorkRef {
	marker := "Requirement " + req.ID + ": "
	var found []gapWorkRef
	for _, wk := range open {
		if wk.Live && !keep(wk) {
			continue
		}
		if strings.Contains(wk.Goal, marker) {
			found = append(found, wk)
		}
	}
	return found
}

// gapReadyWork reports the number of unparked items waiting for a Builder
// (the ledger stages "ready", "rework" and "building"). Items in "queued"
// are already with the Test Runner and are not a Builder backlog.
func gapReadyWork(open []gapWorkRef) int {
	n := 0
	for _, wk := range open {
		switch wk.Stage {
		case "ready", "rework", "building":
			if !wk.Parked {
				n++
			}
		}
	}
	return n
}

// gapReadyLow bounds Builder-ready work for a startup review: at startup
// the Lead is asked only when the Builder backlog is low.
const gapReadyLow = 2

// runGapReview asks the Lead at most once per approved main revision.
// mode is "run" (an explicit operator command, which may retry a failed
// revision), "startup" (the first loop pass, only when ready work is low) or
// "tick" (later loop passes: only new approved revisions). Pause stops every
// call. The review itself never creates work; commissioning needs
// gapReview.build.
func runGapReview(ctx context.Context, s *ledger.Store, p runner.Project, specFile, stateFile string, mode string) (gapReport, error) {
	r := gapReport{Note: gapNote}
	unlock, err := discoverLock(stateFile)
	if err != nil {
		return r, err
	}
	defer unlock()
	spec, _, _, digest, err := readGapSpec(specFile)
	if err != nil {
		return r, err
	}
	st, err := readGapState(stateFile)
	r.gapState = st
	if err != nil {
		return r, err
	}
	if r.Paused, err = s.Paused(ctx); err != nil || r.Paused {
		return r, err
	}
	base, err := p.Base(ctx)
	if err != nil {
		return r, err
	}
	open, live, err := gapOpenWork(ctx, s)
	if err != nil {
		return r, err
	}
	sameRevision := st.Revision == base && st.SpecDigest == digest
	reviewed := sameRevision && st.Result != ""
	ready := gapReadyWork(open)
	// The loop backs off from a failed revision and never retries it
	// automatically. An explicit mw gaps run may retry. Only the first-ever
	// review waits for low ready work.
	var reason string
	switch {
	case st.Failed == base && mode != "run":
		reason = "backing off from failed revision " + clipRevision(base) + "; retry with mw gaps run"
	case sameRevision && reviewed:
		reason = "already reviewed " + clipRevision(base)
	}
	// The startup-only wait for low ready work applies before anything has
	// ever been reviewed. Once a revision is on record, a new approved
	// revision is always reviewed, however busy the queue is.
	deferred := mode == "startup" && st.Revision == "" && ready > gapReadyLow
	if deferred {
		reason = fmt.Sprintf("ready work is high (%d queued items); the startup review waits", ready)
	}
	if reason != "" {
		gapReconcile(&st, spec, open)
		// The idle reason always names the current cause, never a stale one.
		if reviewed && !gapHasGap(st) {
			st.Idle = "scope exhausted on " + clipRevision(base) + ": every requirement is complete, underway or blocked"
		} else {
			st.Idle = reason
		}
		r.Deferred = deferred
		r.Skipped = st.Idle
		r.gapState = st
		return r, writeGapState(stateFile, st)
	}
	req := gapRequest{Mode: "gap-review", Revision: base, PreviousRevision: st.Revision,
		ChangedPaths: discoverChanged(ctx, p.Repo, st.Revision, base), Guidance: []string{},
		Requirements: spec.Requirements, OpenWork: open, LiveWork: live,
		Instruction: gapInstruction, Output: gapOutput}
	if m, _, _, _, err := readDiscoverMap(os.Getenv("MW_FEATURE_MAP")); err == nil {
		req.FeatureMap = m.FeatureMap
	}
	if req.FeatureMap == nil {
		req.FeatureMap = []discoverFeature{}
	}
	for _, path := range gapGuidance {
		if flowGitObject(ctx, p.Repo, base, path) != "" {
			req.Guidance = append(req.Guidance, path)
		}
	}
	input, err := json.Marshal(req)
	if err != nil {
		return r, err
	}
	r.Asked = true
	res, err := askGapLead(ctx, p, base, input)
	if err != nil {
		// The loop backs off: this revision is not retried automatically.
		st.Failed, st.LastRunAt = base, time.Now().UTC().Format(time.RFC3339)
		st.Idle = "the last review failed, retry with mw gaps run"
		r.gapState = st
		return r, errors.Join(err, writeGapState(stateFile, st))
	}
	findings, err := readGapFindings(res, spec, func(path string) bool { return flowGitObject(ctx, p.Repo, base, path) == "blob" },
		func(id string) bool { return gitops.CaseProof(ctx, p.Repo, base, id) != "" })
	if err != nil {
		st.Failed, st.LastRunAt = base, time.Now().UTC().Format(time.RFC3339)
		st.Idle = "the last review failed, retry with mw gaps run"
		r.gapState = st
		return r, errors.Join(err, writeGapState(stateFile, st))
	}
	next := gapState{Revision: base, SpecDigest: digest, LastRunAt: time.Now().UTC().Format(time.RFC3339),
		Requirements: map[string]gapReqState{}, Commissions: st.Commissions, Findings: []gapFinding{}}
	for id, rs := range st.Requirements {
		next.Requirements[id] = rs
	}
	byFinding := map[string]gapLeadFinding{}
	for _, f := range findings {
		byFinding[f.ID] = f
	}
	// Earlier commissions stay: never repeat a requirement across revisions.
	var commissioned []int64
	budget := spec.GapReview.MaxBuild
	for _, reqDef := range spec.Requirements {
		finding := gapFinding{ID: reqDef.ID, References: reqDef.References}
		rs := next.Requirements[reqDef.ID]
		// readGapFindings guarantees exactly one finding per requirement, so
		// every requirement in the scope is present here.
		rf := byFinding[reqDef.ID]
		gapReconcileReq(&rs, reqDef, open)
		rs.Hash, rs.Revision, rs.Evidence = gapRequirementHash(reqDef), base, rf.Evidence
		finding.Note, finding.Evidence = rf.Note, rf.Evidence
		// Open work keeps a stale missing report from repeating or downgrading
		// the requirement. A regression stays reportable even while live work
		// exists: a fresh missing finding is never forced back to complete.
		if rs.Status == "complete" && rf.Status == "missing" {
			rs.Status, finding.Status = "missing", "missing"
			finding.Work = rs.Work
			finding.Note = strings.TrimSpace("Live work exists but the Lead reports the delivered behavior missing. " + rf.Note)
		} else if rf.Status == "unverified" || rf.Status == "blocked" {
			// A fresh Lead judgment of unverified or blocked is never hidden by
			// ledger work: behavior without test evidence stays unverified and a
			// blocked delivery stays blocked, even when open or live work exists.
			rs.Status, finding.Status = rf.Status, rf.Status
			finding.Work = rs.Work
			note := rf.Note
			if len(rs.Work) > 0 {
				note = "Open or live work covers this requirement, but the Lead reports it " + rf.Status + ". " + rf.Note
			}
			finding.Note = strings.TrimSpace(note)
		} else if rs.Status == "complete" || rs.Status == "underway" {
			finding.Status = rs.Status
			finding.Work = rs.Work
			finding.Note = strings.TrimSpace("Open or live work covers this requirement. " + rf.Note)
		} else {
			rs.Status, finding.Status = rf.Status, rf.Status
			// Underway is real only when the ledger carries work for the
			// requirement; a bare Lead claim must not block commissioning or
			// hide a gap, so without work it counts as unverified.
			if rf.Status == "underway" && len(gapWorkFor(reqDef, open)) == 0 {
				rs.Status, finding.Status = "unverified", "unverified"
				finding.Note = strings.TrimSpace("No open work covers this requirement on the ledger. " + rf.Note)
			}
		}
		// Only genuinely open (non-live) work turns a missing report into
		// underway; live work with a missing report is a reported regression.
		if finding.Status == "missing" && len(gapOpenFor(reqDef, open)) > 0 {
			finding.Status, rs.Status = "underway", "underway"
			finding.Note = strings.TrimSpace("Open work covers this requirement. " + rf.Note)
		}
		if spec.GapReview.Build && finding.Status == "missing" && budget > 0 && len(gapWorkFor(reqDef, open)) == 0 {
			ids, existed, err := gapPlanRequirement(ctx, s, p, gapGoal(reqDef))
			if err != nil && errors.Is(err, ledger.ErrPaused) {
				// A pause issued during the Lead call still fences the write:
				// keep every commission already made in this pass, do not
				// mark the revision failed and report the pause.
				next.Findings = append(next.Findings, finding)
				next.Requirements[reqDef.ID] = rs
				r.Commissioned = commissioned
				r.Paused = true
				r.gapState = next
				return r, writeGapState(stateFile, next)
			}
			if err != nil {
				// Keep every commission already made in this pass, record the
				// failure and back off: the loop never retries this revision
				// automatically; an explicit mw gaps run may.
				next.Failed, next.LastRunAt = base, time.Now().UTC().Format(time.RFC3339)
				next.Idle = "commission " + reqDef.ID + " failed, retry with mw gaps run"
				next.Findings = append(next.Findings, finding)
				next.Requirements[reqDef.ID] = rs
				r.Commissioned = commissioned
				r.gapState = next
				return r, errors.Join(writeGapState(stateFile, next), fmt.Errorf("commission %s: %w", reqDef.ID, err))
			}
			finding.Work, rs.Work = ids, ids
			if !existed {
				commissioned = append(commissioned, ids...)
				next.Commissions = append(next.Commissions, ids...)
				budget--
			}
			finding.Status, rs.Status = "underway", "underway"
		}
		next.Findings = append(next.Findings, finding)
		next.Requirements[reqDef.ID] = rs
	}
	next.Result = gapSummary(next)
	next.Idle = ""
	if !gapHasGap(next) {
		next.Idle = "scope exhausted on " + clipRevision(base) + ": every requirement is complete, underway or blocked"
	}
	r.Commissioned = commissioned
	r.gapState = next
	return r, writeGapState(stateFile, next)
}

// gapReconcileReq updates one requirement from the ledger, independent of the
// Lead reply, so underway and complete reflect real work. Live work means the
// behavior is delivered and verified live.
func gapReconcileReq(rs *gapReqState, reqDef gapRequirement, open []gapWorkRef) {
	marker := "Requirement " + reqDef.ID + ": "
	hash := gapRequirementHash(reqDef)
	// An edited requirement is new content: its stale status and work list
	// from the old content must not survive.
	if rs.Hash != "" && rs.Hash != hash {
		*rs = gapReqState{}
	}
	matched := false
	for _, wk := range open {
		if !strings.Contains(wk.Goal, marker) {
			continue
		}
		matched = true
		if wk.Live {
			rs.Status = "complete"
		} else if rs.Status == "" || rs.Status == "missing" {
			rs.Status = "underway"
		}
		if len(rs.Work) == 0 || !slices.Contains(rs.Work, wk.ID) {
			rs.Work = append(rs.Work, wk.ID)
		}
	}
	// Without current ledger work the ledger cannot keep a requirement
	// complete or underway: a regression must be reportable again, so the
	// fresh Lead finding decides.
	if !matched && (rs.Status == "complete" || rs.Status == "underway") {
		rs.Status = ""
		rs.Work = nil
	}
	if rs.Hash == "" {
		rs.Hash = hash
	}
}

func gapReconcile(st *gapState, spec gapSpec, open []gapWorkRef) {
	for _, reqDef := range spec.Requirements {
		rs := st.Requirements[reqDef.ID]
		gapReconcileReq(&rs, reqDef, open)
		st.Requirements[reqDef.ID] = rs
	}
}

// gapHasGap reports whether any requirement still needs action: a missing,
// unverified requirement. Blocked is a delivered state waiting
// on something else, so it is not a gap.
func gapHasGap(st gapState) bool {
	for _, f := range st.Findings {
		if f.Status == "missing" || f.Status == "unverified" {
			return true
		}
	}
	return false
}

func clipRevision(rev string) string {
	if len(rev) > 12 {
		return rev[:12]
	}
	return rev
}

func gapSummary(st gapState) string {
	counts := map[string]int{}
	for _, f := range st.Findings {
		counts[f.Status]++
	}
	parts := []string{}
	for _, status := range gapStatuses {
		if counts[status] > 0 {
			parts = append(parts, fmt.Sprintf("%d %s", counts[status], status))
		}
	}
	return strings.Join(parts, ", ")
}

// askGapLead runs the configured planner on a fresh checkout of approved main.
func askGapLead(ctx context.Context, p runner.Project, base string, input []byte) (gapLeadResult, error) {
	out, _, err := launchPlanner(ctx, p, base, bytes.NewReader(input), "MW_PLANNER_MODE=gap-review")
	if err != nil {
		return gapLeadResult{}, err
	}
	if out.Len() > 1<<20 {
		return gapLeadResult{}, errors.New("Lead output exceeds 1 MiB")
	}
	return readGapResult(out)
}

// readGapResult accepts exactly one JSON object with known fields.
func readGapResult(r io.Reader) (gapLeadResult, error) {
	var res gapLeadResult
	dec := json.NewDecoder(r)
	dec.DisallowUnknownFields()
	if err := dec.Decode(&res); err != nil {
		return res, fmt.Errorf("malformed Lead gap result: %w", err)
	}
	if dec.Decode(new(any)) != io.EOF {
		return res, errors.New("malformed Lead gap result: expected a single JSON object")
	}
	if len(res.Findings) > 200 {
		return res, errors.New("Lead returned more than 200 findings")
	}
	return res, nil
}

// gapTestPath reports whether a path looks like a test file on this
// repository layout.
func gapTestPath(path string) bool {
	n := strings.ToLower(path)
	if strings.Contains(n, "_test.") || strings.Contains(n, ".test.") ||
		strings.Contains(n, ".spec.") {
		return true
	}
	// A test directory must be a whole path segment, so a file such as
	// src/contests/x.js does not count as test evidence.
	for _, seg := range strings.Split(n, "/") {
		switch seg {
		case "tests", "test", "e2e", "spec", "specs", "__tests__":
			return true
		}
	}
	return false
}

// readGapFindings validates the reply against the approved scope and the
// revision. The Lead cannot invent requirements, statuses or evidence, and
// it must report every requirement in the scope exactly once.
func readGapFindings(res gapLeadResult, spec gapSpec, isFile func(string) bool, isCase func(string) bool) ([]gapLeadFinding, error) {
	byID := map[string]gapRequirement{}
	for _, reqDef := range spec.Requirements {
		byID[reqDef.ID] = reqDef
	}
	seen := map[string]bool{}
	for _, f := range res.Findings {
		if _, ok := byID[f.ID]; !ok {
			return nil, fmt.Errorf("the Lead reported unknown requirement %q", f.ID)
		}
		if seen[f.ID] {
			return nil, fmt.Errorf("the Lead reported %q twice", f.ID)
		}
		seen[f.ID] = true
		if !slices.Contains(gapStatuses, f.Status) {
			return nil, fmt.Errorf("requirement %s has status %q", f.ID, f.Status)
		}
		if len(f.Evidence) > 20 {
			return nil, fmt.Errorf("requirement %s cites more than 20 evidence items", f.ID)
		}
		for _, ev := range f.Evidence {
			// Every evidence item stands alone: a valid first item must not
			// carry later invented items past the revision check.
			valid, test := false, false
			if !flowText(ev, 500) {
				return nil, fmt.Errorf("requirement %s cites empty evidence", f.ID)
			}
			if isCase(ev) {
				valid, test = true, true
			} else if isFile(ev) {
				valid = true
				test = gapTestPath(ev)
			}
			if !valid {
				return nil, fmt.Errorf("requirement %s cites %q, which is not on this revision", f.ID, ev)
			}
			// complete means delivered and verified: evidence must be a test.
			if f.Status == "complete" && !test {
				return nil, fmt.Errorf("requirement %s cites %q, which is not test evidence", f.ID, ev)
			}
		}
		if f.Status == "complete" && len(f.Evidence) == 0 {
			return nil, fmt.Errorf("requirement %s is complete without test evidence", f.ID)
		}
		switch f.Status {
		case "missing", "unverified", "blocked":
			if !flowText(f.Note, 4000) {
				return nil, fmt.Errorf("requirement %s needs a note naming the concrete gap", f.ID)
			}
		default:
			if len(f.Note) > 4000 {
				return nil, fmt.Errorf("requirement %s has an overlong note", f.ID)
			}
		}
	}
	if len(res.Findings) == 0 {
		return nil, errors.New("the Lead reported no requirements")
	}
	// The Lead must report every requirement in the approved scope.
	for id := range byID {
		if !seen[id] {
			return nil, fmt.Errorf("the Lead did not report requirement %q", id)
		}
	}
	return res.Findings, nil
}

// gapGoalArchived reports whether every work id a prior goal produced is
// archived. Unknown ids count as archived so a stale goal can never block
// recommissioning forever.
func gapGoalArchived(ctx context.Context, s *ledger.Store, ids []int64) bool {
	st, err := s.State(ctx)
	if err != nil {
		return false
	}
	stage := map[int64]string{}
	for _, wk := range st.Work {
		stage[wk.ID] = wk.Stage
	}
	for _, id := range ids {
		if stage[id] != "archived" {
			return false
		}
	}
	return true
}

// gapPlanRequirement commissions one missing requirement. Unlike planGoalIDs
// it plans through PlanWhileRunning, so a concurrent mw pause fences the
// write with the dispatch lock. An existing goal whose work ids are all
// archived no longer covers the requirement: a replacement identity derived
// from those prior ids plans fresh work, so an operator-superseded commission
// never blocks recommissioning, is never reported as underway, and a
// replacement archived in turn chains the next one. Open or live work still
// deduplicates. Manual mw goal planning is untouched.
func gapPlanRequirement(ctx context.Context, s *ledger.Store, p runner.Project, goal string) ([]int64, bool, error) {
	goal = strings.TrimSpace(goal)
	if goal == "" {
		return nil, false, errors.New("supply a goal")
	}
	text := goal
	for range 50 {
		prior, err := s.Goal(ctx, text)
		if err != nil {
			return nil, false, err
		}
		if len(prior) == 0 {
			break
		}
		if !gapGoalArchived(ctx, s, prior) {
			return prior, true, nil
		}
		parts := make([]string, len(prior))
		for i, id := range slices.Sorted(slices.Values(prior)) {
			parts[i] = strconv.FormatInt(id, 10)
		}
		// Stable across restarts: the identity depends only on the ledger.
		text = goal + "\nGap review replacement for archived work: " + strings.Join(parts, ", ")
	}
	out, _, err := launchPlanner(ctx, p, "", strings.NewReader(text))
	if err != nil {
		return nil, false, err
	}
	steps, err := readBriefs(out)
	if err != nil {
		return nil, false, err
	}
	for i := range steps {
		if strings.TrimSpace(steps[i].Criteria) == "" {
			return nil, false, errors.New("Lead omitted acceptance criteria")
		}
		steps[i].Criteria = "Goal: " + text + "\n" + steps[i].Criteria
	}
	ids, err := s.PlanWhileRunning(ctx, text, steps)
	return ids, false, err
}

// gapLoop runs gap review from mw loop when gapReview.enabled is set. The
// first pass runs at startup (only when ready work is low); later passes
// review only new approved revisions. A failed revision backs off until
// an operator runs mw gaps run.
func gapLoop(stop context.Context, s *ledger.Store, p runner.Project, every time.Duration) {
	mode := "startup"
	for stop.Err() == nil {
		if specFile, stateFile, err := gapPaths(); err == nil {
			if spec, _, _, _, err := readGapSpec(specFile); err == nil && spec.GapReview.Enabled {
				if rep, err := runGapReview(stop, s, p, specFile, stateFile, mode); err != nil && stop.Err() == nil {
					fmt.Fprintln(os.Stderr, "Gap review:", err)
				} else if rep.Paused {
					// A paused pass did nothing: keep startup mode so the
					// first-ever review still honors the low-ready-work rule
					// after the project is unpaused.
				} else if rep.Asked || !rep.Deferred {
					// A completed or skipped pass that is not a deferred startup means
					// later passes only need new approved revisions. A deferred
					// startup stays in startup mode so it retries once ready work
					// is low.
					mode = "tick"
				}
			}
		}
		select {
		case <-stop.Done():
			return
		case <-time.After(every):
		}
	}
}

// gapStatusLine summarizes the last result and the reason for inactivity for
// mw lead status. It reports, never starts anything. paused names the pause
// as the current reason for inactivity.
func gapStatusLine(paused bool) string {
	specFile, stateFile, err := gapPaths()
	if err != nil {
		return ""
	}
	st, err := readGapState(stateFile)
	if err != nil {
		return "Gap review: the state file is damaged, run mw gaps run"
	}
	if _, _, _, digest, err := readGapSpec(specFile); err != nil {
		return "Gap review: " + err.Error()
	} else if st.Revision != "" && st.SpecDigest != "" && st.SpecDigest != digest {
		return "Gap review: the approved scope changed, run mw gaps"
	}
	if st.Result == "" && st.Idle == "" {
		line := "Gap review: not run yet"
		if paused {
			line += " · the project is paused"
		}
		return line
	}
	line := "Gap review"
	if st.Result != "" {
		line += ": last result " + st.Result
	}
	if st.Idle != "" {
		line += " · " + st.Idle
	}
	if line == "Gap review" {
		line = "Gap review: not run yet"
	}
	if paused {
		line += " · the project is paused"
	}
	return line
}
