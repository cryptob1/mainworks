// Package targets judges project delivery targets against ledger events and
// keeps the register of improvements the Lead is asked to make, one at a
// time. It is guidance only: it never spends, schedules, changes capacity,
// relaxes a gate or skips a review. See docs/targets.md.
package targets

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"math"
)

// Targets uses the names and units of the dashboard performance.targets.
type Targets struct {
	MergedPerHour               float64 `json:"mergedPerHour"`
	LivePerHour                 float64 `json:"livePerHour"`
	FirstPassRate               float64 `json:"firstPassRate"`
	MaxRetriesPerItem           float64 `json:"retriesPerItem"`
	MaxMedianClaimToLiveMinutes float64 `json:"claimToLiveMinutes"`
	MaxAttentionRate            float64 `json:"attentionRate"`
	MaxCriticalEscapes          float64 `json:"maxCriticalEscapes"`
	MinSeededDefectsPct         float64 `json:"minSeededDefectsPct"`
	MaxReferenceCents           float64 `json:"maxReferenceCents"`
}

// Defaults are the shared starting targets every installation is offered.
func Defaults() Targets { return Targets{10, 8, 0.90, 0.20, 15, 0.05, 0, 100, 100} }

// Parse reads a plain targets file or a project file with performance.targets.
// Unset fields keep their defaults. Unknown target fields are rejected.
func Parse(data []byte) (Targets, error) {
	var top map[string]json.RawMessage
	if err := json.Unmarshal(data, &top); err != nil {
		return Targets{}, fmt.Errorf("targets must be one JSON object: %w", err)
	}
	if perf, ok := top["performance"]; ok {
		return performance(perf)
	}
	return overlay(data)
}

// ParseProject reads only performance.targets of a project file. A file
// without them yields the defaults.
func ParseProject(data []byte) (Targets, error) {
	var top map[string]json.RawMessage
	if err := json.Unmarshal(data, &top); err != nil {
		return Targets{}, fmt.Errorf("project file: %w", err)
	}
	if perf, ok := top["performance"]; ok {
		return performance(perf)
	}
	return Defaults(), nil
}

func performance(data []byte) (Targets, error) {
	var perf map[string]json.RawMessage
	if err := json.Unmarshal(data, &perf); err != nil {
		return Targets{}, fmt.Errorf("performance: %w", err)
	}
	if t, ok := perf["targets"]; ok {
		return overlay(t)
	}
	return Defaults(), nil
}

func overlay(data []byte) (Targets, error) {
	var in struct {
		Merged    *float64 `json:"mergedPerHour"`
		Live      *float64 `json:"livePerHour"`
		FirstPass *float64 `json:"firstPassRate"`
		Retries   *float64 `json:"retriesPerItem"`
		Claim     *float64 `json:"claimToLiveMinutes"`
		Attention *float64 `json:"attentionRate"`
		Escapes   *float64 `json:"maxCriticalEscapes"`
		Seeded    *float64 `json:"minSeededDefectsPct"`
		Cents     *float64 `json:"maxReferenceCents"`
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&in); err != nil {
		return Targets{}, fmt.Errorf("targets: %w", err)
	}
	t := Defaults()
	for _, f := range []struct {
		v, dst *float64
		max    float64
	}{
		{in.Merged, &t.MergedPerHour, 0}, {in.Live, &t.LivePerHour, 0}, {in.FirstPass, &t.FirstPassRate, 1},
		{in.Retries, &t.MaxRetriesPerItem, 0}, {in.Claim, &t.MaxMedianClaimToLiveMinutes, 0}, {in.Attention, &t.MaxAttentionRate, 1},
		{in.Escapes, &t.MaxCriticalEscapes, 0}, {in.Seeded, &t.MinSeededDefectsPct, 100}, {in.Cents, &t.MaxReferenceCents, 0},
	} {
		if f.v == nil {
			continue
		}
		if *f.v < 0 || math.IsNaN(*f.v) || math.IsInf(*f.v, 0) {
			return Targets{}, errors.New("delivery targets must be non-negative numbers")
		}
		if f.max > 0 && *f.v > f.max {
			return Targets{}, errors.New("rate targets are fractions from 0 to 1 and percentages at most 100")
		}
		*f.dst = *f.v
	}
	return t, nil
}

// Observation holds quality facts recorded outside the ledger. A nil field
// is unavailable, never success.
type Observation struct {
	CriticalEscapes, SeededDefects, DetectedDefects, ReferenceRuns, ReferenceCents *int
}

// Validate rejects negative counts and more detected than seeded defects.
func (o Observation) Validate() error {
	for _, f := range []struct {
		name string
		v    *int
	}{{"criticalEscapes", o.CriticalEscapes}, {"seededDefects", o.SeededDefects}, {"detectedDefects", o.DetectedDefects}, {"referenceRuns", o.ReferenceRuns}, {"referenceCents", o.ReferenceCents}} {
		if f.v != nil && *f.v < 0 {
			return fmt.Errorf("%s must not be negative", f.name)
		}
	}
	if o.SeededDefects != nil && o.DetectedDefects != nil && *o.DetectedDefects > *o.SeededDefects {
		return errors.New("detectedDefects cannot exceed seededDefects")
	}
	return nil
}
