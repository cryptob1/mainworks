package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"math"
	"os"
	"strings"
	"time"

	"mainworks.local/v3/internal/ledger"
	"mainworks.local/v3/internal/runner"
	"mainworks.local/v3/internal/targets"
)

// mw targets reads the delivery targets on demand. It shares the register
// and its lock with the Lead follow-up loop, only reads the ledger and never
// spends, schedules, relaxes a gate or skips a review.
const targetsUsage = "mw targets [-window HOURS] [-config FILE] [-observations FILE] [-prev-observations FILE]"

// maxWindowHours bounds -window to one leap year.
const maxWindowHours = 366 * 24

type targetsOptions struct {
	window            time.Duration
	config            *targets.Targets
	current, previous targets.Observation
}

// parseTargetsArgs validates every argument offline, before the ledger.
func parseTargetsArgs(args []string) (targetsOptions, error) {
	var o targetsOptions
	fs := flag.NewFlagSet("targets", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	window := fs.Float64("window", 24, "window length in hours")
	config := fs.String("config", "", "targets JSON for this reading")
	obs := fs.String("observations", "", "observations JSON for the current window")
	prevObs := fs.String("prev-observations", "", "observations JSON for the previous window")
	if err := fs.Parse(args); err != nil || fs.NArg() != 0 {
		return o, errors.New(targetsUsage)
	}
	if math.IsNaN(*window) || math.IsInf(*window, 0) || *window <= 0 || *window > maxWindowHours {
		return o, fmt.Errorf("-window must be a finite positive number of hours, at most %d", maxWindowHours)
	}
	o.window = time.Duration(*window * float64(time.Hour))
	if strings.TrimSpace(*config) != "" {
		data, err := os.ReadFile(*config)
		if err != nil {
			return o, fmt.Errorf("read targets config: %w", err)
		}
		t, err := targets.Parse(data)
		if err != nil {
			return o, err
		}
		o.config = &t
	}
	var err error
	if o.current, err = readObservations(*obs, "observations"); err != nil {
		return o, err
	}
	o.previous, err = readObservations(*prevObs, "prev-observations")
	return o, err
}

// targetsCommand prints the reading and records it in the shared register.
func targetsCommand(ctx context.Context, s *ledger.Store, p runner.Project, w io.Writer, o targetsOptions) error {
	res, err := p.JudgeTargets(ctx, s, runner.TargetsRun{Now: time.Now(), Window: o.window, Targets: o.config, Current: o.current, Previous: o.previous, Wait: true})
	fmt.Fprint(w, res.Guidance)
	for _, n := range res.Notes {
		fmt.Fprintln(w, "Register:", n.Text)
	}
	if err != nil {
		return err
	}
	fmt.Fprintln(w, "Register file:", res.Register)
	switch {
	case res.Pending == 0:
	case p.DeliveryTargets != "" && p.LeadFollowUp != "":
		fmt.Fprintf(w, "%d register notes wait for the next Lead follow-up pass.\n", res.Pending)
	default:
		fmt.Fprintf(w, "%d register notes are recorded but not delivered. Set DeliveryTargets and LeadFollowUp so the follow-up loop hands them to the Lead.\n", res.Pending)
	}
	return nil
}

// readObservations reads one optional observations file. Unknown fields and
// negative counts are rejected, so a typo never reads as met.
func readObservations(path, what string) (targets.Observation, error) {
	if strings.TrimSpace(path) == "" {
		return targets.Observation{}, nil
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return targets.Observation{}, fmt.Errorf("read %s: %w", what, err)
	}
	var in struct {
		CriticalEscapes *int `json:"criticalEscapes"`
		SeededDefects   *int `json:"seededDefects"`
		DetectedDefects *int `json:"detectedDefects"`
		ReferenceRuns   *int `json:"referenceRuns"`
		ReferenceCents  *int `json:"referenceCents"`
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err = dec.Decode(&in); err != nil {
		return targets.Observation{}, fmt.Errorf("%s: %w", what, err)
	}
	o := targets.Observation(in)
	if err = o.Validate(); err != nil {
		return targets.Observation{}, fmt.Errorf("%s: %w", what, err)
	}
	return o, nil
}
