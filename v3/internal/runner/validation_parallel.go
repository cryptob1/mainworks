package runner

import (
	"context"
	"errors"
	"fmt"
	"os/exec"
	"time"

	"mainworks.local/v3/internal/job"
	"mainworks.local/v3/internal/ledger"
)

type producerOutcome struct {
	evidence *ledger.Evidence
	err      error
	readErr  error
	output   string
	elapsed  time.Duration
}

func phaseExitCode(err error) (int, bool) {
	var ex *exec.ExitError
	if errors.As(err, &ex) {
		return ex.ExitCode(), true
	}
	return 0, false
}

func phaseSeconds(d time.Duration) float64 {
	return float64(d.Milliseconds()) / 1000
}

// joinValidationPhases combines the verdicts of the Validator command and the
// candidate gate producer that ran concurrently for one candidate, reproducing
// the sequential path where the Validator runs first:
//
//   - Any Validator error decides the verdict, retry behaviour, and verified
//     OOM mint first (exit 1 -> "failed"; any other error -> "retry", with
//     oomMinted true only when the Validator command itself exited 82).
//   - Only when the Validator passed does the producer's error or pinned
//     scenario definition mismatch classify the outcome (exit 1 or mismatch ->
//     "failed"; any other error including producer exit 82 -> "retry", never
//     minting a verified Validator OOM).
func joinValidationPhases(valErr, prodErr error) (outcome string, err error, oomMinted bool) {
	if valErr != nil {
		outcome = "retry"
		valCode, valExited := phaseExitCode(valErr)
		if valExited && valCode == 1 {
			outcome = "failed"
		}
		return outcome, valErr, outcome != "failed" && valExited && valCode == job.CgroupOOMExit
	}
	if prodErr != nil {
		outcome = "retry"
		var mismatch producerDefinitionMismatch
		if prodCode, prodExited := phaseExitCode(prodErr); (prodExited && prodCode == 1) || errors.As(prodErr, &mismatch) {
			outcome = "failed"
		}
		return outcome, prodErr, false
	}
	return "retry", nil, false
}

func (p Project) runParallelCandidateValidation(
	ctx context.Context,
	a ledger.Assignment,
	r *ledger.Result,
	cmd *exec.Cmd,
	validateRunner func() error,
) (elapsed time.Duration, err error, oomMinted bool, ran bool, evidence *ledger.Evidence, prodOut string) {
	doneCh := make(chan struct{})
	var prod producerOutcome
	joinedStart := time.Now()
	go func() {
		defer close(doneCh)
		prodStart := time.Now()
		prep, prepErr := p.prepareProtectedProducer(ctx, a)
		if prepErr != nil {
			prod = producerOutcome{
				err:     prepErr,
				elapsed: time.Since(prodStart),
			}
			return
		}
		ev, runErr, outStr := p.runProtectedProducerCapture(ctx, a, prep)
		var readErr error
		if runErr == nil {
			ev, readErr = readEvidence(prep.path)
		}
		prep.cleanup()
		prod = producerOutcome{
			evidence: ev,
			err:      runErr,
			readErr:  readErr,
			output:   outStr,
			elapsed:  time.Since(prodStart),
		}
	}()

	var valErr error
	var valElapsed time.Duration
	launchedVal := false

	if ctx.Err() == nil {
		launchedVal = true
		valStart := time.Now()
		valErr = validateRunner()
		valElapsed = time.Since(valStart)
	}

	<-doneCh

	if ctx.Err() != nil {
		return 0, ctx.Err(), false, launchedVal, nil, prod.output
	}

	outcome, joinedErr, oom := joinValidationPhases(valErr, prod.err)
	joinedElapsed := time.Since(joinedStart)

	r.Detail += fmt.Sprintf("\nCandidate gate producer %.3fs · candidate %s", phaseSeconds(prod.elapsed), a.Candidate)
	if launchedVal {
		r.Detail += fmt.Sprintf("\nValidator command %.3fs · candidate %s", phaseSeconds(valElapsed), a.Candidate)
	}
	r.Detail += fmt.Sprintf("\nValidation joined %.3fs · candidate %s", phaseSeconds(joinedElapsed), a.Candidate)

	if joinedErr != nil {
		r.Outcome = outcome
		return valElapsed, joinedErr, oom, launchedVal, nil, prod.output
	}

	ev := prod.evidence
	if prod.readErr != nil {
		return valElapsed, prod.readErr, false, launchedVal, nil, prod.output
	}
	if ev == nil {
		return valElapsed, errors.New("Validator must write a regular JSON receipt up to 64 KiB at MW_EVIDENCE"), false, launchedVal, nil, prod.output
	}
	if err := a.CheckEvidence(ev); err != nil {
		return valElapsed, err, false, launchedVal, nil, prod.output
	}
	for _, name := range a.Proofs {
		r.Detail += "\n" + name + " · " + ev.Passed[name]
	}
	return valElapsed, nil, false, launchedVal, ev, prod.output
}
