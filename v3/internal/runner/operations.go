package runner

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"

	"mainworks.local/v3/internal/job"
	"mainworks.local/v3/internal/ledger"
)

// Each host runs the same loop against shared PostgreSQL and Git storage.
// A worker only takes work it can execute. Slot locks span project processes.
type Machine struct {
	Stages   []string
	Slots    int
	Disabled bool
}

func (p Project) machine(host, stage string) (*os.File, error) {
	data, err := os.ReadFile(p.Machines)
	if err != nil {
		return nil, err
	}
	var machines map[string]Machine
	if err = json.Unmarshal(data, &machines); err != nil {
		return nil, err
	}
	m := machines[host]
	stage = ledger.ActiveStage(stage)
	if m.Disabled || m.Slots < 1 || !slices.Contains(m.Stages, stage) {
		return nil, ledger.ErrBusy
	}
	dir := p.Machines + ".slots"
	if err = os.MkdirAll(dir, 0700); err != nil {
		return nil, err
	}
	slot, err := reserveSlot(dir, host, m.Slots)
	if slot == nil && err == nil {
		err = ledger.ErrBusy
	}
	return slot, err
}

// RefreshAccounts runs AccountProbe with the same validation, shared lock,
// 30-second coalescing and expiry limits as an assignment attempt. Without a
// probe it does nothing.
func (p Project) RefreshAccounts(ctx context.Context) error {
	if p.AccountProbe == "" {
		return nil
	}
	return p.refresh(ctx)
}

// A provider adapter returns the whole registry. Never replace a valid
// observation with partial output from a failed or timed out probe.
func (p Project) refresh(ctx context.Context) error {
	dir := filepath.Dir(p.Registry)
	lock, err := reserveSlot(dir, ".refresh", 1)
	if err != nil || lock == nil {
		return err
	}
	defer lock.Close()
	if info, e := os.Stat(p.Registry); e == nil && time.Since(info.ModTime()) < 30*time.Second {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, p.AccountProbe)
	cmd.Env = []string{"PATH=/usr/local/bin:/usr/bin:/bin", "HOME=" + os.Getenv("HOME")}
	f, err := os.CreateTemp(dir, ".registry-")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	cmd.Stdout = f
	err = job.Run(cmd)
	if e := f.Close(); err != nil || e != nil {
		return errors.New("provider probe failed")
	}
	next := p
	next.Registry = f.Name()
	rows, err := next.Accounts()
	if err != nil || rows == nil {
		return errors.New("invalid provider response")
	}
	for alias, a := range rows {
		if !accountAlias.MatchString(alias) || a.ValidUntil.After(time.Now().Add(15*time.Minute)) || !a.validBudget() {
			return errors.New("invalid provider account or expiration")
		}
	}
	return os.Rename(f.Name(), p.Registry)
}

func (a Account) validBudget() bool {
	return (a.DailyCents == 0 && a.MaxCents == 0) || (a.DailyCents >= a.MaxCents && a.MaxCents > 0)
}

// Debit the full per-launch ceiling up front, including interrupted jobs.
// The trusted provider wrapper must enforce MW_MAX_CENTS at the provider.
func (p Project) budget(name string, a Account, debit bool) (bool, error) {
	if !a.validBudget() {
		return false, nil
	}
	if a.DailyCents == 0 {
		return true, nil
	}
	dir := filepath.Dir(p.Registry)
	lock, err := fileLock(filepath.Join(dir, ".budget-"+name+".lock"), 0)
	if err != nil {
		return false, err
	}
	defer lock.Close()
	path := filepath.Join(dir, fmt.Sprintf("spent-%s-%s.json", name, time.Now().UTC().Format("2006-01-02")))
	var spent int64
	raw, err := os.ReadFile(path)
	if err == nil {
		if json.Unmarshal(raw, &spent) != nil || spent < 0 {
			return false, errors.New("invalid account spend record")
		}
	} else if !os.IsNotExist(err) {
		return false, err
	}
	if spent > a.DailyCents-a.MaxCents {
		return false, nil
	}
	if !debit {
		return true, nil
	}
	f, err := os.CreateTemp(dir, ".spent-")
	if err != nil {
		return false, err
	}
	defer os.Remove(f.Name())
	err = json.NewEncoder(f).Encode(spent + a.MaxCents)
	if err == nil {
		err = f.Sync()
	}
	if closeErr := f.Close(); err != nil || closeErr != nil {
		return false, errors.Join(err, closeErr)
	}
	return true, os.Rename(f.Name(), path)
}

// Run a trusted release adapter against exactly the previous known-good
// revision. The adapter must conditionally switch only from MW_FAILED_REVISION.
func (p Project) rollback(ctx context.Context, a ledger.Assignment) error {
	if !observedSHA.MatchString(a.LastLive) || a.LastLive == a.Candidate {
		return errors.New("no distinct verified live revision")
	}
	cmd := exec.CommandContext(ctx, "git", "--git-dir="+p.Repo, "rev-parse", "refs/mw/rollout-intent")
	head, err := cmd.Output()
	if err != nil || strings.TrimSpace(string(head)) != a.Candidate {
		return errors.New("deployment superseded")
	}
	home, err := os.MkdirTemp("", "mw-rollback-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(home)
	observation := filepath.Join(home, "revision")
	cmd = exec.CommandContext(ctx, p.Rollback)
	cmd.Dir = home
	cmd.Env = []string{"HOME=" + home, "PATH=/usr/local/bin:/usr/bin:/bin", "MW_FAILED_REVISION=" + a.Candidate, "MW_REVISION=" + a.LastLive, "MW_OBSERVED_REVISION=" + observation}
	if err = job.Run(cmd); err != nil {
		return err
	}
	data, err := job.ReadRegular(observation, 128)
	if err != nil || strings.TrimSpace(string(data)) != a.LastLive {
		return errors.New("rollback revision mismatch")
	}
	return nil
}

// Keep external Lead calls outside ledger transactions. Use the same work
// lock as the dispatch path so concurrent loops cannot call twice.
func (p Project) Supervise(ctx context.Context, s *ledger.Store) error {
	work, err := s.LeadCandidates(ctx)
	if err != nil {
		return err
	}
	var failures error
	for _, w := range work {
		if !w.NeedsLead() {
			continue
		}
		err = p.followUp(ctx, s, w)
		if err != nil && !errors.Is(err, ledger.ErrStale) && !errors.Is(err, ledger.ErrBusy) && !errors.Is(err, syscall.EWOULDBLOCK) {
			failures = errors.Join(failures, err)
		}
	}
	return failures
}

func (p Project) followUp(ctx context.Context, s *ledger.Store, w ledger.Work) error {
	lock, err := p.lockWork(w.ID)
	if err != nil {
		return err
	}
	defer lock.Close()
	current, err := s.Preview(ctx, w.ID)
	if err != nil {
		return err
	}
	if current.Epoch != w.Epoch || !current.NeedsLead() {
		return ledger.ErrStale
	}
	data, err := json.Marshal(current)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, p.LeadFollowUp)
	cmd.Env = []string{"PATH=/usr/local/bin:/usr/bin:/bin", "HOME=" + os.Getenv("HOME")}
	cmd.Stdin = bytes.NewReader(data)
	var out logBuffer
	cmd.Stdout = &out
	if err = job.Run(cmd); err != nil {
		return err
	}
	switch strings.TrimSpace(out.String()) {
	case "retry":
		return s.LeadDecision(ctx, current, true)
	case "escalate":
		return s.LeadDecision(ctx, current, false)
	default:
		return errors.New("Lead must choose retry or escalate")
	}
}
