package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"mainworks.local/v3/internal/dashboard"
	"mainworks.local/v3/internal/ledger"
	"mainworks.local/v3/internal/runner"
)

// The Agents tab reuses the mw agents aggregation and publishes only
// sanitized rows for this project's configured aliases.
func TestAgentSnapshot(t *testing.T) {
	now := time.Now()
	zero := int64(0)
	registry := filepath.Join(t.TempDir(), "private-status.json")
	fresh := now.Add(time.Hour)
	// Dispatch admits only records naming this machine, so eligible fixtures do too.
	host, err := os.Hostname()
	if err != nil {
		t.Fatal(err)
	}
	accounts := map[string]runner.Account{
		"blue":          {Host: host, Roles: []string{"worker"}, State: "exhausted", Slots: 1, DailyCents: 777777, MaxCents: 555555, ValidUntil: fresh},
		"green": {Host: host, Roles: []string{"worker", "reviewer"}, State: "available", Slots: 1, ValidUntil: fresh,
			Agents: map[string]runner.AgentSetup{"worker": {Harness: "claude-code", Model: "opus"}, "reviewer": {Harness: "codex", Model: "gpt-5"}}},
		"gold":          {Host: host, Roles: []string{"reviewer"}, State: "available", Slots: 2, ValidUntil: now.Add(-time.Minute)},
		"teal":          {Host: host, Roles: []string{"reviewer"}, State: "available", Slots: 2, Remaining: &zero, ValidUntil: fresh},
		"rose": {Host: "secret-host", Roles: []string{"worker"}, State: "available", Slots: 1, ValidUntil: fresh,
			Agents: map[string]runner.AgentSetup{"worker": {Harness: "claude-code", Model: "sk-ant-api03-AbCdEf0123456789AbCdEf0123"}}},
		"plum":          {Host: host, Roles: []string{"reviewer"}, State: "available", Slots: 1, ValidUntil: fresh},
		"other-project": {Host: "secret-host", State: "available", Slots: 3, ValidUntil: fresh},
	}
	data, err := json.Marshal(accounts)
	if err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(registry, data, 0600); err != nil {
		t.Fatal(err)
	}
	p := runner.Project{BuilderAccounts: []string{"blue", "green", "alice@example.com", "rose", "plum"}, ReviewAccounts: []string{"green", "gold", "teal"}, Registry: registry}
	soon, past := now.Add(time.Minute), now.Add(-time.Minute)
	work := []ledger.Work{{ID: 7, Account: "green", Expires: &soon}, {ID: 8, Account: "blue", Expires: &past}, {ID: 9, Account: "other-project", Expires: &soon}}

	// mw agents keeps the full private records.
	pool, err := p.AgentPool(work, now)
	if err != nil || len(pool) != 7 || pool["other-project"] != nil || pool["blue"].Health == nil || pool["blue"].Health.Host != host ||
		!slices.Equal(pool["green"].Active, []int64{7}) || len(pool["blue"].Active) != 0 || pool["alice@example.com"].Health != nil ||
		!slices.Equal(pool["green"].Roles, []string{"Builder", "Code Reviewer"}) {
		t.Fatal(pool, err)
	}

	m := http.NewServeMux()
	dashboard.RegisterAgentList(m, func(context.Context) (dashboard.AgentSnapshot, error) { return agentSnapshot(p, work, now), nil })
	rec := httptest.NewRecorder()
	m.ServeHTTP(rec, httptest.NewRequest("GET", "/api/agents", nil))
	body := rec.Body.String()
	for _, private := range []string{"secret-host", "alice", "example", "777777", "555555", "other-project", "private-status", "cents", "remaining", "host", "worker", "sk-ant"} {
		if strings.Contains(body, private) {
			t.Fatal("leaked", private, body)
		}
	}
	var got struct {
		Agents []struct {
			Alias, Status, Reason string
			Active                []int64
			Setup                 []struct{ Role, Harness, Model string }
		}
	}
	if err = json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatal(err, body)
	}
	want := []string{"blue Exhausted", "green Busy", "Agent 3 Unknown", "rose Unavailable", "plum Unavailable", "gold Unknown", "teal Exhausted"}
	if len(got.Agents) != len(want) {
		t.Fatal(body)
	}
	for i, a := range got.Agents {
		if a.Alias+" "+a.Status != want[i] {
			t.Errorf("row %d = %s %s, want %s", i, a.Alias, a.Status, want[i])
		}
	}
	if got.Agents[5].Reason != "Health record expired" || got.Agents[3].Reason != "Not eligible for its role on this Coordinator" || got.Agents[4].Reason != got.Agents[3].Reason ||
		!slices.Equal(got.Agents[1].Active, []int64{7}) || len(got.Agents[0].Active) != 0 {
		t.Fatal(body)
	}
	type setup = struct{ Role, Harness, Model string }
	if !slices.Equal(got.Agents[1].Setup, []setup{{"Builder", "claude-code", "opus"}, {"Code Reviewer", "codex", "gpt-5"}}) ||
		!slices.Equal(got.Agents[3].Setup, []setup{{"Builder", "claude-code", ""}}) ||
		!slices.Equal(got.Agents[2].Setup, []setup{{"Builder", "", ""}}) {
		t.Fatal("harness and model labels", body)
	}

	// An unreadable registry fails mw agents but leaves the tab with Unknown rows.
	p.Registry = filepath.Join(t.TempDir(), "missing.json")
	if _, err := p.AgentPool(work, now); err == nil {
		t.Fatal("missing registry accepted")
	}
	for _, row := range dashboard.AgentRows(agentSnapshot(p, work, now), now) {
		if row.Status != "Unknown" || row.Reason != "Health registry unreadable" {
			t.Fatal(row)
		}
	}
}

// Settings come from the loaded project and never publish its paths.
func TestProjectSettings(t *testing.T) {
	p := runner.Project{ReleaseStrategy: "adaptive", MaxBatchSize: 3, Seconds: 600, Rollback: "/opt/private/rollback", Machines: "/srv/private/machines.json",
		BuilderAccounts: []string{"blue"}, ReviewAccounts: []string{"gold"}}
	m := http.NewServeMux()
	dashboard.RegisterSettings(m, projectSettings(p))
	rec := httptest.NewRecorder()
	m.ServeHTTP(rec, httptest.NewRequest("GET", "/api/settings", nil))
	want := `{"release_strategy":"adaptive","max_batch_size":3,"assignment_seconds":600,"lease_seconds":1230,"machines":true,"single_merge_writer":true,"independent_review":true}`
	if rec.Body.String() != want {
		t.Fatal(rec.Body.String())
	}
	s := projectSettings(runner.Project{Seconds: 60})
	if s.ReleaseStrategy != "individual" || s.MaxBatchSize > 1 || s.LeaseSeconds != 90 || s.Machines || s.IndependentReview || !s.SingleMergeWriter {
		t.Fatal(s)
	}
}
