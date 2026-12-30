package runner

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"mainworks.local/v3/internal/ledger"
)

// Synthetic account snapshots with real slot locks: repair_review_first must
// only reorder the existing reviewer rotation for a repair that is holding
// successors (FailedGate review or validation) on a multiple-lane project.
func TestRepairReviewFirstPrefersFlaggedReviewer(t *testing.T) {
	host, err := os.Hostname()
	if err != nil {
		t.Fatal(err)
	}
	p := Project{Registry: filepath.Join(t.TempDir(), "accounts.json"), ReviewAccounts: []string{"builder", "first", "second", "third"}}
	fresh := func(first bool) Account {
		a := Account{Host: host, Roles: []string{"reviewer"}, State: "available", Slots: 1, ValidUntil: time.Now().Add(time.Hour)}
		a.RepairReviewFirst = first
		return a
	}
	publish := func(first Account) {
		data, _ := json.Marshal(map[string]Account{"builder": fresh(false), "first": first, "second": fresh(false), "third": fresh(false)})
		if err := os.WriteFile(p.Registry, data, 0600); err != nil {
			t.Fatal(err)
		}
	}
	publish(fresh(true))
	// A repair holding successors: gate re-review after a rejection. ID 2
	// makes the ordinary rotation start at "second", so expecting "first"
	// proves the preference moved the ordering (attempt zero included).
	hold := ledger.Work{ID: 2, Stage: "review", FailedGate: "review", Builders: []string{"builder"}}
	name, slot, wait, err := p.reserve(hold)
	if err != nil || slot == nil || name != "first" || wait != "" {
		t.Fatal(name, wait, err)
	}
	slot.Close()
	// The preference rotates by Retries from the flagged offset: retries
	// move past the preferred alias instead of pinning to it.
	hold.Retries = 1
	for _, want := range []string{"second", "third"} {
		name, slot, _, err := p.reserve(hold)
		if err != nil || slot == nil || name != want {
			t.Fatal("retry", hold.Retries, want, name, err)
		}
		slot.Close()
		hold.Retries++
	}
	// Both holds qualify: validation fences the same successors. The same
	// ID keeps the assertion distinguishing: the ordinary rotation would
	// pick "second" here, so the validation gate alone must yield "first".
	hold = ledger.Work{ID: 2, Stage: "review", FailedGate: "validation", Builders: []string{"builder"}}
	if name, slot, _, err := p.reserve(hold); err != nil || slot == nil || name != "first" {
		t.Fatal(name, err)
	} else {
		slot.Close()
	}
}

// Without the flag, a holding repair keeps the ordinary ID-based rotation.
func TestRepairReviewFirstOptOutKeepsRotation(t *testing.T) {
	host, err := os.Hostname()
	if err != nil {
		t.Fatal(err)
	}
	p := Project{Registry: filepath.Join(t.TempDir(), "accounts.json"), ReviewAccounts: []string{"builder", "one", "two", "three"}}
	a := Account{Host: host, Roles: []string{"reviewer"}, State: "available", Slots: 1, ValidUntil: time.Now().Add(time.Hour)}
	data, _ := json.Marshal(map[string]Account{"builder": a, "one": a, "two": a, "three": a})
	if err := os.WriteFile(p.Registry, data, 0600); err != nil {
		t.Fatal(err)
	}
	w := ledger.Work{Stage: "review", FailedGate: "review", Builders: []string{"builder"}}
	counts := map[string]int{}
	for w.ID = 1; w.ID <= 15; w.ID++ {
		name, slot, _, err := p.reserve(w)
		if err != nil || slot == nil {
			t.Fatal(name, err)
		}
		counts[name]++
		slot.Close()
	}
	if counts["one"] != 5 || counts["two"] != 5 || counts["three"] != 5 {
		t.Fatal(counts)
	}
	// A plain infrastructure retry without a hold also stays ordinary, even
	// when an account carries the flag.
	flag := a
	flag.RepairReviewFirst = true
	data, _ = json.Marshal(map[string]Account{"builder": a, "one": flag, "two": a, "three": a})
	if err := os.WriteFile(p.Registry, data, 0600); err != nil {
		t.Fatal(err)
	}
	w.FailedGate = ""
	w.ID = 7
	if name, slot, _, err := p.reserve(w); err != nil || slot == nil || name == "one" {
		t.Fatal("flag leaked into an ordinary retry", name, err)
	} else {
		slot.Close()
	}
}

// Single lane, ineligible, wrong role or host, Builder identity, a switched
// off role, a busy reviewer and a failed launch never select the preference,
// and reserve never waits on a preferred reviewer while another can proceed.
func TestRepairReviewFirstEligibility(t *testing.T) {
	host, err := os.Hostname()
	if err != nil {
		t.Fatal(err)
	}
	p := Project{Registry: filepath.Join(t.TempDir(), "accounts.json"), ReviewAccounts: []string{"builder", "first", "second"}, BuilderAccounts: []string{"builder"}}
	base := func(hostName string) Account {
		return Account{Host: hostName, Roles: []string{"reviewer"}, State: "available", Slots: 1, ValidUntil: time.Now().Add(time.Hour)}
	}
	base2 := func(hostName string, flag bool) Account {
		a := base(hostName)
		a.RepairReviewFirst = flag
		return a
	}
	disabled := func(hostName string) Account {
		a := base(hostName)
		a.State = "disabled"
		return a
	}
	// The independent pool here is [first, second]. With ID 3 the ordinary
	// rotation starts at second, so any choice of first proves the preference
	// or demotion moved the ordering.
	publish := func(firstFlag bool) {
		first := base(host)
		first.RepairReviewFirst = firstFlag
		data, _ := json.Marshal(map[string]Account{"builder": base(host), "first": first, "second": base(host)})
		if err := os.WriteFile(p.Registry, data, 0600); err != nil {
			t.Fatal(err)
		}
	}
	alter := func(change func(a *Account)) {
		first := base(host)
		first.RepairReviewFirst = true
		change(&first)
		data, _ := json.Marshal(map[string]Account{"builder": base(host), "first": first, "second": base(host)})
		if err := os.WriteFile(p.Registry, data, 0600); err != nil {
			t.Fatal(err)
		}
	}
	hold := func() ledger.Work {
		return ledger.Work{ID: 3, Stage: "review", FailedGate: "review", Builders: []string{"builder"}}
	}
	reserve := func(w ledger.Work) string {
		t.Helper()
		name, slot, wait, err := p.reserve(w)
		if err != nil || slot == nil {
			t.Fatal(name, wait, err)
		}
		slot.Close()
		return name
	}
	// Single lane: no preference.
	publish(true)
	p.TestLanes = 1
	if got := reserve(hold()); got == "first" {
		t.Fatal("preference applied on a single-lane project")
	}
	p.TestLanes = 0
	// A flagged Builder of this item never reviews its own work: with only
	// the Builder flagged, no eligible flagged account remains in the pool.
	alter(func(a *Account) { a.RepairReviewFirst = false })
	builderFlag := base2(host, true)
	regData, mErr := json.Marshal(map[string]Account{"builder": builderFlag, "first": base(host), "second": base(host)})
	if mErr != nil {
		t.Fatal(mErr)
	}
	if err := os.WriteFile(p.Registry, regData, 0600); err != nil {
		t.Fatal(err)
	}
	if got := reserve(hold()); got != "second" {
		t.Fatal("flagged Builder preferred", got)
	}
	// Wrong host.
	alter(func(a *Account) { a.Host = "other-host" })
	if got := reserve(hold()); got != "second" {
		t.Fatal("flagged other-host preferred", got)
	}
	// Wrong role: worker only.
	alter(func(a *Account) { a.Roles = []string{"worker"} })
	if got := reserve(hold()); got != "second" {
		t.Fatal("flagged worker-only preferred", got)
	}
	// Exhausted.
	alter(func(a *Account) { a.Remaining = new(int64) })
	if got := reserve(hold()); got != "second" {
		t.Fatal("flagged exhausted preferred", got)
	}
	// Role switched off in Factory Settings.
	alter(func(a *Account) {})
	p.RolesOff = map[string]bool{ledger.RoleKey("first", ledger.RoleReview): true}
	if got := reserve(hold()); got != "second" {
		t.Fatal("switched-off preferred", got)
	}
	p.RolesOff = nil
	// Busy preferred reviewer: reserve takes the alternative instead of
	// waiting for a slot.
	alter(func(a *Account) {})
	first, slot, _, err := p.reserve(hold())
	if err != nil || slot == nil || first != "first" {
		t.Fatal(first, err)
	}
	if got := reserve(hold()); got != "second" {
		t.Fatal("waited on a busy preferred reviewer", got)
	}
	slot.Close()
	// A preferred reviewer whose latest launch on this item failed is
	// demoted like any other candidate, including after exit 75.
	launch := hold()
	launch.Launches = []string{"first"}
	if got := reserve(launch); got != "second" {
		t.Fatal("launch failure not demoted", got)
	}
	// No available reviewer at all waits instead of inventing a choice.
	alter(func(a *Account) {})
	downData, mErr := json.Marshal(map[string]Account{"builder": base(host), "first": disabled(host), "second": disabled(host)})
	if mErr != nil {
		t.Fatal(mErr)
	}
	if err := os.WriteFile(p.Registry, downData, 0600); err != nil {
		t.Fatal(err)
	}
	if _, slot, wait, err := p.reserve(hold()); err != nil || slot != nil || wait == "" {
		t.Fatal("reserved an unavailable reviewer", wait, err)
	}
}

// hasAlternate applies the same preference ordering, so a failed launch on a
// holding repair still reports the honest alternate set.
func TestRepairReviewFirstHasAlternate(t *testing.T) {
	host, err := os.Hostname()
	if err != nil {
		t.Fatal(err)
	}
	p := Project{Registry: filepath.Join(t.TempDir(), "accounts.json"), ReviewAccounts: []string{"builder", "first", "second"}, BuilderAccounts: []string{"builder"}}
	a := Account{Host: host, Roles: []string{"reviewer"}, State: "available", Slots: 1, ValidUntil: time.Now().Add(time.Hour)}
	flag := a
	flag.RepairReviewFirst = true
	data, _ := json.Marshal(map[string]Account{"builder": a, "first": flag, "second": a})
	if err := os.WriteFile(p.Registry, data, 0600); err != nil {
		t.Fatal(err)
	}
	w := ledger.Work{ID: 3, Stage: "review", FailedGate: "review", Builders: []string{"builder"}}
	asn := ledger.Assignment{Work: w}
	asn.Account = "second"
	alt, known := p.hasAlternate(asn)
	if !alt || !known {
		t.Fatal(alt, known)
	}
	// The preferred reviewer is not on the first retry's path alone: a retry
	// rotates past it, so the next attempt is not pinned to the flag.
	names, _ := p.rankCandidates(w, []string{"builder", "first", "second"}, map[string]Account{"builder": a, "first": flag, "second": a}, host)
	if names[0] != "first" {
		t.Fatal(names)
	}
	w.Retries = 1
	names, _ = p.rankCandidates(w, []string{"builder", "first", "second"}, map[string]Account{"builder": a, "first": flag, "second": a}, host)
	if names[0] == "first" || names[0] == "builder" {
		t.Fatal("retry pinned to the preferred reviewer", names)
	}
}
