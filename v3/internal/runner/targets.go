package runner

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"syscall"
	"time"

	"mainworks.local/v3/internal/ledger"
	"mainworks.local/v3/internal/targets"
)

// Delivery targets ride the Lead follow-up loop. Each pass reads the ledger,
// judges the last day against the previous one and appends new register
// notes to the shared decisions file the follow-up already receives. No
// credentials travel and no model is called. See docs/targets.md.

// targetsWindow is the rolling window of the loop.
const targetsWindow = 24 * time.Hour

// TargetsRun is one reading. Wait blocks on a busy register instead of
// skipping it. Only the loop delivers notes to the Lead.
type TargetsRun struct {
	Now               time.Time
	Window            time.Duration
	Targets           *targets.Targets
	Current, Previous targets.Observation
	Wait              bool
	deliver           bool
}

// TargetsResult is the report and the register state after one reading.
type TargetsResult struct {
	Guidance string
	Notes    []targets.Note
	Register string
	Pending  int
}

// LoadTargets reads the configured targets: the shared defaults overlaid
// with performance.targets of MW_FEATURE_MAP, or an explicit file.
func (p Project) LoadTargets() (targets.Targets, error) {
	path := p.DeliveryTargets
	if path == "" || path == "default" {
		if path = os.Getenv("MW_FEATURE_MAP"); path == "" {
			return targets.Defaults(), nil
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return targets.Targets{}, err
		}
		return targets.ParseProject(data)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return targets.Targets{}, err
	}
	return targets.Parse(data)
}

// JudgeTargets reads the ledger and records the reading in the register.
func (p Project) JudgeTargets(ctx context.Context, s *ledger.Store, run TargetsRun) (TargetsResult, error) {
	if run.Window <= 0 {
		run.Window = targetsWindow
	}
	if run.Now.IsZero() {
		run.Now = time.Now()
	}
	events, err := s.TargetSamples(ctx, run.Now.Add(-2*run.Window))
	if err != nil {
		return TargetsResult{}, err
	}
	return p.judgeEvents(events, run)
}

// DeliverTargets is one loop pass. A register another process holds is
// skipped until the next pass.
func (p Project) DeliverTargets(ctx context.Context, s *ledger.Store) error {
	_, err := p.JudgeTargets(ctx, s, TargetsRun{deliver: true})
	if err != nil && !errors.Is(err, syscall.EWOULDBLOCK) {
		return fmt.Errorf("delivery targets: %w", err)
	}
	return nil
}

func (p Project) judgeEvents(events []ledger.Event, run TargetsRun) (TargetsResult, error) {
	var res TargetsResult
	var t targets.Targets
	if run.Targets != nil {
		t = *run.Targets
	} else if loaded, err := p.LoadTargets(); err != nil {
		return res, err
	} else {
		t = loaded
	}
	cur := targets.Measure(events, run.Now.Add(-run.Window), run.Now)
	prev := targets.Measure(events, run.Now.Add(-2*run.Window), run.Now.Add(-run.Window))
	cc, pc := targets.Judge(t, cur, run.Current), targets.Judge(t, prev, run.Previous)
	res.Guidance = targets.Guidance(cur, cc, pc)
	if err := p.ensureLeadDir(); err != nil {
		return res, err
	}
	flags := syscall.LOCK_NB
	if run.Wait {
		flags = 0
	}
	lock, err := fileLock(filepath.Join(p.LeadDir, "targets.lock"), flags)
	if err != nil {
		return res, err
	}
	defer lock.Close()
	res.Register = filepath.Join(p.LeadDir, "targets-improvements.json")
	reg, err := targets.LoadRegister(res.Register)
	if err != nil {
		return res, err
	}
	res.Notes = reg.Step(cur, cc, pc)
	if run.deliver && len(reg.Pending) > 0 {
		texts := make([]string, len(reg.Pending))
		for i, n := range reg.Pending {
			texts[i] = n.Text
		}
		if err = p.appendLeadDecisions(texts, run.Now); err != nil {
			return res, err
		}
		reg.Delivered, reg.Pending = append(reg.Delivered, reg.Pending...), nil
	}
	res.Pending = len(reg.Pending)
	return res, reg.Save(res.Register)
}

// ensureLeadDir creates the private Lead directory for a fresh headless
// project and refuses one other users can read.
func (p Project) ensureLeadDir() error {
	if p.LeadDir == "" {
		return errors.New("set MW_PROJECT or MW_LEAD_DIR so delivery targets have a private Lead directory")
	}
	if err := os.MkdirAll(p.LeadDir, 0o700); err != nil {
		return err
	}
	info, err := os.Lstat(p.LeadDir)
	if err != nil {
		return err
	}
	if !info.IsDir() || info.Mode().Perm()&0o077 != 0 {
		return fmt.Errorf("the Lead directory %s must be a private directory (chmod 700)", p.LeadDir)
	}
	return nil
}

// LockLeadShared serializes every update of the shared decisions file: the
// Lead conversation and this loop, so neither loses the other's entries.
func (p Project) LockLeadShared() (*os.File, error) {
	if err := p.ensureLeadDir(); err != nil {
		return nil, err
	}
	return fileLock(filepath.Join(p.LeadDir, "decisions.lock"), 0)
}

// appendLeadDecisions appends decisions once each, keeping every other entry.
func (p Project) appendLeadDecisions(texts []string, now time.Time) error {
	lock, err := p.LockLeadShared()
	if err != nil {
		return err
	}
	defer lock.Close()
	return p.appendLockedDecisions(texts, now)
}

// Callers hold decisions.lock, including nonblocking maintenance passes.
func (p Project) appendLockedDecisions(texts []string, now time.Time) error {
	path := p.LeadDecisionsFile()
	doc := map[string]json.RawMessage{}
	data, err := os.ReadFile(path)
	if err != nil && !os.IsNotExist(err) {
		return err
	}
	var list []json.RawMessage
	if err == nil {
		if json.Unmarshal(data, &doc) != nil || doc == nil || doc["decisions"] != nil && json.Unmarshal(doc["decisions"], &list) != nil {
			return errors.New("the shared Lead decisions file is damaged")
		}
	}
	seen := map[string]bool{}
	for _, raw := range list {
		var d struct {
			Text string `json:"text"`
		}
		if json.Unmarshal(raw, &d) == nil {
			seen[d.Text] = true
		}
	}
	for _, text := range texts {
		if seen[text] {
			continue
		}
		seen[text] = true
		raw, err := json.Marshal(map[string]any{"at": now.UTC(), "text": text})
		if err != nil {
			return err
		}
		list = append(list, raw)
	}
	if list == nil {
		list = []json.RawMessage{}
	}
	if doc["decisions"], err = json.Marshal(list); err != nil {
		return err
	}
	if _, ok := doc["goals"]; !ok {
		doc["goals"] = json.RawMessage("[]")
	}
	out, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err = os.WriteFile(tmp, append(out, '\n'), 0o600); err != nil {
		return err
	}
	if err = os.Rename(tmp, path); err != nil {
		os.Remove(tmp)
		return err
	}
	return nil
}
