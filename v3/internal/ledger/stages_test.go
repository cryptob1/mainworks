package ledger

import (
	"slices"
	"testing"
)

// Stages is the single source of the dispatched lifecycle: sorted, without
// duplicates, and every stage resolves to an active stage that is itself a
// dispatched stage owned by a named role.
func TestStagesMatchActiveStage(t *testing.T) {
	stages := Stages()
	if len(stages) != len(steps) {
		t.Fatalf("Stages returned %d entries for %d steps", len(stages), len(steps))
	}
	if !slices.IsSorted(stages) || len(slices.Compact(slices.Clone(stages))) != len(stages) {
		t.Fatalf("Stages not sorted and unique: %v", stages)
	}
	for _, stage := range stages {
		active := ActiveStage(stage)
		if active == "" || StageActor(stage) == "" {
			t.Fatalf("stage %q has no active stage or actor", stage)
		}
		if !slices.Contains(stages, active) || ActiveStage(active) != active {
			t.Fatalf("stage %q resolves to %q, which is not a stable active stage", stage, active)
		}
	}
	if ActiveStage("live") != "" || slices.Contains(stages, "live") {
		t.Fatal("live must not be a dispatched stage")
	}
	// Callers receive a copy and cannot change the lifecycle.
	stages[0] = "mutated"
	if slices.Contains(Stages(), "mutated") {
		t.Fatal("Stages exposed the internal map")
	}
}
