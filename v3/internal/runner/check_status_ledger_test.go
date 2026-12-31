package runner

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"mainworks.local/v3/internal/ledger"
	"mainworks.local/v3/internal/pgtest"
)

// ledgerStubs builds the operator wrapper environment for the exact migrated
// approved command under Project.snapshotCheck: snapshotCheck runs
// /bin/sh -ec with PATH=/usr/local/bin:/usr/bin:/bin, so the wrapper preamble
// exports the approved command's environment ($root, $MW_CHECKOUT, $log) and
// puts the trusted router stubs on PATH. The preamble is environment, not a
// change of the command: the migrated command below stays byte-identical.
// The log lives outside the packed checkout so tar never races tee's file.
func ledgerStubs(t *testing.T, prod string, withWorker bool) string {
	t.Helper()
	base := t.TempDir()
	root := filepath.Join(base, "bin")
	if err := os.MkdirAll(root, 0700); err != nil {
		t.Fatal(err)
	}
	if withWorker {
		// The prod code is baked into the stub because snapshotCheck runs
		// the check with a fixed environment.
		if err := os.WriteFile(filepath.Join(root, "full-check"),
			[]byte("#!/bin/sh\ncat >/dev/null\nexit "+prod+"\n"), 0700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(root, "verify"),
		[]byte("#!/bin/sh\necho continued\nexit 0\n"), 0700); err != nil {
		t.Fatal(err)
	}
	return fmt.Sprintf("root=%q\nMW_CHECKOUT=$PWD\nlog=%q\nbase=$MW_BASE\nexport root MW_CHECKOUT log base\nPATH=\"$root:$PATH\"; export PATH\n",
		root, filepath.Join(base, "snap.log"))
}

// installedTemplate is the exact wrapped installed approved command shape
// (finding 142) with its wrapper quote closed at the very end. snapshotCheck
// runs the command with /bin/sh -ec, so the first line execs /bin/bash -ec
// with the remaining lines as its script: the Bash-only syntax of the
// trusted pipeline (|&, arrays, (( ))) and of the pinned handler always runs
// under real Bash, whatever /bin/sh is on the host, exactly as in
// production.
func installedTemplate() string {
	return wrappedOpenSDRTemplate + "'\n"
}

// TestRepairCheckStatusLedgerOutcomes drives the migrated Preflight command
// through Project.snapshotCheck on disposable work against a real ledger and
// proves the actual ledger outcomes: infrastructure faults (worker 75,
// signal, pack, log, missing evidence, simultaneous faults) leave the
// failure budget unchanged, record no defect charge and never pass, while a
// genuine worker assertion 1 with healthy pack and log still charges one
// failed check. The old || exit 1 template charging exit 75 as a defect is
// pinned as the reason for the migration.
func TestRepairCheckStatusLedgerOutcomes(t *testing.T) {
	t.Setenv("MW_SNAPSHOT_WORKER", "")
	os.Unsetenv("MW_SNAPSHOT_WORKER")
	oldTemplate := installedTemplate()
	migrated := repairedLine(oldTemplate)
	// The commands driven below are exactly the accepted migration pair.
	if migrated == oldTemplate || !projectWith(oldTemplate).RepairsCheckStatus(projectWith(migrated)) {
		t.Fatal("the installed wrapped migration pair was refused")
	}
	for name, tc := range map[string]struct {
		prod         string
		command      string
		mutate       func(string) string
		wantExit     int // 0 means success: err == nil
		wantOutcome  string
		wantFailures int
		workerStubs  bool
	}{
		"success continues":       {prod: "0", command: migrated, wantExit: 0, workerStubs: true},
		"genuine assertion 1":     {prod: "1", command: migrated, wantExit: 1, wantOutcome: "failed", wantFailures: 1, workerStubs: true},
		"old template charged 75": {prod: "75", command: oldTemplate, wantExit: 1, wantOutcome: "failed", wantFailures: 1, workerStubs: true},
		"worker 75":               {prod: "75", command: migrated, wantExit: 75, wantOutcome: "retry", wantFailures: 0, workerStubs: true},
		"signal":                  {prod: "143", command: migrated, wantExit: 75, wantOutcome: "retry", wantFailures: 0, workerStubs: true},
		"pack fault":              {prod: "0", command: migrated, mutate: packFault, wantExit: 75, wantOutcome: "retry", wantFailures: 0, workerStubs: true},
		// Isolated log fault: a healthy worker (prod 0) with a failing
		// tee — PIPESTATUS (0,0,1) — must be infrastructure 75.
		"log fault":               {prod: "0", command: migrated, mutate: logFault, wantExit: 75, wantOutcome: "retry", wantFailures: 0, workerStubs: true},
		"missing worker evidence": {prod: "0", command: migrated, wantExit: 75, wantOutcome: "retry", wantFailures: 0},
		// Simultaneous faults with a worker assertion: prod 1 with a
		// failing tee — PIPESTATUS (0,1,1) — must be infrastructure 75,
		// never charged as the worker's defect.
		"simultaneous faults": {prod: "1", command: migrated, mutate: logFault, wantExit: 75, wantOutcome: "retry", wantFailures: 0, workerStubs: true},
		"simultaneous pack fault": {prod: "1", command: migrated, mutate: packFault, wantExit: 75, wantOutcome: "retry", wantFailures: 0, workerStubs: true},
		"simultaneous infra and assertion": {prod: "75", command: migrated, mutate: logFault, wantExit: 75, wantOutcome: "retry", wantFailures: 0, workerStubs: true},
	} {
		t.Run(name, func(t *testing.T) {
			p, _ := fixture(t)
			p.Seconds = 60
			command := tc.command
			if tc.mutate != nil {
				command = tc.mutate(command)
			}
			script := ledgerStubs(t, tc.prod, tc.workerStubs) + command
			// Without workerStubs the stub directory carries no full-check at
			// all: the worker stage can then only fail with command-not-found
			// (127), and the handler must still give infrastructure 75 —
			// never a pass without the pipeline's evidence.
			p.Preflight, p.PostMerge = script, script
			url := pgtest.URL(t)
			ctx := t.Context()
			s, err := ledger.Open(ctx, url, p.policyKey())
			if err != nil {
				t.Fatal(err)
			}
			defer s.Close()
			w, err := s.Create(ctx, "Ledger outcome", name, 1, 1)
			if err != nil {
				t.Fatal(err)
			}
			lock, err := p.lockWork(w.ID)
			if err != nil {
				t.Fatal(err)
			}
			defer lock.Close()
			a, err := s.Claim(ctx, w.ID, time.Minute)
			if err != nil {
				t.Fatal(err)
			}
			base, err := p.Base(ctx)
			if err != nil {
				t.Fatal(err)
			}
			tree := obsGit(t, "--git-dir="+p.Repo, "rev-parse", base+"^{tree}")
			rev := obsGit(t, "--git-dir="+p.Repo, "-c", "user.email=test@local", "-c", "user.name=test", "commit-tree", tree, "-p", base, "-m", name)
			obsGit(t, "--git-dir="+p.Repo, "update-ref", "refs/mw/submissions/"+rev, rev)
			r := ledger.Result{Base: base, Head: rev}
			err = p.snapshotCheck(ctx, a, &r, "preflight", p.Preflight, rev)
			gotExit := 0
			if err != nil {
				var ex *exec.ExitError
				if !errors.As(err, &ex) {
					t.Fatalf("non-exit error from snapshotCheck: %v", err)
				}
				gotExit = ex.ExitCode()
			}
			// The exact pipeline exit code is asserted for every subtest.
			if gotExit != tc.wantExit {
				t.Fatalf("pipeline exit %d, want %d (detail=%s)", gotExit, tc.wantExit, r.Detail)
			}
			// Assert Project.snapshotCheck's own r.Outcome classification:
			// it marks exactly exit 1 as a failed check and never touches
			// the outcome of an infrastructure exit, so a retry outcome
			// must still be the untouched empty value here.
			switch {
			case tc.wantExit == 0:
				if !strings.Contains(r.Detail, "continued") {
					t.Fatalf("success must continue all remaining checks: detail=%s", r.Detail)
				}
				return
			case tc.wantOutcome == "failed":
				if r.Outcome != "failed" {
					t.Fatalf("snapshotCheck outcome %q, want failed (exit %d detail=%s)", r.Outcome, gotExit, r.Detail)
				}
			default:
				if r.Outcome != "" {
					t.Fatalf("snapshotCheck must not classify infrastructure exit %d as %q", gotExit, r.Outcome)
				}
			}
			if tc.wantOutcome == "retry" && strings.Contains(r.Detail, "continued") {
				t.Fatal("an infrastructure fault must not run the remaining checks")
			}
			// Finish like the production caller: the caller classifies the
			// non-1 exit as an infrastructure retry on its own result copy.
			r.Outcome = tc.wantOutcome
			if err = s.Finish(ctx, a, r); err != nil {
				t.Fatal(err)
			}
			got, err := s.Preview(ctx, w.ID)
			if err != nil {
				t.Fatal(err)
			}
			if got.Failures != tc.wantFailures {
				t.Fatalf("failures %d, want %d", got.Failures, tc.wantFailures)
			}
			if tc.wantOutcome == "retry" {
				// Infrastructure: no verdict, no defect charge, and the
				// ledger's own bounded backoff holds the row for a fresh
				// assignment — no automatic rerun of this attempt happens.
				if got.Retries != 1 || got.RetryAt == nil {
					t.Fatalf("retry budget: retries=%d retryAt=%v", got.Retries, got.RetryAt)
				}
			}
		})
	}
}

func packFault(c string) string {
	return strings.Replace(c, "tar -cf - .", "tar -cf - ./no-such-dir", 1)
}

func logFault(c string) string {
	return strings.Replace(c, `tee "$log"`, `tee "$log/x"`, 1)
}

// TestRepairCheckStatusTransportLedgerOutcomes drives the migrated command
// through the remote worker path with a lost transport receipt: the ledger
// records an infrastructure retry with no defect charge, unchanged failure
// budget, no verdict, and no blind rerun — the pending attempt stays fenced
// until an operator reconciles it.
func TestRepairCheckStatusTransportLedgerOutcomes(t *testing.T) {
	worker := strings.Repeat("a", 32)
	oldID := localMachineID
	t.Cleanup(func() { localMachineID = oldID })
	localMachineID = func() string { return strings.Repeat("b", 32) }
	t.Setenv("MW_SNAPSHOT_WORKER", worker)
	old := snapshotTransport
	t.Cleanup(func() { snapshotTransport = old })
	p, _ := fixture(t)
	p.Seconds = 30
	script := ledgerStubs(t, "0", true) + repairedLine(installedTemplate())
	p.Preflight, p.PostMerge = script, script
	url := pgtest.URL(t)
	ctx := t.Context()
	s, err := ledger.Open(ctx, url, p.policyKey())
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	w, err := s.Create(ctx, "Transport outcome", "no receipt", 1, 1)
	if err != nil {
		t.Fatal(err)
	}
	lock, err := p.lockWork(w.ID)
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Close()
	a, err := s.Claim(ctx, w.ID, time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	base, err := p.Base(ctx)
	if err != nil {
		t.Fatal(err)
	}
	tree := obsGit(t, "--git-dir="+p.Repo, "rev-parse", base+"^{tree}")
	rev := obsGit(t, "--git-dir="+p.Repo, "-c", "user.email=test@local", "-c", "user.name=test", "commit-tree", tree, "-p", base, "-m", "transport-loss")
	obsGit(t, "--git-dir="+p.Repo, "update-ref", "refs/mw/submissions/"+rev, rev)
	config, scratch := t.TempDir(), t.TempDir()
	for name, data := range map[string]string{"policy": p.policyKey(), "preflight": script} {
		if err := os.WriteFile(filepath.Join(config, name), []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
	}
	calls := 0
	snapshotTransport = func(ctx context.Context) *exec.Cmd {
		calls++
		cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestSnapshotTransportHelper$", "--", worker, config, p.Repo, scratch, "loss")
		cmd.Env = []string{"MW_FAKE_SNAPSHOT=yes", "PATH=/usr/bin:/bin"}
		return cmd
	}
	r := ledger.Result{Base: base, Head: rev, Outcome: "retry"}
	err = p.snapshotCheck(ctx, a, &r, "preflight", p.Preflight, rev)
	if err == nil || r.Outcome != "retry" {
		t.Fatalf("lost transport must give no verdict: err=%v outcome=%q", err, r.Outcome)
	}
	if !strings.Contains(err.Error(), "snapshot transport interrupted") {
		t.Fatalf("lost transport must report a safe reason: %v", err)
	}
	if err = s.Finish(ctx, a, r); err != nil {
		t.Fatal(err)
	}
	got, err := s.Preview(ctx, w.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.Failures != 0 || got.Retries != 1 || got.RetryAt == nil {
		t.Fatalf("transport fault charged work: failures=%d retries=%d retryAt=%v", got.Failures, got.Retries, got.RetryAt)
	}
	// No blind retry: the fenced pending attempt blocks a second placement
	// without another transport call until an operator reconciles it.
	if err = p.snapshotCheck(ctx, a, &r, "preflight", p.Preflight, rev); err == nil || calls != 1 {
		t.Fatalf("blind rerun after lost receipt: err=%v calls=%d", err, calls)
	}
}
