package main

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"mainworks.local/v3/internal/dashboard"
	"mainworks.local/v3/internal/doctor"
	"mainworks.local/v3/internal/runner"
)

// Factory Settings shows the effective Doctor setup of an opted-in project
// and the latest outcome its history recorded, as fixed words and a time.
// Paths, aliases, incident keys, codes and notes stay private.
func TestProjectSettingsDoctor(t *testing.T) {
	t.Setenv("MW_TEST_SLOTS", "")
	dir := t.TempDir()
	at := time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC)
	save := func(latest string) {
		t.Helper()
		h := &doctor.History{Incidents: []doctor.IncidentRecord{
			{ID: "d-11111111", Key: "infra:namespace private key", Code: "wrapper-namespace", Outcome: doctor.OutcomeRefused, LastSeen: at.Add(-time.Hour), Note: "secret refusal note"},
			{ID: "d-22222222", Key: "hold:fixture private key", Code: "fixture-missing", Outcome: latest, LastSeen: at, Note: "secret diagnosis"},
		}}
		if err := h.Save(dir); err != nil {
			t.Fatal(err)
		}
	}
	p := runner.Project{Seconds: 60, Doctor: "/opt/private/doctor/run", DoctorDir: dir, BuilderAccounts: []string{"blue"},
		ReviewAccounts: []string{"gold", "teal"}, Registry: "/srv/private/accounts.json"}
	read := func() string {
		t.Helper()
		m := http.NewServeMux()
		dashboard.RegisterSettings(m, projectSettings(p))
		rec := httptest.NewRecorder()
		m.ServeHTTP(rec, httptest.NewRequest("GET", "/api/settings", nil))
		return rec.Body.String()
	}
	for _, latest := range []string{doctor.OutcomeResumed, doctor.OutcomeUnavailable} {
		save(latest)
		body := read()
		for _, want := range []string{`"doctor":true`, `"doctor_agents":2`, `"doctor_registry":true`, `"doctor_outcome":"` + latest + `"`, `"doctor_at":"2026-12-20T10:00:00Z"`} {
			if !strings.Contains(body, want) {
				t.Fatal("Settings lacks", want, body)
			}
		}
		for _, private := range []string{"/opt", "/srv", "private", "secret", "gold", "teal", "d-2222", "fixture", "namespace"} {
			if strings.Contains(body, private) {
				t.Fatal("Settings leaked", private, body)
			}
		}
	}
	// Before opting in, or after rollback, the row publishes nothing.
	p.Doctor = ""
	if body := read(); strings.Contains(body, `"doctor`) {
		t.Fatal("an unset Doctor published a row:", body)
	}
}
