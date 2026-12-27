package targets

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"
	"time"
)

// Improvement is one open or settled improvement for one cause.
type Improvement struct {
	Cause     string        `json:"cause"`
	Target    string        `json:"target"`
	Opened    time.Time     `json:"opened"`
	Window    time.Duration `json:"window"`
	Baseline  *float64      `json:"baseline,omitempty"`
	NextAfter time.Time     `json:"next_after"`
	Status    string        `json:"status,omitempty"`
	Settled   time.Time     `json:"settled"`
}

// Note is one message for the Lead, named by its window and delivered once.
type Note struct {
	Key    string `json:"key"`
	Window string `json:"window"`
	Text   string `json:"text"`
}

// Register is the private improvement register of one project.
type Register struct {
	Open      []Improvement `json:"open"`
	Settled   []Improvement `json:"settled"`
	Pending   []Note        `json:"pending"`
	Delivered []Note        `json:"delivered"`
}

// LoadRegister reads the register. A missing file is an empty register.
func LoadRegister(path string) (Register, error) {
	var g Register
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return g, nil
	}
	if err != nil {
		return g, err
	}
	if err = json.Unmarshal(data, &g); err != nil {
		return g, fmt.Errorf("the targets register %s is damaged: %w", path, err)
	}
	return g, nil
}

// Save replaces the register atomically with mode 0600.
func (g Register) Save(path string) error {
	if len(g.Delivered) > 200 {
		g.Delivered = g.Delivered[len(g.Delivered)-200:]
	}
	data, err := json.MarshalIndent(g, "", "  ")
	if err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err = os.WriteFile(tmp, append(data, '\n'), 0o600); err != nil {
		return err
	}
	if err = os.Rename(tmp, path); err != nil {
		os.Remove(tmp)
		return err
	}
	return nil
}

func (g *Register) note(key string, r Reading, text string) []Note {
	for _, list := range [][]Note{g.Pending, g.Delivered} {
		for _, n := range list {
			if n.Key == key {
				return nil
			}
		}
	}
	n := Note{Key: key, Window: WindowName(r), Text: "Delivery targets, window " + WindowName(r) + ": " + text}
	g.Pending = append(g.Pending, n)
	return []Note{n}
}

func find(cs []Check, name string) (Check, bool) {
	for _, c := range cs {
		if c.Name == name {
			return c, true
		}
	}
	return Check{}, false
}

func hasCause(r Reading, name string) bool {
	for _, c := range r.Causes {
		if c.Name == name {
			return true
		}
	}
	return false
}

// Step settles open improvements on a fresh equivalent window and opens at
// most one improvement for a sustained miss. It returns the new notes.
func (g *Register) Step(cur Reading, cc, pc []Check) []Note {
	var notes []Note
	var still []Improvement
	length := cur.End.Sub(cur.Start)
	for _, imp := range g.Open {
		c, ok := find(cc, imp.Target)
		fresh := length == imp.Window && !cur.Start.Before(imp.NextAfter)
		if !fresh || !ok || (c.Status != Met && c.Status != Missed) {
			// Missing data, low demand or another window length: no verdict.
			still = append(still, imp)
			continue
		}
		imp.NextAfter = cur.End
		status, text := "", ""
		switch {
		case imp.Baseline == nil:
			status, text = "cleared", fmt.Sprintf("the %s improvement for %s closed without a stored baseline; no success is claimed.", imp.Cause, imp.Target)
		case c.Status == Met:
			status, text = "verified", fmt.Sprintf("verified improvement: %s is %.2f against target %.2f after the %s fix, baseline %.2f.", imp.Target, c.Value, c.Target, imp.Cause, *imp.Baseline)
		case worse(c, *imp.Baseline):
			status, text = "regression", fmt.Sprintf("regression: %s is %.2f, worse than baseline %.2f, against target %.2f after the %s fix.", imp.Target, c.Value, *imp.Baseline, c.Target, imp.Cause)
		case !better(c, *imp.Baseline) && !hasCause(cur, imp.Cause):
			status, text = "cleared", fmt.Sprintf("the %s cause is gone but %s still misses without betterment; closed as cleared, no success is claimed.", imp.Cause, imp.Target)
		}
		if status == "" {
			still = append(still, imp)
			continue
		}
		imp.Status, imp.Settled = status, cur.End
		g.Settled = append(g.Settled, imp)
		notes = append(notes, g.note(status+":"+imp.Cause+":"+imp.Opened.UTC().Format(time.RFC3339)+":"+WindowName(cur), cur, text)...)
	}
	g.Open = still
	if len(g.Open) > 0 {
		return notes
	}
	sustained := map[string]Check{}
	for _, c := range cc {
		if p, ok := find(pc, c.Name); ok && c.Status == Missed && p.Status == Missed {
			sustained[c.Name] = c
		}
	}
	for _, cause := range cur.Causes {
		for _, name := range causeTargets[cause.Name] {
			c, ok := sustained[name]
			if !ok {
				continue
			}
			prev, _ := find(pc, name)
			base := c.Value
			g.Open = append(g.Open, Improvement{Cause: cause.Name, Target: name, Opened: cur.End, Window: length, Baseline: &base, NextAfter: cur.End})
			text := fmt.Sprintf("%s missed with real demand in two equivalent windows, %.2f against target %.2f, previous window %.2f. Largest actionable bottleneck: %s. Fix this one cause; a fresh window of the same length is then compared with this baseline. %s",
				name, c.Value, c.Target, prev.Value, describe(cause), strings.TrimSpace(rules))
			return append(notes, g.note("open:"+cause.Name+":"+WindowName(cur), cur, text)...)
		}
	}
	return notes
}

func worse(c Check, base float64) bool {
	if c.Lower {
		return c.Value > base
	}
	return c.Value < base
}

func better(c Check, base float64) bool {
	if c.Lower {
		return c.Value < base
	}
	return c.Value > base
}
