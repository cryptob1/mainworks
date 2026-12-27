package targets

import (
	"slices"
	"strings"
	"testing"
	"time"

	"mainworks.local/v3/internal/ledger"
)

var base = time.Date(2026, 1, 5, 12, 0, 0, 0, time.UTC)

// gen records n items in the hour after start; the first failing items fail
// review once before their live check passes.
func gen(seq *int64, start time.Time, first int64, n, failing int) []ledger.Event {
	var out []ledger.Event
	add := func(id int64, after time.Duration, action, stage string) {
		*seq++
		out = append(out, ledger.Event{ID: *seq, WorkID: id, At: start.Add(after), Actor: "Coordinator", Action: action, Stage: stage})
	}
	for i := range n {
		id := first + int64(i)
		add(id, 5*time.Minute, "assigned", "review")
		if i < failing {
			add(id, 10*time.Minute, "failed", "rework")
			add(id, 20*time.Minute, "assigned", "building")
			add(id, 40*time.Minute, "passed", "live")
		} else {
			add(id, 15*time.Minute, "passed", "live")
		}
	}
	return out
}

func step(g *Register, ev []ledger.Event, at time.Time) []Note {
	cur, prev := Measure(ev, at.Add(-time.Hour), at), Measure(ev, at.Add(-2*time.Hour), at.Add(-time.Hour))
	return g.Step(cur, Judge(Defaults(), cur, Observation{}), Judge(Defaults(), prev, Observation{}))
}

func TestIdleLowDemandAndMissingData(t *testing.T) {
	idle := Measure(nil, base.Add(-time.Hour), base)
	zero := 0
	checks := Judge(Defaults(), idle, Observation{CriticalEscapes: &zero})
	for _, c := range checks {
		if c.Status == Met || c.Status == Missed {
			t.Errorf("idle window judged %s as %s", c.Name, c.Status)
		}
	}
	if checks[6].Status != Idle || checks[7].Status != Unavailable || checks[8].Status != Unavailable {
		t.Errorf("observations in an idle window: %+v", checks[6:])
	}
	var seq int64
	var g Register
	if notes := step(&g, append(gen(&seq, base.Add(-2*time.Hour), 1, 2, 2), gen(&seq, base.Add(-time.Hour), 11, 2, 2)...), base); len(notes) != 0 || len(g.Open) != 0 {
		t.Fatalf("low demand opened an improvement: %+v", g)
	}
	if notes := step(&g, nil, base); len(notes) != 0 || len(g.Open) != 0 {
		t.Fatal("idle windows opened an improvement")
	}
	seeded, detected := 4, 3
	partial := Judge(Defaults(), idle, Observation{SeededDefects: &seeded})
	if partial[7].Status != Unavailable {
		t.Error("seeded defects without detections must stay unavailable")
	}
	busy := Measure(gen(&seq, base.Add(-time.Hour), 21, 6, 0), base.Add(-time.Hour), base)
	if c := Judge(Defaults(), busy, Observation{SeededDefects: &seeded, DetectedDefects: &detected})[7]; c.Status != Missed || c.Value != 75 {
		t.Errorf("seeded defects: %+v", c)
	}
}

func TestDuplicateEventsCountOnce(t *testing.T) {
	var ev []ledger.Event
	for i, a := range [][2]string{{"assigned", "building"}, {"passed", "merged"}, {"passed", "merged"}, {"passed", "live"}, {"passed", "live"}} {
		ev = append(ev, ledger.Event{ID: int64(i + 1), WorkID: 7, At: base.Add(time.Duration(i-10) * time.Minute), Action: a[0], Stage: a[1]})
	}
	r := Measure(ev, base.Add(-time.Hour), base)
	if r.Merged != 1 || r.Live != 1 || r.FirstPass != 1 || r.Cohort != 1 || len(r.ClaimToLive) != 1 {
		t.Fatalf("duplicates counted twice: %+v", r)
	}
}

func TestSustainedMissVerificationAndRegression(t *testing.T) {
	var seq int64
	ev := append(gen(&seq, base.Add(-2*time.Hour), 1, 6, 4), gen(&seq, base.Add(-time.Hour), 101, 6, 4)...)
	var g Register
	notes := step(&g, ev, base)
	if len(g.Open) != 1 || g.Open[0].Cause != CodeFailure || g.Open[0].Target != "firstPassRate" || len(notes) != 1 ||
		!strings.Contains(notes[0].Text, "#101") || !strings.Contains(notes[0].Text, "stage review") {
		t.Fatalf("no improvement opened: %+v %+v", g, notes)
	}
	// Repeated passes and a later window without data add nothing.
	if again := step(&g, ev, base); len(again) != 0 || len(g.Open) != 1 || len(g.Pending) != 1 {
		t.Fatalf("duplicate improvement: %+v", g)
	}
	if empty := step(&g, ev, base.Add(time.Hour)); len(empty) != 0 || len(g.Open) != 1 {
		t.Fatalf("verdict on a window without data: %+v", g)
	}
	fresh := func(failing int) (Register, []Note) {
		var g Register
		step(&g, ev, base)
		notes := step(&g, append(slices.Clone(ev), gen(&seq, base, 201, 6, failing)...), base.Add(time.Hour))
		return g, notes
	}
	g, notes = fresh(0)
	if len(notes) != 1 || !strings.Contains(notes[0].Text, "verified improvement") || len(g.Open) != 0 || g.Settled[0].Status != "verified" {
		t.Fatalf("verified improvement: %+v %+v", g, notes)
	}
	g, notes = fresh(6)
	if len(notes) == 0 || !strings.Contains(notes[0].Text, "regression") || g.Settled[0].Status != "regression" {
		t.Fatalf("regression: %+v %+v", g, notes)
	}
}

func TestParseAndObservations(t *testing.T) {
	for _, body := range []string{`{"mergedPerHour":-1}`, `{"firstPassRate":1.5}`, `{"Unknown":1}`, `{"performance":{"targets":{"attentionRate":2}}}`, `[]`} {
		if _, err := Parse([]byte(body)); err == nil {
			t.Errorf("accepted %s", body)
		}
	}
	tg, err := Parse([]byte(`{"featureMap":[],"performance":{"benchmarkGoals":["x"],"targets":{"livePerHour":3}}}`))
	if err != nil || tg.LivePerHour != 3 || tg.MergedPerHour != 10 {
		t.Fatalf("project file: %+v %v", tg, err)
	}
	if tg, err = ParseProject([]byte(`{"featureMap":[]}`)); err != nil || tg != Defaults() {
		t.Fatalf("project without targets: %+v %v", tg, err)
	}
	neg, two, one := -1, 2, 1
	if err := (Observation{ReferenceRuns: &neg}).Validate(); err == nil || !strings.Contains(err.Error(), "referenceRuns") {
		t.Errorf("negative runs: %v", err)
	}
	if err := (Observation{SeededDefects: &one, DetectedDefects: &two}).Validate(); err == nil {
		t.Error("more detected than seeded defects accepted")
	}
}
