package runner

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"mainworks.local/v3/internal/job"
	"mainworks.local/v3/internal/ledger"
)

func TestSnapshotTransportHelper(t *testing.T) {
	if os.Getenv("MW_FAKE_SNAPSHOT") != "yes" {
		return
	}
	args := os.Args[len(os.Args)-5:]
	h := snapshotHost{args[0], args[1], args[2], args[3], func() (*os.File, error) {
		return os.Open(os.DevNull)
	}, func(cmd *exec.Cmd) (int, error) {
		err := job.Run(cmd)
		if args[4] == "oom" {
			return -1, errors.New("snapshot check killed by 8 GiB memory limit (oom_kill=1)")
		}
		if err == nil {
			return 0, nil
		}
		var ex *exec.ExitError
		if errors.As(err, &ex) && ex.ExitCode() == 1 {
			return 1, nil
		}
		return -1, err
	}}
	var out bytes.Buffer
	if h.serve(context.Background(), os.Stdin, &out) != nil {
		os.Exit(75)
	}
	var reply snapshotReceipt
	if !snapshotDecode(out.Bytes(), &reply) {
		os.Exit(75)
	}
	switch args[4] {
	case "wrong":
		reply.Request.Epoch++
	case "loss":
		os.Exit(1)
	case "missing":
		os.Exit(0)
	}
	os.Stdout.Write(snapshotFrame(reply))
	os.Exit(0)
}

func TestRemoteBoundSnapshots(t *testing.T) {
	worker := strings.Repeat("a", 32)
	oldID := localMachineID
	localMachineID = func() string { return strings.Repeat("b", 32) }
	t.Cleanup(func() { localMachineID = oldID })
	t.Setenv("MW_SNAPSHOT_WORKER", worker)
	t.Setenv("PRIVATE_SENTINEL", "must not leak")
	old := snapshotTransport
	t.Cleanup(func() { snapshotTransport = old })
	for _, phase := range []string{"preflight", "post-merge"} {
		for _, mode := range []string{"pass", "fail", "exit75", "oom", "wrong", "loss", "missing", "cancel", "mismatch"} {
			t.Run(phase+"/"+mode, func(t *testing.T) {
				p, _ := fixture(t)
				p.Seconds = 30
				base, err := p.Base(t.Context())
				if err != nil {
					t.Fatal(err)
				}
				tree := obsGit(t, "--git-dir="+p.Repo, "rev-parse", base+"^{tree}")
				rev := obsGit(t, "--git-dir="+p.Repo, "-c", "user.email=test@local", "-c", "user.name=Test", "commit-tree", tree, "-p", base, "-m", mode)
				obsGit(t, "--git-dir="+p.Repo, "update-ref", "refs/mw/submissions/"+rev, rev)
				config, scratch := t.TempDir(), t.TempDir()
				mark := filepath.Join(config, "started")
				script := `test "$MW_PHASE" = ` + phase + `
test "$MW_ID" = 19
test "$MW_BASE" = ` + base + `
test "$MW_REVISION" = ` + rev + `
test "$(git rev-parse HEAD)" = "$MW_REVISION"
test "$(git rev-parse HEAD^)" = "$MW_BASE"
test "$MW_TEST_SLOTS" = 3
test "$MW_DOCTOR" = /usr/local/bin/mw-doctor
test -z "${PRIVATE_SENTINEL-}${SSH_AUTH_SOCK-}${MW_DATABASE_URL-}"
echo exact-script
echo x >> ` + testShellQuote(mark) + "\n"
				if mode == "fail" || mode == "loss" || mode == "wrong" {
					script += "exit 1\n"
				}
				if mode == "exit75" {
					script += "echo infra-diag-output; exit 75\n"
				}
				if mode == "oom" {
					script += "echo oom-diag-output\n"
				}
				if mode == "cancel" {
					script += "sleep 300 & wait\n"
				}
				p.Preflight, p.PostMerge = script, script
				if mode == "mismatch" {
					script += "\n"
				}
				for name, data := range map[string]string{"policy": p.policyKey(), phase: script} {
					if err := os.WriteFile(filepath.Join(config, name), []byte(data), 0600); err != nil {
						t.Fatal(err)
					}
				}
				calls := 0
				snapshotTransport = func(ctx context.Context) *exec.Cmd {
					calls++
					if mode == "cancel" {
						cmd := exec.CommandContext(ctx, "/bin/sh", "-ec", `read request; touch "$1"; sleep 300 & wait`, "transport", mark)
						cmd.Env = []string{"PATH=/usr/bin:/bin"}
						return cmd
					}
					cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestSnapshotTransportHelper$", "--", worker, config, p.Repo, scratch, mode)
					cmd.Env = []string{"MW_FAKE_SNAPSHOT=yes", "PATH=/usr/bin:/bin", "MW_TEST_SLOTS=3", "MW_DOCTOR=/usr/local/bin/mw-doctor"}
					return cmd
				}
				a := ledger.Assignment{Work: ledger.Work{ID: 19, Epoch: 7, Stage: "building", Candidate: rev}}
				if phase == "post-merge" {
					a.Stage = "merged"
				}
				r := ledger.Result{Base: base, Head: rev, Candidate: rev, Outcome: "retry"}
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				if mode == "cancel" {
					go func() {
						for ctx.Err() == nil {
							if _, e := os.Stat(mark); e == nil {
								cancel()
								return
							}
							time.Sleep(10 * time.Millisecond)
						}
					}()
				}
				err = p.snapshotCheck(ctx, a, &r, phase, p.Preflight, rev)
				if calls != 1 || (err == nil) != (mode == "pass") || (r.Outcome == "failed") != (mode == "fail") {
					t.Fatal(calls, err, r)
				}
				if mode == "pass" && !strings.Contains(r.Detail, "exact-script") {
					t.Fatal(r.Detail)
				}
				if mode == "exit75" && (!strings.Contains(r.Detail, "infra-diag-output") || !strings.Contains(r.Detail, "exit status 75")) {
					t.Fatalf("exit75 lost diagnostics: %s", r.Detail)
				}
				if mode == "oom" && (!strings.Contains(r.Detail, "oom-diag-output") || !strings.Contains(r.Detail, "oom_kill=1")) {
					t.Fatalf("oom lost diagnostics: %s", r.Detail)
				}
				if mode == "mismatch" && !strings.Contains(r.Detail, "snapshot script mismatch") {
					t.Fatalf("mismatch lost reason: %s", r.Detail)
				}
				if mode == "loss" || mode == "wrong" || mode == "missing" {
					if p.snapshotCheck(ctx, a, &r, phase, p.Preflight, rev) == nil || calls != 1 {
						t.Fatal("blind rerun")
					}
				}
			})
		}
	}
}

func TestDefaultSnapshotPlacement(t *testing.T) {
	t.Setenv("MW_SNAPSHOT_WORKER", "")
	os.Unsetenv("MW_SNAPSHOT_WORKER")
	p, _ := fixture(t)
	rev, err := p.Base(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	r := ledger.Result{Base: rev}
	if err = p.snapshotCheck(t.Context(), ledger.Assignment{}, &r, "preflight", "echo local", rev); err != nil || !strings.Contains(r.Detail, "local") {
		t.Fatal(err, r)
	}
}

// Separate bare repository proof: a worker mirror cloned before submission or
// candidate creation fails closed with retry and a safe reason, and passes
// once the exact private ref and its ancestry are synchronized.
func TestRemoteSnapshotSeparateRepo(t *testing.T) {
	worker := strings.Repeat("a", 32)
	oldID := localMachineID
	localMachineID = func() string { return strings.Repeat("b", 32) }
	t.Cleanup(func() { localMachineID = oldID })
	t.Setenv("MW_SNAPSHOT_WORKER", worker)
	old := snapshotTransport
	t.Cleanup(func() { snapshotTransport = old })
	for _, phase := range []string{"preflight", "post-merge"} {
		t.Run(phase, func(t *testing.T) {
			p, _ := fixture(t)
			p.Seconds = 30
			mirror := filepath.Join(t.TempDir(), "mirror.git")
			obsGit(t, "clone", "--bare", p.Repo, mirror)
			base, err := p.Base(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			tree := obsGit(t, "--git-dir="+p.Repo, "rev-parse", base+"^{tree}")
			rev := obsGit(t, "--git-dir="+p.Repo, "-c", "user.email=test@local", "-c", "user.name=Test", "commit-tree", tree, "-p", base, "-m", "private-"+phase)
			ref := "refs/mw/submissions/" + rev
			if phase == "post-merge" {
				ref = "refs/mw/candidates/" + rev
			}
			obsGit(t, "--git-dir="+p.Repo, "update-ref", ref, rev)
			config, scratch := t.TempDir(), t.TempDir()
			script := "test \"$(git rev-parse HEAD)\" = \"$MW_REVISION\"\ntest \"$(git rev-parse HEAD^)\" = \"$MW_BASE\"\necho mirror-ok\n"
			p.Preflight, p.PostMerge = script, script
			for name, data := range map[string]string{"policy": p.policyKey(), phase: script} {
				if err := os.WriteFile(filepath.Join(config, name), []byte(data), 0600); err != nil {
					t.Fatal(err)
				}
			}
			snapshotTransport = func(ctx context.Context) *exec.Cmd {
				cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestSnapshotTransportHelper$", "--", worker, config, mirror, scratch, "pass")
				cmd.Env = []string{"MW_FAKE_SNAPSHOT=yes", "PATH=/usr/bin:/bin"}
				return cmd
			}
			a := ledger.Assignment{Work: ledger.Work{ID: 23, Epoch: 3, Stage: "building", Candidate: rev}}
			if phase == "post-merge" {
				a.Stage = "merged"
			}
			r := ledger.Result{Base: base, Head: rev, Candidate: rev, Outcome: "retry"}
			err = p.snapshotCheck(t.Context(), a, &r, phase, script, rev)
			if err == nil || r.Outcome != "retry" {
				t.Fatalf("missing revision must retry without verdict: err=%v outcome=%q", err, r.Outcome)
			}
			if !strings.Contains(r.Detail, "snapshot worker:") {
				t.Fatalf("missing revision must report safe reason: %s", r.Detail)
			}
			obsGit(t, "--git-dir="+mirror, "fetch", "--quiet", p.Repo, ref+":"+ref)
			r2 := ledger.Result{Base: base, Head: rev, Candidate: rev, Outcome: "retry"}
			if err = p.snapshotCheck(t.Context(), a, &r2, phase, script, rev); err != nil {
				t.Fatalf("synced mirror failed: %v detail=%s", err, r2.Detail)
			}
			if !strings.Contains(r2.Detail, "mirror-ok") {
				t.Fatalf("missing script output after sync: %s", r2.Detail)
			}
		})
	}
}

func TestAdmitSnapshotAt(t *testing.T) {
	dir := t.TempDir()
	lockPath := filepath.Join(dir, "mw-snapshot.lock")
	ioPSI := filepath.Join(dir, "io.psi")
	memInfo := filepath.Join(dir, "meminfo")
	memPSI := filepath.Join(dir, "mem.psi")
	write := func(path, body string) {
		t.Helper()
		if err := os.WriteFile(path, []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
	}
	healthy := func() {
		write(ioPSI, "some avg10=1.25 avg60=0.50 avg300=0.10 total=0\nfull avg10=0.00 avg60=0.00 avg300=0.00 total=0\n")
		write(memInfo, "MemTotal:       32768000 kB\nMemAvailable:   16777216 kB\n")
		write(memPSI, "some avg10=0.10 avg60=0.00 avg300=0.00 total=0\nfull avg10=0.25 avg60=0.00 avg300=0.00 total=0\n")
	}
	diskOK := func(string) (uint64, error) { return uint64(workerScratchFloor), nil }
	diskLow := func(string) (uint64, error) { return uint64(workerScratchFloor) - 1, nil }

	healthy()
	lock, err := admitSnapshotAt(lockPath, dir, ioPSI, memInfo, memPSI, diskOK)
	if err != nil {
		t.Fatalf("healthy admission failed: %v", err)
	}
	// Second concurrent caller must be refused while the outer slot is held.
	if _, err := admitSnapshotAt(lockPath, dir, ioPSI, memInfo, memPSI, diskOK); err == nil {
		t.Fatal("expected slot contention refusal")
	}
	lock.Close()

	// Disk below 32 GiB floor.
	if _, err := admitSnapshotAt(lockPath, dir, ioPSI, memInfo, memPSI, diskLow); err == nil || !strings.Contains(err.Error(), "disk") {
		t.Fatalf("expected disk refusal, got %v", err)
	}
	// I/O PSI > 20.
	write(ioPSI, "some avg10=20.01 avg60=0.00 avg300=0.00 total=0\n")
	if _, err := admitSnapshotAt(lockPath, dir, ioPSI, memInfo, memPSI, diskOK); err == nil || !strings.Contains(err.Error(), "I/O") {
		t.Fatalf("expected I/O pressure refusal, got %v", err)
	}
	healthy()
	// MemAvailable < 8 GiB.
	write(memInfo, "MemAvailable:   8388607 kB\n")
	if _, err := admitSnapshotAt(lockPath, dir, ioPSI, memInfo, memPSI, diskOK); err == nil || !strings.Contains(err.Error(), "memory") {
		t.Fatalf("expected available memory refusal, got %v", err)
	}
	healthy()
	// Memory PSI full avg10 >= 1.
	write(memPSI, "some avg10=2.00 avg60=0.00 avg300=0.00 total=0\nfull avg10=1.00 avg60=0.00 avg300=0.00 total=0\n")
	if _, err := admitSnapshotAt(lockPath, dir, ioPSI, memInfo, memPSI, diskOK); err == nil || !strings.Contains(err.Error(), "memory pressure") {
		t.Fatalf("expected memory pressure refusal, got %v", err)
	}
	// Unreadable memory pressure fails closed.
	if _, err := admitSnapshotAt(lockPath, dir, ioPSI, memInfo, filepath.Join(dir, "missing"), diskOK); err == nil {
		t.Fatal("expected unreadable memory pressure refusal")
	}
}

func TestRemoteSnapshotClockSkewAndCgroupFailClosed(t *testing.T) {
	q := snapshotRequest{
		Nonce:       strings.Repeat("a", 26),
		Policy:      strings.Repeat("1", 64),
		Phase:       "preflight",
		Script:      strings.Repeat("2", 64),
		Revision:    strings.Repeat("3", 40),
		Base:        strings.Repeat("4", 40),
		Worker:      strings.Repeat("a", 32),
		Coordinator: strings.Repeat("b", 32),
		ID:          1,
		Epoch:       1,
		Deadline:    time.Now().Add(time.Hour + 30*time.Second).UnixMilli(),
	}
	if !q.valid() {
		t.Fatal("expected 30s clock-skew tolerance at 1h max deadline")
	}
	q.Deadline = time.Now().Add(time.Hour + 2*time.Minute).UnixMilli()
	if q.valid() {
		t.Fatal("expected deadline beyond skew tolerance to be rejected")
	}
	// Pin the default parent so an operator-exported
	// MW_SNAPSHOT_CGROUP_PARENT cannot redirect this refusal case onto a real
	// delegated parent. Use a context-bound command, as production does, so
	// the refusal cannot be satisfied by exec rejecting a Cancel installed on
	// a plain exec.Command. Then prove the refusal happened before launch.
	t.Setenv("MW_SNAPSHOT_CGROUP_PARENT", "")
	os.Unsetenv("MW_SNAPSHOT_CGROUP_PARENT")
	if _, err := job.CgroupRelative("/sys/fs/cgroup/mw-snapshot"); err != nil {
		ran := filepath.Join(t.TempDir(), "ran")
		cmd := exec.CommandContext(t.Context(), "/bin/sh", "-c", `touch "$1"`, "refusal", ran)
		code, runErr := runSnapshotTree(cmd)
		if code != -1 || runErr == nil {
			t.Fatalf("expected fail-closed cgroup refusal, got code=%d err=%v", code, runErr)
		}
		if strings.Contains(runErr.Error(), "CommandContext") {
			t.Fatalf("refusal is a false positive from exec Cancel misuse, not cgroup refusal: %v", runErr)
		}
		if _, statErr := os.Stat(ran); !errors.Is(statErr, os.ErrNotExist) {
			t.Fatalf("refused check must not run: statErr=%v", statErr)
		}
	}
}

func TestSnapshotCgroupParentAndPlacementChecks(t *testing.T) {
	t.Setenv("MW_SNAPSHOT_CGROUP_PARENT", "")
	os.Unsetenv("MW_SNAPSHOT_CGROUP_PARENT")
	if got, err := snapshotCgroupParent(); err != nil || got != "/sys/fs/cgroup/mw-snapshot" {
		t.Fatalf("default parent = %q, %v", got, err)
	}
	t.Setenv("MW_SNAPSHOT_CGROUP_PARENT", "/sys/fs/cgroup/user.slice/user-1000.slice/user@1000.service/mw-snapshot.slice")
	if got, err := snapshotCgroupParent(); err != nil || got != "/sys/fs/cgroup/user.slice/user-1000.slice/user@1000.service/mw-snapshot.slice" {
		t.Fatalf("custom parent = %q, %v", got, err)
	}
	for _, bad := range []string{"", "relative/path", "/sys/fs/cgroup/mw-snapshot/", "/sys/fs/cgroup/../mw-snapshot"} {
		t.Setenv("MW_SNAPSHOT_CGROUP_PARENT", bad)
		if _, err := snapshotCgroupParent(); err == nil {
			t.Fatalf("expected invalid MW_SNAPSHOT_CGROUP_PARENT %q to fail", bad)
		}
	}
	if err := verifyWorkerInCgroupParent("mw-snapshot", "0::/mw-snapshot/worker\n"); err != nil {
		t.Fatalf("sibling leaf under mw-snapshot must pass: %v", err)
	}
	if err := verifyWorkerInCgroupParent(
		"user.slice/user-1000.slice/user@1000.service/mw-snapshot.slice",
		"0::/user.slice/user-1000.slice/user@1000.service/mw-snapshot.slice/run-r123.scope\n",
	); err != nil {
		t.Fatalf("user-systemd sibling scope must pass: %v", err)
	}
	for _, tc := range []struct {
		name, parent, self string
	}{
		{"root parent", "", "0::/mw-snapshot/worker\n"},
		{"sshd session outside parent", "mw-snapshot", "0::/user.slice/user-1000.slice/session-42.scope\n"},
		{"direct parent not leaf", "mw-snapshot", "0::/mw-snapshot\n"},
		{"prefix collision", "mw-snapshot", "0::/mw-snapshot-other/worker\n"},
		{"missing cgroup v2 line", "mw-snapshot", "1:name=systemd:/mw-snapshot/worker\n"},
	} {
		if err := verifyWorkerInCgroupParent(tc.parent, tc.self); err == nil {
			t.Fatalf("%s: expected fail-closed error", tc.name)
		}
	}
}

func TestSnapshotOOMHelper(t *testing.T) {
	if os.Getenv("MW_SNAPSHOT_OOM_HELPER") != "1" {
		return
	}
	b := make([]byte, 64<<20)
	for i := range b {
		b[i] = byte(i)
	}
	if len(b) != 64<<20 {
		os.Exit(4)
	}
	os.Exit(0)
}

// realPlacementCommands returns fresh context-bound commands for the real
// cgroup rehearsal. job.RunInLeaf installs cmd.Cancel, which exec refuses on
// a command not created with CommandContext, so plain exec.Command would
// fail before the check ever runs. Production snapshot_worker.go builds its
// command with exec.CommandContext as well.
func realPlacementCommands(ctx context.Context) (pass, fail, oom *exec.Cmd) {
	pass = exec.CommandContext(ctx, "/bin/sh", "-c", "exit 0")
	fail = exec.CommandContext(ctx, "/bin/sh", "-c", "exit 1")
	oom = exec.CommandContext(ctx, os.Args[0], "-test.run=^TestSnapshotOOMHelper$")
	oom.Env = append(os.Environ(), "MW_SNAPSHOT_OOM_HELPER=1")
	return pass, fail, oom
}

// Offline guard: the rehearsal commands must accept the Cancel hook that
// job.RunInLeaf installs and still report their real exit status.
func TestRealPlacementCommandsAcceptCancel(t *testing.T) {
	pass, fail, oom := realPlacementCommands(t.Context())
	for _, cmd := range []*exec.Cmd{pass, fail, oom} {
		cmd.Cancel = func() error { return cmd.Process.Kill() }
	}
	if err := pass.Run(); err != nil {
		t.Fatalf("pass command with Cancel: %v", err)
	}
	err := fail.Run()
	var ex *exec.ExitError
	if !errors.As(err, &ex) || ex.ExitCode() != 1 {
		t.Fatalf("fail command with Cancel must exit 1, got %v", err)
	}
	if err := oom.Run(); err != nil {
		t.Fatalf("unbounded OOM helper with Cancel: %v", err)
	}
}

// TestRealSnapshotCgroupPlacement is the real-kernel rehearsal. A skip is
// never kernel proof. For adoption the operator runs this exact compiled
// test binary (-test.run=^TestRealSnapshotCgroupPlacement$ -test.v) from a
// sibling driver leaf under a disposable delegated child cgroup offering
// cpu, memory and pids, with MW_SNAPSHOT_CGROUP_PARENT set to that child and
// MW_SNAPSHOT_REQUIRE_KERNEL=1 so a missing parent fails instead of skipping.
func TestRealSnapshotCgroupPlacement(t *testing.T) {
	parent := os.Getenv("MW_SNAPSHOT_CGROUP_PARENT")
	if parent == "" {
		if os.Getenv("MW_SNAPSHOT_REQUIRE_KERNEL") == "1" {
			t.Fatal("MW_SNAPSHOT_REQUIRE_KERNEL=1 but MW_SNAPSHOT_CGROUP_PARENT is unset: no kernel proof")
		}
		t.Skip("set MW_SNAPSHOT_CGROUP_PARENT from a sibling leaf under a delegated cgroup v2 subtree for real-kernel rehearsal")
	}
	pass, _, _ := realPlacementCommands(t.Context())
	code, err := runSnapshotTreeIn(pass, parent, 32<<20)
	if err != nil || code != 0 {
		t.Fatalf("pass check failed: code=%d err=%v", code, err)
	}
	_, fail, _ := realPlacementCommands(t.Context())
	code, err = runSnapshotTreeIn(fail, parent, 32<<20)
	if err != nil || code != 1 {
		t.Fatalf("fail check failed: code=%d err=%v", code, err)
	}
	_, _, cmd := realPlacementCommands(t.Context())
	code, err = runSnapshotTreeIn(cmd, parent, 2<<20)
	if code != -1 || err == nil || !strings.Contains(err.Error(), "oom_kill=") {
		t.Fatalf("OOM check must report verified oom_kill: code=%d err=%v", code, err)
	}
}

func TestVerifySnapshotRepoOwnership(t *testing.T) {
	p, _ := fixture(t)
	uid := os.Geteuid()
	if err := verifySnapshotRepoOwnership(p.Repo, uid); err != nil {
		t.Fatalf("same-uid bare repo must pass ownership check: %v", err)
	}
	if err := verifySnapshotRepoOwnership(p.Repo, uid+1); err == nil || !strings.Contains(err.Error(), "ownership mismatch") {
		t.Fatalf("foreign-uid bare repo must fail with ownership mismatch, got %v", err)
	}
	if err := verifySnapshotRepoOwnership(filepath.Join(t.TempDir(), "missing.git"), uid); err == nil {
		t.Fatal("missing repo must fail closed")
	}
	file := filepath.Join(t.TempDir(), "not-a-dir")
	if err := os.WriteFile(file, []byte("x"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := verifySnapshotRepoOwnership(file, uid); err == nil {
		t.Fatal("non-directory repo path must fail closed")
	}
}

func TestSnapshotWorkerForeignOwnedRepo(t *testing.T) {
	p, _ := fixture(t)
	p.Seconds = 30
	base, err := p.Base(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	tree := obsGit(t, "--git-dir="+p.Repo, "rev-parse", base+"^{tree}")
	rev := obsGit(t, "--git-dir="+p.Repo, "-c", "user.email=test@local", "-c", "user.name=Test", "commit-tree", tree, "-p", base, "-m", "foreign-owned")
	obsGit(t, "--git-dir="+p.Repo, "update-ref", "refs/mw/submissions/"+rev, rev)
	obsGit(t, "--git-dir="+p.Repo, "update-ref", "refs/mw/candidates/"+rev, rev)

	mirror := filepath.Join(t.TempDir(), "foreign.git")
	obsGit(t, "clone", "--bare", p.Repo, mirror)
	obsGit(t, "--git-dir="+mirror, "fetch", "--quiet", p.Repo,
		"refs/mw/submissions/"+rev+":refs/mw/submissions/"+rev,
		"refs/mw/candidates/"+rev+":refs/mw/candidates/"+rev)
	foreignUID := 65534
	if os.Geteuid() == foreignUID {
		foreignUID = 65533
	}
	if err := os.Chown(mirror, foreignUID, -1); err != nil {
		t.Skipf("unprivileged to chown bare repo fixture to uid %d: %v", foreignUID, err)
	}
	t.Cleanup(func() { _ = os.Chown(mirror, os.Geteuid(), -1) })

	worker := strings.Repeat("a", 32)
	oldID := localMachineID
	localMachineID = func() string { return strings.Repeat("b", 32) }
	t.Cleanup(func() { localMachineID = oldID })
	t.Setenv("MW_SNAPSHOT_WORKER", worker)
	old := snapshotTransport
	t.Cleanup(func() { snapshotTransport = old })

	for _, phase := range []string{"preflight", "post-merge"} {
		t.Run(phase, func(t *testing.T) {
			config, scratch := t.TempDir(), t.TempDir()
			ran := filepath.Join(config, "ran")
			script := "echo ran > " + testShellQuote(ran) + "\n"
			p.Preflight, p.PostMerge = script, script
			for name, data := range map[string]string{"policy": p.policyKey(), phase: script} {
				if err := os.WriteFile(filepath.Join(config, name), []byte(data), 0600); err != nil {
					t.Fatal(err)
				}
			}
			snapshotTransport = func(ctx context.Context) *exec.Cmd {
				cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestSnapshotTransportHelper$", "--", worker, config, mirror, scratch, "pass")
				cmd.Env = []string{"MW_FAKE_SNAPSHOT=yes", "PATH=/usr/bin:/bin"}
				return cmd
			}
			a := ledger.Assignment{Work: ledger.Work{ID: 31, Epoch: 2, Stage: "building", Candidate: rev}}
			if phase == "post-merge" {
				a.Stage = "merged"
			}
			r := ledger.Result{Base: base, Head: rev, Candidate: rev, Outcome: "retry"}
			err := p.snapshotCheck(t.Context(), a, &r, phase, script, rev)
			if err == nil {
				t.Fatalf("foreign-owned repo must not pass: detail=%s", r.Detail)
			}
			if r.Outcome != "retry" {
				t.Fatalf("foreign-owned repo must not consume a verdict: outcome=%q detail=%s", r.Outcome, r.Detail)
			}
			if !strings.Contains(r.Detail, "ownership mismatch") || !strings.Contains(r.Detail, fmt.Sprintf("uid %d", foreignUID)) {
				t.Fatalf("expected explicit ownership-mismatch diagnostic, got: %s", r.Detail)
			}
			if _, statErr := os.Stat(ran); !errors.Is(statErr, os.ErrNotExist) {
				t.Fatalf("check script must not run on foreign-owned repo: statErr=%v", statErr)
			}
		})
	}
}
