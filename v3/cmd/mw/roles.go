package main

import (
	"encoding/json"
	"errors"
	"io"
	"maps"
	"net/http"
	"os"
	"slices"

	"mainworks.local/v3/internal/dashboard"
	"mainworks.local/v3/internal/ledger"
	"mainworks.local/v3/internal/runner"
)

// liveProject rereads the project file at path so the shared mw serve and the
// private mw operator list the same configured aliases and pools, even when
// one of them started before the file changed. A file that cannot be loaded
// or names another repository keeps the project loaded at startup.
func liveProject(path string, started runner.Project) runner.Project {
	if path == "" {
		return started
	}
	next, _, err := runner.Load(path)
	if err != nil || next.Repo != started.Repo {
		return started
	}
	return next
}

// floorError is a fixed reason a switch would weaken dispatch.
type floorError string

func (e floorError) Error() string { return string(e) }

// roleFloor refuses switches that add a problem the current ones do not
// have: no Builder, no Code Reviewer, or a Builder without an independent
// Code Reviewer. Problems the project file already has never block a change.
func roleFloor(p runner.Project, before, after map[string]bool) error {
	had := p.RoleProblems(before)
	for _, problem := range p.RoleProblems(after) {
		if !slices.Contains(had, problem) {
			return floorError(problem)
		}
	}
	return nil
}

// toggled returns off with one alias and switch key turned on or off.
func toggled(off map[string]bool, alias, key string, enabled bool) map[string]bool {
	next := maps.Clone(off)
	if next == nil {
		next = map[string]bool{}
	}
	if enabled {
		delete(next, ledger.RoleKey(alias, key))
	} else {
		next[ledger.RoleKey(alias, key)] = true
	}
	return next
}

// roleLock says why the switch for one configured role cannot flip now.
// Empty means it can. Turning a role on needs registry enrollment.
func roleLock(p runner.Project, off map[string]bool, alias, role string, health *runner.Account, host string) string {
	key := roleKeys[role]
	enabling := off[ledger.RoleKey(alias, key)]
	if enabling && p.Registry != "" && (health == nil || !health.Admits(registryRoles[role], host)) {
		return "Enroll the alias for this role in the shared registry before turning it on"
	}
	if err := roleFloor(p, off, toggled(off, alias, key, enabling)); err != nil {
		return err.Error()
	}
	return ""
}

// validateRole maps a request to a configured alias without trusting the
// client: the position must still show the same public label, the alias
// must be in the pool, and turning a role on needs enrollment. It returns
// the alias, or a status code and a fixed message.
func validateRole(p runner.Project, agent int, alias, role string, enabled bool, enrolled func(name, registryRole string) (bool, error)) (string, int, string) {
	if role != ledger.RoleBuild && role != ledger.RoleReview {
		return "", http.StatusBadRequest, "Only Build and Review can be changed here. Tests and QA stay with the trusted runners."
	}
	aliases := p.AgentAliases()
	if agent < 1 || agent > len(aliases) || dashboard.PublicAlias(aliases[agent-1], agent) != alias {
		return "", http.StatusConflict, "The agent list changed. Reload and try again."
	}
	name, pool, registryRole := aliases[agent-1], p.BuilderAccounts, "worker"
	if role == ledger.RoleReview {
		pool, registryRole = p.ReviewAccounts, "reviewer"
	}
	if !slices.Contains(pool, name) {
		return "", http.StatusBadRequest, "This alias is not in that pool in the project file."
	}
	if enabled && p.Registry != "" {
		ok, err := enrolled(name, registryRole)
		if err != nil {
			return "", http.StatusServiceUnavailable, "Enrollment cannot be confirmed now. Try again shortly."
		}
		if !ok {
			return "", http.StatusConflict, "This alias is not enrolled for that role on this Coordinator."
		}
	}
	return name, 0, ""
}

// roleAction serves POST /api/agents/roles on the private operator listener
// only. One Build or Review switch changes per request, transactionally,
// with history, and the reply carries the state read back from the ledger.
func roleAction(s *ledger.Store, project func() runner.Project) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Cache-Control", "no-store")
		reply := func(code int, body any) {
			w.WriteHeader(code)
			json.NewEncoder(w).Encode(body)
		}
		refuse := func(code int, message string) { reply(code, map[string]string{"error": message}) }
		var in struct {
			Agent    int    `json:"agent"`
			Alias    string `json:"alias"`
			Role     string `json:"role"`
			Enabled  *bool  `json:"enabled"`
			Revision *int64 `json:"revision"`
		}
		dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096))
		dec.DisallowUnknownFields()
		if r.Header.Get("Content-Type") != "application/json" || dec.Decode(&in) != nil || dec.Decode(new(any)) != io.EOF || in.Enabled == nil || in.Revision == nil {
			refuse(http.StatusBadRequest, "Expected agent, alias, role, enabled and revision.")
			return
		}
		p := project()
		host, _ := os.Hostname()
		name, code, message := validateRole(p, in.Agent, in.Alias, in.Role, *in.Enabled, func(name, registryRole string) (bool, error) {
			accounts, err := p.Accounts()
			return err == nil && accounts[name].Admits(registryRole, host), err
		})
		if code != 0 {
			refuse(code, message)
			return
		}
		next, err := s.SetRole(r.Context(), name, in.Role, *in.Enabled, *in.Revision, "Factory Settings", func(current, next ledger.RoleSettings) error {
			return roleFloor(p, current.Off, next.Off)
		})
		var floor floorError
		switch {
		case errors.Is(err, ledger.ErrStaleRoles):
			refuse(http.StatusConflict, "Settings changed since this page read them. Reload and try again.")
		case errors.As(err, &floor):
			refuse(http.StatusConflict, string(floor))
		case err != nil:
			refuse(http.StatusServiceUnavailable, "Unable to confirm change. Refresh before retrying.")
		default:
			reply(http.StatusOK, map[string]any{"ok": true, "revision": next.Revision, "enabled": !next.Off[ledger.RoleKey(name, in.Role)]})
		}
	}
}

// registerRoleSwitch adds the Build and Review switch endpoint only on the
// private operator listener. The shared mw serve never registers it, so a
// POST there is refused by the mux and never reaches the ledger.
func registerRoleSwitch(m *http.ServeMux, operator bool, s *ledger.Store, project func() runner.Project) {
	if operator {
		m.HandleFunc("POST /api/agents/roles", roleAction(s, project))
	}
}
