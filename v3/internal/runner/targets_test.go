package runner

import (
	"crypto/rand"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"mainworks.local/v3/internal/ledger"
	"mainworks.local/v3/internal/pgtest"
)

// A fresh headless project receives a sustained miss once through the shared
// decisions file the follow-up reads, without a prior Lead session, and keeps
// owner decisions written concurrently.
func TestTargetsDeliveryOffline(t *testing.T) {
	t.Setenv("MW_FEATURE_MAP", "")
	p := Project{LeadDir: filepath.Join(t.TempDir(), "missing", "lead"), DeliveryTargets: "default"}
	now := time.Date(2026, 3, 2, 9, 0, 0, 0, time.UTC)
	var events []ledger.Event
	for w, start := range []time.Time{now.Add(-2 * time.Hour), now.Add(-time.Hour)} {
		for i := range 6 {
			id := int64(w*10 + i + 1)
			for j, a := range [][2]string{{"assigned", "building"}, {"retry", "rework"}, {"passed", "live"}} {
				events = append(events, ledger.Event{ID: int64(len(events) + 1), WorkID: id, At: start.Add(time.Duration(5+10*j) * time.Minute), Action: a[0], Stage: a[1]})
			}
		}
	}
	run := TargetsRun{Now: now, Window: time.Hour, deliver: true}
	res, err := p.judgeEvents(events, run)
	if err != nil || len(res.Notes) != 1 || res.Pending != 0 || !strings.Contains(res.Notes[0].Text, "infrastructure retry") {
		t.Fatalf("delivery: %+v %v", res, err)
	}
	if info, err := os.Stat(p.LeadDir); err != nil || info.Mode().Perm() != 0o700 {
		t.Fatalf("private Lead directory: %v %v", info, err)
	}
	lead := func() string {
		t.Helper()
		cmd := exec.Command("/bin/sh", "-c", `grep -c 'Delivery targets' "$MW_LEAD_DECISIONS"`)
		cmd.Env = append(p.LeadContextEnv(), "PATH=/usr/bin:/bin")
		out, err := cmd.Output()
		if err != nil {
			t.Fatal(err)
		}
		return strings.TrimSpace(string(out))
	}
	if got := lead(); got != "1" {
		t.Fatalf("the Lead read %s notes", got)
	}
	if res, err = p.judgeEvents(events, run); err != nil || len(res.Notes) != 0 || lead() != "1" {
		t.Fatalf("duplicate delivery: %+v %v", res, err)
	}
	var wg sync.WaitGroup
	errs := make(chan error, 10)
	for i := range 5 {
		wg.Add(2)
		go func() {
			defer wg.Done()
			errs <- p.appendLeadDecisions([]string{fmt.Sprintf("loop %d", i)}, now)
		}()
		go func() {
			defer wg.Done()
			errs <- ownerDecision(p, fmt.Sprintf("owner %d", i))
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
	data, err := os.ReadFile(p.LeadDecisionsFile())
	if err != nil {
		t.Fatal(err)
	}
	for i := range 5 {
		for _, text := range []string{fmt.Sprintf("loop %d", i), fmt.Sprintf("owner %d", i)} {
			if !strings.Contains(string(data), `"`+text+`"`) {
				t.Errorf("lost decision %q", text)
			}
		}
	}
	if err = os.Chmod(p.LeadDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err = p.judgeEvents(events, run); err == nil {
		t.Error("a Lead directory readable by others was accepted")
	}
}

// ownerDecision writes like the Lead conversation does, under the same lock.
func ownerDecision(p Project, text string) error {
	lock, err := p.LockLeadShared()
	if err != nil {
		return err
	}
	defer lock.Close()
	var sh map[string][]map[string]any
	if data, err := os.ReadFile(p.LeadDecisionsFile()); err == nil {
		if err = json.Unmarshal(data, &sh); err != nil {
			return err
		}
	}
	if sh == nil {
		sh = map[string][]map[string]any{}
	}
	sh["decisions"] = append(sh["decisions"], map[string]any{"text": text})
	data, err := json.Marshal(sh)
	if err != nil {
		return err
	}
	return os.WriteFile(p.LeadDecisionsFile(), data, 0o600)
}

// The real follow-up pass judges targets for a fresh headless project.
func TestSuperviseParkedJudgesTargets(t *testing.T) {
	url := pgtest.URL(t)
	t.Setenv("MW_FEATURE_MAP", "")
	s, err := ledger.Open(t.Context(), url, "targets-loop-"+rand.Text())
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	p := Project{LeadDir: filepath.Join(t.TempDir(), "lead"), DeliveryTargets: "default", LeadFollowUp: "/bin/true"}
	if err = p.SuperviseParked(t.Context(), s); err != nil {
		t.Fatal(err)
	}
	if _, err = os.Stat(filepath.Join(p.LeadDir, "targets-improvements.json")); err != nil {
		t.Fatalf("the follow-up pass did not judge targets: %v", err)
	}
}
