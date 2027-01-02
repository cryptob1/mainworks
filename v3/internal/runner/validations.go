package runner

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"syscall"
	"time"

	"mainworks.local/v3/internal/job"
	"mainworks.local/v3/internal/ledger"
)

// Candidate validation runs on any free validation host from Machines, at
// most Validations at once per project. A host that is disabled, busy,
// unreachable or below admission is skipped and never waited on: the item
// keeps its place and a later pass retries it. What validation checks does
// not change, and stacked candidates still publish in lane order.
const (
	validationStage      = "validation"
	validationPool       = "validations"
	openValidations      = 64
	validationProbeLimit = 10 * time.Second
)

// ValidationLimit resolves the default of two concurrent validations.
func (p Project) ValidationLimit() int {
	if p.Validations == 0 {
		return 2
	}
	return p.Validations
}

// validationDir holds the per-project validation count locks.
func (p Project) validationDir() string { return p.Repo + ".mw-validations" }

// validationLease holds one running validation and its host slot.
type validationLease struct {
	Host  string
	files []*os.File
}

func (l *validationLease) Close() error {
	var err error
	for _, f := range l.files {
		err = errors.Join(err, f.Close())
	}
	l.files = nil
	return err
}

// reserveValidation takes one validation slot without waiting. Without
// Machines it only records the running validation for mw state. With
// Machines it takes the project limit and the first free, admitted
// validation host, local first. Otherwise it answers ledger.ErrBusy.
func (p Project) reserveValidation(ctx context.Context, local string) (*validationLease, error) {
	dir := p.validationDir()
	if err := os.MkdirAll(dir, 0700); err != nil {
		return nil, err
	}
	if p.Machines == "" {
		slot, err := reserveSlot(dir, validationPool, openValidations)
		if err != nil {
			return nil, err
		}
		if slot == nil {
			return nil, ledger.ErrBusy
		}
		return &validationLease{files: []*os.File{slot}}, nil
	}
	hosts, machines, err := p.validationHosts(local)
	if err != nil {
		return nil, err
	}
	if len(hosts) == 0 {
		return nil, ledger.ErrBusy
	}
	pool, err := reserveSlot(dir, validationPool, p.ValidationLimit())
	if err != nil {
		return nil, err
	}
	if pool == nil {
		return nil, ledger.ErrBusy
	}
	slots := p.Machines + ".slots"
	if err = os.MkdirAll(slots, 0700); err != nil {
		pool.Close()
		return nil, err
	}
	for _, host := range hosts {
		m := machines[host]
		// A busy or unreadable slot skips the host before any probe runs.
		slot, err := reserveSlot(slots, host, m.Slots)
		if err != nil || slot == nil {
			continue
		}
		if !admitsValidation(ctx, host, m) {
			slot.Close()
			continue
		}
		return &validationLease{Host: host, files: []*os.File{slot, pool}}, nil
	}
	pool.Close()
	return nil, ledger.ErrBusy
}

// validationHosts lists enabled hosts with a validation slot, local first.
func (p Project) validationHosts(local string) ([]string, map[string]Machine, error) {
	data, err := os.ReadFile(p.Machines)
	if err != nil {
		return nil, nil, err
	}
	var machines map[string]Machine
	if err = json.Unmarshal(data, &machines); err != nil {
		return nil, nil, err
	}
	var hosts []string
	for host, m := range machines {
		if !m.Disabled && m.Slots > 0 && slices.Contains(m.Stages, validationStage) {
			hosts = append(hosts, host)
		}
	}
	slices.SortFunc(hosts, func(a, b string) int {
		switch {
		case a == b:
			return 0
		case a == local:
			return -1
		case b == local:
			return 1
		}
		return cmp.Compare(a, b)
	})
	return hosts, machines, nil
}

// admitsValidation runs the host's optional Probe. Exit 0 admits the host;
// any other exit, a relative path or no answer within the limit skips it.
func admitsValidation(ctx context.Context, host string, m Machine) bool {
	if m.Probe == "" {
		return true
	}
	if !filepath.IsAbs(m.Probe) {
		return false
	}
	run, cancel := context.WithTimeout(ctx, validationProbeLimit)
	defer cancel()
	cmd := exec.CommandContext(run, m.Probe)
	cmd.Env = []string{"PATH=/usr/local/bin:/usr/bin:/bin", "HOME=" + os.Getenv("HOME"), "MW_HOST=" + host}
	return job.Run(cmd) == nil
}

// RunningValidations counts the validations running now for mw state.
func (p Project) RunningValidations() (int, error) {
	n := 0
	for i := 0; i < 4096; i++ {
		path := filepath.Join(p.validationDir(), fmt.Sprintf("mw-%s-%d.lock", validationPool, i))
		f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW, 0)
		if errors.Is(err, os.ErrNotExist) {
			return n, nil
		}
		if err != nil {
			return n, err
		}
		err = syscall.Flock(int(f.Fd()), syscall.LOCK_SH|syscall.LOCK_NB)
		f.Close()
		switch {
		case errors.Is(err, syscall.EWOULDBLOCK):
			n++
		case err != nil:
			return n, err
		}
	}
	return n, nil
}
