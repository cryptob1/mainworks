package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// pidsByCmdline scans /proc directly instead of pgrep, so a missing tool
// cannot make the cancellation check vacuous. The needle must name the
// running child alone: it appears only in the innermost sh -c argv, never
// in the wrapper, bwrap or sleeper argv, which carry only the bare sleeper
// path, so a match proves a live worker that has actually started.
func pidsByCmdline(t *testing.T, needle string) []string {
	t.Helper()
	entries, err := os.ReadDir("/proc")
	if err != nil {
		t.Fatal(err)
	}
	var found []string
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		if _, err := strconv.Atoi(entry.Name()); err != nil {
			continue
		}
		raw, err := os.ReadFile(filepath.Join("/proc", entry.Name(), "cmdline"))
		if err != nil {
			continue // process vanished or is not ours to read
		}
		if strings.Contains(strings.ReplaceAll(string(raw), "\x00", " "), needle) {
			found = append(found, entry.Name())
		}
	}
	return found
}

// Leave time for pipe cleanup and a useful failure before go test expires.
// A wrapper can leave descendants holding its output pipes open even after
// the wrapper exits. Bound both process execution and the final pipe drain.
func nestedOutput(t *testing.T, stage string, limit time.Duration, dir string, argv ...string) ([]byte, error) {
	t.Helper()
	if deadline, ok := t.Deadline(); ok {
		limit = min(limit, time.Until(deadline)-3*time.Second)
	}
	ctx, cancel := context.WithTimeout(t.Context(), limit)
	defer cancel()
	cmd := exec.CommandContext(ctx, argv[0], argv[1:]...)
	cmd.Dir = dir
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error {
		err := syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		if errors.Is(err, syscall.ESRCH) {
			return os.ErrProcessDone
		}
		return err
	}
	cmd.WaitDelay = time.Second
	start := time.Now()
	t.Logf("starting %s (limit %s)", stage, limit)
	out, err := cmd.CombinedOutput()
	t.Logf("finished %s in %s: %v", stage, time.Since(start), err)
	if ctx.Err() != nil {
		return out, fmt.Errorf("%s after %s: %w", stage, limit, ctx.Err())
	}
	if errors.Is(err, exec.ErrWaitDelay) {
		return out, fmt.Errorf("%s: output pipes remained open: %w", stage, err)
	}
	return out, err
}

// nestedBwrapAvailable reports whether this host can actually run a second
// Bubblewrap layer. It is an honest capability probe, never a stub. It binds
// /usr/lib, /lib and /lib64 exactly like the wrapper's boundary, so /bin/sh
// finds its dynamic loader and the probe measures the real capability
// instead of silently failing on a loader error.
func nestedBwrapAvailable(t *testing.T) bool {
	t.Helper()
	runtime := "/run/user/" + strconv.Itoa(os.Getuid())
	if fi, err := os.Stat(runtime); err != nil || !fi.IsDir() {
		return false
	}
	fh, err := os.OpenFile(filepath.Join(runtime, ".probe"), os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return false
	}
	fh.Close()
	os.Remove(filepath.Join(runtime, ".probe"))
	out, err := nestedOutput(t, "Bubblewrap capability probe", 10*time.Second, "", "/usr/bin/bwrap",
		"--unshare-all", "--unshare-user", "--die-with-parent",
		"--ro-bind", "/usr/bin", "/usr/bin", "--symlink", "usr/bin", "/bin",
		"--ro-bind", "/usr/lib", "/usr/lib",
		"--ro-bind", "/lib", "/lib", "--ro-bind-try", "/lib64", "/lib64",
		"--proc", "/proc", "--dev", "/dev",
		"--setenv", "PATH", "/usr/bin:/bin",
		"--", "/bin/sh", "-c", "readlink /proc/self/ns/user")
	if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, exec.ErrWaitDelay) {
		t.Fatalf("%v: %s", err, out)
	}
	return err == nil && strings.HasPrefix(strings.TrimSpace(string(out)), "user:[")
}

// Exercise the dedicated nested-worker profile end to end on disposable
// sources: capability verification inside the actual boundary (second user
// namespace compared against the boundary's own, real mount operations on
// /mnt and /run, writable private tmpfs and account databases, offline
// interface set, scratch hydration of the embedded Postgres overlay),
// top-level symlink safety, both failure mappings, preflight refusals that
// never launch the gate, protected environment, cleanup and cancellation.
// Opt-in like the default isolation trial; the default mw-gate-isolated and
// its --disable-userns stay unchanged.
func TestNestedWorkerGate(t *testing.T) {
	if os.Getenv("MW_TEST_BWRAP_NESTED") != "1" {
		t.Skip("set MW_TEST_BWRAP_NESTED=1 on the dedicated offline nested-worker host")
	}
	if expected := os.Getenv("MW_TEST_BWRAP_EXPECTED_HOST"); expected != "" {
		host, err := os.Hostname()
		if err != nil || !borrowedRunnerHost(host, expected) {
			t.Fatalf("expected runner %q, got host %q (hostname error %v)", expected, host, err)
		}
		t.Logf("qualifying nested worker boundary on host=%s", host)
	}
	if !nestedBwrapAvailable(t) {
		t.Fatal("nested Bubblewrap user namespaces or /run/user/<uid> unavailable on this host; profile requires a dedicated nested-worker host")
	}
	// The disposable contention trial exercises both admission modes.
	t.Setenv("MW_TEST_SLOTS", "2")
	wrapper, err := filepath.Abs("../../scripts/mw-gate-nested")
	if err != nil {
		t.Fatal(err)
	}
	tmp := t.TempDir()
	gate := filepath.Join(tmp, "mw-gate")
	if out, err := nestedOutput(t, "build mw-gate", time.Minute, "", "go", "build", "-o", gate, "."); err != nil {
		t.Fatal(err, string(out))
	}
	t.Setenv("MW_DATABASE_URL", "fake database")
	t.Setenv("SSH_AUTH_SOCK", filepath.Join(tmp, "absent-socket"))
	t.Setenv("MW_TITLE", "private task title")
	base := fixture(t, ` [{"check":"nested","command":"python3 probe.py"}]`)
	// A minimal dependency tree shipping the hydration manifest: the
	// wrapper must hydrate it inside the boundary into the scratch
	// overlay, never into the checkout.
	if err = os.MkdirAll("node_modules/@embedded-postgres/linux-x64/native/lib", 0700); err != nil {
		t.Fatal(err)
	}
	write(t, "node_modules/@embedded-postgres/linux-x64/native/lib/liba.so.1.0", "library")
	write(t, "node_modules/@embedded-postgres/linux-x64/native/pg-symlinks.json",
		`[{"source":"native/lib/liba.so.1.0","target":"native/lib/liba.so"}]`)
	// A top-level symlink must be recreated inside the boundary, never
	// followed as a bind source: the private host file it points at must
	// not be visible through it.
	secret := filepath.Join(tmp, "private-host-file")
	write(t, secret, "host private")
	if err = os.Symlink(secret, "top-link"); err != nil {
		t.Fatal(err)
	}
	write(t, "probe.py", fmt.Sprintf(`import os, subprocess, socket
from pathlib import Path
assert not set(os.environ).intersection({'MW_DATABASE_URL','SSH_AUTH_SOCK','MW_TITLE'})
assert str(Path.home()) == '/tmp/home'
assert os.environ.get('TMPDIR') == '/var/tmp' and os.access('/var/tmp', os.W_OK)
assert os.environ.get('VITEST_MAX_WORKERS') == '2'
assert 'MW_TEST_SUMMARY' not in os.environ
assert os.path.isdir('/mnt') and os.path.isdir('/run')
# The boundary is offline: loopback only, no external interface or route.
assert [name for _, name in socket.if_nameindex()] == ['lo']
# The suite's scratch locations are writable; the checkout is not.
os.makedirs('/work/.mainworks/test-data', exist_ok=True)
assert os.access('/work/dist', os.W_OK)
assert not os.access('/work/tests', os.W_OK) and not os.access('probe.py', os.W_OK)
assert ':' + str(os.getuid()) + ':' in Path('/etc/passwd').read_text()
# Hydration landed in the scratch overlay, not in the checkout bind.
native = '/work/node_modules/@embedded-postgres/linux-x64/native'
assert os.path.exists(native + '/lib/liba.so'), 'embedded Postgres not hydrated'
# The top-level symlink was recreated, not followed as a bind source.
assert os.path.islink('/work/top-link')
assert not os.path.exists('/work/top-link'), 'host private file leaked through top-level symlink'
assert os.path.exists('/work/.mainworks/test-data') and os.path.exists('/work/dist')
# A real nested Bubblewrap worker inside the actual boundary.
inner = subprocess.run(
    ['/usr/bin/bwrap', '--unshare-all', '--unshare-user', '--die-with-parent',
     '--ro-bind', '/usr/bin', '/usr/bin', '--symlink', 'usr/bin', '/bin',
     '--ro-bind', '/usr/lib', '/usr/lib', '--ro-bind', '/lib', '/lib', '--ro-bind-try', '/lib64', '/lib64',
     '--proc', '/proc', '--dev', '/dev', '--tmpfs', '/tmp',
     '--dir', '/mnt', '--dir', '/run', '--tmpfs', '/mnt', '--tmpfs', '/run',
     '--setenv', 'PATH', '/usr/bin:/bin', '--', '/bin/sh', '-c',
     'echo probe > /mnt/probe && echo probe > /run/probe && readlink /proc/self/ns/user'],
    capture_output=True, text=True)
assert inner.returncode == 0, inner.stderr
lines = inner.stdout.splitlines()
# A real second user namespace inside the boundary, not the outer one.
assert lines[0] != os.readlink('/proc/self/ns/user'), lines
# The inner layer left nothing behind in the outer sandbox and is offline too.
assert not os.path.exists('/mnt/probe') and not os.path.exists('/run/probe')
assert [n for _, n in socket.if_nameindex()] == ['lo']
with socket.socket() as server:
    server.bind(('127.0.0.1', 0))
    server.listen()
    with socket.create_connection(server.getsockname(), timeout=1):
        pass
print('PASS nested')
`))

	t.Setenv("MW_BASE", base)
	t.Setenv("MW_REVISION", commit(t))
	t.Setenv("MW_PROOFS", `["check:nested"]`)
	check := func(path string, code int, message string) {
		t.Helper()
		out, err := nestedOutput(t, fmt.Sprintf("nested gate %s expecting %d %q", filepath.Base(path), code, message), 30*time.Second, "", wrapper, path)
		var exit *exec.ExitError
		if err != nil && !errors.As(err, &exit) {
			t.Fatalf("%v: %s", err, out)
		}
		if (err == nil && code != 0) || (err != nil && exit.ExitCode() != code) || !strings.Contains(string(out), message) {
			t.Fatalf("expected %d and %q, got %v: %s", code, message, err, out)
		}
	}
	// Missing requirements: 75 with a clear reason, never a defect.
	check(filepath.Join(tmp, "absent"), 75, "absolute path")
	check("mw-gate-relative", 75, "absolute path")
	// Real boundary: the full probe passes, exercising the /mnt and /run
	// mount operations, the private tmpfs, the account databases, the
	// offline interface set, the scratch provisioning and hydration, and
	// the nested namespace.
	summary := filepath.Join(tmp, "summary.json")
	t.Setenv("MW_TEST_SUMMARY", summary)
	checkSummary := func(status string, complete bool) {
		t.Helper()
		data, err := os.ReadFile(summary)
		if err != nil {
			t.Fatal(err)
		}
		var result struct {
			Revision string
			Complete bool
			Suites   []struct{ ID, Status string }
		}
		if json.Unmarshal(data, &result) != nil || result.Revision != os.Getenv("MW_REVISION") || result.Complete != complete || len(result.Suites) != 1 || result.Suites[0].ID != "nested-gate" || result.Suites[0].Status != status {
			t.Fatalf("unexpected nested adapter summary: %s", data)
		}
	}
	check(gate, 0, "PASS nested")
	checkSummary("passed", true)
	// A second outer launch can hit the namespace quota even though the
	// probe succeeded. Compare the gate process with the probing shell.
	identity := filepath.Join(tmp, "namespace-gate")
	write(t, identity, `#!/bin/sh
test ! -e /work/.mainworks/probe && test ! -e /work/dist/probe || exit 1
echo "running gate namespace $(readlink /proc/self/ns/user)"
`)
	if err := os.Chmod(identity, 0700); err != nil {
		t.Fatal(err)
	}
	identityOut, err := nestedOutput(t, "namespace continuity", 30*time.Second, "", wrapper, identity)
	if err != nil {
		t.Fatalf("%v: %s", err, identityOut)
	}
	_, rest, found := strings.Cut(string(identityOut), "nested gate namespace ")
	outer, _, _ := strings.Cut(rest, "\n")
	_, workerRest, workerFound := strings.Cut(string(identityOut), "nested worker namespace ")
	worker, _, _ := strings.Cut(workerRest, "\n")
	if !found || !strings.HasPrefix(outer, "user:[") ||
		!strings.Contains(string(identityOut), "running gate namespace "+outer+"\n") ||
		!workerFound || !strings.HasPrefix(worker, "user:[") || worker == outer {
		t.Fatalf("expected one outer namespace and a distinct worker: %s", identityOut)
	}
	// The wrapper sets MW_GATE_NESTED, its own answer to the gate's
	// nested-host routing request: a gate that would ask again (exit 79)
	// runs instead because the wrapper answers it, and the wrapper passes
	// the code through unmapped anyway so the Coordinator keeps its signal.
	ask := filepath.Join(tmp, "ask-gate")
	write(t, ask, "#!/bin/sh\ntest \"$MW_GATE_NESTED\" = 1 && exit 0\nexit 79\n")
	if err = os.Chmod(ask, 0700); err != nil {
		t.Fatal(err)
	}
	check(ask, 0, "")
	// Preflight refusals: a boundary that cannot deliver the capability
	// exits 75 with a named reason and never launches the gate.
	for _, tc := range []struct {
		name, stub, message string
		patchIn             bool // patch only the inner probe bwrap, keep the real boundary
	}{
		// A genuinely failed Bubblewrap setup (real bwrap exits 1 with
		// no useful output) surfaces as a setup failure. The outer
		// invocation is stubbed, because the real layer exits 1 before
		// any inner layer can run.
		{"rc1", "#!/bin/sh\necho 'Creating new namespace failed' >&2\nexit 1\n", "Bubblewrap setup failed", false},
		// Real bwrap exits 2 or 3 when namespace creation is refused.
		// The failure must happen inside the real boundary: only the
		// inner probe bwrap is replaced, so the outer boundary runs
		// for real and the inner layer reports the refusal.
		{"rc2", "", "inner user namespace refused", true},
		{"rc3", "", "inner user namespace refused", true},
		{"rc4", "", "inner private tmpfs not writable", true},
		{"rc5", "", "failed mount point or account database requirement in boundary", true},
		{"rc7", "", "offline network requirement not met in boundary", true},
		// A layer that reports the boundary's own namespace is no second
		// namespace: refused, and the gate never launches.
		{"same-ns", "", "inner user namespace refused", true},
	} {
		stub := filepath.Join(tmp, "bwrap-stub-"+tc.name)
		write(t, stub, tc.stub)
		if err := os.Chmod(stub, 0700); err != nil {
			t.Fatal(err)
		}
		refusing := filepath.Join(tmp, "wrapper-refuse-"+tc.name)
		raw, err := os.ReadFile(wrapper)
		if err != nil {
			t.Fatal(err)
		}
		patched := string(raw)
		var mark string
		if tc.patchIn {
			// Replace only the inner probe's bwrap invocation, keeping
			// the real outer boundary. The failing inner command exits
			// with the mapped status before any /bin/sh child runs.
			// The rest of the original argv becomes inert positional
			// arguments of sh -c.
			innerRc := strings.TrimPrefix(tc.name, "rc")
			if tc.name == "same-ns" {
				patched = strings.Replace(patched, "inner=$(/usr/bin/bwrap",
					`inner=$(exec sh -c "readlink /proc/self/ns/user" stub`, 1)
				mark = `exec sh -c "readlink`
			} else {
				patched = strings.Replace(patched, "inner=$(/usr/bin/bwrap",
					fmt.Sprintf(`inner=$(exec sh -c "exit %s" stub`, innerRc), 1)
				mark = fmt.Sprintf(`exec sh -c "exit %s"`, innerRc)
			}
		} else {
			patched = strings.ReplaceAll(patched, "/usr/bin/bwrap", stub)
			mark = stub
		}
		if !strings.Contains(patched, mark) {
			t.Fatalf("patch produced no change for stub %s", tc.name)
		}
		write(t, refusing, patched)
		if err := os.Chmod(refusing, 0700); err != nil {
			t.Fatal(err)
		}
		out, err := nestedOutput(t, "nested refusal "+tc.name, 15*time.Second, "", refusing, gate)
		var exit *exec.ExitError
		if !errors.As(err, &exit) || exit.ExitCode() != 75 || !strings.Contains(string(out), tc.message) || strings.Contains(string(out), "PASS nested") {
			t.Fatalf("refusal %s: expected 75 and %q without the gate running, got %v: %s", tc.name, tc.message, err, out)
		}
	}
	// A real defect maps to 1.
	write(t, "probe.py", "raise SystemExit(1)")
	t.Setenv("MW_REVISION", commit(t))
	check(gate, 1, "FAIL nested")
	checkSummary("failed", false)
	// Retryable fault: 75.
	t.Setenv("MW_REVISION", base)
	check(gate, 75, "HEAD differs")
	checkSummary("inconclusive", false)
	t.Setenv("MW_TEST_SUMMARY", "")
	// Protected dependencies: the shared slot is honored.
	runtime := "/run/user/" + strconv.Itoa(os.Getuid())
	if err := os.MkdirAll(runtime, 0700); err != nil {
		t.Fatal(err)
	}
	lock, err := os.OpenFile(filepath.Join(runtime, "mw-test.lock"), os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Close()
	if err = syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		t.Fatal(err)
	}
	check(gate, 75, "HEAD differs") // Slot two remains available.
	t.Setenv("MW_TEST_SLOTS", "1")
	check(gate, 76, "Test Runner slot unavailable")
	t.Setenv("MW_TEST_SLOTS", "")
	if err = syscall.Flock(int(lock.Fd()), syscall.LOCK_UN); err != nil {
		t.Fatal(err)
	}
	// Cancellation: a killed wrapper leaves no worker behind. The marker
	// rides in the running child's own command line (a sh -c comment) and
	// appears in no wrapper, bwrap or sleeper argv, whose own mentions are
	// only the bare sleeper path, so the wait-for-marker loop cannot pass
	// before the worker is actually running inside the boundary. The
	// trailing builtin (wait on its own line) keeps the shell alive, so
	// dash's last-command exec optimization cannot strip the marker.
	sleeper := filepath.Join(tmp, "sleep-gate")
	write(t, sleeper, fmt.Sprintf("#!/bin/sh\nexec /bin/sh -c 'sleep 30 # %s\nwait'\n", sleeper))
	if err := os.Chmod(sleeper, 0700); err != nil {
		t.Fatal(err)
	}
	needle := "sleep 30 # " + sleeper
	cmd := exec.Command(wrapper, sleeper)
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	// Wait until the worker is actually running inside the sandbox, visible
	// from the host only through its /proc cmdline.
	deadline := time.Now().Add(30 * time.Second)
	for len(pidsByCmdline(t, needle)) == 0 {
		if time.Now().After(deadline) {
			_ = cmd.Process.Kill()
			_, _ = cmd.Process.Wait()
			t.Fatal("trial sleeper never started")
		}
		time.Sleep(50 * time.Millisecond)
	}
	if err := cmd.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	if _, err := cmd.Process.Wait(); err != nil {
		t.Fatal(err)
	}
	deadline = time.Now().Add(10 * time.Second)
	for {
		if left := pidsByCmdline(t, needle); len(left) == 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("cancelled trial left a worker behind: %v", pidsByCmdline(t, needle))
		}
		time.Sleep(200 * time.Millisecond)
	}
	// Cleanup: nothing written into the disposable checkout. The fixture
	// runs in its own temporary Git repository, so this attests the exact
	// sources the trial used, not the developer's working tree.
	out, err := nestedOutput(t, "checkout cleanliness", 10*time.Second, "", "git", "status", "--porcelain")
	if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, exec.ErrWaitDelay) {
		t.Fatalf("%v: %s", err, out)
	}
	if err != nil {
		t.Fatalf("cleanliness check needs git metadata: %v: %s", err, out)
	}
	if len(strings.TrimSpace(string(out))) != 0 {
		t.Fatalf("checkout not clean: %s", out)
	}
}

// Host-free coverage of the real fixture qualification's base policy rule:
// exactly one direct check running the checkout runner over exactly the
// present fixtures. It needs no Bubblewrap, fixtures or Git on the host:
//
//	go test -count=1 ./cmd/mw-gate -run TestFixturePolicyCheck
func TestFixturePolicyCheck(t *testing.T) {
	const runner = "tests/helpers/run-tests.ts"
	present := []string{"tests/a.test.ts", "tests/b.test.ts"}
	policy := func(checks string) []byte {
		return []byte(`{"delivery":{"mergeGate":{"preMerge":` + checks + `}}}`)
	}
	direct := func(command string) []byte {
		return policy(`[{"check":"fixtures","command":"` + command + `"}]`)
	}
	exact := "node --import tsx " + runner + " tests/a.test.ts tests/b.test.ts"
	name, err := fixturePolicyCheck(direct(exact), runner, present)
	if err != nil || name != "fixtures" {
		t.Fatalf("expected the exact policy to select check fixtures, got %q, %v", name, err)
	}
	for _, tc := range []struct {
		name   string
		policy []byte
		want   string
	}{
		{"unparseable", []byte("{"), "not parseable"},
		{"two checks", policy(`[{"check":"a","command":"true"},{"check":"b","command":"true"}]`), "declares 2 checks"},
		{"missing fixture", direct("node --import tsx " + runner + " tests/a.test.ts"), "does not run the runner over exactly"},
		{"extra fixture", direct(exact + " tests/c.test.ts"), "does not run the runner over exactly"},
		{"other runner", direct("node --import tsx other.ts tests/a.test.ts tests/b.test.ts"), "does not run the runner over exactly"},
		{"reordered", direct("node --import tsx " + runner + " tests/b.test.ts tests/a.test.ts"), "does not run the runner over exactly"},
	} {
		if _, err := fixturePolicyCheck(tc.policy, runner, present); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Fatalf("%s: expected %q, got %v", tc.name, tc.want, err)
		}
	}
}

// fixturePolicyCheck confirms the disposable base policy declares exactly one
// plain preMerge check that invokes the checkout's runner with exactly the
// present fixture files, and returns its name. Anything else runs a different
// suite and proves nothing about these files: the error names the gap.
func fixturePolicyCheck(policy []byte, runner string, present []string) (string, error) {
	var config struct {
		Delivery struct {
			MergeGate struct {
				PreMerge []struct {
					Check, Command string
				}
			}
		}
	}
	if err := json.Unmarshal(policy, &config); err != nil {
		return "", fmt.Errorf("mainworks.json is not parseable: %w", err)
	}
	declared := config.Delivery.MergeGate.PreMerge
	if len(declared) != 1 {
		return "", fmt.Errorf("the disposable base policy declares %d checks; the fixture qualification needs exactly one direct runner check", len(declared))
	}
	name := declared[0].Check
	argv := strings.Fields(declared[0].Command)
	want := append([]string{"node", "--import", "tsx", runner}, present...)
	mismatch := fmt.Errorf("the base policy check %q does not run the runner over exactly the present fixtures %v: %q", name, present, declared[0].Command)
	if len(argv) != len(want) {
		return "", mismatch
	}
	for i, arg := range want {
		if argv[i] != arg {
			return "", mismatch
		}
	}
	return name, nil
}

// The operator supplies the expected machine independently of the checkout.
// A short name also matches that machine's fully qualified hostname.
func borrowedRunnerHost(host, expected string) bool {
	if expected == "" || strings.TrimSpace(expected) != expected || strings.HasPrefix(expected, ".") {
		return false
	}
	if !strings.Contains(expected, ".") {
		host, _, _ = strings.Cut(host, ".")
	}
	return strings.EqualFold(host, expected)
}

func TestBorrowedRunnerHost(t *testing.T) {
	for _, tc := range []struct {
		host, expected string
		want           bool
	}{
		{"runner", "runner", true},
		{"Runner.example.org", "runner", true},
		{"runner.example.org", "runner.example.net", false},
		{"runner-other", "runner", false},
		{"runner", "", false},
		{"", "", false},
	} {
		if got := borrowedRunnerHost(tc.host, tc.expected); got != tc.want {
			t.Errorf("borrowedRunnerHost(%q, %q) = %v, want %v", tc.host, tc.expected, got, tc.want)
		}
	}
}

// Qualify the incident fixture without requiring a synthetic single-check
// base policy. The fixed entry runs only inside the real nested wrapper.
// Once requested, an unavailable host or a skipped case must fail the trial.
func TestBorrowedSessionNestedRunner(t *testing.T) {
	if os.Getenv("MW_TEST_BWRAP_BORROWED") != "1" {
		t.Skip("set MW_TEST_BWRAP_BORROWED=1 on the dedicated nested-worker host")
	}
	expected := os.Getenv("MW_TEST_BWRAP_EXPECTED_HOST")
	if expected == "" {
		t.Fatal("set MW_TEST_BWRAP_EXPECTED_HOST to the assigned runner hostname")
	}
	host, err := os.Hostname()
	if err != nil || !borrowedRunnerHost(host, expected) {
		t.Fatalf("expected runner %q, got host %q (hostname error %v)", expected, host, err)
	}
	root, err := filepath.Abs("../../..")
	if err != nil {
		t.Fatal(err)
	}
	revision, err := git("rev-parse", "--verify", "HEAD")
	if err != nil {
		t.Fatal(err)
	}
	revision = strings.TrimSpace(revision)
	if assigned := os.Getenv("MW_REVISION"); assigned != "" && assigned != revision {
		t.Fatalf("assigned revision %s differs from checkout %s", assigned, revision)
	}
	if err := clean("", revision); err != nil {
		t.Fatal(err)
	}
	t.Setenv("MW_REVISION", revision)
	t.Setenv("MW_TEST_SLOTS", "1")
	const suite = "tests/borrowed-session-yield-keeps-attempt.test.ts"
	entry := filepath.Join(t.TempDir(), "borrowed-session-runner")
	script := `#!/bin/sh
test "$MW_GATE_NESTED" = 1 || exit 75
test "$(git rev-parse --verify HEAD)" = "$MW_REVISION" || exit 75
git diff --quiet --no-ext-diff "$MW_REVISION" -- || exit 75
exec node --disable-sigusr1 --import tsx tests/helpers/run-tests.ts --test-reporter=tap ` + suite + "\n"
	if err := os.WriteFile(entry, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	t.Logf("host=%s revision=%s suite=%s", host, revision, suite)
	out, err := nestedOutput(t, "borrowed session Test Runner", 6*time.Minute, root,
		filepath.Join(root, "v3", "scripts", "mw-gate-nested"), entry)
	t.Logf("%s", out)
	if err != nil {
		t.Fatal(err)
	}
	if err := checkBorrowedReport(string(out), suite); err != nil {
		t.Fatal(err)
	}
}

// Reproducible opt-in qualification on real project fixtures: the same
// wrapper and gate run the checkout's actual suite runner over the nested
// fixtures present in this checkout, preserving full selected-suite
// execution. It needs a dedicated offline nested-worker host, a Git
// checkout, tests/helpers/run-tests.ts and the fixture files. Infrastructure
// that is missing is reported by name and never stubbed.
//
//	go test -v -count=1 ./cmd/mw-gate -run TestNestedWorkerRealFixtures
func TestNestedWorkerRealFixtures(t *testing.T) {
	if os.Getenv("MW_TEST_BWRAP_NESTED_REAL") != "1" {
		t.Skip("set MW_TEST_BWRAP_NESTED_REAL=1 on the dedicated offline nested-worker host with the real fixtures")
	}
	// This test runs from v3/cmd/mw-gate, so the repository root — the
	// standalone checkout the wrapper requires as its working directory —
	// is three levels up, and the wrapper lives under v3/scripts.
	root, err := filepath.Abs("../../..")
	if err != nil {
		t.Fatal(err)
	}
	wrapper := filepath.Join(root, "v3", "scripts", "mw-gate-nested")
	if _, err := os.Stat(wrapper); err != nil {
		t.Fatal(err)
	}
	const runner = "tests/helpers/run-tests.ts"
	fixtures := []string{
		"tests/borrowed-session-yield-keeps-attempt.test.ts",
		"tests/breakage-catch-rate.test.ts",
		"tests/merge-trials-run-whole-on-build-machines.test.ts",
		"tests/remote-session-login.test.ts",
		"tests/warm-image-ancestry.test.ts",
		"tests/login-home-temporary-copies.test.ts",
	}
	var missing []string
	if _, err := os.Stat(filepath.Join(root, runner)); err != nil {
		missing = append(missing, runner)
	}
	var present []string
	for _, f := range fixtures {
		if _, err := os.Stat(filepath.Join(root, f)); err == nil {
			present = append(present, f)
		}
	}
	if _, err := os.Stat(filepath.Join(root, ".git")); err != nil {
		missing = append(missing, ".git (git metadata in the checkout)")
	}
	if len(present) == 0 {
		missing = append(missing, "none of the nested-worker fixture files")
	}
	if len(missing) != 0 {
		t.Skipf("real fixture qualification prerequisites missing on this host: %s; present fixtures: %v (report unavailable infrastructure, do not stub it)", strings.Join(missing, ", "), present)
	}
	if !nestedBwrapAvailable(t) {
		t.Skip("nested Bubblewrap user namespaces or /run/user/<uid> unavailable on this host; profile requires a dedicated nested-worker host")
	}
	tmp := t.TempDir()
	gate := filepath.Join(tmp, "mw-gate")
	if out, err := nestedOutput(t, "build mw-gate", time.Minute, "", "go", "build", "-o", gate, "."); err != nil {
		t.Fatal(err, string(out))
	}
	base := os.Getenv("MW_BASE")
	revision := os.Getenv("MW_REVISION")
	if base == "" || revision == "" {
		t.Skip("real fixture qualification needs MW_BASE and MW_REVISION for the candidate checkout, supplied by the operator")
	}
	t.Setenv("MW_BASE", base)
	t.Setenv("MW_REVISION", revision)
	t.Setenv("MW_PROOFS", "")
	// The base policy must select exactly the present fixtures: a plain
	// (selection-free) preMerge check that invokes the checkout's own
	// runner with exactly the fixture files present here. Anything else
	// runs a different suite and proves nothing about these files, so it
	// is reported as a host preparation gap, never stubbed.
	policy, err := nestedOutput(t, "read base fixture policy", 10*time.Second, root, "git", "show", base+":mainworks.json")
	if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, exec.ErrWaitDelay) {
		t.Fatalf("%v: %s", err, policy)
	}
	if err != nil {
		t.Skipf("cannot read mainworks.json on MW_BASE %s: %v", base, err)
	}
	name, err := fixturePolicyCheck(policy, runner, present)
	if err != nil {
		t.Skipf("real fixture qualification on MW_BASE %s: %v", base, err)
	}
	// Force the check through the reviewed proof channel, so selection is
	// explicit and never depends on changed-path matching.
	t.Setenv("MW_PROOFS", fmt.Sprintf(`["check:%s"]`, name))
	// The wrapper requires the checkout root as its working directory for
	// its [ -d .git ] guard and its root=$(pwd -P).
	t.Logf("qualifying check %q with %s over %v", name, runner, present)
	out, runErr := nestedOutput(t, "real fixture wrapper "+name, 2*time.Minute, root, wrapper, gate)
	if err := checkRealFixtureRun(out, runErr, name, runner, present); err != nil {
		t.Fatalf("%v", err)
	}
	t.Logf("qualified %d real fixtures through the nested profile: %v", len(present), present)
}

// checkRealFixtureRun checks the real fixture qualification's exit and
// report. A successful run returns a nil error, which carries no exit code,
// so only a non-nil error is a failure; nothing dereferences a nil
// *exec.ExitError. Every report check of the real qualification stays here:
// exactly the forced check passing, its RUN line naming the checkout runner
// and every present fixture.
func checkRealFixtureRun(out []byte, err error, name, runner string, present []string) error {
	if err != nil {
		return fmt.Errorf("real fixture qualification failed (exit %w): %s", err, out)
	}
	// Prove execution of exactly these files: the report must show the
	// forced check running the runner with every present fixture, and
	// exactly this one check passing.
	report := string(out)
	if !strings.Contains(report, "preMerge passed=1") {
		return fmt.Errorf("expected exactly the forced check to pass, got: %s", report)
	}
	var runLine string
	for _, line := range strings.Split(report, "\n") {
		if strings.HasPrefix(line, "RUN "+name+" ") {
			runLine = line
			break
		}
	}
	if runLine == "" {
		return fmt.Errorf("the forced check %q never ran: %s", name, report)
	}
	for _, f := range present {
		if !strings.Contains(runLine, f) {
			return fmt.Errorf("fixture %s was not selected for execution: %s", f, runLine)
		}
	}
	if !strings.Contains(runLine, runner) {
		return fmt.Errorf("the run line does not invoke the checkout runner: %s", runLine)
	}
	return nil
}

// Exercise a stalled wrapper and a child holding both output pipes without
// requiring a nested-worker host. Even a complete-looking report cannot
// turn an expired command into a pass.
func TestRealFixtureRunDeadline(t *testing.T) {
	start := time.Now()
	out, runErr := nestedOutput(t, "real fixture wrapper fixtures", 500*time.Millisecond, "",
		"/bin/sh", "-c", `echo 'RUN fixtures node runner a.test.ts'; echo 'preMerge passed=1'; echo 'worker stalled' >&2; sleep 15 & wait`)
	err := checkRealFixtureRun(out, runErr, "fixtures", "runner", []string{"a.test.ts"})
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("expected a deadline failure, got %v", err)
	}
	if !strings.Contains(err.Error(), "real fixture wrapper fixtures") || !strings.Contains(err.Error(), "RUN fixtures") || !strings.Contains(err.Error(), "worker stalled") {
		t.Fatalf("missing stage or partial output: %v", err)
	}
	if elapsed := time.Since(start); elapsed > 5*time.Second {
		t.Fatalf("stalled wrapper took %s to stop", elapsed)
	}
}

// Focused coverage of the real fixture outcome handling, with no special host
// permissions, Bubblewrap or fixtures: plain /bin/sh commands stand in for the
// wrapper so success (exit 0 with nil error, the case that used to panic),
// nonzero exits and each report check are exercised on every host:
//
//	go test -count=1 ./cmd/mw-gate -run TestRealFixtureRunOutcome
func TestRealFixtureRunOutcome(t *testing.T) {
	const runner = "tests/helpers/run-tests.ts"
	present := []string{"tests/a.test.ts", "tests/b.test.ts"}
	good := "RUN fixtures node --import tsx " + runner + " tests/a.test.ts tests/b.test.ts\nPASS fixtures\npreMerge passed=1\n"
	sh := func(script string, args ...string) []string {
		return append([]string{"/bin/sh", "-c", script, "sh"}, args...)
	}
	for _, tc := range []struct {
		name string
		cmd  []string
		want []string // empty means success
	}{
		{"success", sh(`printf '%s' "$1"`, good), nil},
		{"nonzero", sh(`printf '%s' "$1"; exit 3`, good), []string{"real fixture qualification failed", "exit status 3"}},
		{"defect", sh(`echo 'FAIL fixtures'; exit 1`), []string{"real fixture qualification failed", "exit status 1", "FAIL fixtures"}},
		{"not-passed", sh(`printf '%s' "$1"`, strings.Replace(good, "passed=1", "passed=0", 1)), []string{"expected exactly the forced check to pass"}},
		{"never-ran", sh(`echo 'preMerge passed=1'`), []string{`the forced check "fixtures" never ran`}},
		{"missing-fixture", sh(`printf '%s' "$1"`, strings.Replace(good, " tests/b.test.ts", "", 1)), []string{"fixture tests/b.test.ts was not selected"}},
		{"other-runner", sh(`printf '%s' "$1"`, strings.Replace(good, runner, "other.ts", 1)), []string{"does not invoke the checkout runner"}},
	} {
		out, runErr := nestedOutput(t, tc.name, 5*time.Second, "", tc.cmd...)
		err := checkRealFixtureRun(out, runErr, "fixtures", runner, present)
		if len(tc.want) == 0 {
			if err != nil {
				t.Fatalf("%s: expected success, got %v", tc.name, err)
			}
			continue
		}
		if err == nil {
			t.Fatalf("%s: expected failure %q, got success", tc.name, tc.want)
		}
		for _, w := range tc.want {
			if !strings.Contains(err.Error(), w) {
				t.Fatalf("%s: expected %q in %v", tc.name, w, err)
			}
		}
	}
}
