package main

import (
	"os"
	"time"

	"mainworks.local/v3/internal/dashboard"
	"mainworks.local/v3/internal/ledger"
	"mainworks.local/v3/internal/runner"
)

// agentSnapshot reduces the mw agents aggregation for the dashboard. Each
// record contributes only its state, slot count, expiry, whether credit is
// at zero and whether dispatch could admit it here. Hosts, record roles,
// spending limits and balances stay private.
func agentSnapshot(p runner.Project, work []ledger.Work, now time.Time) dashboard.AgentSnapshot {
	pool, err := p.AgentPool(work, now)
	host, _ := os.Hostname()
	snap := dashboard.AgentSnapshot{Registry: p.Registry != "", HealthOK: err == nil}
	for _, name := range p.AgentAliases() {
		entry := pool[name]
		in := dashboard.AgentInput{Alias: name, Roles: entry.Roles, Active: entry.Active}
		if a := entry.Health; a != nil {
			in.Health = &dashboard.AgentHealth{State: a.State, Slots: a.Slots, Exhausted: a.Remaining != nil && *a.Remaining <= 0,
				Ineligible: !admitted(*a, entry.Roles, host), ValidUntil: a.ValidUntil, Setup: map[string]dashboard.AgentSetup{}}
			for role, key := range registryRoles {
				harness, model := a.Setup(key)
				in.Health.Setup[role] = dashboard.AgentSetup{Harness: harness, Model: model}
			}
		}
		snap.Agents = append(snap.Agents, in)
	}
	return snap
}

// registryRoles maps dashboard role names to registry roles.
var registryRoles = map[string]string{"Builder": "worker", "Code Reviewer": "reviewer"}

// admitted applies the dispatch checks that do not depend on freshness:
// some configured role must be allowed by the record on this Coordinator
// within a valid budget.
func admitted(a runner.Account, roles []string, host string) bool {
	for _, role := range roles {
		if a.Admits(registryRoles[role], host) {
			return true
		}
	}
	return false
}

// projectSettings reads the effective limits for Factory Settings from the
// loaded project. Only counts and flags leave this function.
func projectSettings(p runner.Project) dashboard.Settings {
	s := dashboard.Settings{ReleaseStrategy: "individual", MaxBatchSize: p.BatchLimit(), AssignmentSeconds: p.Seconds,
		LeaseSeconds: int(p.Lease() / time.Second), Machines: p.Machines != "",
		// The ledger serializes publication for every project. Reviewer
		// independence is checked whenever a reviewer pool exists.
		SingleMergeWriter: true, IndependentReview: len(p.ReviewAccounts) > 0}
	if s.MaxBatchSize > 1 {
		s.ReleaseStrategy = "adaptive"
	}
	return s
}
