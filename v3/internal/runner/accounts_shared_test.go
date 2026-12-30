package runner

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"mainworks.local/v3/internal/ledger"
)

// The shared-authority tests stand in for the documented topology: two hosts
// with separate registries and different aliases that map one real provider
// login to one common lock directory. Each record carries the full session
// ceiling in Slots, exactly as docs/operations.md prescribes. The parent
// process is one host; the helper process below is the other. The helper
// reaches the shared directory through a different local path (a symlink),
// which is what the identity-file key must survive. Everything stays on the
// local filesystem, with no network and no provider calls.

const helperGate = "MW_SHARED_AUTHORITY_HELPER"

// sharedAccount is one registry record under the documented configuration:
// every record mapping the login carries the full ceiling.
func sharedAccount(shared string, slots int) Account {
	host, _ := os.Hostname()
	return Account{Host: host, Roles: []string{"worker"}, State: "available",
		Slots: slots, ValidUntil: time.Now().Add(time.Hour), Shared: shared}
}

// localAccount is an unrelated login without a shared mapping.
func localAccount() Account {
	host, _ := os.Hostname()
	return Account{Host: host, Roles: []string{"worker"}, State: "available",
		Slots: 1, ValidUntil: time.Now().Add(time.Hour)}
}

// reviewerAccount maps one login's reviewer role to a shared authority.
func reviewerAccount(shared string, slots int) Account {
	host, _ := os.Hostname()
	return Account{Host: host, Roles: []string{"reviewer"}, State: "available",
		Slots: slots, ValidUntil: time.Now().Add(time.Hour), Shared: shared}
}

func writeRegistry(t *testing.T, registry string, accounts map[string]Account) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(registry), 0700); err != nil {
		t.Fatal(err)
	}
	data, err := json.Marshal(accounts)
	if err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(registry, data, 0600); err != nil {
		t.Fatal(err)
	}
}

// acquire reserves n slots one at a time, retrying while the pool reports
// busy, and returns the held reservations.
func acquireShared(t *testing.T, p Project, w ledger.Work, n int, deadline time.Time) []*reservation {
	t.Helper()
	var held []*reservation
	for len(held) < n {
		if time.Now().After(deadline) {
			t.Fatalf("acquired %d of %d slots before deadline", len(held), n)
		}
		_, slot, wait, err := p.reserve(w)
		if err != nil {
			t.Fatalf("reserve: %v", err)
		}
		if slot == nil {
			if wait != "" && wait != ledger.SessionsBusy {
				t.Fatalf("unexpected wait without a slot: %q", wait)
			}
			time.Sleep(10 * time.Millisecond)
			continue
		}
		if wait != "" {
			t.Fatalf("unexpected wait with a slot: %q", wait)
		}
		held = append(held, slot)
	}
	return held
}

// busy reports whether a single reservation attempt is refused because the
// pool is full, with no error.
func busyShared(t *testing.T, p Project, w ledger.Work) bool {
	t.Helper()
	_, slot, _, err := p.reserve(w)
	if err != nil {
		t.Fatalf("reserve: %v", err)
	}
	return slot == nil
}

// clearSignals removes the helper handshake files so a new helper process
// starts from a clean slate.
func clearSignals(t *testing.T, dir string) {
	t.Helper()
	for _, name := range []string{"ready", "freed", "done", "release", "release-one", "race", "child-race"} {
		os.Remove(filepath.Join(dir, name))
	}
}

func startHelper(t *testing.T, dir, shared, registry string, mode string, take int) {
	t.Helper()
	clearSignals(t, dir)
	cmd := exec.Command(os.Args[0], "-test.run=^TestSharedAuthorityHelper$", "-test.timeout=120s")
	cmd.Env = append(os.Environ(),
		helperGate+"=1",
		"MW_HELPER_DIR="+dir,
		"MW_HELPER_SHARED="+shared,
		"MW_HELPER_REGISTRY="+registry,
		"MW_HELPER_MODE="+mode,
		"MW_HELPER_TAKE="+fmt.Sprint(take),
	)
	var out bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &out
	t.Cleanup(func() {
		if cmd.Process != nil {
			_ = cmd.Process.Kill()
		}
		_ = cmd.Wait()
		if t.Failed() {
			t.Logf("helper output: %s", out.String())
		}
	})
	if err := cmd.Start(); err != nil {
		t.Fatalf("start helper: %v: %s", err, out.String())
	}
}

func waitFile(t *testing.T, path string, deadline time.Time) []byte {
	t.Helper()
	for {
		data, err := os.ReadFile(path)
		if err == nil {
			return data
		}
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", path)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// hostProject builds one host's project with its own registry directory.
func hostProject(registry string, aliases ...string) Project {
	return Project{Registry: registry, BuilderAccounts: aliases, Repo: filepath.Dir(registry)}
}

func TestSharedAuthorityTwoProcesses(t *testing.T) {
	base := t.TempDir()
	shared := filepath.Join(base, "authority")
	if err := os.Mkdir(shared, 0700); err != nil {
		t.Fatal(err)
	}
	// The second host mounts the same export at a different local path.
	// The symlink stands in for that mount point; the capacity key must be
	// identical for both paths or the login is silently double-booked.
	altPath := filepath.Join(base, "host-b", "mnt", "login-locks")
	if err := os.MkdirAll(filepath.Dir(altPath), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(shared, altPath); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(30 * time.Second)

	// Documented configuration: each record for the login carries the full
	// ceiling (10), so ten sessions can run in total across both hosts.
	const ceiling = 10
	publish := func(registry, alias string) {
		write := map[string]Account{alias: sharedAccount(shared, ceiling)}
		writeRegistry(t, registry, write)
	}

	w := ledger.Work{Stage: "ready"}

	// Any combination: 6 on the helper host plus 4 locally fills the pool.
	regA := filepath.Join(base, "host-a", "accounts.json")
	regB := filepath.Join(base, "host-b", "accounts.json")
	publish(regA, "alpha")
	publish(regB, "bravo")
	p := hostProject(regA, "alpha")

	startHelper(t, base, altPath, regB, "hold", 6)
	waitFile(t, filepath.Join(base, "ready"), deadline)
	held := acquireShared(t, p, w, 4, deadline)

	// The 11th reservation waits.
	if !busyShared(t, p, w) {
		t.Fatal("11th slot was granted across hosts with different mount paths")
	}

	// A slot freed on either host is reusable: release one locally.
	held[3].Close()
	held = held[:3]
	freed := acquireShared(t, p, w, 1, deadline)
	held = append(held, freed[0])
	for _, s := range held[:3] {
		s.Close()
	}

	// The helper keeps holding 6 until the release file appears.
	os.WriteFile(filepath.Join(base, "release-one"), nil, 0600)
	waitFile(t, filepath.Join(base, "freed"), deadline)
	ten := acquireShared(t, p, w, 4, deadline)
	if !busyShared(t, p, w) {
		t.Fatal("pool exceeded ten across hosts")
	}
	os.WriteFile(filepath.Join(base, "release"), nil, 0600)
	waitFile(t, filepath.Join(base, "done"), deadline)
	for _, s := range append(ten, freed...) {
		s.Close()
	}
	os.Remove(filepath.Join(base, "ready"))

	// Ten from either host alone: the helper host takes all ten.
	startHelper(t, base, altPath, regB, "hold", 10)
	waitFile(t, filepath.Join(base, "ready"), deadline)
	if !busyShared(t, p, w) {
		t.Fatal("slot granted while the other host held all ten")
	}
	// Freed slot reusable from this host while the other holds nine.
	os.WriteFile(filepath.Join(base, "release-one"), nil, 0600)
	waitFile(t, filepath.Join(base, "freed"), deadline)
	one := acquireShared(t, p, w, 1, deadline)
	if !busyShared(t, p, w) {
		t.Fatal("pool exceeded ten after cross-host reuse")
	}
	os.WriteFile(filepath.Join(base, "release"), nil, 0600)
	waitFile(t, filepath.Join(base, "done"), deadline)
	for _, s := range one {
		s.Close()
	}

	// Contention: nine held, both hosts race for the last slot. Exactly one
	// reservation is granted and the pool never exceeds ten.
	startHelper(t, base, altPath, regB, "race", 9)
	waitFile(t, filepath.Join(base, "ready"), deadline)
	os.WriteFile(filepath.Join(base, "race"), nil, 0600)
	var localSlot *reservation
	local := make(chan *reservation, 1)
	go func() {
		_, slot, _, err := p.reserve(w)
		if err != nil {
			local <- nil
			return
		}
		local <- slot
	}()
	other := waitFile(t, filepath.Join(base, "child-race"), deadline)
	granted := 0
	if localSlot = <-local; localSlot != nil {
		granted++
	}
	if string(bytes.TrimSpace(other)) == "1" {
		granted++
	}
	if granted != 1 {
		t.Fatalf("contention granted %d extra slots, want exactly 1", granted)
	}
	if !busyShared(t, p, w) {
		t.Fatal("pool exceeded ten after contention")
	}
	if localSlot != nil {
		localSlot.Close()
	}
	os.WriteFile(filepath.Join(base, "release"), nil, 0600)
	waitFile(t, filepath.Join(base, "done"), deadline)
	clearSignals(t, base)

	// Unrelated logins are unaffected while this login is fully booked,
	// including from a mixed pool on this host.
	startHelper(t, base, altPath, regB, "hold", 10)
	waitFile(t, filepath.Join(base, "ready"), deadline)
	writeRegistry(t, regA, map[string]Account{
		"alpha": sharedAccount(shared, ceiling),
		"solo":  localAccount(),
	})
	solo := hostProject(regA, "alpha", "solo")
	slot := acquireShared(t, solo, w, 1, deadline)
	if slot[0].snapshot.Shared != "" {
		t.Fatal("mixed pool reserved on the refused login instead of the unrelated one")
	}
	slot[0].Close()

	// A different shared authority is its own capacity pool.
	second := filepath.Join(base, "authority2")
	if err := os.Mkdir(second, 0700); err != nil {
		t.Fatal(err)
	}
	writeRegistry(t, regA, map[string]Account{
		"beta": sharedAccount(second, 1),
	})
	beta := hostProject(regA, "beta")
	slot = acquireShared(t, beta, w, 1, deadline)
	slot[0].Close()
	writeRegistry(t, regA, map[string]Account{"alpha": sharedAccount(shared, ceiling)})
	if !busyShared(t, p, w) {
		t.Fatal("shared pool leaked while unrelated logins ran")
	}

	// Loss of connection: the authority refuses the mapped alias without a
	// charged attempt and without touching local slots. The registry stays
	// mounted, only the authority directory goes away.
	os.Rename(shared, shared+".down")
	name, slotRef, wait, err := p.reserve(w)
	if err != nil {
		t.Fatalf("unreachable authority produced a hard error: %v", err)
	}
	if slotRef != nil || name != "" {
		t.Fatal("unreachable authority allowed a reservation")
	}
	if !strings.Contains(wait, "shared authority") {
		t.Fatalf("wait %q does not name the shared authority refusal", wait)
	}
	// No local slot was opened for the refused login.
	if _, err = os.Stat(filepath.Join(base, "host-a", "mw-alpha-0.lock")); err == nil {
		t.Fatal("unreachable authority fell back to local slots")
	}

	// Recovery: restoring the authority resumes sharing without overlap.
	os.Rename(shared+".down", shared)
	os.WriteFile(filepath.Join(base, "release-one"), nil, 0600)
	waitFile(t, filepath.Join(base, "freed"), deadline)
	recovered := acquireShared(t, p, w, 1, deadline)
	if !busyShared(t, p, w) {
		t.Fatal("recovery overlapped a held slot")
	}
	os.WriteFile(filepath.Join(base, "release"), nil, 0600)
	waitFile(t, filepath.Join(base, "done"), deadline)
	recovered[0].Close()
}

// TestSharedAuthorityHelper is the second host in
// TestSharedAuthorityTwoProcesses. Its files record progress:
// ready (slots held), freed (one slot released), child-race (contention
// outcome), done (all slots released and the process is exiting).
func TestSharedAuthorityHelper(t *testing.T) {
	if os.Getenv(helperGate) == "" {
		t.Skip("helper process for TestSharedAuthorityTwoProcesses")
	}
	dir := os.Getenv("MW_HELPER_DIR")
	shared := os.Getenv("MW_HELPER_SHARED")
	registry := os.Getenv("MW_HELPER_REGISTRY")
	mode := os.Getenv("MW_HELPER_MODE")
	take := 0
	fmt.Sscan(os.Getenv("MW_HELPER_TAKE"), &take)
	deadline := time.Now().Add(60 * time.Second)

	writeRegistry(t, registry, map[string]Account{"bravo": sharedAccount(shared, 10)})
	p := hostProject(registry, "bravo")
	w := ledger.Work{Stage: "ready"}

	held := acquireShared(t, p, w, take, deadline)
	os.WriteFile(filepath.Join(dir, "ready"), []byte(fmt.Sprint(len(held))), 0600)

	if mode == "race" {
		waitFile(t, filepath.Join(dir, "race"), deadline)
		acquired := 0
		_, slot, _, err := p.reserve(w)
		if err != nil {
			t.Fatalf("reserve: %v", err)
		}
		if slot != nil {
			acquired = 1
			held = append(held, slot)
		}
		os.WriteFile(filepath.Join(dir, "child-race"), []byte(fmt.Sprint(acquired)), 0600)
	}

	for {
		if _, err := os.Stat(filepath.Join(dir, "release-one")); err == nil {
			if len(held) > 0 {
				held[0].Close()
				held = held[1:]
			}
			os.Remove(filepath.Join(dir, "release-one"))
			os.WriteFile(filepath.Join(dir, "freed"), nil, 0600)
			continue
		}
		if _, err := os.Stat(filepath.Join(dir, "release")); err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("helper timed out waiting for release")
		}
		time.Sleep(10 * time.Millisecond)
	}
	for _, s := range held {
		s.Close()
	}
	os.WriteFile(filepath.Join(dir, "done"), nil, 0600)
}

// One process checks: identity derivation inside the directory, authority
// refusal, unchanged local behavior and the registry re-check after a
// shared claim.
func TestSharedAuthorityUnit(t *testing.T) {
	base := t.TempDir()
	shared := filepath.Join(base, "authority")
	if err := os.Mkdir(shared, 0700); err != nil {
		t.Fatal(err)
	}
	// The identity lives in the directory, so different local paths to the
	// same directory derive the same capacity key.
	alt := filepath.Join(base, "alt-view")
	if err := os.Symlink(shared, alt); err != nil {
		t.Fatal(err)
	}
	_, keyA, err := sharedAuthority(shared)
	if err != nil {
		t.Fatal(err)
	}
	_, keyB, err := sharedAuthority(alt)
	if err != nil {
		t.Fatal(err)
	}
	if keyA == "" || keyA != keyB {
		t.Fatalf("capacity key differs per path: %q vs %q", keyA, keyB)
	}
	other := filepath.Join(base, "other")
	if err := os.Mkdir(other, 0700); err != nil {
		t.Fatal(err)
	}
	if _, keyC, err := sharedAuthority(other); err != nil || keyC == keyA {
		t.Fatalf("separate authorities share a key: %q", keyC)
	}
	for _, bad := range []string{"relative/lock", filepath.Join(base, "missing")} {
		if _, _, err := sharedAuthority(bad); err == nil {
			t.Fatalf("invalid authority %q accepted", bad)
		} else if _, ok := err.(*SharedRefusal); !ok {
			t.Fatalf("authority %q refused with %T, want *SharedRefusal", bad, err)
		}
	}
	notDir := filepath.Join(base, "file")
	os.WriteFile(notDir, nil, 0600)
	if _, _, err := sharedAuthority(notDir); err == nil {
		t.Fatal("non-directory authority accepted")
	}

	registry := filepath.Join(base, "host-a", "accounts.json")
	writeRegistry(t, registry, map[string]Account{
		"alpha": sharedAccount(shared, 1),
		"solo":  localAccount(),
	})
	w := ledger.Work{Stage: "ready"}

	// Local behavior without the mapping keeps the registry directory.
	solo := hostProject(registry, "solo")
	held := acquireShared(t, solo, w, 1, deadline(t))
	if _, err := os.Stat(filepath.Join(base, "host-a", "mw-solo-0.lock")); err != nil {
		t.Fatal("local slot did not stay beside the registry:", err)
	}
	ents, _ := os.ReadDir(shared)
	for _, e := range ents {
		if strings.HasPrefix(e.Name(), "mw-solo-") {
			t.Fatal("unmapped alias wrote slot locks into the authority", ents)
		}
	}
	held[0].Close()

	// The mapping claims through the authority and re-checks the registry.
	p := hostProject(registry, "alpha")
	held = acquireShared(t, p, w, 1, deadline(t))
	ents, _ = os.ReadDir(shared)
	if len(ents) != 2 { // one slot lock plus the identity file
		t.Fatal("mapped alias did not claim through the authority", ents)
	}
	held[0].Close()

	// A mapping change invalidates the claim like any other snapshot change.
	host, _ := os.Hostname()
	if p.stillEligible("alpha", Account{Host: host, Roles: []string{"worker"}, State: "available",
		Slots: 1, ValidUntil: time.Now().Add(time.Hour), Shared: other}) {
		t.Fatal("changed authority kept the claim eligible")
	}
}

// TestSharedAuthorityMixedPool checks the dispatch behavior when the mapped
// authority is down: the refused alias is skipped without a charged attempt,
// later candidates in the same pool still work, and with no other candidate
// the item waits with a reason instead of failing.
func TestSharedAuthorityMixedPool(t *testing.T) {
	base := t.TempDir()
	shared := filepath.Join(base, "authority")
	if err := os.Mkdir(shared, 0700); err != nil {
		t.Fatal(err)
	}
	registry := filepath.Join(base, "host-a", "accounts.json")
	w := ledger.Work{Stage: "ready"}
	down := filepath.Join(base, "gone")

	// Mixed pool: the mapped login plus an unrelated local login. With the
	// authority down, dispatch still reserves the unrelated alias.
	writeRegistry(t, registry, map[string]Account{
		"alpha": sharedAccount(down, 5),
		"solo":  localAccount(),
	})
	p := hostProject(registry, "alpha", "solo")
	name, slot, wait, err := p.reserve(w)
	if err != nil {
		t.Fatalf("unreachable authority blocked the whole pool: %v", err)
	}
	if slot == nil || name != "solo" {
		t.Fatalf("reserve name=%q slot=%v, want solo reserved", name, slot)
	}
	_ = wait
	slot.Close()

	// Only the mapped alias: no slot, no error, a wait that names the
	// refusal. The ledger records this as an uncharged wait.
	writeRegistry(t, registry, map[string]Account{"alpha": sharedAccount(down, 5)})
	only := hostProject(registry, "alpha")
	name, slot, wait, err = only.reserve(w)
	if err != nil {
		t.Fatalf("refusal became a hard error: %v", err)
	}
	if slot != nil || name != "" {
		t.Fatal("refused login reserved a slot")
	}
	if !strings.Contains(wait, "shared authority") || !strings.Contains(wait, "unreachable") {
		t.Fatalf("wait %q does not name the unreachable authority", wait)
	}

	// Reviewer pools behave the same way: a refused reviewer alias does not
	// hard-fail review dispatch.
	writeRegistry(t, registry, map[string]Account{"rv": reviewerAccount(down, 5)})
	rp := hostProject(registry)
	rp.ReviewAccounts = []string{"rv"}
	wr := ledger.Work{Stage: "review"}
	_, slotR, waitR, err := rp.reserve(wr)
	if err != nil {
		t.Fatalf("review dispatch refused: %v", err)
	}
	if slotR != nil {
		t.Fatal("refused reviewer alias reserved a slot")
	}
	if !strings.Contains(waitR, "shared authority") {
		t.Fatalf("review wait %q does not name the refusal", waitR)
	}

	// Restore the authority and the alias reserves again through it.
	if err = os.Mkdir(down, 0700); err != nil {
		t.Fatal(err)
	}
	writeRegistry(t, registry, map[string]Account{"alpha": sharedAccount(down, 1)})
	held := acquireShared(t, only, w, 1, deadline(t))
	ents, _ := os.ReadDir(down)
	if len(ents) != 2 {
		t.Fatal("recovered authority did not take the claim", ents)
	}
	held[0].Close()
}

func deadline(t *testing.T) time.Time {
	t.Helper()
	return time.Now().Add(10 * time.Second)
}
