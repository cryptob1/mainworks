package dashboard

import (
	"context"
	"encoding/json"
	"net/http"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"mainworks.local/v3/internal/ledger"
)

// Agents is the public summary behind the shared header. Counts describe the
// project file, not availability. The Factory Agents tab reads /api/agents.
type Agents struct {
	Name      string `json:"name"`
	Builders  int    `json:"builders"`
	Reviewers int    `json:"reviewers"`
	Registry  bool   `json:"registry"`
}

const fallbackLabel = "Project"

var (
	plainLabel = regexp.MustCompile(`^[\p{L}\p{N}](?:[\p{L}\p{N} ._-]{0,46}[\p{L}\p{N}])?$`)
	// Digests, tokens and similar identifiers can be private even when plain.
	opaqueLabel   = regexp.MustCompile(`^(?:[0-9a-fA-F]{16,}|[A-Za-z0-9_-]{32,})$`)
	genericLabels = map[string]bool{
		"app": true, "bare": true, "checkout": true, "code": true, "default": true, "git": true, "home": true,
		"main": true, "master": true, "mirror": true, "origin": true, "private": true, "project": true,
		"projects": true, "repo": true, "repos": true, "repository": true, "root": true, "secret": true,
		"source": true, "src": true, "temp": true, "test": true, "tmp": true, "work": true, "workspace": true,
	}
)

func publicLabel(s string) bool {
	return plainLabel.MatchString(s) && !opaqueLabel.MatchString(s) && !strings.Contains(s, "..") && !genericLabels[strings.ToLower(s)]
}

// ProjectLabel picks the public display name once at startup. A plain
// MW_PROJECT_NAME wins. Otherwise use the repository folder without .git,
// never its path. Generic or private-looking values become Project.
func ProjectLabel(name, repo string) string {
	if name = strings.TrimSpace(name); publicLabel(name) {
		return name
	}
	if repo != "" {
		if base := strings.TrimSuffix(filepath.Base(repo), ".git"); publicLabel(base) {
			return base
		}
	}
	return fallbackLabel
}

// RegisterAgents publishes the header label and configured pool sizes.
func RegisterAgents(m *http.ServeMux, a Agents) {
	if !publicLabel(a.Name) && a.Name != fallbackLabel {
		a.Name = fallbackLabel
	}
	a.Builders, a.Reviewers = max(a.Builders, 0), max(a.Reviewers, 0)
	body, _ := json.Marshal(a)
	m.HandleFunc("GET /api/project", func(w http.ResponseWriter, r *http.Request) {
		write(w, "application/json", body)
	})
}

// AgentHealth is the part of a registry record the Agents tab may use. The
// caller reduces any credit balance to Exhausted and the host, role and
// budget checks of dispatch to Ineligible. Hosts, spending limits, balances,
// registry paths and provider responses never reach this package.
type AgentHealth struct {
	State      string
	Slots      int
	Exhausted  bool
	Ineligible bool
	ValidUntil time.Time

	// Harness and model labels per configured role, keyed Builder or Code Reviewer.
	Setup map[string]AgentSetup

	// Admits says per configured role whether the record enrolls the alias
	// for it on this Coordinator within a valid budget.
	Admits map[string]bool
}

// AgentSetup is the registry's harness and model for one role.
type AgentSetup struct{ Harness, Model string }

// AgentInput is one configured alias from the mw agents aggregation.
type AgentInput struct {
	Alias  string
	Roles  []string
	Health *AgentHealth
	Active []int64

	// Disabled marks roles an operator turned off in Factory Settings, keyed
	// Builder or Code Reviewer. Locked gives a fixed reason a role's switch
	// cannot change now. Neither is ever inferred from a login.
	Disabled map[string]bool
	Locked   map[string]string
}

// AgentSnapshot lists this project's configured aliases in pool order.
type AgentSnapshot struct {
	Agents   []AgentInput
	Registry bool
	HealthOK bool

	// Editable is true only on the private operator listener. RoleRevision
	// is the switch history the rows were read at.
	Editable     bool
	RoleRevision int64
}

// AgentRow is the public projection of one alias. Status is one of
// Available, Busy, Exhausted, Unavailable or Unknown.
type AgentRow struct {
	Alias      string     `json:"alias"`
	Roles      []string   `json:"roles"`
	Status     string     `json:"status"`
	Reason     string     `json:"reason"`
	Slots      *int       `json:"slots,omitempty"`
	Occupied   int        `json:"occupied"`
	Active     []int64    `json:"active"`
	ValidUntil *time.Time `json:"valid_until,omitempty"`

	// Setup lists the harness and model per role. Empty means unknown.
	Setup []RoleSetup `json:"setup"`

	// Agent is the 1-based position in pool order, the handle a switch uses.
	// Capabilities lists Build, Review, Test and QA in that order.
	Agent        int          `json:"agent"`
	Capabilities []Capability `json:"capabilities"`
}

// RoleSetup is one role's public harness and model labels.
type RoleSetup struct {
	Role    string `json:"role"`
	Harness string `json:"harness"`
	Model   string `json:"model"`
}

// Capability is one role of an alias. Configured and On are the project
// file and the Factory Settings switch. Effective says whether dispatch
// would give the alias new work in that role now, with a plain Reason.
// Editable and Action say whether the switch can change and why not.
type Capability struct {
	Role       string `json:"role"`
	Key        string `json:"key"`
	Configured bool   `json:"configured"`
	On         bool   `json:"on"`
	Effective  bool   `json:"effective"`
	Editable   bool   `json:"editable"`
	Reason     string `json:"reason"`
	Action     string `json:"action"`
}

// Short plain aliases only. Emails, hosts, paths and tokens fail this test.
var shortAlias = regexp.MustCompile(`^[A-Za-z0-9](?:[A-Za-z0-9_-]{0,22}[A-Za-z0-9])?$`)

func publicAlias(alias string, n int) string {
	if shortAlias.MatchString(alias) && !opaqueLabel.MatchString(alias) {
		return alias
	}
	return "Agent " + strconv.Itoa(n)
}

// PublicAlias is the label a row shows for the alias at 1-based position n.
// The operator role switch compares it to refuse a changed list.
func PublicAlias(alias string, n int) string { return publicAlias(alias, n) }

// AgentRows derives each status from fixed rules. A missing, expired or
// unreadable health record is Unknown. Occupied slots and active work
// count this project's unexpired assignments only.
func AgentRows(snap AgentSnapshot, now time.Time) []AgentRow {
	missing := "No health record"
	switch {
	case !snap.Registry:
		missing = "No shared registry configured"
	case !snap.HealthOK:
		missing = "Health registry unreadable"
	}
	rows := make([]AgentRow, 0, len(snap.Agents))
	for i, a := range snap.Agents {
		active := append([]int64{}, a.Active...)
		slices.Sort(active)
		row := AgentRow{Agent: i + 1, Alias: publicAlias(a.Alias, i+1), Roles: []string{}, Occupied: len(active), Active: active}
		for _, role := range a.Roles {
			if (role == "Builder" || role == "Code Reviewer") && !slices.Contains(row.Roles, role) {
				row.Roles = append(row.Roles, role)
			}
		}
		h := a.Health
		if !snap.Registry || !snap.HealthOK {
			h = nil
		}
		row.Setup = []RoleSetup{}
		for _, role := range row.Roles {
			s := RoleSetup{Role: role}
			if h != nil {
				s.Harness, s.Model = ledger.AgentLabel(h.Setup[role].Harness), ledger.AgentLabel(h.Setup[role].Model)
			}
			row.Setup = append(row.Setup, s)
		}
		switch {
		case h == nil:
			row.Status, row.Reason = "Unknown", missing
		case !now.Before(h.ValidUntil):
			row.Status, row.Reason = "Unknown", "Health record expired"
		case h.Exhausted || h.State == "exhausted":
			row.Status, row.Reason = "Exhausted", "Credit used up. Waiting for a fresh observation."
		// An unavailable probe may omit the reviewer role and its slots.
		// That alone says nothing about the configured permissions or limit.
		case h.State == "unavailable":
			row.Status, row.Reason = "Unavailable", "Waiting for a successful account check before assigning new work"
			if row.Occupied > 0 {
				row.Reason = "Work is assigned. New assignments wait for a successful account check"
			}
		case h.Ineligible:
			row.Status, row.Reason = "Unavailable", "Not eligible for its role on this Coordinator"
		case h.State != "available" || h.Slots <= 0:
			row.Status, row.Reason = "Unavailable", "Not accepting new work"
		case row.Occupied >= h.Slots:
			row.Status, row.Reason = "Busy", "Every slot in use by this project"
		default:
			row.Status, row.Reason = "Available", "Healthy with a free slot"
		}
		if h != nil && !h.ValidUntil.IsZero() {
			until := h.ValidUntil.UTC().Truncate(time.Second)
			row.ValidUntil = &until
		}
		if row.Status != "Unknown" && !(h.State == "unavailable" && h.Slots == 0) {
			slots := h.Slots
			row.Slots = &slots
		}
		row.Capabilities = capabilities(a, row, h, now, snap.Registry, snap.Editable, missing)
		rows = append(rows, row)
	}
	return rows
}

// capabilities derives Build, Review, Test and QA for one row. A role is
// configured only by the project pools and switched only by an operator,
// never inferred from a login or from the roles a registry record lists.
func capabilities(a AgentInput, row AgentRow, h *AgentHealth, now time.Time, registry, editable bool, missing string) []Capability {
	caps := make([]Capability, 0, 4)
	for _, s := range []struct{ label, role, key, pool, work string }{
		{"Build", "Builder", ledger.RoleBuild, "BuilderAccounts", "building"},
		{"Review", "Code Reviewer", ledger.RoleReview, "ReviewAccounts", "review"},
	} {
		c := Capability{Role: s.label, Key: s.key, Configured: slices.Contains(row.Roles, s.role)}
		c.On = c.Configured && !a.Disabled[s.role]
		switch {
		case !c.Configured:
			c.Reason = "Not in " + s.pool + " in the project file"
		case !c.On:
			c.Reason = "Turned off in Factory Settings"
		case !registry:
			c.Effective = true
			c.Reason = "Takes new " + s.work + " work. Without a shared registry, health is not checked"
		case h == nil:
			c.Reason = missing + ". Enrollment cannot be confirmed"
		case !h.Admits[s.role]:
			c.Reason = "Not enrolled for " + s.work + " on this Coordinator"
		case !now.Before(h.ValidUntil):
			c.Reason = "Health record expired. Waiting for a fresh account check"
		case row.Status == "Available" || row.Status == "Busy":
			c.Effective = true
			c.Reason = "Takes new " + s.work + " work"
			if row.Status == "Busy" {
				c.Reason += " when a slot frees"
			}
			if ledger.AgentLabel(h.Setup[s.role].Harness) == "" {
				c.Reason += ". No launcher is recorded for this role"
			}
		default:
			c.Reason = "On, but the account is " + strings.ToLower(row.Status)
		}
		switch {
		case !editable:
			c.Action = "Read only here. Use the operator dashboard to change it"
		case !c.Configured:
			c.Action = "Add the alias to " + s.pool + " in the project file"
		case a.Locked[s.role] != "":
			c.Action = a.Locked[s.role]
		default:
			c.Editable = true
		}
		caps = append(caps, c)
	}
	never := "Coding accounts never receive test evidence credentials"
	return append(caps,
		Capability{Role: "Test", Reason: "Tests run on the trusted Test Runner, never on a coding account", Action: never},
		Capability{Role: "QA", Reason: "Validation and QA run on the trusted Validator, never on a coding account", Action: never})
}

// RegisterAgentList serves the Factory Agents tab. read reuses the mw agents
// aggregation. Only sanitized rows for configured aliases leave the process.
func RegisterAgentList(m *http.ServeMux, read func(context.Context) (AgentSnapshot, error)) {
	m.HandleFunc("GET /api/agents", func(w http.ResponseWriter, r *http.Request) {
		snap, err := read(r.Context())
		var body []byte
		if err == nil {
			now := time.Now()
			body, err = json.Marshal(struct {
				CheckedAt      time.Time  `json:"checked_at"`
				Registry       bool       `json:"registry"`
				HealthReadable bool       `json:"health_readable"`
				Agents         []AgentRow `json:"agents"`
				Editable       bool       `json:"editable"`
				RoleRevision   int64      `json:"role_revision"`
			}{now.UTC().Truncate(time.Second), snap.Registry, snap.Registry && snap.HealthOK, AgentRows(snap, now), snap.Editable, snap.RoleRevision})
		}
		if err != nil {
			w.Header().Set("Cache-Control", "no-store")
			http.Error(w, "Agent status unavailable", http.StatusServiceUnavailable)
			return
		}
		write(w, "application/json", body)
	})
}

// Settings are the effective delivery limits under Factory Settings. The
// caller derives them from the trusted project file at startup. Only fixed
// words, counts and flags are published, never paths or commands.
type Settings struct {
	ReleaseStrategy   string `json:"release_strategy"`
	MaxBatchSize      int    `json:"max_batch_size"`
	AssignmentSeconds int    `json:"assignment_seconds"`
	LeaseSeconds      int    `json:"lease_seconds"`
	Machines          bool   `json:"machines"`
	TestLanes         int    `json:"test_lanes"`
	SingleMergeWriter bool   `json:"single_merge_writer"`
	IndependentReview bool   `json:"independent_review"`
	// Lead roles, resolved with the same precedence as mw goal: the
	// project setting wins, MW_PLANNER keeps older installations working.
	LeadPlanner  bool `json:"lead_planner"`
	LeadFollowUp bool `json:"lead_follow_up"`
	// Automatic Lead investigation of blocked QA holds, from LeadQA.
	LeadQA bool `json:"lead_qa_investigation"`

	// Browser QA limits of one interactive run, from InteractiveSteps and
	// InteractiveMinutes. Zero when interactive QA is not configured.
	InteractiveQA      bool `json:"interactive_qa"`
	InteractiveSteps   int  `json:"interactive_steps"`
	InteractiveMinutes int  `json:"interactive_minutes"`
	// Effective per-host Test Runner admission slots from MW_TEST_SLOTS on
	// this Coordinator. Empty resolves to the default of two; 1 to 16 is the
	// configured count; zero means the configured value is invalid, so the
	// adapters admit no test jobs until the operator checks MW_TEST_SLOTS.
	TestSlots int `json:"test_slots"`
	// Adaptive releases: the shared-candidate size learned from real
	// outcomes while it is below MaxBatchSize, with one fixed reason.
	EffectiveBatchSize int    `json:"effective_batch_size,omitempty"`
	BatchReason        string `json:"batch_reason,omitempty"`
	// Who runs tests and QA besides the Test Runner command: the
	// nested-worker test host and the screenshot QA agent, never paths.
	NestedTests bool `json:"nested_tests,omitempty"`
	VisualQA    bool `json:"visual_qa,omitempty"`

	// Factory Doctor: configured, the approved Code Reviewer aliases it
	// may run on, whether a shared registry enforces their health and
	// limits, and the latest outcome as one fixed word with its time.
	Doctor         bool       `json:"doctor,omitempty"`
	DoctorAgents   int        `json:"doctor_agents,omitempty"`
	DoctorRegistry bool       `json:"doctor_registry,omitempty"`
	DoctorOutcome  string     `json:"doctor_outcome,omitempty"`
	DoctorAt       *time.Time `json:"doctor_at,omitempty"`
}

// RegisterSettings serves fixed settings behind the Settings tab.
func RegisterSettings(m *http.ServeMux, s Settings) {
	body, _ := json.Marshal(normalizeSettings(s))
	m.HandleFunc("GET /api/settings", func(w http.ResponseWriter, r *http.Request) {
		write(w, "application/json", body)
	})
}

// RegisterLiveSettings reads the settings for every request, so the adapted
// batch size follows the ledger while the other limits stay fixed.
func RegisterLiveSettings(m *http.ServeMux, read func(context.Context) Settings) {
	m.HandleFunc("GET /api/settings", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		body, _ := json.Marshal(normalizeSettings(read(r.Context())))
		write(w, "application/json", body)
	})
}

// normalizeSettings publishes only bounded counts, flags and fixed words.
func normalizeSettings(s Settings) Settings {
	if s.ReleaseStrategy != "adaptive" || s.MaxBatchSize < 2 {
		s.ReleaseStrategy, s.MaxBatchSize = "individual", 1
	}
	s.MaxBatchSize = min(s.MaxBatchSize, 16)
	s.TestLanes = min(max(s.TestLanes, 1), 16)
	s.AssignmentSeconds, s.LeaseSeconds = max(s.AssignmentSeconds, 0), max(s.LeaseSeconds, 0)
	if !s.InteractiveQA {
		s.InteractiveSteps, s.InteractiveMinutes = 0, 0
	}
	s.InteractiveSteps, s.InteractiveMinutes = max(s.InteractiveSteps, 0), max(s.InteractiveMinutes, 0)
	// The producer already resolves MW_TEST_SLOTS the way the adapters do.
	// Anything outside 1 to 16 here is a fault, never a silent default.
	if s.TestSlots < 1 || s.TestSlots > 16 {
		s.TestSlots = 0
	}
	// Only an adapted size below the configured maximum is shown, and only
	// with one of the two fixed reasons the ledger reports.
	if s.ReleaseStrategy != "adaptive" || s.EffectiveBatchSize < 1 || s.EffectiveBatchSize >= s.MaxBatchSize {
		s.EffectiveBatchSize, s.BatchReason = 0, ""
	}
	if s.BatchReason != ledger.BatchSplitReason && s.BatchReason != ledger.BatchRecoveryReason {
		s.BatchReason = ""
	}
	// The Doctor row publishes only fixed outcome words and a time.
	if !s.Doctor {
		s.DoctorAgents, s.DoctorRegistry, s.DoctorOutcome, s.DoctorAt = 0, false, "", nil
	}
	s.DoctorAgents = max(s.DoctorAgents, 0)
	switch s.DoctorOutcome {
	case "investigating", "repair-commissioned", "resumed", "escalated", "observed", "refused", "operator-resolved", "agent-unavailable":
	default:
		s.DoctorOutcome = ""
	}
	if s.DoctorOutcome == "" || s.DoctorAt == nil || s.DoctorAt.IsZero() {
		s.DoctorOutcome, s.DoctorAt = "", nil
	} else {
		at := s.DoctorAt.UTC().Truncate(time.Second)
		s.DoctorAt = &at
	}
	return s
}
