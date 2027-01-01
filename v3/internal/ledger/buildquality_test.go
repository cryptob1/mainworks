package ledger

import (
	"math"
	"testing"
	"time"
)

func TestBuildQuality(t *testing.T) {
	now := time.Date(2027, 1, 1, 12, 0, 0, 0, time.UTC)
	old := now.Add(-48 * time.Hour)
	events := []Event{
		{Actor: "Builder", Action: "passed", At: old},
		{Actor: "Code Reviewer", Action: "failed", At: old},
		{Actor: "Builder", Action: "passed", At: now},
		{Actor: "Builder", Action: "retry", At: now},
		{Actor: "Test Runner", Action: "failed", At: now},
		{Actor: "Code Reviewer", Action: "passed", At: now},
		{Actor: "Builder", Action: "passed", At: now},
		{Actor: "Code Reviewer", Action: "early-rejected", At: now},
		{Actor: "Code Reviewer", Action: "assigned", At: now},
	}
	q := MeasureBuilds(events, now)
	check := func(name string, got BuildWindow, builds, reviews, rejections int, perBuild, rate float64) {
		t.Helper()
		if got.Builds != builds || got.Reviews != reviews || got.Rejections != rejections ||
			math.Abs(got.RejectionsPerBuild-perBuild) > 1e-9 || math.Abs(got.ReviewRejectionRate-rate) > 1e-9 {
			t.Fatalf("%s: %+v", name, got)
		}
	}
	check("all", q.All, 3, 3, 2, 2.0/3, 2.0/3)
	check("day", q.Day, 2, 2, 1, 0.5, 0.5)
	empty := MeasureBuilds(nil, now)
	check("empty", empty.All, 0, 0, 0, 0, 0)
}
