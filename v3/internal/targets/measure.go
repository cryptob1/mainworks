package targets

import (
	"fmt"
	"slices"
	"sort"
	"strings"
	"time"

	"mainworks.local/v3/internal/ledger"
)

// MinSamples is the real demand a figure needs before it counts.
const MinSamples = 5

// Statuses of one check. Only met and missed are verdicts.
const (
	Met         = "met"
	Missed      = "missed"
	Idle        = "idle"
	LowDemand   = "low-demand"
	Unavailable = "unavailable"
)

// Causes the Lead can act on, read only from explicit ledger actions.
const (
	Hold         = "hold"
	BaseMovement = "base movement"
	CodeFailure  = "code failure"
	InfraRetry   = "infrastructure retry"
)

// causeTargets lists, in order, the targets each cause can move.
var causeTargets = map[string][]string{
	Hold:         {"attentionRate", "firstPassRate", "claimToLiveMinutes"},
	BaseMovement: {"firstPassRate", "claimToLiveMinutes"},
	CodeFailure:  {"firstPassRate", "claimToLiveMinutes"},
	InfraRetry:   {"retriesPerItem", "firstPassRate", "claimToLiveMinutes"},
}

const rules = "Targets never authorize spending: no paid calls, capacity changes, relaxed gates or skipped review. Do not invent work to hit a number.\n"

// Cause aggregates one bottleneck with its stage wait, items and samples.
type Cause struct {
	Name         string        `json:"name"`
	Samples      int           `json:"samples"`
	Items        []int64       `json:"items"`
	Wait         time.Duration `json:"wait"`
	Longest      time.Duration `json:"longest"`
	LongestStage string        `json:"longest_stage"`
}

// Reading counts distinct items in the half-open window (Start, End].
type Reading struct {
	Start, End time.Time

	Events, Active, Merged, Live, FirstPass, Cohort, Retries, Attention int

	ClaimToLive []float64
	Causes      []Cause
}

func causeOf(e ledger.Event) string {
	switch {
	case e.Action == "attention" || e.Verdict == "blocked":
		return Hold
	case e.Action == "base-moved" || e.Action == "conflict":
		return BaseMovement
	case e.Action == "failed":
		return CodeFailure
	case e.Action == "retry" || e.Action == "recovered":
		return InfraRetry
	}
	return ""
}

// Measure reads one window from the full history of the items in events,
// ordered by event id. Each item counts once however often it repeats.
func Measure(events []ledger.Event, start, end time.Time) Reading {
	r := Reading{Start: start, End: end}
	in := func(t time.Time) bool { return t.After(start) && !t.After(end) }
	items := map[int64][]ledger.Event{}
	var order []int64
	for _, e := range events {
		if _, ok := items[e.WorkID]; !ok {
			order = append(order, e.WorkID)
		}
		items[e.WorkID] = append(items[e.WorkID], e)
	}
	causes := map[string]*Cause{}
	for _, id := range order {
		es := items[id]
		var first, live time.Time
		active, merged, disrupted, attention, retries := false, false, false, false, 0
		for i, e := range es {
			if e.Action == "assigned" && first.IsZero() {
				first = e.At
			}
			if e.At.After(end) {
				continue
			}
			switch e.Action {
			case "failed", "retry", "recovered", "base-moved", "attention", "conflict":
				disrupted = true
			case "attention-resolved":
				attention = true
			}
			if (e.Action == "retry" || e.Action == "recovered") && e.Verdict != "blocked" {
				retries++
			}
			if !in(e.At) {
				continue
			}
			active = true
			r.Events++
			if e.Action == "passed" && e.Stage == "merged" {
				merged = true
			}
			if e.Action == "passed" && e.Stage == "live" && live.IsZero() {
				live = e.At
			}
			name := causeOf(e)
			if name == "" {
				continue
			}
			c := causes[name]
			if c == nil {
				c = &Cause{Name: name}
				causes[name] = c
			}
			c.Samples++
			if !slices.Contains(c.Items, id) {
				c.Items = append(c.Items, id)
			}
			// The ledger stores the destination stage, so the stage the
			// item waited in comes from its previous event.
			var wait time.Duration
			stage := e.Stage
			if i > 0 {
				wait, stage = e.At.Sub(es[i-1].At), es[i-1].Stage
				if a := ledger.ActiveStage(stage); a != "" {
					stage = a
				}
			}
			c.Wait += wait
			if wait > c.Longest || c.LongestStage == "" {
				c.Longest, c.LongestStage = wait, stage
			}
		}
		if active {
			r.Active++
		}
		if merged {
			r.Merged++
		}
		if !live.IsZero() {
			r.Live++
			if !disrupted {
				r.FirstPass++
			}
			if !first.IsZero() && !first.After(live) {
				r.ClaimToLive = append(r.ClaimToLive, live.Sub(first).Minutes())
			}
		}
		if in(first) {
			r.Cohort++
			r.Retries += retries
			if attention {
				r.Attention++
			}
		}
	}
	for _, c := range causes {
		r.Causes = append(r.Causes, *c)
	}
	sort.Slice(r.Causes, func(i, j int) bool {
		a, b := r.Causes[i], r.Causes[j]
		if a.Wait != b.Wait {
			return a.Wait > b.Wait
		}
		if a.Samples != b.Samples {
			return a.Samples > b.Samples
		}
		return a.Name < b.Name
	})
	return r
}

// Check is one target judged on one window.
type Check struct {
	Name, Status  string
	Value, Target float64
	Samples       int
	Lower         bool
}

// Judge compares a reading with the targets. An idle window or low demand
// is never a verdict, and an unrecorded observation is unavailable.
func Judge(t Targets, r Reading, o Observation) []Check {
	hours := r.End.Sub(r.Start).Hours()
	if hours <= 0 {
		hours = 1
	}
	ratio := func(n, d int) float64 {
		if d == 0 {
			return 0
		}
		return float64(n) / float64(d)
	}
	checks := []Check{
		{Name: "mergedPerHour", Value: float64(r.Merged) / hours, Target: t.MergedPerHour, Samples: r.Active},
		{Name: "livePerHour", Value: float64(r.Live) / hours, Target: t.LivePerHour, Samples: r.Active},
		{Name: "firstPassRate", Value: ratio(r.FirstPass, r.Live), Target: t.FirstPassRate, Samples: r.Live},
		{Name: "retriesPerItem", Value: ratio(r.Retries, r.Cohort), Target: t.MaxRetriesPerItem, Samples: r.Cohort, Lower: true},
		{Name: "claimToLiveMinutes", Value: median(r.ClaimToLive), Target: t.MaxMedianClaimToLiveMinutes, Samples: len(r.ClaimToLive), Lower: true},
		{Name: "attentionRate", Value: ratio(r.Attention, r.Cohort), Target: t.MaxAttentionRate, Samples: r.Cohort, Lower: true},
	}
	for i := range checks {
		switch {
		case r.Events == 0:
			checks[i].Status = Idle
		case checks[i].Samples < MinSamples:
			checks[i].Status = LowDemand
		default:
			checks[i].Status = verdict(checks[i])
		}
	}
	seeded := o.SeededDefects != nil && o.DetectedDefects != nil && *o.SeededDefects > 0
	runs := o.ReferenceRuns != nil && o.ReferenceCents != nil && *o.ReferenceRuns > 0
	var pct, cents float64
	if seeded {
		pct = 100 * val(o.DetectedDefects) / val(o.SeededDefects)
	}
	if runs {
		cents = val(o.ReferenceCents) / val(o.ReferenceRuns)
	}
	for _, c := range []Check{
		{Name: "maxCriticalEscapes", Status: avail(o.CriticalEscapes != nil), Value: val(o.CriticalEscapes), Target: t.MaxCriticalEscapes, Samples: 1, Lower: true},
		{Name: "minSeededDefectsPct", Status: avail(seeded), Value: pct, Target: t.MinSeededDefectsPct, Samples: int(val(o.SeededDefects))},
		{Name: "maxReferenceCents", Status: avail(runs), Value: cents, Target: t.MaxReferenceCents, Samples: int(val(o.ReferenceRuns)), Lower: true},
	} {
		switch {
		case c.Status == Unavailable:
		case r.Events == 0:
			c.Status = Idle
		default:
			c.Status = verdict(c)
		}
		checks = append(checks, c)
	}
	return checks
}

func avail(ok bool) string {
	if ok {
		return ""
	}
	return Unavailable
}

func verdict(c Check) string {
	met := c.Value >= c.Target
	if c.Lower {
		met = c.Value <= c.Target
		if c.Name == "attentionRate" && c.Target > 0 {
			met = c.Value < c.Target
		}
	}
	if met {
		return Met
	}
	return Missed
}

func val(p *int) float64 {
	if p == nil {
		return 0
	}
	return float64(*p)
}

func median(v []float64) float64 {
	if len(v) == 0 {
		return 0
	}
	s := slices.Clone(v)
	slices.Sort(s)
	n := len(s)
	if n%2 == 1 {
		return s[n/2]
	}
	return (s[n/2-1] + s[n/2]) / 2
}

// WindowName names a window by its UTC bounds.
func WindowName(r Reading) string {
	return r.Start.UTC().Format(time.RFC3339) + "/" + r.End.UTC().Format(time.RFC3339)
}

func describe(c Cause) string {
	items, more := c.Items, ""
	if len(items) > 10 {
		items, more = items[:10], fmt.Sprintf(" and %d more", len(items)-10)
	}
	ids := make([]string, len(items))
	for i, id := range items {
		ids[i] = fmt.Sprintf("#%d", id)
	}
	return fmt.Sprintf("%s, %d samples on %d items, total stage wait %s, longest %s at stage %s, items %s%s",
		c.Name, c.Samples, len(c.Items), c.Wait.Round(time.Second), c.Longest.Round(time.Second), c.LongestStage, strings.Join(ids, ", "), more)
}

// Guidance is the plain report of one reading for the operator and the Lead.
func Guidance(r Reading, cur, prev []Check) string {
	var b strings.Builder
	fmt.Fprintf(&b, "Delivery targets, window %s: %d events on %d items.\n", WindowName(r), r.Events, r.Active)
	for i, c := range cur {
		fmt.Fprintf(&b, "- %s: %s", c.Name, c.Status)
		if c.Status == Met || c.Status == Missed {
			fmt.Fprintf(&b, ", %.2f against %.2f", c.Value, c.Target)
		}
		if i < len(prev) {
			fmt.Fprintf(&b, ", previous window %s", prev[i].Status)
		}
		fmt.Fprintf(&b, " (samples %d)\n", c.Samples)
	}
	if r.Events == 0 {
		b.WriteString("Idle window: no verdict and no improvement.\n")
	}
	for _, c := range r.Causes {
		b.WriteString("- cause " + describe(c) + "\n")
	}
	b.WriteString(rules)
	return b.String()
}
