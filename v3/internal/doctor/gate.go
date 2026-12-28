package doctor

import (
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"

	"mainworks.local/v3/internal/diagnose"
	"mainworks.local/v3/internal/ledger"
)

// GateIncident contains only bounded identifiers from the producer's failure
// envelope. Never copy a command, assertion value or output tail into inspect.
type GateIncident struct {
	Case      string `json:"case"`
	Step      string `json:"step"`
	Signature string `json:"signature"`
	Failures  int    `json:"failures"`
	Repair    int64  `json:"repair,omitempty"`
	Owner     string `json:"owner"`
	Status    string `json:"status"`
	Latest    time.Time `json:"-"`
	Events    map[int64]int64 `json:"-"`
}

func (g GateIncident) Label() string {
	return fmt.Sprintf("e2e:%s step %s %s", g.Case, g.Step, g.Signature)
}

func (g GateIncident) Goal() string { return "Doctor gate repair " + g.Label() }

// Match the installed candidate gate's single failed case and its immediately
// following diagnostic. The step name must identify a check and criterion.
// A quoted report in a passing test, progress line or output tail is inert.
var gateReport = regexp.MustCompile(`(?m)^Candidate gate failed e2e:([a-z][a-z0-9_.-]{0,62})\r?\n  e2e:([a-z][a-z0-9_.-]{0,62}): failed at step ([1-9][0-9]{0,3}) ([a-z][a-z0-9_.-]{1,62} AC-[1-9][0-9]{0,5}): ([^\r\n]+)`)

func gateFailure(e ledger.Event, stage string) *GateIncident {
	if e.Actor != "Validator" || stage != "validation" || e.Action != "failed" || !strings.Contains(e.Detail, "Candidate gate failed ") {
		return nil
	}
	text := diagnose.FailureEvidence(e.Detail)
	m := gateReport.FindStringSubmatch(text)
	if m == nil || m[1] != m[2] || strings.Count(text, "Candidate gate failed ") != 1 || strings.Contains(text, "Candidate gate passed ") {
		return nil
	}
	g := &GateIncident{Case: m[1], Step: m[3], Signature: m[4], Status: "unlinked", Owner: "Doctor", Events: map[int64]int64{}}
	if f := diagnose.Parse(e.Actor, m[5]); f.Infrastructure != "" || f.Kind == diagnose.Timeout || strings.Contains(m[5], "did not finish within") {
		g.Status, g.Owner = "environment", "operator"
	}
	return g
}

type gateGroup struct {
	gate *GateIncident
	seen map[int64]bool
}

func gateIncidents(st ledger.State, now time.Time) ([]Incident, map[int64]bool) {
	groups := map[string]*gateGroup{}
	assigned := map[int64]string{}
	current := map[int64]*gateGroup{}
	latest := map[int64]ledger.Event{}
	for _, e := range st.Events {
		if supervisory(e.Action) {
			continue
		}
		id := e.WorkID
		latest[id] = e
		delete(current, id)
		if e.Action == "assigned" || e.Action == "recovered" {
			assigned[id] = e.Stage
			continue
		}
		g := gateFailure(e, assigned[id])
		delete(assigned, id)
		if g == nil {
			continue
		}
		k := g.Label()
		group := groups[k]
		if group == nil {
			group = &gateGroup{g, map[int64]bool{}}
			groups[k] = group
		}
		group.seen[id] = true
		group.gate.Failures++
		if e.At.After(group.gate.Latest) {
			group.gate.Latest = e.At
		}
		if g.Status == "environment" {
			group.gate.Status, group.gate.Owner = g.Status, g.Owner
		}
		current[id] = group
	}
	covered := map[int64]bool{}
	byKey := map[string]*Incident{}
	var order []string
	for _, w := range st.Work {
		group := current[w.ID]
		if group == nil || w.Stage != "rework" || w.Owner != "" || w.Expires != nil || w.Waiting != "" || w.Attention != "" || w.RetryAt != nil && w.RetryAt.After(now) {
			continue
		}
		g := group.gate
		if len(group.seen) < 2 && w.Failures < 2 {
			continue
		}
		key := "Validator|validation|candidate-gate|" + st.DoctorScope + "|" + g.Label()
		inc := byKey[key]
		if inc == nil {
			inc = &Incident{Key: key, Trigger: TriggerRecurring, Actor: "Validator", Stage: "validation", Cause: "candidate-gate|" + g.Label(), Gate: g}
			byKey[key] = inc
			order = append(order, key)
		}
		covered[w.ID] = true
		g.Events[w.ID] = latest[w.ID].ID
		inc.Affected = append(inc.Affected, w.ID)
		if inc.Primary.ID == 0 || w.ID < inc.Primary.ID {
			inc.Primary, inc.Epoch, inc.Revision = w, w.Epoch, latest[w.ID].Revision
		}
	}
	var out []Incident
	for _, key := range order {
		inc := byKey[key]
		slices.Sort(inc.Affected)
		inc.Gate.findRepair(st)
		out = append(out, *inc)
	}
	return out, covered
}

func (g *GateIncident) findRepair(st ledger.State) {
	if g.Status == "environment" {
		return
	}
	label := strings.TrimPrefix(g.Label(), "e2e:")
	for _, w := range st.Work {
		title := strings.TrimSpace(w.Title)
		if w.Goal != g.Goal() && title != "Repair "+label && title != "Fix "+label && title != "Repair "+g.Label() && title != "Fix "+g.Label() {
			continue
		}
		if g.Repair != 0 || g.Events[w.ID] != 0 {
			g.Repair, g.Owner, g.Status = 0, "operator", "ambiguous"
			return
		}
		g.Repair, g.Owner, g.Status = w.ID, w.Owner, w.Stage
		if g.Owner == "" {
			g.Owner = ledger.StageActor(w.Stage)
		}
		if w.Parked() || w.Held() || w.Stage == "archived" {
			g.Owner, g.Status = "operator", "blocked"
		}
		if w.Stage == "live" {
			g.Owner, g.Status = "operator", "stale"
			for _, e := range st.Events {
				if e.WorkID == w.ID && e.Actor == "Validator" && e.Action == "passed" && e.Stage == "live" && w.Candidate != "" && e.Revision == w.Candidate && e.At.After(g.Latest) {
					g.Owner, g.Status = "Doctor", "live"
				}
			}
		}
	}
}
