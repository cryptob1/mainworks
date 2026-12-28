package main

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"mainworks.local/v3/internal/job"
)

// cgroupCheckout reuses the disposable Git checkout and fake SSH, df, awk
// and sudo from the placement fixtures, then replaces the fake Docker
// client with one that resolves --cgroup-parent exactly as Docker's
// cgroupfs driver does — relative to the cgroup root, never as an absolute
// filesystem path — and joins the resolved group before the job runs: it
// records the resolved group path, snapshots the group's memory.max,
// writes its own process into the group's subtree (the join evidence the
// adapter samples), and can simulate a kernel OOM kill recorded by that
// same group, a leaked group file, or an ordinary assertion. The fake also
// enforces the cgroup v2 kernel rule the review reproduced: a container's
// leaf scope only exposes memory.* control files when the job group's own
// cgroup.subtree_control enables the memory controller, so a runtime asked
// to join a group that never delegated memory fails instead of pretending
// containment. No real Docker or cgroup tree is involved.
func cgroupCheckout(t *testing.T) (parent string) {
	t.Helper()
	checkout(t)
	root := filepath.Join(os.Getenv("HOME"), "cgroot")
	parent = filepath.Join(root, "mw-test")
	if err := os.MkdirAll(parent, 0755); err != nil {
		t.Fatal(err)
	}
	put := func(dir, name, body string) {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0700); err != nil {
			t.Fatal(err)
		}
	}
	put(parent, "cgroup.controllers", "cpuset cpu io memory pids\n")
	put(parent, "cgroup.subtree_control", "cpu memory pids\n")
	// The adapter maps the job group onto the cgroup v2 mount root through
	// the kernel's own mountinfo; point that read at the disposable root.
	mkdir := job.MkdirCgroup
	t.Cleanup(func() { job.MkdirCgroup = mkdir })
	job.MkdirCgroup = func(dir string, mode os.FileMode) error {
		if err := os.Mkdir(dir, mode); err != nil {
			return err
		}
		put(dir, "cgroup.controllers", "memory cpu pids\n")
		put(dir, "memory.events", "oom_kill 0\n")
		return nil
	}
	saved := job.ProcMountInfo
	job.ProcMountInfo = func() (string, error) {
		return "36 30 0:34 / " + root + " ro,nosuid - cgroup2 cgroup2 rw\n", nil
	}
	t.Cleanup(func() { job.ProcMountInfo = saved })
	put(os.Getenv("HOME"), "docker", `#!/bin/bash
echo "$@" >> "$HOME/invocations"
cg=""
for a in "$@"; do
  case "$a" in
    --cgroup-parent=*) cg="${a#--cgroup-parent=}";;
  esac
done
case "$1" in
image) echo ready;;
inspect)
  if [[ "$3" == '{{.State.Pid}}' ]]; then cat "$HOME/pid"; else cat "$HOME/state"; fi;;
kill|rm)
  if test -e "$HOME/pid"; then kill -KILL -- "-$(cat "$HOME/pid")" 2>/dev/null || :; fi
  exit 0;;
run)
  case "$cg" in /*|"") echo "bad cgroup-parent: $cg" >> "$HOME/invocations"; exit 2;; esac
  resolved="$HOME/cgroot/$cg"
  echo "$resolved" >> "$HOME/container-cgroup"
  # Kernel rule: a child scope only exposes the control files for the
  # controllers in the group's own subtree_control, and the adapter's
  # runtime command sets --cpus and --pids-limit alongside --memory, so a
  # real runtime refuses unless all three are delegated; this fake must too.
  ok=1
  for c in memory cpu pids; do
    tr ' ' '\n' < "$resolved/cgroup.subtree_control" 2>/dev/null | grep -qx "[+]$c" \
      || tr ' ' '\n' < "$resolved/cgroup.subtree_control" 2>/dev/null | grep -qx "$c" \
      || ok=0
  done
  if test "$ok" != 1; then
    echo "leaf of $cg lacks a delegated controller: cpu memory pids required in cgroup.subtree_control" >> "$HOME/invocations"
    exit 1
  fi
  cp "$resolved/memory.max" "$HOME/seen-memory.max" 2>/dev/null || echo no-max > "$HOME/seen-memory.max"
  if test "$FIXTURE_CG" != nojoin; then
    mkdir -p "$resolved/docker-$$"
    : > "$resolved/docker-$$/cgroup.procs"
  fi
  case "$FIXTURE_CG" in
    oom) echo "oom_kill 1" > "$resolved/memory.events";;
    missing) rm "$resolved/memory.events";;
    leak) touch "$resolved/leaked-by-container";;
  esac
  while test "$1" != -c; do
    case "$1" in MW_REVISION=*|MW_REUSED_SUITES=*) export "$1";; esac
    shift
  done
  args=(); for a in "$@"; do args+=("${a//\/tmp\/src/$HOME/work}"); done
  echo 'true false 0' > "$HOME/state"
  exec 3<&0
  setsid /bin/sh "${args[@]}" <&3 &
  child=$!
  if test "$FIXTURE_CG" != nojoin; then
    echo "$child" >> "$resolved/docker-$$/cgroup.procs"
  fi
  echo "$child" > "$HOME/pid"
  wait "$child"
  rc=$?
  echo "false false $rc" > "$HOME/state"
  exit "$rc";;
*) exit 2;;
esac
`)

	return parent
}

func runCgroup(t *testing.T, script string, extra ...string) (code int, out, log string, home string) {
	t.Helper()
	var stdout, logBuf bytes.Buffer
	args := append([]string{"-image", "example.com/repo@" + pin, "-hosts", "local", "-timeout", "20s"}, extra...)
	args = append(args, "--", script)
	code = run(args, fakeSHA(t), "", &stdout, &logBuf, filepath.Join(os.Getenv("HOME"), "admission.lock"))
	return code, stdout.String(), logBuf.String(), os.Getenv("HOME")
}

func fakeSHA(t *testing.T) string {
	t.Helper()
	out, err := exec.Command("git", "rev-parse", "HEAD").Output()
	if err != nil {
		t.Fatal(err)
	}
	return strings.TrimSpace(string(out))
}

// The configured containment exists before the job runs, bounds the
// group to the -memory limit, delegates memory (plus cpu and pids) from the
// job group to its children so the runtime's leaf can be bounded, joins the
// container at exactly that group — the runtime receives the cgroup-root-
// relative path, not an absolute host path — and the group is removed again
// afterwards. Docker's default private cgroup namespace on cgroup v2 is
// kept: no --cgroupns flag, so the container never gains a read-only view
// of the host cgroup tree.
func TestCgroupContainment(t *testing.T) {
	parent := cgroupCheckout(t)
	home := os.Getenv("HOME")
	code, out, log, _ := runCgroup(t, `echo job`, "-cgroup-parent", parent, "-memory", "2g")
	if code != 0 {
		t.Fatalf("code %d, log %s", code, log)
	}
	if out == "" {
		t.Fatal("no output")
	}
	inv, _ := os.ReadFile(filepath.Join(home, "invocations"))
	if !strings.Contains(string(inv), "--cgroup-parent=mw-test/mw-test-") ||
		strings.Contains(string(inv), "--cgroup-parent=/") ||
		strings.Contains(string(inv), "--cgroupns") {
		t.Fatalf("container must join the job group by its cgroup-root-relative path, with no cgroup namespace override: %s", inv)
	}
	b, err := os.ReadFile(filepath.Join(home, "seen-memory.max"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.TrimSpace(string(b)) != "2147483648" {
		t.Fatalf("memory.max seen by the container: %q", b)
	}
	// The group the runtime joined is the group the supervisor created.
	joined, err := os.ReadFile(filepath.Join(home, "container-cgroup"))
	if err != nil {
		t.Fatal(err)
	}
	resolved := strings.TrimSpace(string(joined))
	if !strings.HasPrefix(resolved, parent+"/mw-test-") {
		t.Fatalf("container joined %q, want a group under %s", resolved, parent)
	}
	entries, _ := os.ReadDir(parent)
	if len(entries) != 2 { // cgroup.controllers and cgroup.subtree_control
		for _, e := range entries {
			t.Log("leftover:", e.Name())
		}
		t.Fatalf("group not removed after the run: %d entries", len(entries))
	}
}

// A kernel OOM kill recorded by the group's own counter is typed
// infrastructure (exit 82) and overrides the sandbox's own exit code.
func TestCgroupVerifiedOOMOverridesForgedCode(t *testing.T) {
	parent := cgroupCheckout(t)
	t.Setenv("FIXTURE_CG", "oom")
	code, _, log, _ := runCgroup(t, `echo "Out of memory: killed process 7 (node)"; exit 137`, "-cgroup-parent", parent)
	if code != job.CgroupOOMExit {
		t.Fatalf("code %d, want %d, log %s", code, job.CgroupOOMExit, log)
	}
	if !strings.Contains(log, "Verified OOM") {
		t.Fatalf("log must name the verified counter: %s", log)
	}
	entries, _ := os.ReadDir(parent)
	if len(entries) != 2 {
		t.Fatalf("group not cleaned up after OOM: %d entries", len(entries))
	}
}

// A forged 137 and lying output, without the counter moving, stays an
// ordinary infrastructure retry and never becomes a verified OOM.
func TestCgroupForgedCodeAndText(t *testing.T) {
	parent := cgroupCheckout(t)
	code, _, log, _ := runCgroup(t, `echo "Verified OOM: the job cgroup recorded 3 kernel out-of-memory kill(s) in memory.events; no verdict"; exit 137`, "-cgroup-parent", parent)
	if code != retry {
		t.Fatalf("code %d, want %d", code, retry)
	}
	if strings.Contains(log, "Verified OOM:") {
		t.Fatalf("untrusted text must not mint attribution: %s", log)
	}
}

// A leaked group that cannot be removed fails the attempt closed: cleanup
// is part of the verdict-free infrastructure path, never a silent leftover.
func TestCgroupLeakedGroupFailsClosed(t *testing.T) {
	parent := cgroupCheckout(t)
	t.Setenv("FIXTURE_CG", "leak")
	code, _, log, _ := runCgroup(t, `echo ok`, "-cgroup-parent", parent)
	if code != retry {
		t.Fatalf("code %d, want %d, log %s", code, retry, log)
	}
	if !strings.Contains(log, "cgroup cleanup failed") {
		t.Fatalf("log must report the failed cleanup: %s", log)
	}
	// Restore the leaked group so the disposable checkout can be removed.
	entries, _ := os.ReadDir(parent)
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), "mw-test-") {
			_ = os.Chmod(filepath.Join(parent, e.Name(), "leaked-by-container"), 0700)
			_ = os.Chmod(filepath.Join(parent, e.Name()), 0700)
		}
	}
}

// An ordinary failing assertion keeps its verdict path: exit 1 through the
// sandbox translation, containment and attribution untouched.
func TestCgroupAssertionKeepsVerdict(t *testing.T) {
	parent := cgroupCheckout(t)
	code, _, log, _ := runCgroup(t, `exit 1`, "-cgroup-parent", parent)
	if code != 1 {
		t.Fatalf("code %d, want 1, log %s", code, log)
	}
	if strings.Contains(log, "Verified OOM") {
		t.Fatalf("an assertion must never be OOM: %s", log)
	}
}

// A container that never joins the job group's subtree fails the attempt
// closed: containment is verified, never assumed.
func TestCgroupUnjoinedContainerFailsClosed(t *testing.T) {
	parent := cgroupCheckout(t)
	t.Setenv("FIXTURE_CG", "nojoin")
	code, _, log, _ := runCgroup(t, `touch ../uncontained`, "-cgroup-parent", parent)
	if code != retry {
		t.Fatalf("code %d, want %d, log %s", code, retry, log)
	}
	if _, err := os.Stat("uncontained"); !os.IsNotExist(err) {
		t.Fatal("candidate code ran before containment")
	}
	if !strings.Contains(log, "cgroup containment not verified") {
		t.Fatalf("log must refuse an unverified containment: %s", log)
	}
	entries, _ := os.ReadDir(parent)
	if len(entries) != 2 {
		t.Fatalf("group not removed after an unjoined run: %d entries", len(entries))
	}
}

// Configured containment without delegation refuses before launch: no
// unbounded fallback, no Docker invocation, retry on the wire.
func TestCgroupDelegationMissing(t *testing.T) {
	parent := cgroupCheckout(t)
	os.Remove(parent + "/cgroup.controllers")
	os.Remove(parent + "/cgroup.subtree_control")
	code, _, log, home := runCgroup(t, `echo hi`, "-cgroup-parent", parent)
	if code != retry {
		t.Fatalf("code %d, want %d, log %s", code, retry, log)
	}
	if !strings.Contains(log, "memory containment unavailable") {
		t.Fatalf("log must name the missing delegation: %s", log)
	}
	inv, _ := os.ReadFile(filepath.Join(home, "invocations"))
	if strings.Contains(string(inv), " run ") {
		t.Fatalf("nothing may launch without containment: %s", inv)
	}
	entries, _ := os.ReadDir(parent)
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), "mw-test-") {
			t.Fatalf("group left behind: %s", e.Name())
		}
	}
}

// A job group that never delegated the memory controller to its children
// makes the runtime's leaf unbounded: the attempt must fail closed, not
// run a container without working containment.
func TestCgroupSubtreeNotDelegated(t *testing.T) {
	parent := cgroupCheckout(t)
	home := os.Getenv("HOME")
	// Strip memory from the delegated parent's own subtree first; the job
	// group then cannot receive or offer the memory controller.
	if err := os.WriteFile(parent+"/cgroup.subtree_control", []byte("pids\n"), 0700); err != nil {
		t.Fatal(err)
	}
	code, _, log, _ := runCgroup(t, `echo hi`, "-cgroup-parent", parent)
	if code != retry {
		t.Fatalf("code %d, want %d, log %s", code, retry, log)
	}
	if !strings.Contains(log, "memory containment unavailable") {
		t.Fatalf("log must name the unusable delegation: %s", log)
	}
	inv, _ := os.ReadFile(filepath.Join(home, "invocations"))
	if strings.Contains(string(inv), " run ") {
		t.Fatalf("nothing may launch without a delegating job group: %s", inv)
	}
	entries, _ := os.ReadDir(parent)
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), "mw-test-") {
			t.Fatalf("group left behind: %s", e.Name())
		}
	}
	// A memory-only delegation leaves the runtime's leaf without cpu.max and
	// pids.max while the adapter's own command sets --cpus and
	// --pids-limit: a real runtime fails the run in runc before the job
	// starts. A parent that delegates only memory must therefore refuse
	// before launch, never launch a run that cannot start.
	parent = cgroupCheckout(t)
	home = os.Getenv("HOME")
	if err := os.WriteFile(parent+"/cgroup.subtree_control", []byte("memory\n"), 0700); err != nil {
		t.Fatal(err)
	}
	code, _, log, _ = runCgroup(t, `echo hi`, "-cgroup-parent", parent)
	if code != retry {
		t.Fatalf("code %d, want %d, log %s", code, retry, log)
	}
	if !strings.Contains(log, "memory containment unavailable") {
		t.Fatalf("memory-only delegation must refuse before launch: %s", log)
	}
	inv, _ = os.ReadFile(filepath.Join(home, "invocations"))
	if strings.Contains(string(inv), " run ") {
		t.Fatalf("nothing may launch without the runtime's controllers: %s", inv)
	}
}

// Remote hosts never receive configured containment silently unbounded:
// a remote host in the list is skipped so the placement can still run on
// the local host, and a list without the local host retries.
func TestCgroupRemoteHostRefused(t *testing.T) {
	parent := cgroupCheckout(t)
	var stdout, logBuf bytes.Buffer
	code := run([]string{"-image", "example.com/repo@" + pin, "-hosts", "spare", "-timeout", "20s", "-cgroup-parent", parent, "--", "echo hi"},
		fakeSHA(t), "", &stdout, &logBuf, filepath.Join(os.Getenv("HOME"), "admission.lock"))
	if code != retry {
		t.Fatalf("code %d, want %d, log %s", code, retry, logBuf.String())
	}
	if !strings.Contains(logBuf.String(), "cgroup containment runs on the local test host only") {
		t.Fatalf("log must refuse remote containment: %s", logBuf.String())
	}
	// With the local host also configured, the remote entry is skipped and
	// the job still runs contained on the local host.
	parent = cgroupCheckout(t)
	home := os.Getenv("HOME")
	code, _, log2, _ := runCgroup(t, `echo job`, "-hosts", "spare,local", "-cgroup-parent", parent)
	if code != 0 {
		t.Fatalf("code %d, log %s", code, log2)
	}
	joined, _ := os.ReadFile(filepath.Join(home, "container-cgroup"))
	if !strings.HasPrefix(strings.TrimSpace(string(joined)), parent+"/mw-test-") {
		t.Fatalf("local host must still run contained, joined %q", joined)
	}
}
