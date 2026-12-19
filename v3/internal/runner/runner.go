// Package runner executes one bounded assignment on a trusted Linux host.
package runner

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"syscall"
	"time"
	"unicode/utf8"

	"mainworks.local/v3/internal/diagnose"
	"mainworks.local/v3/internal/gitops"
	"mainworks.local/v3/internal/job"
	"mainworks.local/v3/internal/ledger"
)

var accountAlias = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_.-]*$`)

type Project struct {
	ReleaseStrategy string `json:",omitempty"`
	MaxBatchSize    int    `json:",omitempty"`
	Machines, AccountProbe, Rollback, LeadFollowUp            string            `json:",omitempty"`
	QAAgent, QACapture, QAArchive                             string            `json:",omitempty"`
	MigrationSandbox                                          *MigrationSandbox `json:",omitempty"`
	MigrationChecks                                           map[string]string `json:",omitempty"`
	RehearsalChecks                                           map[string]string `json:",omitempty"`
	Registry                                                  string            `json:",omitempty"`
	RequiredProofs                                            []string          `json:",omitempty"`
	RepairLive                                                bool              `json:",omitempty"`
	BuilderAccounts                                           []string          `json:",omitempty"`
	ReviewAccounts                                            []string          `json:",omitempty"`
	Remote                                                    string            `json:",omitempty"`
	ScenarioProducer                                          string            `json:",omitempty"`
	Repo, Builder, TestRunner, Review, Validate, Deploy, Live string
	Seconds                                                   int

	// Interactive candidate validation. Both settings bind into the project policy.
	InteractiveQA    string   `json:",omitempty"`
	InteractivePaths []string `json:",omitempty"`

	// Suites each operator-declared journey requires from the Test Runner.
	// Part of the project policy. See docs/premerge.md.
	TestFlows map[string]TestFlow `json:",omitempty"`

	// Repository guidance for model-backed roles, read from an approved
	// revision. AGENTS.md always comes first. See docs/operations.md.
	Guidance []string `json:",omitempty"`
}

func Load(path string) (Project, string, error) {
	var p Project
	b, err := os.ReadFile(path)
	if err != nil {
		return p, "", err
	}
	// Existing pilot configurations and ledger keys use the original name.
	var config struct {
		*Project
		Legacy string `json:"Verifier"`
	}
	config.Project = &p
	if err = json.Unmarshal(b, &config); err != nil {
		return p, "", err
	}
	if p.TestRunner == "" {
		p.TestRunner = config.Legacy
	}
	if !filepath.IsAbs(p.Repo) || p.Seconds < 1 || p.Seconds > 3600 {
		return p, "", errors.New("expected absolute bare Repo and Seconds between 1 and 3600")
	}
	if p.Remote != "" && !gitops.IsGitHub(p.Remote) && (!filepath.IsAbs(p.Remote) || filepath.Clean(p.Remote) != p.Remote || p.Remote == filepath.Clean(p.Repo)) {
		return p, "", errors.New("Remote must be a distinct absolute bare repository path or GitHub SSH repository")
	}
	if p.ScenarioProducer != "" && (!filepath.IsAbs(p.ScenarioProducer) || filepath.Clean(p.ScenarioProducer) != p.ScenarioProducer) {
		return p, "", errors.New("ScenarioProducer must be an absolute path to an operator-controlled executable")
	}
	if p.QAArchive != "" && !filepath.IsAbs(p.QAArchive) {
		return p, "", errors.New("QAArchive must be absolute")
	}
	if p.QAAgent != "" || p.QACapture != "" {
		if p.QAArchive == "" {
			return p, "", errors.New("QA requires QAArchive")
		}
		if !filepath.IsAbs(p.QAAgent) || !filepath.IsAbs(p.QACapture) {
			return p, "", errors.New("QAAgent and QACapture must both be absolute executable paths")
		}
	}
	if p.InteractiveQA != "" || len(p.InteractivePaths) > 0 {
		if !filepath.IsAbs(p.InteractiveQA) || filepath.Clean(p.InteractiveQA) != p.InteractiveQA || p.QAArchive == "" {
			return p, "", errors.New("InteractiveQA must be an absolute path to an operator-controlled executable and requires QAArchive")
		}
		if rel, err := filepath.Rel(filepath.Clean(p.Repo), p.InteractiveQA); err == nil && filepath.IsLocal(rel) {
			return p, "", errors.New("InteractiveQA must be outside the candidate repository")
		}
		for _, prefix := range p.InteractivePaths {
			clean := strings.TrimSuffix(prefix, "/")
			if clean == "." || !filepath.IsLocal(clean) || filepath.ToSlash(filepath.Clean(clean)) != clean {
				return p, "", errors.New("InteractivePaths must be relative repository files or directory prefixes")
			}
		}
	}
	if err = validFlows(p.TestFlows); err != nil {
		return p, "", err
	}
	for _, g := range p.Guidance {
		if g == "" || !filepath.IsLocal(g) || filepath.ToSlash(filepath.Clean(g)) != g {
			return p, "", errors.New("Guidance must list relative repository files")
		}
	}
	for _, c := range []string{p.Builder, p.TestRunner, p.Review, p.Validate, p.Deploy, p.Live} {
		if strings.TrimSpace(c) == "" {
			return p, "", errors.New("all six commands are required")
		}
	}
	if len(p.ReviewAccounts) > 0 && len(p.BuilderAccounts) == 0 {
		return p, "", errors.New("review accounts require named builders")
	}
	if p.Registry != "" && (!filepath.IsAbs(p.Registry) || len(p.BuilderAccounts) == 0 || len(p.ReviewAccounts) == 0) {
		return p, "", errors.New("registry requires an absolute path and both account pools")
	}
	if len(p.RequiredProofs) > 0 && p.ScenarioProducer == "" {
		return p, "", errors.New("required proofs need an independent ScenarioProducer")
	}
	if p.MigrationSandbox != nil && len(p.sourceChecks()) == 0 {
		return p, "", errors.New("MigrationSandbox requires migration or rehearsal checks")
	}
	if err = p.MigrationSandbox.validate(); err != nil {
		return p, "", err
	}
	if len(p.MigrationChecks) > 0 {
		if len(p.RehearsalChecks) > 0 || p.ScenarioProducer == "" || p.Registry == "" {
			return p, "", errors.New("migration requires a production project with a protected producer and registry")
		}
		if _, err := os.Stat(filepath.Join(p.Repo, "mw-rehearsal")); !os.IsNotExist(err) {
			return p, "", errors.New("migration requires a non-rehearsal repository")
		}
	}
	if len(p.RehearsalChecks) > 0 {
		if p.Remote != "" || p.ScenarioProducer == "" || p.Registry == "" {
			return p, "", errors.New("rehearsal requires a local mirror, protected producer and registry")
		}
		if err := checkMirror(p.Repo); err != nil {
			return p, "", err
		}
	}
	for name, cmd := range p.sourceChecks() {
		if !ledger.ValidProofName(name) || strings.TrimSpace(cmd) == "" {
			return p, "", errors.New("empty source check")
		}
	}
	for _, name := range p.RequiredProofs {
		if !ledger.ValidProofName(name) {
			return p, "", errors.New("invalid required proof")
		}
	}
	for _, pool := range [][]string{p.BuilderAccounts, p.ReviewAccounts} {
		seen := map[string]bool{}
		for _, alias := range pool {
			if !accountAlias.MatchString(alias) || seen[alias] {
				return p, "", errors.New("each account list must contain distinct aliases")
			}
			seen[alias] = true
		}
	}
	for _, path := range []string{p.Machines, p.AccountProbe, p.Rollback, p.LeadFollowUp} {
		if path != "" && !filepath.IsAbs(path) {
			return p, "", errors.New("machine and adapter paths must be absolute")
		}
	}
	if p.AccountProbe != "" && p.Registry == "" {
		return p, "", errors.New("AccountProbe requires Registry")
	}
	if p.Rollback != "" && !p.RepairLive {
		return p, "", errors.New("Rollback requires RepairLive")
	}
	switch p.ReleaseStrategy {
	case "", "individual", "adaptive":
	default:
		return p, "", errors.New("ReleaseStrategy must be individual or adaptive")
	}
	if p.MaxBatchSize < 0 || p.MaxBatchSize > 16 || (p.MaxBatchSize > 0 && p.ReleaseStrategy != "adaptive") {
		return p, "", errors.New("MaxBatchSize must be between 1 and 16 with ReleaseStrategy adaptive")
	}
	return p, p.policyKey(), nil
}

// policyKey is the ledger identity of a loaded project. Reviewer extension
// compares it after removing only the appended Code Reviewers.
func (p Project) policyKey() string {
	// Individual is the original behavior and keeps the original policy key.
	strategy := p.ReleaseStrategy
	if strategy == "individual" {
		strategy = ""
	}
	policy, _ := json.Marshal(struct {
		Machines, AccountProbe, Rollback, LeadFollowUp          string            `json:",omitempty"`
		MigrationSandbox                                        *MigrationSandbox `json:",omitempty"`
		MigrationChecks                                         map[string]string `json:",omitempty"`
		RehearsalChecks                                         map[string]string `json:",omitempty"`
		Registry                                                string            `json:",omitempty"`
		RequiredProofs                                          []string          `json:",omitempty"`
		RepairLive                                              bool              `json:",omitempty"`
		Repo, Builder, Verifier, Review, Validate, Deploy, Live string
		Seconds                                                 int
		Remote                                                  string   `json:",omitempty"`
		ScenarioProducer                                        string   `json:",omitempty"`
		BuilderAccounts                                         []string `json:",omitempty"`
		ReviewAccounts                                          []string `json:",omitempty"`
		QAAgent, QACapture, QAArchive                           string   `json:",omitempty"`
		ReleaseStrategy string `json:",omitempty"`
		MaxBatchSize    int    `json:",omitempty"`

		InteractiveQA    string   `json:",omitempty"`
		InteractivePaths []string `json:",omitempty"`
		TestFlows        map[string]TestFlow `json:",omitempty"`
		Guidance         []string            `json:",omitempty"`
	}{p.Machines, p.AccountProbe, p.Rollback, p.LeadFollowUp, p.MigrationSandbox, p.MigrationChecks, p.RehearsalChecks, p.Registry, p.RequiredProofs, p.RepairLive, p.Repo, p.Builder, p.TestRunner, p.Review, p.Validate, p.Deploy, p.Live, p.Seconds, p.Remote, p.ScenarioProducer, p.BuilderAccounts, p.ReviewAccounts, p.QAAgent, p.QACapture, p.QAArchive, strategy, p.MaxBatchSize, p.InteractiveQA, p.InteractivePaths, p.TestFlows, p.Guidance})
	return fmt.Sprintf("%x", sha256.Sum256(policy))
}

func (p Project) sourceChecks() map[string]string {
	if len(p.MigrationChecks) > 0 {
		return p.MigrationChecks
	}
	return p.RehearsalChecks
}

// BatchLimit is the effective number of items one Test Runner job may share.
func (p Project) BatchLimit() int { return p.batchLimit() }

// Lease is how long an assignment stays claimed: the command limit plus 30
// seconds, and one more limit when a failed live check may roll back.
func (p Project) Lease() time.Duration {
	limit := time.Duration(p.Seconds) * time.Second
	ttl := limit + 30*time.Second
	if p.Rollback != "" {
		ttl += limit
	}
	return ttl
}

// Base refreshes the integration repository before selecting a new snapshot.
func (p Project) Base(ctx context.Context) (string, error) {
	if p.Remote != "" {
		return gitops.SyncMain(ctx, p.Repo, p.Remote)
	}
	return gitops.Base(ctx, p.Repo)
}

// Serialize claims and publication. Independent build and test work uses
// private checkouts and can run concurrently after acquiring an assignment.
func (p Project) Step(ctx context.Context, s *ledger.Store, id int64) (ledger.Result, error) {
	return p.step(ctx, s, id, false)
}
func (p Project) Automatic(ctx context.Context, s *ledger.Store, id int64) (ledger.Result, error) {
	return p.step(ctx, s, id, true)
}

// A lease can expire while its old runner still owns files. Lock before
// claiming and hold through cleanup. Keep this empty inode outside the
// removable checkpoint so every contender always locks the same file.
func (p Project) lockWork(id int64) (*os.File, error) {
	path := p.recovery(id) + ".lock"
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return nil, err
	}
	return fileLock(path, syscall.LOCK_NB)
}

func fileLock(path string, flags int) (*os.File, error) {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDONLY|syscall.O_NOFOLLOW, 0600)
	if err != nil {
		return nil, err
	}
	if err = syscall.Flock(int(f.Fd()), syscall.LOCK_EX|flags); err != nil {
		f.Close()
		return nil, err
	}
	return f, nil
}

func (p Project) step(ctx context.Context, s *ledger.Store, id int64, automatic bool) (ledger.Result, error) {
	f, err := os.Open(p.Repo)
	if err != nil {
		return ledger.Result{}, err
	}
	defer f.Close()
	work, err := p.lockWork(id)
	if err != nil {
		return ledger.Result{}, err
	}
	defer work.Close()
	limit := time.Duration(p.Seconds) * time.Second
	ttl := p.Lease()
	var a ledger.Assignment
	var slot *reservation
	if p.Machines != "" || len(p.BuilderAccounts)+len(p.ReviewAccounts) > 0 {
		w, e := s.Preview(ctx, id)
		if e != nil {
			return ledger.Result{}, e
		}
		if p.Machines != "" {
			host, e := os.Hostname()
			if e != nil {
				return ledger.Result{}, e
			}
			machine, e := p.machine(host, w.Stage)
			if e != nil {
				return ledger.Result{}, e
			}
			defer machine.Close()
			w.Machine = host
		}
		if p.AccountProbe != "" {
			if e = p.refresh(ctx); e != nil {
				fmt.Fprintln(os.Stderr, "Account refresh failed, using unexpired observations only")
			}
		}
		w.Account, slot, w.Waiting, e = p.reserve(w)
		if e != nil {
			return ledger.Result{}, e
		}
		// Record what this reservation selects, never an earlier assignment's labels.
		w.Harness, w.Model = "", ""
		if slot != nil {
			defer slot.Close()
			w.Harness, w.Model = slot.snapshot.Setup(stageRole(w.Stage))
		}
		a, err = s.ClaimReserved(ctx, w, ttl, automatic)
	} else if automatic {
		a, err = s.ClaimAutomatic(ctx, id, ttl)
	} else {
		a, err = s.Claim(ctx, id, ttl)
	}
	if err != nil {
		return ledger.Result{}, err
	}
	// The ledger serializes publication claims. Keep the local fence too,
	// in case an expired process still owns the deployment target.
	switch a.Stage {
	case "approved", "merged", "released":
		err = syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
	}
	if err == nil && automatic && a.Stage == "verifying" && p.batchLimit() > 1 {
		members, joinErr := s.JoinBatch(ctx, a, ttl, p.batchLimit())
		if joinErr == nil && len(members) > 0 {
			return p.verifyGroup(ctx, s, limit, append([]ledger.Assignment{a}, members...))
		}
		err = joinErr
	}
	job, cancel := context.WithTimeout(ctx, limit)
	defer cancel()
	// A sibling's verdict can revoke a parallel batch review's lease. Stop the
	// obsolete process instead of waiting for Finish to reject its result.
	// The watcher ends before Finish, so it never reacts to our own verdict.
	stopWatch := func() {}
	if a.Stage == "review" && a.Group != "" {
		watch, stop := context.WithCancel(job)
		done := make(chan struct{})
		go func() {
			defer close(done)
			watchLease(watch, s, a, cancel)
		}()
		stopWatch = func() {
			stop()
			<-done
		}
		defer stopWatch()
	}
	start := time.Now()
	r := ledger.Result{Outcome: "retry", Base: a.Base, Head: a.Head, Candidate: a.Candidate}
	if a.Stage == "validation" || a.Stage == "released" {
		r.Environment = scenarioEnvironment(a)
	}
	if err == nil {
		err = p.executeReserved(job, a, &r, slot)
	}
	if err != nil {
		r.Detail += "\n" + err.Error()
		if a.Stage == "released" && r.Outcome == "failed" && p.Rollback != "" {
			recovery, stop := context.WithTimeout(ctx, limit)
			defer stop()
			if e := p.rollback(recovery, a); e != nil {
				r.Detail += "\nRollback failed: " + e.Error()
			} else {
				r.Detail += "\nRolled back to " + a.LastLive
				r.RolledBack = true
			}
		}
	} else {
		r.Outcome = "passed"
	}
	stopWatch()
	host, _ := os.Hostname()
	r.Detail = fmt.Sprintf("%s · %s · %s · base %s · submission %s · candidate %s\n%s", a.Owner, host, time.Since(start).Round(time.Millisecond), r.Base, r.Head, r.Candidate, strings.TrimSpace(r.Detail))
	r.Detail = strings.ToValidUTF8(strings.ReplaceAll(r.Detail, "\x00", ""), "�")
	err = s.Finish(ctx, a, r)
	if err == nil && r.Outcome == "waiting" {
		return r, ledger.ErrBusy
	}
	if err == nil && a.Stage == "building" && r.Outcome == "passed" {
		err = os.RemoveAll(p.recovery(a.ID))
	}
	return r, err
}

func (p Project) execute(ctx context.Context, a ledger.Assignment, r *ledger.Result) error {
	return p.executeReserved(ctx, a, r, nil)
}
func (p Project) executeReserved(ctx context.Context, a ledger.Assignment, r *ledger.Result, slot *reservation) (result error) {
	var err error
	var script, revision, dir string

	launched := false
	defer func() {
		if a.Account != "" && !launched && result != nil {
			r.Outcome = "waiting"
		}
	}()
	resumed := false
	switch a.Stage {
	case "building":
		var c checkpoint
		c, resumed, err = p.prepare(ctx, a)
		if err != nil {
			return err
		}
		root := p.recovery(a.ID)
		dir = filepath.Join(root, "tree")
		defer func() {
			if a.Account != "" && !launched && !resumed {
				result = errors.Join(result, os.RemoveAll(root))
				return
			}
			if result != nil {
				if saveErr := c.interrupted(ctx, p.Repo, root); saveErr != nil {
					result = errors.Join(result, fmt.Errorf("saving Builder edits: %w", saveErr))
				}
			}
		}()
		r.Base, a.Reason = c.Base, c.Reason
		revision, script = r.Base, p.Builder
	case "verifying":
		if a.Group != "" && r.Candidate != "" {
			// verifyGroup prepared one combined candidate for every member.
			revision, script = r.Candidate, p.TestRunner
			break
		}
		r.Base, err = p.Base(ctx)
		if err != nil {
			return err
		}
		if a.RehearsalBase != "" && a.RehearsalBase != r.Base {
			return errors.New("rehearsal main changed since audit")
		}
		r.Candidate, err = gitops.Candidate(ctx, p.Repo, r.Base, a.Head)
		if errors.Is(err, gitops.ErrConflict) {
			r.Outcome = "failed"
		}
		if err != nil {
			return err
		}
		revision, script = r.Candidate, p.TestRunner
	case "review":
		revision, script = a.Candidate, p.Review
	case "validation":
		revision, script = a.Candidate, p.Validate
	case "approved":
		if len(p.RehearsalChecks) > 0 {
			if err := checkMirror(p.Repo); err != nil {
				return err
			}
		}
		if p.Remote != "" {
			err = gitops.PublishRemote(ctx, p.Repo, p.Remote, a.Base, a.Candidate)
		} else {
			err = gitops.Publish(ctx, p.Repo, a.Base, a.Candidate)
		}
		if errors.Is(err, gitops.ErrStaleBase) {
			r.Outcome = "base-moved"
		}
		return err
	case "merged":
		revision, script = a.Candidate, p.Deploy
	case "released":
		revision, script = a.Candidate, p.Live
	default:
		return errors.New("unknown assignment")
	}
	home, err := os.MkdirTemp("", "mw-job-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(home)
	if dir == "" {
		dir = filepath.Join(home, "tree")
		if err = gitops.Checkout(ctx, p.Repo, revision, dir); err != nil {
			return err
		}
	}
	// Supply a prior submission for explicit repair, without applying stale edits.
	if a.Stage == "building" && a.Head != "" {
		if err = gitops.Checkout(ctx, p.Repo, a.Head, filepath.Join(home, "previous")); err != nil {
			return err
		}
	}
	if a.Stage == "merged" {
		if err = p.reserveRollout(ctx, revision); err != nil {
			return err
		}
	}
	cmd := exec.CommandContext(ctx, "/bin/sh", "-ec", script)
	cmd.Dir = dir
	// A Builder returning to rework reads a deterministic summary of the latest
	// failure before the bounded diagnostics. The ledger keeps the raw reason.
	reason := headTail(a.Reason, reasonLimit)
	if a.Stage == "building" {
		reason = builderReason(a.Reason)
	}
	cmd.Env = []string{"PATH=/usr/local/bin:/usr/bin:/bin", "HOME=" + home, "MW_TITLE=" + a.Title, "MW_CRITERIA=" + a.Criteria, "MW_BASE=" + r.Base, "MW_REVISION=" + revision, "MW_REASON=" + reason, fmt.Sprintf("MW_ID=%d", a.ID)}
	if a.Stage == "review" {
		report := filepath.Join(home, "test-report")
		if err = os.WriteFile(report, []byte(a.TestReport), 0600); err != nil {
			return err
		}
		cmd.Env = append(cmd.Env, "MW_TEST_REPORT="+report)
		if a.PreviousReview != "" {
			previous := filepath.Join(home, "previous-review")
			if err = os.WriteFile(previous, []byte(a.PreviousReview), 0600); err != nil {
				return err
			}
			cmd.Env = append(cmd.Env, "MW_PREVIOUS_REVIEW="+previous)
		}
	}
	// Model-backed roles read guidance from an approved base, never the candidate.
	if a.Stage == "building" || a.Stage == "review" || a.Stage == "validation" {
		guide, summary, err := p.GuidanceContext(ctx, r.Base, home)
		if err != nil {
			return err
		}
		cmd.Env = append(cmd.Env, guide...)
		if summary != "" {
			r.Detail += "\n" + summary
		}
	}
	evidencePath := filepath.Join(home, "evidence.json")
	needsEvidence := len(a.Proofs) > 0 && (a.Stage == "validation" || a.Stage == "released")
	var proofEnv []string
	if len(a.Proofs) > 0 {
		names, _ := json.Marshal(a.Proofs)
		proofEnv = []string{"MW_PROOFS=" + string(names)}
		cmd.Env = append(cmd.Env, proofEnv...)
	}
	if needsEvidence && p.ScenarioProducer == "" {
		cmd.Env = append(cmd.Env, "MW_EVIDENCE="+evidencePath, "MW_ENVIRONMENT="+scenarioEnvironment(a))
	}
	observation := filepath.Join(home, "observed-revision")
	if a.Stage == "merged" || a.Stage == "released" {
		cmd.Env = append(cmd.Env, "MW_OBSERVED_REVISION="+observation, "MW_LEDGER_LIVE="+a.LastLive)
	}
	if resumed {
		cmd.Env = append(cmd.Env, "MW_RESUMED=1")
	}
	if a.Head != "" && (a.Stage == "review" || a.Stage == "validation") {
		cmd.Env = append(cmd.Env, "MW_SUBMISSION="+a.Head)
	}
	if a.Group != "" && a.Stage == "verifying" {
		cmd.Env = append(cmd.Env, "MW_GROUP="+a.Group)
	}
	if a.Account != "" {
		cmd.Env = append(cmd.Env, "MW_ACCOUNT="+a.Account)

	}
	// The launcher must honor the harness and model recorded for this assignment.
	if a.Harness != "" {
		cmd.Env = append(cmd.Env, "MW_HARNESS="+a.Harness)
	}
	if a.Model != "" {
		cmd.Env = append(cmd.Env, "MW_MODEL="+a.Model)
	}
	var out logBuffer
	cmd.Stdout = &out
	cmd.Stderr = &out
	if a.Stage == "verifying" && (len(p.RehearsalChecks) > 0 || a.RehearsalBase != "" || a.ResumedFrom != "") {
		checks := p.sourceChecks()
		names := slices.Sorted(maps.Keys(checks))
		if a.ResumedFrom != "" {
			if len(p.MigrationChecks) == 0 || len(a.SourceChecks) == 0 {
				return errors.New("missing migration checks")
			}
			names = slices.Clone(a.SourceChecks)
		}
		mount, err := p.MigrationSandbox.mount(home)
		if err != nil {
			return err
		}
		for i, name := range append(names, "Test Runner") {
			command := checks[name]
			if i == len(names) {
				command = p.TestRunner
			} else if strings.TrimSpace(command) == "" {
				return errors.New("missing configured source check: " + name)
			}

			// A separate mount and network namespace for each source check.
			// No host fallback. Exit 42 identifies a check failure inside the sandbox.
			args := []string{"--unshare-all", "--unshare-user", "--disable-userns", "--die-with-parent", "--new-session",
				"--ro-bind", "/usr/bin", "/usr/bin", "--symlink", "usr/bin", "/bin", "--ro-bind", "/usr/lib", "/usr/lib", "--ro-bind", "/usr/share", "/usr/share",
				"--ro-bind", "/lib", "/lib", "--ro-bind-try", "/lib64", "/lib64", "--proc", "/proc", "--dev", "/dev"}
			args = append(args, mount...)
			var scratch string
			if sandbox := p.MigrationSandbox; sandbox != nil && sandbox.ScratchRoot != "" {
				scratch, err = os.MkdirTemp(sandbox.ScratchRoot, "mw-check-")
				if err != nil {
					return err
				}
				args = append(args, "--bind", scratch, "/scratch")
			}
			args = append(args,
				"--ro-bind", dir, "/work", "--remount-ro", "/", "--chdir", "/work", "--", "/bin/sh", "-c", `/bin/sh -ec "$1" || { [ "$?" = 1 ] && exit 42; exit 75; }`, "check", command)
			check := exec.CommandContext(ctx, "/usr/bin/bwrap", args...)
			check.Env = []string{"PATH=/usr/bin:/bin", "HOME=/tmp/home", "MW_REVISION=" + revision, "MW_BASE=" + r.Base}
			check.Env = append(check.Env, proofEnv...)
			check.Stdout, check.Stderr = &out, &out
			r.Detail += "\nRequired check " + name
			err = job.Run(check)
			if scratch != "" {
				if cleanupErr := os.RemoveAll(scratch); cleanupErr != nil {
					return cleanupErr
				}
			}
			if err != nil {
				var ex *exec.ExitError
				if ctx.Err() == nil && errors.As(err, &ex) && ex.ExitCode() == 42 {
					r.Outcome = "failed"
				}
				r.Detail += out.String()
				return err
			}
		}
		r.Detail += out.String()
		return ctx.Err()
	}
	// Operator-declared journeys need results from every suite they name.
	var flows *flowPlan
	if a.Stage == "verifying" {
		if flows, err = p.planFlows(ctx, r.Base, revision, home); err != nil {
			return err
		}
		cmd.Env = append(cmd.Env, flows.env()...)
	}
	if err == nil {
		if slot != nil && !p.stillEligible(a.Account, slot.snapshot) {
			r.Outcome = "waiting"
			return errors.New("account eligibility changed before launch")
		}
		if slot != nil && slot.snapshot.MaxCents > 0 {
			ok, e := p.budget(a.Account, slot.snapshot, true)
			if e != nil || !ok {
				r.Outcome = "waiting"
				return errors.New("account budget unavailable")
			}
			cmd.Env = append(cmd.Env, fmt.Sprintf("MW_MAX_CENTS=%d", slot.snapshot.MaxCents))
		}
		// Work may begin once the job is handed over, even if it fails to start
		// cleanly. Charge the attempt and keep the alias recorded as a Builder.
		launched = true
		err = job.Run(cmd)
		if cmd.Process != nil && a.Account != "" {
			r.Detail = "Account " + a.Account + "\n" + r.Detail
		}
	}
	r.Detail += out.String()
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if err != nil {
		var ex *exec.ExitError
		if errors.As(err, &ex) && ex.ExitCode() == 1 && a.Stage != "merged" {
			r.Outcome = "failed"
		}
		return err
	}
	if flows != nil {
		if err = flows.check(r); err != nil {
			return err
		}
	}
	if a.Stage == "building" {
		r.Head, err = gitops.Submit(ctx, p.Repo, dir, r.Base)
		if err == nil && r.Head == r.Base {
			r.Outcome = "failed"
			return errors.New("Builder made no commit")
		}
		return err
	}
	if a.Stage == "merged" || a.Stage == "released" {
		observed, err := job.ReadRegular(observation, 128)
		if err != nil || strings.TrimSpace(string(observed)) != revision {
			if a.Stage == "released" && err == nil && observedSHA.MatchString(strings.TrimSpace(string(observed))) {
				r.Outcome = "failed"
			}
			return fmt.Errorf("active deployment did not report expected revision %s via MW_OBSERVED_REVISION", revision)
		}
		if a.Stage == "released" {
			r.Observed = revision
		}
		r.Detail += "\nObserved active revision " + revision
	}
	if needsEvidence {
		if p.ScenarioProducer != "" {
			r.Evidence, err = p.protectedEvidence(ctx, a, r)
		} else {
			r.Evidence, err = readEvidence(evidencePath)
		}
		if err != nil {
			return err
		}
		if err = a.CheckEvidence(r.Evidence); err != nil {
			return err
		}
		for _, name := range a.Proofs {
			r.Detail += "\n" + name + " · " + r.Evidence.Passed[name]
		}
	}
	if p.QAAgent != "" && (a.Stage == "validation" || a.Stage == "released") {
		if err = p.visualQA(ctx, a, r); err != nil {
			return err
		}
	}
	// Interactive candidate QA runs only after every required check and visual review passed.
	if err = p.candidateQA(ctx, a, r); err != nil {
		return err
	}
	if a.Stage == "merged" {
		// One deployment tags every member of a combined release.
		for _, w := range append([]ledger.Work{a.Work}, a.Members...) {
			if err = p.releaseTag(ctx, w); err != nil {
				return err
			}
		}
		return nil
	}
	return nil
}

// Record the highest attempted rollout before any external side effect. A
// process may die after switching traffic and before publishing its receipt.
// The project lock serializes these attempts. The same revision may retry.
func (p Project) reserveRollout(ctx context.Context, revision string) error {
	const ref = "refs/mw/rollout-intent"
	tip, err := p.Base(ctx)
	if err != nil {
		return err
	}
	git := func(args ...string) (string, error) {
		cmd := exec.CommandContext(ctx, "git", append([]string{"--no-replace-objects", "-c", "core.hooksPath=/dev/null", "--git-dir=" + p.Repo}, args...)...)
		cmd.Env = []string{"GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null"}
		out, err := cmd.Output()
		return strings.TrimSpace(string(out)), err
	}
	if _, err = git("merge-base", "--is-ancestor", revision, tip); err != nil {
		return fmt.Errorf("rollout must be on main: %w", err)
	}
	previous, err := git("for-each-ref", "--format=%(objectname)", ref)
	if err != nil || previous == revision {
		return err
	}
	if previous != "" {
		if _, err = git("merge-base", "--is-ancestor", previous, revision); err != nil {
			return fmt.Errorf("refusing rollout behind %s: %w", previous, err)
		}
	}
	_, err = git("update-ref", "--no-deref", ref, revision, previous)
	return err
}

func truncate(s string, n int) string {
	if len(s) > n {
		return s[:n]
	}
	return s
}

// Raw output and builder feedback stay within fixed byte budgets. Short text
// is kept intact. Longer text keeps its identifying start and its most recent
// end around an omission marker, because test runners report the failing
// assertion last. Cuts never split a UTF-8 sequence.
const (
	logLimit    = 65536
	logHead     = 16384
	reasonLimit = 8192
)

func omission(n int64) string {
	return fmt.Sprintf("\n[... %d bytes omitted ...]\n", n)
}

// headTail returns s when it fits in n bytes. Otherwise it keeps about a
// quarter of n from the start, preferring a line break, and fills the rest
// with the end of s.
func headTail(s string, n int) string {
	if len(s) <= n {
		return s
	}
	keep := n / 4
	head := s[:runeEnd(s, keep)]
	if i := strings.LastIndexByte(head, '\n'); i >= keep/2 {
		head = head[:i+1]
	}
	room := n - len(head) - len(omission(int64(len(s))))
	if room <= 0 {
		return s[:runeEnd(s, n)]
	}
	start := runeStart(s, len(s)-room)
	return head + omission(int64(start-len(head))) + s[start:]
}

// diagnosticsMarker separates the Builder's failure summary from the excerpt.
const diagnosticsMarker = "\nDiagnostics, start and end of the private log:\n"

// builderReason puts a structured summary of the latest failure ahead of the
// head and tail excerpt, within reasonLimit bytes in total.
func builderReason(reason string) string {
	if strings.TrimSpace(reason) == "" {
		return headTail(reason, reasonLimit)
	}
	summary := diagnose.Summary(reason, reasonLimit/4)
	return summary + diagnosticsMarker + headTail(reason, reasonLimit-len(summary)-len(diagnosticsMarker))
}

// runeEnd backs n off to the start of the rune containing byte n.
func runeEnd(s string, n int) int {
	if n >= len(s) {
		return len(s)
	}
	for i := 0; i < utf8.UTFMax-1 && n > 0 && !utf8.RuneStart(s[n]); i++ {
		n--
	}
	return n
}

// runeStart advances n past continuation bytes to the next rune.
func runeStart(s string, n int) int {
	for i := 0; i < utf8.UTFMax-1 && n < len(s) && !utf8.RuneStart(s[n]); i++ {
		n++
	}
	return n
}

// fullRunes drops a trailing incomplete UTF-8 sequence.
func fullRunes(s string) int {
	for i := len(s) - 1; i >= 0 && i >= len(s)-utf8.UTFMax; i-- {
		if utf8.RuneStart(s[i]) {
			if utf8.FullRuneInString(s[i:]) {
				return len(s)
			}
			return i
		}
	}
	return len(s)
}

// logBuffer collects streamed output in bounded memory. It keeps the first
// logHead bytes and enough of the latest bytes to fill logLimit.
type logBuffer struct {
	strings.Builder        // the first logHead bytes
	tail            []byte // later bytes, at most twice the tail budget
	dropped         int64  // bytes discarded between head and tail
}

func (b *logBuffer) Write(data []byte) (int, error) {
	n := len(data)
	if room := logHead - b.Builder.Len(); room > 0 {
		k := min(room, len(data))
		b.Builder.Write(data[:k])
		data = data[k:]
	}
	keep := logLimit - logHead
	if all := len(b.tail) + len(data); all > 2*keep {
		b.dropped += int64(all - keep)
		if len(data) >= keep {
			b.tail = append(b.tail[:0], data[len(data)-keep:]...)
		} else {
			b.tail = append(b.tail[:0], b.tail[len(b.tail)-(keep-len(data)):]...)
			b.tail = append(b.tail, data...)
		}
	} else {
		b.tail = append(b.tail, data...)
	}
	return n, nil
}

// String returns everything when at most logLimit bytes were written.
// Otherwise it returns the head, an omission marker and the latest output.
func (b *logBuffer) String() string {
	head := b.Builder.String()
	total := int64(len(head)+len(b.tail)) + b.dropped
	if total <= logLimit {
		return head + string(b.tail)
	}
	head = head[:fullRunes(head)]
	tail := string(b.tail)
	room := logLimit - len(head) - len(omission(total))
	start := runeStart(tail, len(tail)-room)
	return head + omission(total-int64(len(head)+len(tail)-start)) + tail[start:]
}

func (b *logBuffer) Len() int { return len(b.String()) }

func (b *logBuffer) Reset() {
	b.Builder.Reset()
	b.tail, b.dropped = nil, 0
}
