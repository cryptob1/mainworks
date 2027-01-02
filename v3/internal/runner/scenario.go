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

type preparedProducer struct {
	cmd         *exec.Cmd
	path        string
	observation string
	cleanup     func()
}

func (p Project) prepareProtectedProducer(ctx context.Context, a ledger.Assignment) (*preparedProducer, error) {
	home, err := os.MkdirTemp("", "mw-scenarios-")
	if err != nil {
		return nil, err
	}
	cleanup := func() { _ = os.RemoveAll(home) }
	ok := false
	defer func() {
		if !ok {
			cleanup()
		}
	}()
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
			return nil, producerDefinitionMismatch{fmt.Errorf("scenario %s differs from the approved definition", name)}
		}
		if tree != "" {
			// Git attributes can transform a regular blob during checkout.
			raw, err := os.ReadFile(filepath.Join(tree, "e2e", "cases", id+".json"))
			if err != nil || fmt.Sprintf("%x", sha256.Sum256(raw)) != digest {
				return nil, producerDefinitionMismatch{fmt.Errorf("scenario %s checkout differs from the approved definition", name)}
			}
		}
	}
	ok = true
	return &preparedProducer{cmd: cmd, path: path, observation: observation, cleanup: cleanup}, nil
}

func (p Project) runProtectedProducerCapture(ctx context.Context, a ledger.Assignment, prep *preparedProducer) (*ledger.Evidence, error, string) {
	var out logBuffer
	prep.cmd.Stdout, prep.cmd.Stderr = &out, &out
	err := job.Run(prep.cmd)
	outStr := out.String()
	if ctx.Err() != nil {
		return nil, ctx.Err(), outStr
	}
	if err != nil {
		return nil, fmt.Errorf("protected scenario producer: %w", err), outStr
	}
	if a.Stage == "released" {
		observed, err := job.ReadRegular(prep.observation, 128)
		if err != nil || strings.TrimSpace(string(observed)) != a.Candidate {
			if err == nil && observedSHA.MatchString(strings.TrimSpace(string(observed))) {
				// A valid observed revision that differs from the deployed one
				// is drift, not a setup fault: the deployment moved around
				// the run, so a failed receipt is classified as drift.
				return nil, producerDrift{fmt.Errorf("protected scenario producer observed served revision %s instead of the deployed %s", strings.TrimSpace(string(observed)), a.Candidate)}, outStr
			}
			return nil, fmt.Errorf("protected scenario producer did not observe deployed revision %s", a.Candidate), outStr
		}
	}
	return nil, nil, outStr
}

func (p Project) runProtectedProducer(ctx context.Context, a ledger.Assignment, prep *preparedProducer, r *ledger.Result) (*ledger.Evidence, error) {
	defer prep.cleanup()
	_, err, outStr := p.runProtectedProducerCapture(ctx, a, prep)
	r.Detail += "\n" + outStr
	if err != nil {
		var exit *exec.ExitError
		var drift producerDrift
		if errors.As(err, &drift) || (errors.As(err, &exit) && exit.ExitCode() == 1) {
			r.Outcome = "failed"
		}
		return nil, err
	}
	return readEvidence(prep.path)
}

func (p Project) protectedEvidence(ctx context.Context, a ledger.Assignment, r *ledger.Result) (*ledger.Evidence, error) {
	prep, err := p.prepareProtectedProducer(ctx, a)
	if err != nil {
		var mismatch producerDefinitionMismatch
		if errors.As(err, &mismatch) {
			r.Outcome = "failed"
		}
		return nil, err
	}
	return p.runProtectedProducer(ctx, a, prep, r)
}

var observedSHA = regexp.MustCompile(`^[0-9a-f]{40}([0-9a-f]{24})?$`)

// producerDrift marks a protected producer run whose own served-revision
// observation read a valid, different revision: the deployment moved around
// the run, so the failed receipt must be classified as drift, never as a
// setup fault.
type producerDrift struct{ err error }

func (e producerDrift) Error() string { return e.err.Error() }
func (e producerDrift) Unwrap() error { return e.err }

// producerDefinitionMismatch marks a pinned e2e: proof whose committed or
// checked-out bytes differ from the approved definition, failing the
// candidate rather than retrying.
type producerDefinitionMismatch struct{ err error }

func (e producerDefinitionMismatch) Error() string { return e.err.Error() }
func (e producerDefinitionMismatch) Unwrap() error { return e.err }

func readEvidence(path string) (*ledger.Evidence, error) {
	var evidence *ledger.Evidence
	data, err := job.ReadRegular(path, 65536)
	if err != nil || json.Unmarshal(data, &evidence) != nil || evidence == nil {
		return nil, errors.New("Validator must write a regular JSON receipt up to 64 KiB at MW_EVIDENCE")
	}
	return evidence, nil
}
