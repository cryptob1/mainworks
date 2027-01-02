package runner

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"image/png"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"mainworks.local/v3/internal/gitops"
	"mainworks.local/v3/internal/job"
	"mainworks.local/v3/internal/ledger"
)

// Interactive run limits. The project's InteractiveSteps and InteractiveMinutes
// may raise or lower the defaults within these ceilings, which bound spend.
const (
	DefaultInteractiveSteps   = 8
	MaxInteractiveSteps       = 60
	DefaultInteractiveMinutes = 10
	MaxInteractiveMinutes     = 30
)

// InteractiveLimits returns the step and time limits of one interactive run.
func (p Project) InteractiveLimits() (int, time.Duration) {
	steps, minutes := DefaultInteractiveSteps, DefaultInteractiveMinutes
	if p.InteractiveSteps > 0 {
		steps = p.InteractiveSteps
	}
	if p.InteractiveMinutes > 0 {
		minutes = p.InteractiveMinutes
	}
	return steps, time.Duration(minutes) * time.Minute
}

// uxPaths returns changed paths under the configured prefixes. A prefix
// matches the exact file or anything below it as a directory.
func uxPaths(changed, prefixes []string) []string {
	var hits []string
	for _, path := range changed {
		for _, prefix := range prefixes {
			prefix = strings.TrimSuffix(prefix, "/")
			if path == prefix || strings.HasPrefix(path, prefix+"/") {
				hits = append(hits, path)
				break
			}
		}
	}
	return hits
}

// interactiveScope decides whether pre-merge validation needs the wrapper.
// Deletions and moves count because the diff reports every touched path.
func (p Project) interactiveScope(ctx context.Context, a ledger.Assignment) ([]string, bool, error) {
	if p.InteractiveQA == "" || a.Stage != "validation" {
		return nil, false, nil
	}
	marked := strings.Contains(a.Title, "[UX]")
	if len(p.InteractivePaths) == 0 {
		return nil, marked, nil
	}
	changed, err := gitops.ChangedPaths(ctx, p.Repo, a.Base, a.Candidate)
	if err != nil {
		return nil, false, err
	}
	hits := uxPaths(changed, p.InteractivePaths)
	return hits, marked || len(hits) > 0, nil
}

// canceledQA reports an interruption instead of a hold: the job context was
// canceled while the parent client is still alive, which means supervision
// stopped a conclusively obsolete stage or the client was signaled. Either
// way the attempt releases as a plain retry through Finish and never as a
// human hold.
func canceledQA(ctx context.Context) error {
	if ctx.Err() != nil && !errors.Is(ctx.Err(), context.DeadlineExceeded) {
		return fmt.Errorf("interrupted during interactive QA: %w", ctx.Err())
	}
	return nil
}

// candidateQA runs interactive validation when the project and change need it.
func (p Project) candidateQA(ctx context.Context, a ledger.Assignment, r *ledger.Result) error {
	// An interrupted client (SIGTERM, interrupt) must not record a human hold.
	// A canceled context below returns a plain error and the step records a
	// plain retry; only the job's own validation time limit holds for a person.
	if err := canceledQA(ctx); err != nil {
		return err
	}
	scope, required, err := p.interactiveScope(ctx, a)
	if err != nil {
		if err := canceledQA(ctx); err != nil {
			return err
		}
		return p.holdForPerson(a, r, "could not compare the candidate with its base", "The changed paths could not be listed", err)
	}
	if !required {
		return nil
	}
	return p.interactiveQA(ctx, a, r, scope)
}

// holdForPerson records an inconclusive attempt. The item stops for a person
// with a reason and the exact recovery command. It is never approved. With
// LeadQA configured the Coordinator also asks the Lead to investigate the
// hold on its next supervision pass, without waiting for parked limits.
func (p Project) holdForPerson(a ledger.Assignment, r *ledger.Result, kind, reason string, cause error) error {
	if r.Interactive == nil {
		r.Interactive = &ledger.QARecord{}
	}
	r.Outcome = "attention"
	r.Interactive.Verdict, r.Interactive.Reason = "blocked", truncate(reason, 4096)
	// The trusted fixed stop wording of the shipped wrapper and driver gets a
	// bounded public reason code, with every mapped fixture assertion checked
	// against the trusted Test Runner receipts this assignment carries; raw
	// model output, page text and unlisted names get none.
	r.Interactive.Code = ledger.HoldCode(reason, a.TestFlows)
	next := ""
	if p.LeadQA != "" {
		next = " The Coordinator asks the Lead to investigate this hold and may commission a repair."
	}
	r.Attention = fmt.Sprintf("Interactive QA %s. Nothing was approved. Inspect the private log and QA evidence, fix the wrapper, preview, model, account or archive without changing the candidate, then run on the Coordinator: mw qa-retry %d %d 'what changed'.%s", kind, a.ID, a.Epoch, next)
	r.Detail = fmt.Sprintf("Interactive QA · blocked · %s\n%s", reason, r.Detail)
	return fmt.Errorf("interactive QA %s: %w", kind, cause)
}

// interactiveQA runs the operator's trusted wrapper against an isolated
// candidate. Only a structured pass for this exact revision continues.
// Its record stays separate from any visual QA verdict in the same attempt.
func (p Project) interactiveQA(ctx context.Context, a ledger.Assignment, r *ledger.Result, scope []string) error {
	r.Interactive = &ledger.QARecord{}
	hold := func(kind, reason string, cause error) error {
		// A cancellation of the job context while the parent client is alive
		// (supervision stopped an obsolete stage, or the client was signaled)
		// must reach Finish as a retry, never as an attention hold. Only the
		// job's own time limit keeps its hold.
		if err := canceledQA(ctx); err != nil {
			return err
		}
		return p.holdForPerson(a, r, kind, reason, cause)
	}
	root, err := os.MkdirTemp("", "mw-interactive-")
	if err != nil {
		return hold("was unavailable", "No private workspace for the run", err)
	}
	defer os.RemoveAll(root)
	shots := filepath.Join(root, "capture")
	if err = os.Mkdir(shots, 0700); err != nil {
		return hold("was unavailable", "No private screenshot directory", err)
	}
	tree := filepath.Join(root, "candidate")
	if err = gitops.Checkout(ctx, p.Repo, a.Candidate, tree); err != nil {
		return hold("could not prepare the isolated candidate", "The candidate checkout failed", err)
	}
	observed := filepath.Join(root, "observed")
	result := filepath.Join(root, "result.json")
	// A bounded summary of the trusted Test Runner receipts for this work item
	// and exact candidate, matched in the ledger. Stale or missing proof keeps
	// its status and carries no receipts. No output text travels.
	match := a.TestMatch
	if match != "matched" && match != "stale" {
		match = "missing"
	}
	testSummary := struct {
		Status   string                                  `json:"status"`
		Work     int64                                   `json:"work"`
		Revision string                                  `json:"revision"`
		Flows    map[string]map[string]ledger.SuiteProof `json:"flows,omitempty"`
	}{Status: match, Work: a.ID, Revision: a.Candidate}
	if match == "matched" {
		testSummary.Flows = a.TestFlows
	}
	evidence := filepath.Join(root, "test-evidence.json")
	if data, err := json.Marshal(testSummary); err != nil || os.WriteFile(evidence, data, 0600) != nil {
		return hold("was unavailable", "No private workspace for the run", errors.New("cannot write the Test Runner evidence"))
	}
	// The wrapper reads guidance from the tested base, never the candidate.
	guide, summary, err := p.GuidanceContext(ctx, a.Base, root)
	if err != nil {
		return hold("could not read the approved guidance", "The approved guidance could not be read", err)
	}
	cmd := exec.CommandContext(ctx, p.InteractiveQA)
	cmd.Dir = root
	cmd.Env = []string{"PATH=/usr/local/bin:/usr/bin:/bin", "HOME=" + root, "MW_TITLE=" + a.Title, "MW_CRITERIA=" + a.Criteria,
		"MW_BASE=" + a.Base, "MW_REVISION=" + a.Candidate, "MW_ENVIRONMENT=candidate", fmt.Sprintf("MW_ID=%d", a.ID),
		"MW_SCENARIO_TREE=" + tree, "MW_QA_DIR=" + shots, "MW_OBSERVED_REVISION=" + observed, "MW_QA_RESULT=" + result,
		"MW_UX_PATHS=" + truncate(strings.Join(scope, "\n"), 8192), "MW_TEST_EVIDENCE=" + evidence}
	cmd.Env = append(cmd.Env, guide...)
	// Browser QA judges the interface against the standard design principle.
	// That this run happens at all is the UI signal: interactiveScope required
	// the wrapper only through the [UX] title mark or a changed path under
	// InteractivePaths, so the principle always rides this briefing even when
	// the criteria carry no listed keyword. The wrapper forwards it to the driver.
	cmd.Env = append(cmd.Env, designPrincipleEnv(a.Criteria, true)...)
	// The wrapper passes these to the driver. Media checks below use the same step limit.
	steps, budget := p.InteractiveLimits()
	cmd.Env = append(cmd.Env, fmt.Sprintf("MW_QA_MAX_STEPS=%d", steps), fmt.Sprintf("MW_QA_RUN_MS=%d", budget.Milliseconds()))
	if summary != "" {
		r.Detail += "\n" + summary
	}
	var out logBuffer
	cmd.Stdout, cmd.Stderr = &out, &out
	runErr := job.Run(cmd)
	r.Detail += "\nInteractive QA wrapper\n" + out.String()
	// Keep the media of every attempt, including one that stops later.
	count, mediaErr := p.keepInteractive(a, r, shots)
	if ctx.Err() != nil {
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			return hold("timed out", "The run exceeded the validation time limit", ctx.Err())
		}
		// The client was signaled, not the job limit: record no hold. The
		// interrupted attempt releases as a plain retry through Finish.
		return fmt.Errorf("interrupted during interactive QA: %w", ctx.Err())
	}
	// A fixture setup failure from the trusted wrapper's rendered-state check
	// holds under its own safe wording, which names the operator's scenario,
	// before any media or revision complaint. Only the fixed wording passes.
	if scenario, reason, ok := setupVerdict(result, a.Candidate); ok {
		return hold("stopped on a fixture setup failure for scenario "+scenario, fixtureSetupMark+reason, errors.Join(errors.New("fixture setup failure"), runErr))
	}
	// An unloadable preview is an environment fault, not a QA block: the wrapper
	// probed the scenario's declared unavailable state before any model session.
	// The attempt releases as a plain retry, so the item is retried without a
	// human hold and without charging it, exactly like an interrupted stage.
	if envFaultVerdict(result, a.Candidate) {
		// The retry is free, but not endless: after two retries this candidate
		// has already failed to load its start page repeatedly, so the state
		// persists and the item holds for a person instead of cycling through
		// the retry budget again.
		if a.PriorRetries >= 2 {
			return hold("stopped repeatedly on an environment fault", "The preview did not serve the start page on repeated attempts. Inspect the preview and the seeded repository, then run mw qa-retry.", errors.New("the environment fault persists after retries"))
		}
		return errors.New("interactive QA environment fault: the preview did not serve the scenario start page; the attempt is retried")
	}
	if runErr != nil {
		return hold("was unavailable", "The wrapper stopped without a verdict", runErr)
	}
	if mediaErr != nil {
		return hold("returned missing or invalid screenshots", "Screenshots were missing or invalid", mediaErr)
	}
	var answer struct {
		Revision, Verdict, Reason string
		Evidence                  *qaEvidence     `json:"evidence"`
		Observations              json.RawMessage `json:"observations"`
	}
	data, readErr := job.ReadRegular(result, 65536)
	complete := readErr == nil && json.Unmarshal(data, &answer) == nil && strings.TrimSpace(answer.Reason) != "" && len(answer.Reason) <= 4096
	// The driver's bounded clipboard and request evidence travels beside the verdict. It is only valid
	// bound to this exact candidate, with counts within the driver's saturated bounds and a well-formed
	// copy digest; anything else holds the run instead of trusting another candidate's counts.
	if complete && !validQAEvidence(answer.Evidence, a.Candidate) {
		return hold("reported invalid interactive QA evidence", "The clipboard and request evidence is invalid or names another revision", errors.New("invalid interactive QA evidence"))
	}
	// A blocked verdict for this revision keeps its own reason, such as missing
	// automated proof, even when the driver stopped before confirming the revision.
	if complete && strings.TrimSpace(answer.Revision) == a.Candidate && answer.Verdict == "blocked" {
		noteEvidence(r, answer.Evidence)
		observeDesign(r, "Interactive QA", answer.Observations)
		return hold("was blocked", answer.Reason, errors.New("the wrapper reported blocked"))
	}
	sha, err := job.ReadRegular(observed, 128)
	if err != nil || strings.TrimSpace(string(sha)) != a.Candidate {
		return hold("did not confirm the candidate revision", "The preview did not report the assigned revision", errors.New("observed revision mismatch"))
	}
	if !complete {
		return hold("returned an incomplete verdict", "No structured verdict with a reason", errors.New("missing structured verdict"))
	}
	if strings.TrimSpace(answer.Revision) != a.Candidate {
		return hold("reported a different revision", "The verdict names a different revision", errors.New("verdict revision mismatch"))
	}
	switch answer.Verdict {
	case "pass":
	case "fail":
		r.Interactive.Verdict, r.Interactive.Reason = "fail", answer.Reason
		r.Outcome = "failed"
		r.Detail = fmt.Sprintf("Interactive QA · fail · %d screenshots · %s\n%s", count, answer.Reason, r.Detail)
		noteEvidence(r, answer.Evidence)
		observeDesign(r, "Interactive QA", answer.Observations)
		return errors.New("interactive QA found a defect")
	case "blocked":
		// The bounded evidence the driver attached to the blocked verdict is recorded beside the hold too.
		noteEvidence(r, answer.Evidence)
		observeDesign(r, "Interactive QA", answer.Observations)
		return hold("was blocked", answer.Reason, errors.New("the wrapper reported blocked"))
	default:
		return hold("returned an unknown verdict", "The verdict was not pass, fail or blocked", errors.New("unknown verdict"))
	}
	r.Interactive.Verdict, r.Interactive.Reason = "pass", answer.Reason
	r.Detail = fmt.Sprintf("Interactive QA · pass · %d screenshots · %s\n%s", count, answer.Reason, r.Detail)
	noteEvidence(r, answer.Evidence)
	observeDesign(r, "Interactive QA", answer.Observations)
	return nil
}

type qaEvidence struct {
	Revision string `json:"revision"`
	Viewport string `json:"viewport"`
	Actions  int    `json:"actions"`
	Copy     struct {
		Writes   int    `json:"writes"`
		API      int    `json:"api"`
		Fallback int    `json:"fallback"`
		Denied   int    `json:"denied"`
		Bytes    int    `json:"bytes"`
		Match    string `json:"match"`
	} `json:"copy"`
	Requests struct {
		Served        int `json:"served"`
		Write         int `json:"write"`
		External      int `json:"external"`
		ExternalWrite int `json:"externalWrite"`
		Blocked       int `json:"blocked"`
	} `json:"requests"`
	Views map[string]struct {
		Actions       int `json:"actions"`
		Writes        int `json:"writes"`
		API           int `json:"api"`
		Fallback      int `json:"fallback"`
		Denied        int `json:"denied"`
		Matched       int `json:"matched"`
		Wrong         int `json:"wrong"`
		Served        int `json:"served"`
		Write         int `json:"write"`
		External      int `json:"external"`
		ExternalWrite int `json:"externalWrite"`
	} `json:"views"`
}

// qaEvidence mirrors the bounded clipboard and request evidence the trusted driver and wrapper write
// beside the verdict. Counts saturate at 999 on the driver side; Match is a bounded equality status
// (matched, wrong, written, none) the driver computed, never a digest of the clipboard text, which for
// short synthetic text could be brute-forced. Views hold the same counts per observed viewport width.
var (
	qaMatchStatus = map[string]bool{"matched": true, "wrong": true, "written": true, "none": true}
	qaViewPattern = regexp.MustCompile(`^[a-z]{1,16}$`)
)

// validQAEvidence checks the candidate binding and the bounded shape of the evidence. Missing evidence
// stays allowed so an older wrapper still records an ordinary verdict; present evidence must be sound.
func validQAEvidence(ev *qaEvidence, candidate string) bool {
	if ev == nil {
		return true
	}
	if strings.TrimSpace(ev.Revision) != candidate || len(ev.Viewport) > 16 || len(ev.Revision) > 128 {
		return false
	}
	bounded := func(n int) bool { return n >= 0 && n <= 999 }
	counts := []int{ev.Actions, ev.Copy.Writes, ev.Copy.API, ev.Copy.Fallback, ev.Copy.Denied, ev.Copy.Bytes,
		ev.Requests.Served, ev.Requests.Write, ev.Requests.External, ev.Requests.ExternalWrite, ev.Requests.Blocked}
	for _, n := range counts {
		if !bounded(n) {
			return false
		}
	}
	if ev.Copy.Match != "" && !qaMatchStatus[ev.Copy.Match] {
		return false
	}
	if len(ev.Views) > 16 {
		return false
	}
	for name, view := range ev.Views {
		if !qaViewPattern.MatchString(name) {
			return false
		}
		for _, n := range []int{view.Actions, view.Writes, view.API, view.Fallback, view.Denied, view.Matched, view.Wrong,
			view.Served, view.Write, view.External, view.ExternalWrite} {
			if !bounded(n) {
				return false
			}
		}
	}
	return true
}

// noteEvidence appends the revision-checked evidence as a structured, bounded record beside the verdict,
// so the private detail carries counts tied to action, viewport and revision, not only log text.
func noteEvidence(r *ledger.Result, ev *qaEvidence) {
	if ev == nil {
		return
	}
	if data, err := json.Marshal(ev); err == nil {
		r.Detail += "\nInteractive QA evidence " + truncate(string(data), 4096)
	}
}

// keepInteractive validates the attempt's media and archives every valid
// file. It shares the visual QA directory when visual review already ran.
func (p Project) keepInteractive(a ledger.Assignment, r *ledger.Result, shots string) (int, error) {
	entries, err := os.ReadDir(shots)
	if err != nil {
		return 0, err
	}
	allowed := map[string]bool{"run.webm": true}
	limit, _ := p.InteractiveLimits()
	for i := 1; i <= limit; i++ {
		allowed[fmt.Sprintf("%d.png", i)] = true
	}
	present := map[string]bool{}
	var problems []error
	for _, e := range entries {
		if !allowed[e.Name()] {
			problems = append(problems, fmt.Errorf("unexpected file %q", truncate(e.Name(), 64)))
			continue
		}
		present[e.Name()] = true
	}
	count := 0
	for count < limit && present[fmt.Sprintf("%d.png", count+1)] {
		count++
	}
	numbered := len(present)
	if present["run.webm"] {
		numbered--
	}
	if count == 0 || numbered != count {
		problems = append(problems, fmt.Errorf("requires 1 to %d numbered screenshots starting at 1.png", limit))
	}
	media := map[string][]byte{}
	var names []string
	valid := 0
	for i := 1; i <= count; i++ {
		name := fmt.Sprintf("%d.png", i)
		data, err := job.ReadRegular(filepath.Join(shots, name), 8<<20)
		if err == nil {
			err = checkPNG(data)
		}
		if err != nil {
			problems = append(problems, fmt.Errorf("screenshot %s: %w", name, err))
			break
		}
		names, media[name] = append(names, name), data
		valid++
	}
	if present["run.webm"] {
		data, err := job.ReadRegular(filepath.Join(shots, "run.webm"), 128<<20)
		if err != nil || !bytes.HasPrefix(data, []byte{0x1a, 0x45, 0xdf, 0xa3}) {
			problems = append(problems, errors.New("invalid or oversized video"))
		} else {
			names, media["run.webm"] = append(names, "run.webm"), data
		}
	}
	if len(names) > 0 {
		if err = p.archiveInteractive(a, r, names, media); err != nil {
			problems = append(problems, fmt.Errorf("QA archive: %w", err))
		}
	}
	return valid, errors.Join(problems...)
}

func checkPNG(data []byte) error {
	cfg, err := png.DecodeConfig(bytes.NewReader(data))
	if err != nil || int64(cfg.Width)*int64(cfg.Height) > 32000000 {
		return errors.New("invalid or oversized PNG")
	}
	if _, err := png.Decode(bytes.NewReader(data)); err != nil {
		return errors.New("invalid PNG")
	}
	return nil
}

// archiveInteractive stores media under names that cannot collide with visual QA.
func (p Project) archiveInteractive(a ledger.Assignment, r *ledger.Result, names []string, media map[string][]byte) error {
	dir := ""
	if r.QAPath != "" {
		dir = filepath.Join(p.QAArchive, r.QAPath)
	} else {
		if err := os.MkdirAll(p.QAArchive, 0700); err != nil {
			return err
		}
		created, err := os.MkdirTemp(p.QAArchive, fmt.Sprintf("work-%d-", a.ID))
		if err != nil {
			return err
		}
		dir, r.QAPath = created, filepath.Base(created)
	}
	for _, name := range names {
		stored := "interactive-" + name
		if err := os.WriteFile(filepath.Join(dir, stored), media[name], 0600); err != nil {
			return err
		}
		r.Interactive.Files = append(r.Interactive.Files, stored)
	}
	return nil
}

// fixtureSetupMark precedes the safe wording of a fixture setup failure in the
// hold reason. Only wording that fixtureSetupReason accepts follows it.
const fixtureSetupMark = "Fixture setup failure: "

// fixtureSetupReason is the only wording the shipped wrapper reports for a
// scenario whose fixture did not render its expected state. It names the
// operator's scenario and a fixed cause, never page content or a log.
var fixtureSetupReason = regexp.MustCompile(`^Setup missing: (?:fixture for scenario ([a-z0-9][a-z0-9-]{0,63}) (?:did not show the expected (?:element|text)|showed fewer than [1-9][0-9]? expected elements|redirected the scenario start path|could not evaluate the expected selector|did not render its expected state)|scenario ([a-z0-9][a-z0-9-]{0,63}) did not render its expected state in time on the preview)$`)

// fixtureSetup returns the scenario named by a fixture setup reason.
func fixtureSetup(reason string) (string, bool) {
	m := fixtureSetupReason.FindStringSubmatch(reason)
	switch {
	case m == nil:
		return "", false
	case m[1] != "":
		return m[1], true
	}
	return m[2], true
}

// setupVerdict reads a blocked fixture setup verdict for this candidate from
// the wrapper's result file. Any other result is left to the usual checks.
func setupVerdict(file, candidate string) (string, string, bool) {
	var answer struct {
		Revision, Verdict, Reason string
		Setup                     bool
	}
	data, err := job.ReadRegular(file, 65536)
	if err != nil || json.Unmarshal(data, &answer) != nil || !answer.Setup || answer.Verdict != "blocked" || strings.TrimSpace(answer.Revision) != candidate {
		return "", "", false
	}
	reason := strings.TrimSpace(answer.Reason)
	scenario, ok := fixtureSetup(reason)
	return scenario, reason, ok
}

// envFaultReason is the only wording the shipped wrapper reports when the
// preview could not serve the page under test: a scenario start page or, for
// a --path wrapper or a launcher that never announced an origin, the page in
// general. It names only the scenario, never page content or a log.
var envFaultReason = regexp.MustCompile(`^Environment fault: (scenario [a-z0-9][a-z0-9-]{0,63} )?start page did not load on the preview$`)

// envFaultVerdict reads a blocked environment-fault verdict for this candidate
// from the wrapper's result file. Any other result is left to the usual checks.
func envFaultVerdict(file, candidate string) bool {
	var answer struct {
		Revision, Verdict, Reason string
		Environment               bool
	}
	data, err := job.ReadRegular(file, 65536)
	if err != nil || json.Unmarshal(data, &answer) != nil || !answer.Environment || answer.Verdict != "blocked" || strings.TrimSpace(answer.Revision) != candidate {
		return false
	}
	return envFaultReason.MatchString(strings.TrimSpace(answer.Reason))
}
