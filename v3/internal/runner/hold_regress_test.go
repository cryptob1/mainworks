package runner

// Regression tests relocated from hold_test.go when the dead-linked-repair
// re-investigation coverage replaced them there. They keep the original
// protections: unconfigured LeadQA preservation, adapter failure backoff and
// shared-dashboard privacy, policyKey stability and adapterIssue redaction.

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"mainworks.local/v3/internal/ledger"
	"mainworks.local/v3/internal/pgtest"
)

// Without LeadQA the Coordinator leaves holds for the operator.
func TestLeadQAHoldUnconfigured(t *testing.T) {
	url := pgtest.URL(t)
	p, key, dir := holdProject(t)
	ctx := t.Context()
	setAnswer(t, dir, `{"revision":"REV","verdict":"blocked","reason":"No model account"}`)
	s, err := ledger.Open(ctx, url, key)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	held := holdItem(t, p, s, "Invoice download")
	if strings.Contains(held.Attention, "asks the Lead") {
		t.Fatal("an unconfigured project promises automatic investigation", held.Attention)
	}
	if err = p.Supervise(ctx, s); err != nil {
		t.Fatal(err)
	}
	after, err := s.Preview(ctx, held.ID)
	if err != nil || after.Attention != held.Attention || after.HoldSeen != "" || after.Epoch != held.Epoch {
		t.Fatal("supervision without LeadQA changed the hold", after, err)
	}
}

// A failing adapter records a fixed reason that never reaches the shared
// dashboard, and backs off instead of being called on every pass.
func TestLeadQAHoldAdapterFailure(t *testing.T) {
	url := pgtest.URL(t)
	p, key, dir := holdProject(t)
	ctx := t.Context()
	secret := filepath.Join(dir, "private-adapter-dir")
	if err := os.Mkdir(secret, 0700); err != nil {
		t.Fatal(err)
	}
	p.LeadQA = filepath.Join(secret, "lead-qa")
	script := "#!/bin/sh\necho called >> \"$(dirname \"$0\")/calls\"\necho \"fork/exec $0 failed\" >&2\nexit 3\n"
	if err := os.WriteFile(p.LeadQA, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	setAnswer(t, dir, `{"revision":"REV","verdict":"blocked","reason":"No model account"}`)
	s, err := ledger.Open(ctx, url, key)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	held := holdItem(t, p, s, "Invoice export")
	for range 3 {
		_ = p.Supervise(ctx, s)
	}
	calls, err := os.ReadFile(filepath.Join(secret, "calls"))
	if err != nil || strings.Count(string(calls), "called") != 1 {
		t.Fatalf("adapter calls %q, want one during the backoff: %v", calls, err)
	}
	after, err := s.Preview(ctx, held.ID)
	if err != nil || after.HoldIssue != "The Lead QA adapter exited with status 3." || after.HoldFailures != 1 || after.HoldRetryAt == nil || after.Attention != held.Attention {
		t.Fatal("adapter failure not recorded", after, err)
	}
	if note := s.NoteHold(ctx, after); !strings.Contains(note, "exited with status 3") || !strings.Contains(note, "mw qa-retry") || strings.Contains(note, "private-adapter-dir") {
		t.Fatal("mw attention lacks the specific reason", note)
	}
	shared, _, err := s.Dashboard(ctx, false, "")
	if err != nil {
		t.Fatal(err)
	}
	data, err := json.Marshal(shared)
	if err != nil {
		t.Fatal(err)
	}
	for _, private := range []string{"private-adapter-dir", "fork/exec", "exited with status", "hold_issue"} {
		if strings.Contains(string(data), private) {
			t.Fatal("shared dashboard leaks", private)
		}
	}
}

// LeadQA is not project policy, and adapter failures read as fixed sentences.
func TestLeadQAHoldSetup(t *testing.T) {
	p := Project{Repo: "/srv/git/app.git", Seconds: 60, Builder: "b", TestRunner: "t", Review: "r", Validate: "v", Deploy: "d", Live: "l"}
	before := p.policyKey()
	p.LeadQA = "/opt/mainworks/lead-qa"
	if p.policyKey() != before {
		t.Fatal("LeadQA changed the policy key, so it could not be enabled while items are held")
	}
	secret := filepath.Join(t.TempDir(), "private-adapter-dir")
	err := exec.Command(filepath.Join(secret, "lead-qa")).Run()
	if issue := adapterIssue(context.Background(), err); err == nil || strings.Contains(issue, "private") || !strings.Contains(issue, "could not start") {
		t.Fatal(issue, err)
	}
	err = exec.Command("/bin/sh", "-c", "echo /srv/private >&2; exit 3").Run()
	if issue := adapterIssue(context.Background(), err); issue != "The Lead QA adapter exited with status 3." {
		t.Fatal(issue)
	}
	timed, cancel := context.WithTimeout(context.Background(), 0)
	defer cancel()
	<-timed.Done()
	if issue := adapterIssue(timed, errors.New("signal: killed")); !strings.Contains(issue, "30 seconds") {
		t.Fatal(issue)
	}
}
