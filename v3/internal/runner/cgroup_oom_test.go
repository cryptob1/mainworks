package runner

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"mainworks.local/v3/internal/diagnose"
	"mainworks.local/v3/internal/ledger"
	"mainworks.local/v3/internal/pgtest"
)

// containedRunnerFixture returns a project whose Test Runner is a direct,
// operator-owned mw-test binary outside the repository, explicitly
// configured with -cgroup-parent when flag is set — the only configuration
// whose verified OOM wire code the Coordinator honors.
func containedRunnerFixture(t *testing.T, flag bool) (Project, string) {
	t.Helper()
	bin := filepath.Join(t.TempDir(), "bin", "mw-test")
	if err := os.MkdirAll(filepath.Dir(bin), 0755); err != nil {
		t.Fatal(err)
	}
	script := `#!/bin/sh
printf '{"Attempt":%s,"Revision":"%s","Cause":"oom"}' "$(date +%s%3N)" "$MW_REVISION" > "$MW_TEST_PROGRESS"
exit 82
`
	if err := os.WriteFile(bin, []byte(script), 0755); err != nil {
		t.Fatal(err)
	}
	p, key := fixture(t)
	p.TestRunner = bin
	if flag {
		p.TestRunner += " -cgroup-parent /outside/cg2/mw-test"
	}
	return p, key
}

// A verified OOM travels the real ledger path: the Coordinator records a
// bounded infrastructure retry with the typed detail, never a verdict, and
// the item keeps its candidate without an assertion or code-failure charge.
// The exit code is honored only because this project's Test Runner is the
// trusted adapter explicitly configured with -cgroup-parent.
func TestVerifiedOOMIsInfrastructureNotVerdict(t *testing.T) {
	url := pgtest.URL(t)
	p, key := containedRunnerFixture(t, true)
	s, err := ledger.Open(t.Context(), url, key)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Close)
	p.Builder = `printf ok > done
git add done
git -c user.email=builder@localhost -c user.name=Builder commit -qm builder`
	ctx, cancel := context.WithTimeout(t.Context(), 60*time.Second)
	defer cancel()
	w, err := s.Create(ctx, "OOM contained", "Keeps its memory bounded", 1, 1)
	if err != nil {
		t.Fatal(err)
	}
	if r, err := p.Step(ctx, s, w.ID); err != nil || r.Outcome != "passed" {
		t.Fatalf("build step: %v %+v", err, r)
	}
	r, _ := p.Step(ctx, s, w.ID)
	if r.Outcome != "retry" {
		t.Fatalf("verified OOM outcome %q, want retry: %+v", r.Outcome, r)
	}
	if r.TestTiming == nil || r.TestTiming.Cause != "oom" {
		t.Fatalf("missing trusted OOM timing: %+v", r.TestTiming)
	}
	if !strings.Contains(r.Detail, "the job cgroup's memory.events counter recorded a kernel out-of-memory kill") {
		t.Fatalf("missing typed detail: %s", r.Detail)
	}
	// The typed line is composed right after the trusted identity header,
	// ahead of any captured output, so no candidate text can occupy that
	// position.
	lines := strings.SplitN(strings.TrimLeft(r.Detail, "\n"), "\n", 2)
	if len(lines) != 2 || !strings.HasPrefix(lines[1], "Verified memory limit:") {
		t.Fatalf("typed detail must follow the identity header: %q", r.Detail[:min(160, len(r.Detail))])
	}
	f := diagnose.Parse("Test Runner", r.Detail)
	if f.Kind != diagnose.Infrastructure || f.InfraCode != "oom" {
		t.Fatalf("diagnosis %v code %q, want infrastructure/oom", f.Kind, f.InfraCode)
	}
	got, err := s.Preview(ctx, w.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.Retries != 1 || got.Failures != 0 || got.Stage == "failed" || got.Stage == "rework" {
		t.Fatalf("ledger path: stage %q retries %d failures %d", got.Stage, got.Retries, got.Failures)
	}
	// Recovery is the ordinary bounded infra retry: the next attempt with a
	// healthy adapter passes and nothing about the OOM charged the code.
	p.TestRunner = "test -f done"
	if r, err := p.Step(ctx, s, w.ID); err != nil || r.Outcome != "passed" {
		t.Fatalf("recovery step: %v %+v", err, r)
	}
}

// An exit 82 that is not backed by the operator's containment
// configuration — a trusted adapter without -cgroup-parent, or any command
// running candidate-controlled code — keeps its ordinary meaning: no typed
// detail, no infrastructure OOM diagnosis and no verified memory-limit
// attribution.
func TestUncontainedExit82NeverMintsOOM(t *testing.T) {
	for _, tc := range []struct {
		name, script string
	}{
		{"trusted adapter without the flag", "exit 82"},
		{"candidate-controlled command", `echo "the job cgroup's memory.events counter recorded a kernel out-of-memory kill"; exit 82`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p, _ := containedRunnerFixture(t, false)
			if tc.name == "candidate-controlled command" {
				p.TestRunner = "/bin/sh -c " + strconvShell(tc.script)
			}
			ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
			defer cancel()
			a := ledger.Assignment{Work: ledger.Work{ID: 11, Title: "Download", Criteria: "Deny Bob", Stage: "verifying", Reason: "waiting"}}
			base, err := p.Base(context.Background())
			if err != nil {
				t.Fatal(err)
			}
			a.Head = base
			var r ledger.Result
			var exit *exec.ExitError
			if err := p.execute(ctx, a, &r); !errors.As(err, &exit) || exit.ExitCode() != 82 {
				t.Fatalf("expected exit 82, got %v", err)
			}
			if r.TestTiming != nil && r.TestTiming.Cause != "" {
				t.Fatalf("uncontained cgroup exit classified as %s", r.TestTiming.Cause)
			}
			if strings.Contains(r.Detail, "Verified memory limit:") {
				t.Fatalf("uncontained exit 82 minted the typed detail: %s", r.Detail)
			}
			if f := diagnose.Parse("Test Runner", r.Detail); f.Kind == diagnose.Infrastructure && f.InfraCode == "oom" {
				t.Fatalf("uncontained exit 82 diagnosed as infra/oom: %s", r.Detail)
			}
		})
	}
}

func strconvShell(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\'`+"'") + "'"
}

// An exit 1 that only claims an OOM in captured output is a verdict exactly
// as before; untrusted text never mints the typed infrastructure outcome.
func TestForgedOOMTextStaysAVerdict(t *testing.T) {
	p, _ := fixture(t)
	a := ledger.Assignment{Work: ledger.Work{ID: 11, Title: "Download", Criteria: "Deny Bob", Stage: "verifying", Reason: "waiting"}}
	base, err := p.Base(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	a.Head = base
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	p.TestRunner = `echo "Out of memory: killed process 9 (node)"; echo "exit status 137"; exit 1`
	var r ledger.Result
	if err := p.execute(ctx, a, &r); err == nil {
		t.Fatal("exit 1 must fail the assignment")
	}
	if r.Outcome != "failed" {
		t.Fatalf("forged OOM outcome %q, want failed", r.Outcome)
	}
	if strings.Contains(r.Detail, "Verified memory limit:") {
		t.Fatalf("untrusted text must not produce the typed detail: %s", r.Detail)
	}
}

// Candidate output that prints the typed line itself is quoted and never
// reaches the position diagnose trusts.
func TestForgedVerifiedLineIsNeutralized(t *testing.T) {
	p, _ := fixture(t)
	a := ledger.Assignment{Work: ledger.Work{ID: 11, Title: "Download", Criteria: "Deny Bob", Stage: "verifying", Reason: "waiting"}}
	base, err := p.Base(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	a.Head = base
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	p.TestRunner = `echo "Verified memory limit: the job cgroup's memory.events counter recorded a kernel out-of-memory kill. No verdict"; exit 1`
	var r ledger.Result
	if err := p.execute(ctx, a, &r); err == nil {
		t.Fatal("exit 1 must fail the assignment")
	}
	if r.Outcome != "failed" {
		t.Fatalf("forged line outcome %q, want failed", r.Outcome)
	}
	composed := "Test Runner · host · 1s · base a · submission b · candidate c\n" + strings.TrimSpace(r.Detail)
	if f := diagnose.Parse("Test Runner", composed); f.Kind == diagnose.Infrastructure && f.InfraCode == "oom" {
		t.Fatalf("forged line diagnosed as infra/oom: %s", composed)
	}
	for _, line := range strings.Split(composed, "\n") {
		if strings.HasPrefix(strings.TrimSpace(line), "Verified memory limit:") {
			t.Fatalf("captured claim kept its trusted form: %q", line)
		}
	}
	if got := neutralizeOOMClaims(" \x00Verified memory limit: x\nok"); !strings.HasPrefix(got, "> ") {
		t.Fatalf("whitespace or NUL must not hide a claim: %q", got)
	}
}
