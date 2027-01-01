package ledger

import (
	"strings"
	"time"
)

// BuildWindow counts Builder submissions and Code Reviewer verdicts.
// RejectionsPerBuild is the review rejections per accepted Builder
// submission, the measure for the Builder self-check (docs/operations.md).
type BuildWindow struct {
	Builds              int     `json:"builds"`
	Reviews             int     `json:"reviews"`
	Rejections          int     `json:"rejections"`
	RejectionsPerBuild  float64 `json:"rejections_per_build"`
	ReviewRejectionRate float64 `json:"review_rejection_rate"`
}

// BuildQuality reports the windows mw state shows under builds.
type BuildQuality struct {
	All BuildWindow `json:"all"`
	Day BuildWindow `json:"last_24h"`
}

// MeasureBuilds counts from the recorded events only. A build is a passed
// Builder assignment; a rejection is a failed Code Reviewer verdict,
// including an early review rejection.
func MeasureBuilds(events []Event, now time.Time) BuildQuality {
	var q BuildQuality
	since := now.Add(-24 * time.Hour)
	for _, e := range events {
		windows := []*BuildWindow{&q.All}
		if !e.At.Before(since) {
			windows = append(windows, &q.Day)
		}
		for _, w := range windows {
			switch {
			case e.Actor == "Builder" && e.Action == "passed":
				w.Builds++
			case e.Actor == "Code Reviewer" && (e.Action == "failed" || strings.HasPrefix(e.Action, "early-reject")):
				w.Reviews++
				w.Rejections++
			case e.Actor == "Code Reviewer" && (e.Action == "passed" || e.Action == "early-approved"):
				w.Reviews++
			}
		}
	}
	for _, w := range []*BuildWindow{&q.All, &q.Day} {
		if w.Builds > 0 {
			w.RejectionsPerBuild = float64(w.Rejections) / float64(w.Builds)
		}
		if w.Reviews > 0 {
			w.ReviewRejectionRate = float64(w.Rejections) / float64(w.Reviews)
		}
	}
	return q
}
