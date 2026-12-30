package runner

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"

	"mainworks.local/v3/internal/gitops"
	"mainworks.local/v3/internal/job"
	"mainworks.local/v3/internal/ledger"
)

func scenarioEnvironment(a ledger.Assignment) string {
	if a.Stage == "released" {
		return "live"
	}
	return "candidate"
}

func (p Project) protectedEvidence(ctx context.Context, a ledger.Assignment, r *ledger.Result) (*ledger.Evidence, error) {
	home, err := os.MkdirTemp("", "mw-scenarios-")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(home)
	path := filepath.Join(home, "evidence.json")
	proofs, _ := json.Marshal(a.Proofs)
	cmd := exec.CommandContext(ctx, p.ScenarioProducer)
	cmd.Dir = home
	cmd.Env = []string{"PATH=/usr/local/bin:/usr/bin:/bin", "HOME=" + home,
		"MW_REVISION=" + a.Candidate, "MW_ENVIRONMENT=" + scenarioEnvironment(a),
		"MW_PROOFS=" + string(proofs), "MW_EVIDENCE=" + path}
	observation := filepath.Join(home, "observed-revision")
	var tree string
	if a.Stage == "released" {
		cmd.Env = append(cmd.Env, "MW_OBSERVED_REVISION="+observation)
	} else {
		tree = filepath.Join(home, "candidate")
		if err := gitops.Checkout(ctx, p.Repo, a.Candidate, tree); err != nil {
			return nil, err
		}
		cmd.Env = append(cmd.Env, "MW_SCENARIO_TREE="+tree)
		if filepath.IsAbs(p.Repo) {
			// The coordinator's stable repository identity keys reused trial images, never the disposable tree.
			cmd.Env = append(cmd.Env, "MW_SCENARIO_REPOSITORY="+filepath.Clean(p.Repo))
		}
		if deadline, ok := ctx.Deadline(); ok {
			// Lets the producer bound waits for shared resources within the assignment.
			cmd.Env = append(cmd.Env, fmt.Sprintf("MW_DEADLINE=%d", deadline.Unix()))
		}
	}
	for _, proof := range a.Proofs {
		name, digest, pinned := strings.Cut(proof, "@sha256:")
		id, scenario := strings.CutPrefix(name, "e2e:")
		if !pinned || !scenario {
			continue
		}
		if gitops.CaseProof(ctx, p.Repo, a.Candidate, name) != proof {
			r.Outcome = "failed"
			return nil, fmt.Errorf("scenario %s differs from the approved definition", name)
		}
		if tree != "" {
			// Git attributes can transform a regular blob during checkout.
			raw, err := os.ReadFile(filepath.Join(tree, "e2e", "cases", id+".json"))
			if err != nil || fmt.Sprintf("%x", sha256.Sum256(raw)) != digest {
				r.Outcome = "failed"
				return nil, fmt.Errorf("scenario %s checkout differs from the approved definition", name)
			}
		}
	}
	var out logBuffer
	cmd.Stdout, cmd.Stderr = &out, &out
	err = job.Run(cmd)
	r.Detail += "\n" + out.String()
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	if err != nil {
		var exit *exec.ExitError
		if errors.As(err, &exit) && exit.ExitCode() == 1 {
			r.Outcome = "failed"
		}
		return nil, fmt.Errorf("protected scenario producer: %w", err)
	}
	if a.Stage == "released" {
		observed, err := job.ReadRegular(observation, 128)
		if err != nil || strings.TrimSpace(string(observed)) != a.Candidate {
			if err == nil && observedSHA.MatchString(strings.TrimSpace(string(observed))) {
				r.Outcome = "failed"
				// A valid observed revision that differs from the deployed one
				// is drift, not a setup fault: the deployment moved around
				// the run, so a failed receipt is classified as drift.
				return nil, producerDrift{fmt.Errorf("protected scenario producer observed served revision %s instead of the deployed %s", strings.TrimSpace(string(observed)), a.Candidate)}
			}
			return nil, fmt.Errorf("protected scenario producer did not observe deployed revision %s", a.Candidate)
		}
	}
	return readEvidence(path)
}

var observedSHA = regexp.MustCompile(`^[0-9a-f]{40}([0-9a-f]{24})?$`)

// producerDrift marks a protected producer run whose own served-revision
// observation read a valid, different revision: the deployment moved around
// the run, so the failed receipt must be classified as drift, never as a
// setup fault.
type producerDrift struct{ err error }

func (e producerDrift) Error() string { return e.err.Error() }
func (e producerDrift) Unwrap() error { return e.err }

func readEvidence(path string) (*ledger.Evidence, error) {
	var evidence *ledger.Evidence
	data, err := job.ReadRegular(path, 65536)
	if err != nil || json.Unmarshal(data, &evidence) != nil || evidence == nil {
		return nil, errors.New("Validator must write a regular JSON receipt up to 64 KiB at MW_EVIDENCE")
	}
	return evidence, nil
}
