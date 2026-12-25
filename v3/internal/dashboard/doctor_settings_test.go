package dashboard

import (
	"bytes"
	"encoding/json"
	"os"
	"testing"
	"time"
)

// The Factory Doctor row publishes only its flags, a count, one fixed
// outcome word and a time, and nothing at all while Doctor is unset.
func TestDoctorSettings(t *testing.T) {
	at := time.Date(2026, 12, 20, 10, 0, 0, 5, time.UTC)
	s := normalizeSettings(Settings{Doctor: true, DoctorAgents: 2, DoctorRegistry: true, DoctorOutcome: "resumed", DoctorAt: &at})
	if !s.Doctor || s.DoctorAgents != 2 || !s.DoctorRegistry || s.DoctorOutcome != "resumed" || s.DoctorAt == nil || !s.DoctorAt.Equal(at.Truncate(time.Second)) {
		t.Fatalf("the configured row lost its fields: %+v", s)
	}
	s = normalizeSettings(Settings{Doctor: true, DoctorAgents: -1, DoctorOutcome: "/srv/private exited 3", DoctorAt: &at})
	if s.DoctorAgents != 0 || s.DoctorOutcome != "" || s.DoctorAt != nil {
		t.Fatalf("free text reached the Doctor row: %+v", s)
	}
	s = normalizeSettings(Settings{DoctorAgents: 3, DoctorRegistry: true, DoctorOutcome: "resumed", DoctorAt: &at})
	body, err := json.Marshal(s)
	if err != nil || bytes.Contains(body, []byte(`"doctor`)) {
		t.Fatal("an unset Doctor published a row:", string(body), err)
	}
	page, err := os.ReadFile("factory.html")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`id="limit-doctor"`, "function doctorSetting", "'limit-doctor'"} {
		if !bytes.Contains(page, []byte(want)) {
			t.Fatal("factory lacks", want)
		}
	}
}
