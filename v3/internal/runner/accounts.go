package runner

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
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

	// Optional operator mapping for one real provider login that two hosts
	// reach under different aliases through separate registries. The value
	// is an absolute path to one common lock directory on a filesystem every
	// sharing host mounts with coherent locking; the local mount path may
	// differ per host. Aliases whose records name the same directory share
	// that login's session ceiling: each record carries the full ceiling in
	// Slots and the authority counts busy claims from every host against it.
	// It is never a credential, a copied ledger or a second spend limit;
	// each alias keeps its own local budget checks. Empty keeps the
	// per-host lock directory.
	Shared string `json:"shared,omitempty"`

	// Trusted operator metadata per registry role ("worker" or "reviewer").
	// One account can build with one model and review with another.
	Agents map[string]AgentSetup `json:"agents,omitempty"`

	// Optional operator preference, default off. When set, dispatch starts
	// the reviewer rotation here for a repair that is holding successors
	// (a FailedGate review or validation re-review on a multiple-lane
	// project). The trusted probe must include the flag on every refresh to
	// keep it, like any other registry field.
	RepairReviewFirst bool `json:"repair_review_first,omitempty"`
}

// AgentSetup names the harness and model an account uses for one role.
// Only bounded plain identifiers are ever recorded or shown.
type AgentSetup struct {
	Harness string `json:"harness,omitempty"`
	Model   string `json:"model,omitempty"`
}

// Setup returns the labels recorded for role. Missing or unsafe values are
// empty, which reads as unknown.
func (a Account) Setup(role string) (harness, model string) {
	s := a.Agents[role]
	return ledger.AgentLabel(s.Harness), ledger.AgentLabel(s.Model)
}

// stageRole maps a work stage to the registry role that dispatch reserves.
func stageRole(stage string) string {
	switch ledger.ActiveStage(stage) {
	case "building":
		return "worker"
	case "review":
		return "reviewer"
	}
	return ""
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

// AgentStatus is one configured alias as mw agents reports it.
type AgentStatus struct {
	Roles  []string
	Health *Account
	Active []int64
}

// AgentAliases lists the configured aliases in pool order, Builders first.
func (p Project) AgentAliases() []string {
	var names []string
	for _, name := range slices.Concat(p.BuilderAccounts, p.ReviewAccounts) {
		if !slices.Contains(names, name) {
			names = append(names, name)
		}
	}
	return names
}

// AgentPool is the mw agents aggregation: configured roles, registry health
// and unexpired assignments per alias. Registry entries for other aliases are
// ignored. On a registry error the pool is still returned without health.
func (p Project) AgentPool(work []ledger.Work, now time.Time) (map[string]*AgentStatus, error) {
	pool := map[string]*AgentStatus{}
	for _, group := range []struct {
		role  string
		names []string
	}{{"Builder", p.BuilderAccounts}, {"Code Reviewer", p.ReviewAccounts}} {
		for _, name := range group.names {
			if pool[name] == nil {
				pool[name] = &AgentStatus{}
			}
			if !slices.Contains(pool[name].Roles, group.role) {
				pool[name].Roles = append(pool[name].Roles, group.role)
			}
		}
	}
	var err error
	if p.Registry != "" {
		var accounts map[string]Account
		if accounts, err = p.Accounts(); err == nil {
			for name, a := range accounts {
				if entry := pool[name]; entry != nil {
					health := a
					entry.Health = &health
				}
			}
		}
	}
	for _, w := range work {
		if entry := pool[w.Account]; entry != nil && w.Expires != nil && w.Expires.After(now) {
			entry.Active = append(entry.Active, w.ID)
		}
	}
	return pool, err
}

type reservation struct {
	*os.File
	snapshot Account
}

func (p Project) reserve(w ledger.Work) (string, *reservation, string, error) {
	pool, role := p.stagePool(w.Stage)
	if len(pool) == 0 {
		return "", nil, "", nil
	}
	// Factory Settings can turn a role off for an alias. Never infer one.
	if pool = p.switchedOn(pool, role); len(pool) == 0 {
		return "", nil, "Every account for this role is turned off in Factory Settings", nil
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
	// Rotate only the independent, available reviewers. Otherwise every
	// unavailable alias gives the following reviewer an extra turn.
	if role == "reviewer" {
		pool = p.independentReviewPool(w, pool, accounts, host)
	}
	names, withheld := p.rankCandidates(w, pool, accounts, host)
	for _, name := range names {
		// Every stage dispatch maps to the Code Reviewer role excludes the
		// item's Builders, so no account ever reviews its own work.
		if ledger.ActiveStage(w.Stage) == "review" && slices.Contains(w.Builders, name) {
			continue
		}
		if p.Registry == "" {
			return name, nil, "", nil
		}
		a := accounts[name]
		admit, err := p.admitAccount(name, a, role, host)
		if err != nil {
			return "", nil, "", err
		}
		switch admit {
		case admitRole:
			if wait == "Waiting for an independent reviewer" {
				wait = "No account eligible for this role on this machine"
			}
			continue
		case admitHealth:
			if wait != ledger.SessionsBusy {
				wait = "No eligible account with current credit and health information"
			}
			continue
		case admitBudget:
			wait = "Account spending limit reached"
			continue
		}
		slot, err := p.reserveCurrent(name, a)
		var refuse *SharedRefusal
		if errors.As(err, &refuse) {
			// The mapped alias is refused, not this work item: keep trying
			// the remaining candidates so unrelated logins stay unaffected,
			// and leave an uncharged wait when nothing else qualifies.
			wait = refuse.Msg
			continue
		}
		if err != nil {
			return "", nil, "", err
		}
		if slot != nil {
			return name, &reservation{slot, a}, "", nil
		}
		wait = ledger.SessionsBusy
	}
	if withheld {
		wait += ". Other Builders withheld to keep the last independent reviewer"
	}
	return "", nil, wait, nil
}

// stagePool returns the alias pool and registry role a stage reserves from.
func (p Project) stagePool(stage string) ([]string, string) {
	switch ledger.ActiveStage(stage) {
	case "building":
		return p.BuilderAccounts, "worker"
	case "review":
		return p.ReviewAccounts, "reviewer"
	}
	return nil, "worker"
}

// independentReviewPool keeps the independent reviewers the registry reports
// ready, so an unavailable alias never gives the following reviewer an extra
// turn. When nobody qualifies it keeps the pool and the normal wait reasons.
func (p Project) independentReviewPool(w ledger.Work, pool []string, accounts map[string]Account, host string) []string {
	var eligible []string
	for _, name := range pool {
		if !slices.Contains(w.Builders, name) && p.reviewReady(accounts, host, name) {
			eligible = append(eligible, name)
		}
	}
	if len(eligible) > 0 {
		return eligible
	}
	return pool
}

// Admission results shared by reserve and hasAlternate.
const (
	admitOK = iota
	admitRole
	admitHealth
	admitBudget
)

// admitAccount applies the registry checks reserve makes before taking a
// slot: role and host, then health and credit, then the spending limit.
func (p Project) admitAccount(name string, a Account, role, host string) (int, error) {
	if !slices.Contains(a.Roles, role) || a.Host == "" || a.Host != host {
		return admitRole, nil
	}
	// Held after a proven missing runtime until the probe publishes again.
	if p.runtimeHeld(name) {
		return admitHealth, nil
	}
	if !a.available() {
		return admitHealth, nil
	}
	ok, err := p.budget(name, a, false)
	if err != nil {
		return -1, err
	}
	if !ok {
		return admitBudget, nil
	}
	return admitOK, nil
}

// hasAlternate reports whether the retry after a failed launch could proceed
// on another alias. It simulates what Finish records for that retry, then
// applies reserve's own pool, Build and Review switches, independent reviewer
// pool, rankCandidates ordering with the registry snapshot (previous-Builder
// preference and both last independent reviewer checks) and admission checks,
// spending limits included. known is false without a readable registry or
// when the retry parks the item, so unknown stays unknown.
func (p Project) hasAlternate(a ledger.Assignment) (alt, known bool) {
	pool, role := p.stagePool(a.Stage)
	if a.Account == "" || p.Registry == "" || len(pool) == 0 {
		return false, false
	}
	accounts, err := p.Accounts()
	if err != nil {
		return false, false
	}
	host, _ := os.Hostname()
	others := func(list []string) []string {
		return slices.DeleteFunc(slices.Clone(list), func(name string) bool { return name == a.Account })
	}
	w := a.Work
	w.Retries++
	// The retry that reaches the limit parks the item, so no automatic retry
	// follows and no alternate can be advertised.
	if w.Parked() {
		return false, false
	}
	w.Launches = append(others(w.Launches), a.Account)
	if role == "worker" {
		w.RetryBuilders = append(others(w.RetryBuilders), a.Account)
	}
	pool = p.switchedOn(pool, role)
	if role == "reviewer" {
		pool = p.independentReviewPool(w, pool, accounts, host)
	}
	names, _ := p.rankCandidates(w, pool, accounts, host)
	for _, name := range names {
		if name == a.Account || role == "reviewer" && slices.Contains(w.Builders, name) {
			continue
		}
		if admit, err := p.admitAccount(name, accounts[name], role, host); err == nil && admit == admitOK {
			return true, true
		}
	}
	return false, true
}

// demoteLaunchFailed moves aliases whose latest launch failed on this item to
// the end of the order, keeping the relative order of everything else.
func demoteLaunchFailed(names, failed []string) []string {
	if len(failed) == 0 {
		return names
	}
	ordered := make([]string, 0, len(names))
	for _, name := range names {
		if !slices.Contains(failed, name) {
			ordered = append(ordered, name)
		}
	}
	for _, name := range names {
		if slices.Contains(failed, name) {
			ordered = append(ordered, name)
		}
	}
	return ordered
}

// reviewReady reports whether the registry currently lets name review on
// host: the reviewer role is admitted here and the record is available
// (state, slot limit, expiry, credit and budget). Transient slot occupancy is
// deliberately ignored, because a busy reviewer frees up on its own while an
// exhausted or ineligible one may not. Without a Registry every configured
// alias counts. No probe or reservation is made.
func (p Project) reviewReady(accounts map[string]Account, host, name string) bool {
	a := accounts[name]
	return p.Registry == "" || a.Admits("reviewer", host) && a.available() && !p.runtimeHeld(name)
}

// candidates orders the aliases to try. A Builder retry prefers aliases that
// already built this item, so defect repair keeps its context. Aliases whose
// latest attempt ended in an infrastructure retry (Work.RetryBuilders, from
// trusted assignment history) go last, oldest failure first, so another
// eligible login is tried before the one that just failed. While any earlier
// Builder stays configured, a new alias that is the last independent Code
// Reviewer is withheld so review cannot starve.
func (p Project) candidates(w ledger.Work, pool []string) ([]string, bool) {
	return p.rankCandidates(w, pool, nil, "")
}

// repairFirstOffset returns the pool index dispatch should start the
// reviewer rotation from for a repair that is holding successors: a FailedGate
// re-review (gate "review" or "validation") on a multiple-lane project. It
// picks the first flagged account in configured order that is an independent
// reviewer of this item and currently eligible on this host (role, health,
// credit, budget; a merely busy reviewer still counts, since reserve moves on
// when all its slots are taken). Role switches and the independent reviewer
// pool are already applied to the incoming pool. With no flagged eligible
// account, ordinary reviews, single-lane projects or Builder work it returns
// -1 and the normal rotation keeps its current ordering.
func (p Project) repairFirstOffset(w ledger.Work, pool []string, accounts map[string]Account, host string) int {
	if ledger.ActiveStage(w.Stage) != "review" || p.LaneLimit() < 2 {
		return -1
	}
	if w.FailedGate != "review" && w.FailedGate != "validation" {
		return -1
	}
	for i, name := range pool {
		if !slices.Contains(w.Builders, name) && p.reviewReady(accounts, host, name) && accounts[name].RepairReviewFirst {
			return i
		}
	}
	return -1
}

// rankCandidates is candidates with the registry snapshot reserve already
// read. The last independent reviewer is judged twice: among the configured,
// switched on reviewers, and among those the registry currently reports as
// eligible and available (reviewReady). The second check covers a configured
// third reviewer that is exhausted or not eligible on this host: spending the
// only available independent reviewer on a failover would leave review with
// no eligible account. Tradeoff: the retry then goes back to the earlier
// Builder, even if its last attempt just failed on infrastructure, until
// another independent reviewer is available again or the normal retry limit
// ends the attempts. A reviewer that is only busy (all slots taken) still
// counts, so transient load never blocks ordinary failover.
func (p Project) rankCandidates(w ledger.Work, pool []string, accounts map[string]Account, host string) ([]string, bool) {
	// A repair that is holding successors starts the rotation at the first
	// flagged, eligible independent reviewer and still rotates by Retries,
	// so later attempts move on and launch failures demote as usual.
	start := w.ID
	if offset := p.repairFirstOffset(w, pool, accounts, host); offset >= 0 {
		start = int64(offset)
	}
	rotated := make([]string, len(pool))
	for i := range pool {
		rotated[i] = pool[(start+int64(w.Retries+i))%int64(len(pool))]
	}
	if ledger.ActiveStage(w.Stage) != "building" {
		return demoteLaunchFailed(rotated, w.Launches), false
	}
	var prior, fresh, failed []string
	for _, name := range w.RetryBuilders {
		if slices.Contains(rotated, name) && slices.Contains(w.Builders, name) && !slices.Contains(failed, name) {
			failed = append(failed, name)
		}
	}
	for _, name := range rotated {
		switch {
		case slices.Contains(failed, name):
		case slices.Contains(w.Builders, name):
			prior = append(prior, name)
		default:
			fresh = append(fresh, name)
		}
	}
	earlier := len(prior)+len(failed) > 0
	names, withheld := prior, false
	reviewers := p.switchedOn(p.ReviewAccounts, "reviewer")
	ready := slices.DeleteFunc(slices.Clone(reviewers), func(r string) bool { return !p.reviewReady(accounts, host, r) })
	for _, name := range fresh {
		if earlier && (lastReviewer(reviewers, w.Builders, name) || lastReviewer(ready, w.Builders, name)) {
			withheld = true
			continue
		}
		names = append(names, name)
	}
	names = append(names, failed...)
	return demoteLaunchFailed(names, w.Launches), withheld
}

// lastReviewer reports whether name is the only configured Code Reviewer that
// has not built this item.
func lastReviewer(reviewers, builders []string, name string) bool {
	independent := slices.DeleteFunc(slices.Clone(reviewers), func(r string) bool { return slices.Contains(builders, r) })
	return len(independent) == 1 && independent[0] == name
}

// switchedOn drops the aliases an operator turned off in Factory Settings
// for this registry role, "worker" or "reviewer".
func (p Project) switchedOn(pool []string, role string) []string {
	key := ledger.RoleBuild
	if role == "reviewer" {
		key = ledger.RoleReview
	}
	on := make([]string, 0, len(pool))
	for _, name := range pool {
		if !p.RolesOff[ledger.RoleKey(name, key)] {
			on = append(on, name)
		}
	}
	return on
}

// Fixed reasons a set of Build and Review switches is refused.
const (
	NoBuilderLeft     = "Keep at least one Builder on"
	NoReviewerLeft    = "Keep at least one Code Reviewer on"
	NoIndependentLeft = "Keep an independent Code Reviewer on for every Builder"
)

// RoleProblems lists what the switches in off would break for this
// project's pools, as fixed sentences that never name an alias.
func (p Project) RoleProblems(off map[string]bool) []string {
	q := p
	q.RolesOff = off
	builders, reviewers := q.switchedOn(p.BuilderAccounts, "worker"), q.switchedOn(p.ReviewAccounts, "reviewer")
	problems := []string{}
	if len(p.BuilderAccounts) > 0 && len(builders) == 0 {
		problems = append(problems, NoBuilderLeft)
	}
	if len(p.ReviewAccounts) > 0 && len(reviewers) == 0 {
		problems = append(problems, NoReviewerLeft)
	}
	if len(p.ReviewAccounts) > 0 && slices.ContainsFunc(builders, func(b string) bool {
		return !slices.ContainsFunc(reviewers, func(r string) bool { return r != b })
	}) {
		problems = append(problems, NoIndependentLeft)
	}
	return problems
}

// SharedRefusal reports that an operator-mapped shared authority cannot be
// used right now. Dispatch must skip this alias without a charged attempt
// and may still reserve on unrelated aliases in the same pool. It never
// falls back to local slots, so an unreachable authority cannot allow extra
// work for the login it guards.
type SharedRefusal struct{ Msg string }

func (e *SharedRefusal) Error() string { return e.Msg }

// sharedIdentityFile stores the capacity identity of one authority
// directory. Its content, not the local mount path, names the lock files,
// so hosts that mount the same export at different paths contend on one
// pool. Mainworks creates the file on first use; operators never edit it.
const sharedIdentityFile = "mw-shared-identity"

// sharedAuthority validates the operator-mapped lock directory for one
// login and returns the directory plus its capacity key. The directory
// must already exist; an unreachable or unusable authority refuses the
// reservation instead of falling back to local slots.
func sharedAuthority(path string) (string, string, error) {
	if !filepath.IsAbs(path) {
		return "", "", &SharedRefusal{fmt.Sprintf("shared authority %q must be an absolute path", path)}
	}
	dir := filepath.Clean(path)
	info, err := os.Stat(dir)
	if err != nil {
		return "", "", &SharedRefusal{fmt.Sprintf("shared authority %q unreachable: %v", dir, err)}
	}
	if !info.IsDir() {
		return "", "", &SharedRefusal{fmt.Sprintf("shared authority %q is not a directory", dir)}
	}
	key, err := sharedIdentity(dir)
	if err != nil {
		return "", "", &SharedRefusal{fmt.Sprintf("shared authority %q unusable: %v", dir, err)}
	}
	return dir, "shared-" + key, nil
}

// sharedIdentity reads the capacity identity of one authority directory,
// creating a random one on first use. The lock serializes creation so two
// hosts reaching the same directory at once agree on one identity.
func sharedIdentity(dir string) (string, error) {
	f, err := os.OpenFile(filepath.Join(dir, sharedIdentityFile), os.O_RDWR|os.O_CREATE, 0600)
	if err != nil {
		return "", err
	}
	defer f.Close()
	if err = syscall.Flock(int(f.Fd()), syscall.LOCK_EX); err != nil {
		return "", err
	}
	defer syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
	data, err := io.ReadAll(io.LimitReader(f, 256))
	if err != nil {
		return "", err
	}
	key := strings.TrimSpace(string(data))
	if key == "" {
		buf := make([]byte, 16)
		if _, err = rand.Read(buf); err != nil {
			return "", err
		}
		key = hex.EncodeToString(buf)
		if err = f.Truncate(0); err != nil {
			return "", err
		}
		if _, err = f.Seek(0, io.SeekStart); err != nil {
			return "", err
		}
		if _, err = f.WriteString(key); err != nil {
			return "", err
		}
	}
	return key, nil
}

// Treat an atomic registry replacement as a new admission decision.
func (p Project) reserveCurrent(name string, snapshot Account) (*os.File, error) {
	dir, key := filepath.Dir(p.Registry), name
	if snapshot.Shared != "" {
		authority, shared, err := sharedAuthority(snapshot.Shared)
		if err != nil {
			return nil, err
		}
		dir, key = authority, shared
	}
	slot, err := reserveSlot(dir, key, snapshot.Slots)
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
		a.MaxCents == snapshot.MaxCents && a.DailyCents == snapshot.DailyCents && slices.Equal(a.Roles, snapshot.Roles) &&
		a.Shared == snapshot.Shared
}

func (a Account) available() bool {
	return a.State == "available" && a.Slots > 0 && time.Now().Before(a.ValidUntil) &&
		(a.Remaining == nil || *a.Remaining > 0) && a.validBudget()
}

// Admits reports whether dispatch would consider this record for role
// ("worker" or "reviewer") on host, apart from state, slots, expiry and
// credit. The dashboard uses it to report Unavailable without details.
func (a Account) Admits(role, host string) bool {
	return slices.Contains(a.Roles, role) && a.Host != "" && a.Host == host && a.validBudget()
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

// ReviewerExtension loads the bound project and its proposed replacement with
// Load and accepts only appended Code Reviewer aliases. Removing that suffix
// must reproduce the bound policy key exactly.
func ReviewerExtension(boundPath, nextPath string) (Project, string, string, []string, error) {
	bound, key, err := Load(boundPath)
	if err != nil {
		return Project{}, "", "", nil, fmt.Errorf("bound project: %w", err)
	}
	next, nextKey, err := Load(nextPath)
	if err != nil {
		return Project{}, "", "", nil, fmt.Errorf("new project: %w", err)
	}
	n := len(bound.ReviewAccounts)
	if n == 0 {
		return Project{}, "", "", nil, errors.New("only an existing nonempty ReviewAccounts pool can be extended")
	}
	if len(next.ReviewAccounts) <= n {
		return Project{}, "", "", nil, errors.New("append at least one new alias to the end of ReviewAccounts")
	}
	added := slices.Clone(next.ReviewAccounts[n:])
	for _, name := range added {
		if slices.Contains(bound.ReviewAccounts, name) {
			return Project{}, "", "", nil, errors.New("new Code Reviewer aliases must be distinct")
		}
	}
	trimmed := next
	trimmed.ReviewAccounts = next.ReviewAccounts[:n]
	if trimmed.policyKey() != key {
		return Project{}, "", "", nil, errors.New("the new project changes more than appending ReviewAccounts")
	}
	return next, key, nextKey, added, nil
}

// BuilderExtension loads the bound project and its proposed replacement with
// Load and accepts only appended Builder aliases. Removing that suffix must
// reproduce the bound policy key exactly, so reviewers, proofs, limits and
// commands stay the same. Every added alias needs a fresh record in the shared
// Registry that admits the worker role on this host, so an unknown,
// unauthorized or unavailable adapter is refused before the policy changes.
// Without a Registry no new account can be verified, so nothing is accepted.
func BuilderExtension(boundPath, nextPath string) (Project, string, string, []string, error) {
	bound, key, err := Load(boundPath)
	if err != nil {
		return Project{}, "", "", nil, fmt.Errorf("bound project: %w", err)
	}
	next, nextKey, err := Load(nextPath)
	if err != nil {
		return Project{}, "", "", nil, fmt.Errorf("new project: %w", err)
	}
	n := len(bound.BuilderAccounts)
	if n == 0 {
		return Project{}, "", "", nil, errors.New("only an existing nonempty BuilderAccounts pool can be extended")
	}
	if len(next.BuilderAccounts) <= n {
		return Project{}, "", "", nil, errors.New("append at least one new alias to the end of BuilderAccounts")
	}
	added := slices.Clone(next.BuilderAccounts[n:])
	for i, name := range added {
		if slices.Contains(bound.BuilderAccounts, name) || slices.Contains(added[:i], name) {
			return Project{}, "", "", nil, errors.New("new Builder aliases must be distinct")
		}
	}
	trimmed := next
	trimmed.BuilderAccounts = next.BuilderAccounts[:n]
	if trimmed.policyKey() != key {
		return Project{}, "", "", nil, errors.New("the new project changes more than appending BuilderAccounts")
	}
	if next.Registry == "" {
		return Project{}, "", "", nil, errors.New("extend-builders needs a shared Registry to verify each new Builder account; without one no alias is accepted")
	}
	accounts, err := next.Accounts()
	if err != nil {
		return Project{}, "", "", nil, fmt.Errorf("read the account registry: %w", err)
	}
	host, err := os.Hostname()
	if err != nil {
		return Project{}, "", "", nil, fmt.Errorf("read this host name: %w", err)
	}
	for _, name := range added {
		a, ok := accounts[name]
		switch {
		case !ok:
			return Project{}, "", "", nil, fmt.Errorf("new Builder alias %s has no registry record", name)
		case !a.Admits("worker", host):
			return Project{}, "", "", nil, fmt.Errorf("new Builder alias %s is not eligible as a worker on this host", name)
		case !a.available():
			return Project{}, "", "", nil, fmt.Errorf("new Builder alias %s is not currently available", name)
		}
	}
	return next, key, nextKey, added, nil
}
