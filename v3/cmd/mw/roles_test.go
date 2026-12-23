package main

import (
	"errors"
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

// A role change names a configured alias by position and public label, stays
// within its pool and enrollment, and never weakens independent review.
func TestRoleChangeChecks(t *testing.T) {
	p := runner.Project{BuilderAccounts: []string{"blue", "green"}, ReviewAccounts: []string{"green", "gold"}}
	yes := func(string, string) (bool, error) { return true, nil }
	if name, code, _ := validateRole(p, 2, "green", ledger.RoleBuild, false, yes); code != 0 || name != "green" {
		t.Fatal(name, code)
	}
	for _, c := range []struct {
		agent   int
		alias   string
		role    string
		enabled bool
		code    int
	}{
		{2, "green", "test", false, http.StatusBadRequest},
		{2, "green", "qa", true, http.StatusBadRequest},
		{0, "blue", ledger.RoleBuild, false, http.StatusConflict},
		{4, "gold", ledger.RoleReview, false, http.StatusConflict},
		{1, "green", ledger.RoleBuild, false, http.StatusConflict},
		{1, "blue", ledger.RoleReview, false, http.StatusBadRequest},
		{3, "gold", ledger.RoleBuild, true, http.StatusBadRequest},
	} {
		if _, code, message := validateRole(p, c.agent, c.alias, c.role, c.enabled, yes); code != c.code || message == "" {
			t.Errorf("%+v: %d %q", c, code, message)
		}
	}
	// Turning a role on needs enrollment once a registry exists. Turning it off never does.
	p.Registry = "/srv/private/accounts.json"
	no := func(string, string) (bool, error) { return false, nil }
	broken := func(string, string) (bool, error) { return false, errors.New("unreadable") }
	if _, code, _ := validateRole(p, 3, "gold", ledger.RoleReview, true, no); code != http.StatusConflict {
		t.Fatal(code)
	}
	if _, code, _ := validateRole(p, 3, "gold", ledger.RoleReview, true, broken); code != http.StatusServiceUnavailable {
		t.Fatal(code)
	}
	if name, code, _ := validateRole(p, 3, "gold", ledger.RoleReview, false, broken); code != 0 || name != "gold" {
		t.Fatal(name, code)
	}
	// Turning gold off would leave green, a Builder, without an independent reviewer.
	goldOff := map[string]bool{ledger.RoleKey("gold", ledger.RoleReview): true}
	if err := roleFloor(p, nil, goldOff); err == nil || err.Error() != runner.NoIndependentLeft {
		t.Fatal(err)
	}
	if err := roleFloor(p, nil, map[string]bool{ledger.RoleKey("green", ledger.RoleReview): true}); err != nil {
		t.Fatal(err)
	}
	// A problem the project already has never blocks another change.
	if err := roleFloor(p, goldOff, map[string]bool{ledger.RoleKey("gold", ledger.RoleReview): true, ledger.RoleKey("blue", ledger.RoleBuild): true}); err != nil {
		t.Fatal(err)
	}
	if err := roleFloor(p, nil, map[string]bool{ledger.RoleKey("blue", ledger.RoleBuild): true, ledger.RoleKey("green", ledger.RoleBuild): true}); err == nil || err.Error() != runner.NoBuilderLeft {
		t.Fatal(err)
	}
	// The snapshot locks exactly the switches the floor refuses.
	p.Registry = ""
	snap := agentSnapshotWith(p, nil, ledger.RoleSettings{Revision: 7}, true, time.Now())
	if !snap.Editable || snap.RoleRevision != 7 {
		t.Fatal(snap)
	}
	locks := map[string]string{}
	for _, a := range snap.Agents {
		for role, why := range a.Locked {
			locks[a.Alias+" "+role] = why
		}
	}
	want := map[string]string{"blue Builder": "", "green Builder": "", "green Code Reviewer": "", "gold Code Reviewer": runner.NoIndependentLeft}
	if len(locks) != len(want) {
		t.Fatal(locks)
	}
	for k, v := range want {
		if locks[k] != v {
			t.Fatal(k, locks[k])
		}
	}
	rows := dashboard.AgentRows(snap, time.Now())
	if c := rows[2].Capabilities[1]; c.Role != "Review" || c.Editable || c.Action != runner.NoIndependentLeft {
		t.Fatal(c)
	}
	if c := rows[0].Capabilities[0]; c.Role != "Build" || !c.Editable || !c.Effective {
		t.Fatal(c)
	}
}

// Only the operator listener registers the role switch. The shared
// dashboard has no handler, so a POST there never writes.
func TestRoleSwitchOperatorOnly(t *testing.T) {
	for _, operator := range []bool{false, true} {
		m := http.NewServeMux()
		m.HandleFunc("GET /api/agents", func(http.ResponseWriter, *http.Request) {})
		registerRoleSwitch(m, operator, nil, func() runner.Project { return runner.Project{} })
		req := httptest.NewRequest(http.MethodPost, "/api/agents/roles", strings.NewReader("{}"))
		if _, pattern := m.Handler(req); (pattern == "POST /api/agents/roles") != operator {
			t.Fatal(operator, pattern)
		}
		if !operator {
			rec := httptest.NewRecorder()
			m.ServeHTTP(rec, req)
			if rec.Code < 400 {
				t.Fatal("shared listener accepted a role change", rec.Code)
			}
		}
	}
}

// Both listeners reread the project file, so a running mw serve lists the
// same aliases as mw operator after the pools change. An unreadable file or
// another repository keeps the startup project.
func TestLiveProject(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "project.json")
	write := func(body string) {
		t.Helper()
		if err := os.WriteFile(path, []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
	}
	project := func(builders string) string {
		return `{"Repo":"` + dir + `","Seconds":30,"Builder":"false","TestRunner":"false","Review":"false","Validate":"false","Deploy":"false","Live":"false","BuilderAccounts":` + builders + `,"ReviewAccounts":["red"]}`
	}
	write(project(`["blue"]`))
	started, _, err := runner.Load(path)
	if err != nil {
		t.Skip("this host rejects the minimal project:", err)
	}
	if got := liveProject("", started).AgentAliases(); !slices.Equal(got, []string{"blue", "red"}) {
		t.Fatal(got)
	}
	write(project(`["green", "blue"]`))
	if got := liveProject(path, started).AgentAliases(); !slices.Equal(got, []string{"green", "blue", "red"}) {
		t.Fatal("shared listener kept stale pools", got)
	}
	other := started
	other.Repo = filepath.Join(dir, "other.git")
	if got := liveProject(path, other).AgentAliases(); !slices.Equal(got, []string{"blue", "red"}) {
		t.Fatal("another repository's file was used", got)
	}
	write("{")
	if got := liveProject(path, started).AgentAliases(); !slices.Equal(got, []string{"blue", "red"}) {
		t.Fatal("unreadable file replaced the startup project", got)
	}
}
