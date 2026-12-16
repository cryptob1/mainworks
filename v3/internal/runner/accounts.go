package runner

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"syscall"
	"time"

	"mainworks.local/v3/internal/ledger"
)

// One operator-owned directory shared by all projects on this Coordinator.
// The trusted provider integration publishes fresh limits, never credentials.
type Account struct {
	DailyCents int64     `json:"daily_cents,omitempty"`
	MaxCents   int64     `json:"max_cents,omitempty"`
	Remaining  *int64    `json:"remaining_credits,omitempty"`
	Host       string    `json:"host,omitempty"`
	Roles      []string  `json:"roles"`
	State      string    `json:"state"`
	Slots      int       `json:"slots"`
	ValidUntil time.Time `json:"valid_until"`
}

func (p Project) Accounts() (map[string]Account, error) {
	var accounts map[string]Account
	raw, err := os.ReadFile(p.Registry)
	if err != nil {
		return nil, err
	}
	if err = json.Unmarshal(raw, &accounts); err != nil {
		return nil, err
	}
	return accounts, nil
}

type reservation struct {
	*os.File
	snapshot Account
}

func (p Project) reserve(w ledger.Work) (string, *reservation, string, error) {
	var pool []string
	role := "worker"
	switch ledger.ActiveStage(w.Stage) {
	case "building":
		pool = p.BuilderAccounts
	case "review":
		pool = p.ReviewAccounts
		role = "reviewer"
	}
	if len(pool) == 0 {
		return "", nil, "", nil
	}
	var accounts map[string]Account
	if p.Registry != "" {
		var err error
		accounts, err = p.Accounts()
		if err != nil {
			return "", nil, "Account status unavailable", nil
		}
	}
	host, _ := os.Hostname()
	wait := "Waiting for an independent reviewer"
	for i := range pool {
		name := pool[(w.ID+int64(w.Retries+i))%int64(len(pool))]
		if w.Stage == "review" && slices.Contains(w.Builders, name) {
			continue
		}
		if p.Registry == "" {
			return name, nil, "", nil
		}
		a := accounts[name]
		if !slices.Contains(a.Roles, role) || a.Host == "" || a.Host != host {
			if wait == "Waiting for an independent reviewer" {
				wait = "No account eligible for this role on this machine"
			}
			continue
		}
		if !a.available() {
			if wait != "All eligible sessions busy" {
				wait = "No eligible account with current credit and health information"
			}
			continue
		}
		ok, err := p.budget(name, a, false)
		if err != nil {
			return "", nil, "", err
		}
		if !ok {
			wait = "Account spending limit reached"
			continue
		}
		slot, err := p.reserveCurrent(name, a)
		if err != nil {
			return "", nil, "", err
		}
		if slot != nil {
			return name, &reservation{slot, a}, "", nil
		}
		wait = "All eligible sessions busy"
	}
	return "", nil, wait, nil
}

// Treat an atomic registry replacement as a new admission decision.
func (p Project) reserveCurrent(name string, snapshot Account) (*os.File, error) {
	slot, err := reserveSlot(filepath.Dir(p.Registry), name, snapshot.Slots)
	if err != nil || slot == nil {
		return slot, err
	}
	if !p.stillEligible(name, snapshot) {
		slot.Close()
		return nil, nil
	}
	return slot, nil
}

func (p Project) stillEligible(name string, snapshot Account) bool {
	latest, err := p.Accounts()
	a := latest[name]
	return err == nil && a.available() && a.Host == snapshot.Host && a.Slots >= snapshot.Slots &&
		a.MaxCents == snapshot.MaxCents && a.DailyCents == snapshot.DailyCents && slices.Equal(a.Roles, snapshot.Roles)
}

func (a Account) available() bool {
	return a.State == "available" && a.Slots > 0 && time.Now().Before(a.ValidUntil) &&
		(a.Remaining == nil || *a.Remaining > 0) && a.validBudget()
}

// Scan past the current limit because older reservations survive a reduction.
// Slot files are created consecutively and stay in place after release.
func reserveSlot(dir, name string, limit int) (*os.File, error) {
	var free *os.File
	busy := 0
	defer func() {
		if free != nil {
			free.Close()
		}
	}()
	for i := 0; busy < limit; i++ {
		path := filepath.Join(dir, fmt.Sprintf("mw-%s-%d.lock", name, i))
		flags := os.O_RDONLY | syscall.O_NOFOLLOW
		if free == nil {
			flags |= os.O_CREATE
		}
		f, err := os.OpenFile(path, flags, 0600)
		if free != nil && os.IsNotExist(err) {
			chosen := free
			free = nil
			return chosen, nil
		}
		if err != nil {
			return nil, err
		}
		err = syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
		switch {
		case errors.Is(err, syscall.EWOULDBLOCK):
			busy++
		case err != nil:
			f.Close()
			return nil, err
		case free == nil:
			free = f
			continue
		}
		f.Close()
	}
	return nil, nil
}
