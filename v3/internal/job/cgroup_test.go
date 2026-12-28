package job

import (
	"context"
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

// A fake delegated parent is a plain directory with the two controller
// files the kernel exposes. Every containment decision in EnterCgroup and
// Release reads only files, so the same code runs against the real cgroup
// v2 tree on a delegated host and against this disposable fake offline.
func fakeParent(t *testing.T) string {
	t.Helper()
	mockCgroupFiles(t)
	parent := t.TempDir()
	if err := os.WriteFile(parent+"/cgroup.controllers", []byte("cpuset cpu io memory hugetlb pids rdma misc\n"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(parent+"/cgroup.subtree_control", []byte("cpu memory pids\n"), 0644); err != nil {
		t.Fatal(err)
	}
	return parent
}

func TestOwnerPid(t *testing.T) {
	if pid, ok := ownerPid("mw-test-abc123-" + strconv.Itoa(4194304)); !ok || pid != 4194304 {
		t.Fatalf("ownerPid suffix = %d, %v", pid, ok)
	}
	for _, name := range []string{"mw-test-", "unrelated", "mw-test-x", "mw-test-abc-p", "other-1234"} {
		if _, ok := ownerPid(name); ok {
			t.Fatalf("ownerPid(%q) must not resolve", name)
		}
	}
}

func TestCgroupV2Mount(t *testing.T) {
	info := `36 30 0:34 / /outside/cg2 ro,nosuid,nodev,noexec shared:7 - cgroup2 cgroup2 rw,nsdelegate
24 30 0:35 / /proc rw - proc proc rw
`
	got, ok := CgroupV2(info)
	if !ok || got != "/outside/cg2" {
		t.Fatalf("CgroupV2 = %q, %v", got, ok)
	}
	if _, ok := CgroupV2("30 20 0:3 / /proc rw - proc proc rw\n"); ok {
		t.Fatal("cgroup v1 host must report no cgroup2 mount")
	}
}

func TestCgroupRelative(t *testing.T) {
	saved := ProcMountInfo
	t.Cleanup(func() { ProcMountInfo = saved })
	ProcMountInfo = func() (string, error) {
		return "36 30 0:34 / /outside/cg2 ro - cgroup2 cgroup2 rw\n", nil
	}
	rel, err := CgroupRelative("/outside/cg2/containment/job-abc")
	if err != nil || rel != "containment/job-abc" {
		t.Fatalf("CgroupRelative = %q, %v", rel, err)
	}
	// A group outside the cgroup v2 mount must not resolve: the container
	// would land somewhere else than the group whose counters we read.
	if _, err := CgroupRelative("/outside/mw/x"); err == nil {
		t.Fatal("a group outside the cgroup mount must not resolve")
	}
	ProcMountInfo = func() (string, error) { return "30 20 0:3 / /proc rw - proc proc rw\n", nil }
	if _, err := CgroupRelative("/outside/cg2/containment/x"); err == nil {
		t.Fatal("no cgroup2 mount must refuse to resolve")
	}
}

func TestEnterCgroupDelegationMissing(t *testing.T) {
	base := t.TempDir()
	for _, tc := range []struct{ name, parent string }{
		{"absent parent", filepath.Join(base, "missing")},
		{"memory controller not delegated", func() string {
			p := filepath.Join(base, "partial")
			os.Mkdir(p, 0755)
			os.WriteFile(p+"/cgroup.controllers", []byte("cpuset cpu\n"), 0644)
			return p
		}()},
		{"cpu controller not delegated", func() string {
			p := filepath.Join(base, "nocpu")
			os.Mkdir(p, 0755)
			os.WriteFile(p+"/cgroup.controllers", []byte("memory pids\n"), 0644)
			os.WriteFile(p+"/cgroup.subtree_control", []byte("memory pids\n"), 0644)
			return p
		}()},
		{"subtree control not enabled", func() string {
			p := filepath.Join(base, "nosubtree")
			os.WriteFile(p+"/cgroup.controllers", []byte("memory\n"), 0644)
			os.WriteFile(p+"/cgroup.subtree_control", []byte("cpuset cpu\n"), 0644)
			return p
		}()},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cg, err := EnterCgroup(tc.parent, "job", 1<<20)
			if !errors.Is(err, ErrCgroupDelegation) {
				t.Fatalf("err = %v, want ErrCgroupDelegation", err)
			}
			if cg != nil {
				t.Fatal("no group may be returned")
			}
			matches, _ := filepath.Glob(filepath.Join(tc.parent, "job*"))
			if len(matches) != 0 {
				t.Fatal("no group directory may be left behind")
			}
		})
	}
}

// By the cgroup v2 rule a child scope only exposes memory.max, cpu.max and
// pids.max when the job group's own cgroup.subtree_control enables them.
// EnterCgroup must enable the controllers in the empty job group before any
// process joins, from the group's cgroup.controllers, and fail closed when
// any controller the runtime command sets is not offered to the group.
func TestEnterCgroupEnablesSubtree(t *testing.T) {
	mockCgroupFiles(t)
	base := t.TempDir()
	parent := filepath.Join(base, "parent")
	if err := os.Mkdir(parent, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(parent+"/cgroup.controllers", []byte("cpu memory pids\n"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(parent+"/cgroup.subtree_control", []byte("memory cpu pids\n"), 0644); err != nil {
		t.Fatal(err)
	}
	cg, err := EnterCgroup(parent, "job", 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	defer cg.Release()
	b, err := os.ReadFile(cg.Path() + "/cgroup.subtree_control")
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"memory", "cpu", "pids"} {
		if !hasCtrlToken(string(b), name) {
			t.Fatalf("job group subtree_control = %q, want +%s enabled", strings.TrimSpace(string(b)), name)
		}
	}
	// A group that the kernel does not offer the memory controller must
	// never accept processes: the leaf would have no memory.max to enforce.
	noMem := filepath.Join(base, "nomem")
	if err := os.Mkdir(noMem, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(noMem+"/cgroup.controllers", []byte("cpu\n"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(noMem+"/cgroup.subtree_control", []byte("cpu\n"), 0644); err != nil {
		t.Fatal(err)
	}
	if cg, err := EnterCgroup(noMem, "job", 1<<20); !errors.Is(err, ErrCgroupDelegation) || cg != nil {
		t.Fatalf("err = %v, want ErrCgroupDelegation", err)
	}
	matches, _ := filepath.Glob(filepath.Join(noMem, "job*"))
	if len(matches) != 0 {
		t.Fatal("a failed enablement must leave no group behind")
	}
}

func TestEnterCgroupBoundsAndAttribution(t *testing.T) {
	parent := fakeParent(t)
	cg, err := EnterCgroup(parent, "job", 3*1024*1024)
	if err != nil {
		t.Fatal(err)
	}
	defer cg.Release()
	// The owner is the creating adapter's pid, carried in the directory
	// name: a real cgroup v2 filesystem allows mkdir but never file
	// creation, so no owner mark file can exist inside the group.
	if want := parent + "/job-" + strconv.Itoa(os.Getpid()); cg.Path() != want {
		t.Fatalf("path %q, want %q", cg.Path(), want)
	}
	// RAM is bounded by the limit and swap is disabled outright, so RAM plus
	// swap stays within the limit.
	if b, err := os.ReadFile(filepath.Join(parent, "job-"+strconv.Itoa(os.Getpid()), "memory.max")); err != nil || strings.TrimSpace(string(b)) != strconv.Itoa(3*1024*1024) {
		t.Fatalf("memory.max = %q, %v", b, err)
	}
	if b, err := os.ReadFile(filepath.Join(parent, "job-"+strconv.Itoa(os.Getpid()), "memory.swap.max")); err != nil || strings.TrimSpace(string(b)) != "0" {
		t.Fatalf("memory.swap.max = %q, %v, want swap disabled", b, err)
	}
	if n, err := cg.OOMKills(); err != nil || n != 0 {
		t.Fatalf("initial OOMKills = %d, %v", n, err)
	}
	events := filepath.Join(parent, "job-"+strconv.Itoa(os.Getpid()), "memory.events")
	os.WriteFile(events, []byte("anon 0\nfile 0\noom 1\noom_kill 1\n"), 0644)
	if n, err := cg.OOMKills(); err != nil || n != 1 {
		t.Fatalf("OOMKills after one kill = %d, %v", n, err)
	}
	// Only the oom_kill counter counts; an oom event without a kill is not
	// a verified termination cause.
	os.WriteFile(events, []byte("anon 0\nfile 0\noom 4\noom_kill 1\n"), 0644)
	if n, _ := cg.OOMKills(); n != 1 {
		t.Fatalf("oom event without a kill changed attribution: %d", n)
	}
	// On the kernel these files are virtual and never block rmdir; the fake
	// exposes them as plain files, so remove them before Release as the
	// kernel's empty group would be.
	for _, f := range []string{"memory.max", "memory.swap.max", "memory.events"} {
		os.Remove(filepath.Join(parent, "job-"+strconv.Itoa(os.Getpid()), f))
	}
	if err := cg.Release(); err != nil {
		t.Fatalf("Release: %v", err)
	}
	if _, err := os.Stat(cg.Path()); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("Release must remove the group")
	}
	if err := cg.Release(); err != nil {
		t.Fatalf("second Release: %v", err)
	}
}

func TestReleaseKillsProcesses(t *testing.T) {
	parent := fakeParent(t)
	cg, err := EnterCgroup(parent, "job", 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	// No cgroup.kill file: the fallback must signal every live pid.
	cmd := exec.Command("/bin/sh", "-c", "sleep 30")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer cmd.Process.Kill()
	if err := cg.Adopt(cmd.Process.Pid); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	if err := cg.Release(); err != nil {
		t.Fatalf("Release with a live process: %v", err)
	}
	select {
	case err := <-done:
		var ex *exec.ExitError
		if !errors.As(err, &ex) || ex.Sys().(syscall.WaitStatus).Signal() != syscall.SIGKILL {
			t.Fatalf("child exit %v, want SIGKILL", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Release did not kill the adopted process")
	}
}

// Release must cover descendant groups too: a container runtime nests its
// own child scope under the job group, and processes parked there do not
// show in the job group's own cgroup.procs.
func TestReleaseKillsDescendantGroups(t *testing.T) {
	parent := fakeParent(t)
	cg, err := EnterCgroup(parent, "job", 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	sub := filepath.Join(parent, "job-"+strconv.Itoa(os.Getpid()), "docker-scope")
	if err := os.Mkdir(sub, 0755); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("/bin/sh", "-c", "sleep 30")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer cmd.Process.Kill()
	// Only the descendant scope lists the pid; the job group itself is empty.
	if err := os.WriteFile(sub+"/cgroup.procs", []byte(strconv.Itoa(cmd.Process.Pid)+"\n"), 0644); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	if err := cg.Release(); err != nil {
		t.Fatalf("Release with a live process in a descendant group: %v", err)
	}
	select {
	case err := <-done:
		var ex *exec.ExitError
		if !errors.As(err, &ex) || ex.Sys().(syscall.WaitStatus).Signal() != syscall.SIGKILL {
			t.Fatalf("child exit %v, want SIGKILL", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Release did not kill the process in the descendant group")
	}
	if _, err := os.Stat(sub); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("descendant group must be removed")
	}
	if _, err := os.Stat(filepath.Join(parent, "job-"+strconv.Itoa(os.Getpid()))); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("job group must be removed")
	}
}

// The join verification sees a process parked in a descendant scope, where
// a container runtime places it, and an empty subtree reads as unjoined.
func TestCgroupPopulatedSeesDescendants(t *testing.T) {
	parent := fakeParent(t)
	cg, err := EnterCgroup(parent, "job", 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	if CgroupPopulated(cg.Path()) {
		t.Fatal("a fresh group must read as unpopulated")
	}
	sub := filepath.Join(cg.Path(), "docker-scope")
	if err := os.Mkdir(sub, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(sub+"/cgroup.procs", []byte("4242\n"), 0644); err != nil {
		t.Fatal(err)
	}
	if !CgroupPopulated(cg.Path()) {
		t.Fatal("a process in a descendant scope must count as joined")
	}
	if err := os.WriteFile(sub+"/cgroup.procs", nil, 0644); err != nil {
		t.Fatal(err)
	}
	if err := cg.Release(); err != nil {
		t.Fatalf("Release: %v", err)
	}
	if CgroupPopulated(cg.Path()) {
		t.Fatal("a removed group must read as unpopulated")
	}
}

// A group whose owning adapter died — the Coordinator had to SIGKILL it, so
// its cleanup never ran — is reaped by the next attempt on the same parent.
// The owner is read from the directory name, exactly as on a real cgroup v2
// filesystem where no owner file can be created. A live owner's group and a
// foreign directory are never touched.
func TestReapStaleCgroups(t *testing.T) {
	parent := fakeParent(t)
	// Forge the dead owner directly in the name: a pid that cannot exist.
	dead := 1 << 22
	if err := syscall.Kill(dead, 0); !errors.Is(err, syscall.ESRCH) {
		t.Skip("pid could exist; pick another host")
	}
	staleName := "mw-test-" + strconv.Itoa(dead)
	if err := os.Mkdir(filepath.Join(parent, staleName), 0755); err != nil {
		t.Fatal(err)
	}
	live, err := EnterCgroup(parent, "mw-test-live", 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	defer live.Release()
	foreign := filepath.Join(parent, "unrelated")
	if os.Mkdir(foreign, 0755) == nil {
		defer os.Remove(foreign)
	}
	ReapStaleCgroups(parent)
	if _, err := os.Stat(filepath.Join(parent, staleName)); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("a stale group with a dead owner must be reaped")
	}
	if _, err := os.Stat(live.Path()); err != nil {
		t.Fatal("a live owner's group must never be reaped")
	}
	if _, err := os.Stat(foreign); err != nil {
		t.Fatal("a foreign directory must never be reaped")
	}
	// The reaped group must not carry live processes into the removal: a
	// process parked in a stale group is killed before the group goes.
	again := filepath.Join(parent, staleName)
	if err := os.Mkdir(again, 0755); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("/bin/sh", "-c", "sleep 30")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer cmd.Process.Kill()
	if err := os.WriteFile(again+"/cgroup.procs", []byte(strconv.Itoa(cmd.Process.Pid)+"\n"), 0644); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	ReapStaleCgroups(parent)
	select {
	case err := <-done:
		var ex *exec.ExitError
		if !errors.As(err, &ex) || ex.Sys().(syscall.WaitStatus).Signal() != syscall.SIGKILL {
			t.Fatalf("stale process exit %v, want SIGKILL", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the reaper did not kill the stale process")
	}
	if _, err := os.Stat(again); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("the reaped stale group must be removed")
	}
}

// The graceful stop must not leave a child that ignores SIGTERM behind,
// neither on cancellation nor after a normal leader exit: os/exec's
// WaitDelay kill reaches only the leader, so RunGrace escalates the whole
// process group to SIGKILL.
func TestRunGraceKillsTermIgnoringGroup(t *testing.T) {
	for _, tc := range []struct {
		name, script string
		cancelAfter  time.Duration
	}{
		{"leader cancelled past the grace window", `trap '' TERM; sleep 30`, 200 * time.Millisecond},
		{"leader exits normally, child ignores TERM", `/bin/sh -c 'trap "" TERM; sleep 30' >/dev/null & sleep 0.2`, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			if tc.cancelAfter > 0 {
				go func() {
					time.Sleep(tc.cancelAfter)
					cancel()
				}()
			}
			cmd := exec.CommandContext(ctx, "/bin/sh", "-c", tc.script)
			started := time.Now()
			_ = RunGrace(cmd, 400*time.Millisecond)
			if elapsed := time.Since(started); elapsed > 5*time.Second {
				t.Fatalf("graceful stop took %s", elapsed)
			}
			// The whole process group is gone: kill(-pgid) reports no such
			// process. A TERM-ignoring survivor would keep the group alive.
			deadline := time.Now().Add(3 * time.Second)
			for {
				err := syscall.Kill(-cmd.Process.Pid, 0)
				if errors.Is(err, syscall.ESRCH) {
					return
				}
				if time.Now().After(deadline) {
					t.Fatalf("%s: group member survived the graceful stop: %v", tc.name, err)
				}
				time.Sleep(50 * time.Millisecond)
			}
		})
	}
}

// realCgroupTarget names the delegated cgroup v2 parent a real-kernel proof
// runs under: the operator's MW_CGROUP_PARENT when set, otherwise the
// cgroup this test process already occupies. The helper migrates itself
// into a leaf under the child group, which needs write access to the leaf's
// own cgroup.procs and, by the kernel's common-ancestor rule, to the
// delegated parent's — both true for an account running inside the
// delegated subtree, which is how the proof is meant to run.
func realCgroupTarget(t *testing.T) string {
	t.Helper()
	if target := os.Getenv("MW_CGROUP_PARENT"); target != "" {
		return target
	}
	info, err := ProcMountInfo()
	if err != nil {
		t.Skip("no mountinfo:", err)
	}
	root, ok := CgroupV2(info)
	if !ok {
		t.Skip("host runs cgroup v1 or none")
	}
	self, err := os.ReadFile("/proc/self/cgroup")
	if err != nil {
		t.Skip("no /proc/self/cgroup:", err)
	}
	line := strings.TrimSpace(string(self))
	if !strings.HasPrefix(line, "0::") {
		t.Skip("no v2 unified cgroup path for this process")
	}
	return filepath.Join(root, strings.TrimPrefix(line, "0::"))
}

// TestRealMemoryExhaustion proves the whole containment story on the real
// kernel: the group exists with its limit and its own enabled
// subtree_control before the child starts, the child creates a leaf under
// the group — the job group enables controllers, so a direct join would be
// refused with EBUSY — the kernel kills the overallocating process,
// memory.events records the oom_kill and Release removes the group with the
// leaf. Run it from inside a delegated cgroup v2 memory subtree
// (MW_CGROUP_PARENT=<delegated dir> or systemd-run --scope -p Delegate=yes)
// as the delegated account. On a host without that delegation it skips and
// names the reason, which is an environment limitation, not a pass; a
// rehearsal is only complete with a recorded passing run from inside the
// delegation. On a declared delegated host — MW_CGROUP_PARENT set — every
// failure below is a test failure, never a skip: the delegation checks have
// already passed, so anything after them is a real fault, not an
// environment limitation. The helper holds its allocation until containment
// is confirmed, so a join the supervisor cannot sample is a real fault too.
func TestRealMemoryExhaustion(t *testing.T) {
	target := realCgroupTarget(t)
	declared := os.Getenv("MW_CGROUP_PARENT") != ""
	if _, err := os.Stat(target + "/cgroup.controllers"); err != nil {
		if declared {
			t.Fatalf("MW_CGROUP_PARENT names %s, which is not a delegated cgroup subtree: %v", target, err)
		}
		t.Skip("cgroup parent is not a delegated subtree:", err)
	}
	if b, err := os.ReadFile(target + "/cgroup.subtree_control"); err != nil {
		if declared {
			t.Fatalf("MW_CGROUP_PARENT names %s, which is unreadable: %v", target, err)
		}
		t.Skip("cgroup parent unreadable:", err)
	} else if !hasCtrlToken(string(b), "memory") {
		msg := "memory controller not enabled in " + target + "/cgroup.subtree_control; delegate it (echo +memory) and rerun"
		if declared {
			t.Fatal(msg)
		}
		t.Skip(msg)
	}
	cg, err := EnterCgroup(target, "mw-job-test-"+strconv.Itoa(os.Getpid()), 2<<20)
	if err != nil {
		if declared {
			t.Fatalf("cgroup containment setup failed on the declared delegated parent %s: %v", target, err)
		}
		t.Skip("cgroup v2 memory delegation unavailable:", err)
	}
	cmd := exec.Command(os.Args[0], "-test.run=TestOOMHelperProcess$")
	cmd.Env = append(os.Environ(), "MW_OOM_HELPER=1", "MW_CG_PATH="+cg.Path())
	cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
	superviseErr := cg.Supervise(cmd)
	waitErr := cmd.Wait()
	// The kernel's own counter decides what happened, whatever the join
	// sampling saw; a kill it recorded is never reported as a join failure.
	killed, kerr := cg.OOMKills()
	release := func() {
		if err := cg.Release(); err != nil {
			t.Fatalf("Release: %v", err)
		}
	}
	if superviseErr != nil {
		if kerr == nil && killed >= 1 {
			// The kernel killed the helper inside the group before or while
			// the sample ran: containment held, attribution proceeds.
			t.Logf("join sampling missed a confirmed kill: %v", superviseErr)
		} else if code := exitCode(waitErr); code == 6 {
			release()
			t.Fatalf("the kernel refused the helper's self-migration (exit 6): write access to a leaf under %s or to the delegated parent's cgroup.procs is missing: %v", cg.Path(), superviseErr)
		} else {
			release()
			t.Fatalf("supervise failed on a delegated host: %v (helper exit %v)", superviseErr, waitErr)
		}
	}
	if waitErr == nil {
		release()
		t.Fatal("the overallocating helper survived its 2 MiB limit")
	}
	if code := exitCode(waitErr); code == 6 {
		release()
		t.Fatalf("the kernel refused the helper's self-migration (exit 6): write access to a leaf under %s or to the delegated parent's cgroup.procs is missing", cg.Path())
	} else if code == 5 {
		release()
		t.Fatal("helper started without a cgroup path")
	}
	if kerr != nil {
		release()
		t.Fatal(kerr)
	}
	if killed < 1 {
		release()
		t.Fatalf("kernel killed the helper without recording an oom_kill (helper exit %v)", waitErr)
	}
	release()
	if _, err := os.Stat(cg.Path()); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("group left behind")
	}
}

// exitCode reports a command's exit status, 0 when it was killed by a
// signal or is still running.
func exitCode(err error) int {
	var ex *exec.ExitError
	if errors.As(err, &ex) {
		return ex.ExitCode()
	}
	return 0
}

// TestOOMHelperProcess overallocates once containment is in place: it
// creates a leaf under the supervisor's group and migrates itself into the
// leaf — the job group enables controllers in its own subtree_control, so
// the kernel refuses a direct join with EBUSY, and self-migration into the
// leaf needs write access to the leaf's own cgroup.procs plus, by the
// kernel's common-ancestor rule, to the delegated parent's — then holds its
// footprint until containment is confirmed (the supervisor samples the
// group every superviseJoinPoll), and only then allocates far beyond the
// group's limit. Without the hold, a fast kill between migration and the
// first sample made the real-kernel proof a coin flip that reported a false
// environment limitation.
func TestOOMHelperProcess(t *testing.T) {
	if os.Getenv("MW_OOM_HELPER") == "" {
		return
	}
	path := os.Getenv("MW_CG_PATH")
	if path == "" {
		os.Exit(5)
	}
	leaf := filepath.Join(path, "leaf")
	if err := os.Mkdir(leaf, 0755); err != nil {
		os.Exit(6)
	}
	if err := os.WriteFile(leaf+"/cgroup.procs", []byte(strconv.Itoa(os.Getpid())), 0644); err != nil {
		os.Exit(6)
	}
	hold := 250 * time.Millisecond
	if ms := os.Getenv("MW_CG_HOLD_MS"); ms != "" {
		if n, err := strconv.Atoi(ms); err == nil && n >= 0 {
			hold = time.Duration(n) * time.Millisecond
		}
	}
	time.Sleep(hold)
	allocate := make([]byte, 64<<20)
	for i := range allocate {
		allocate[i] = byte(i)
	}
	if len(allocate) != 64<<20 {
		os.Exit(4)
	}
	os.Exit(0)
}

func mockCgroupFiles(t *testing.T) {
	original := MkdirCgroup
	t.Cleanup(func() { MkdirCgroup = original })
	MkdirCgroup = func(dir string, mode os.FileMode) error {
		if err := os.Mkdir(dir, mode); err != nil {
			return err
		}
		if err := os.WriteFile(dir+"/cgroup.controllers", []byte("memory cpu pids"), 0644); err != nil {
			return err
		}
		return os.WriteFile(dir+"/memory.events", []byte("oom_kill 0\n"), 0644)
	}
}

// Adopt moves one trusted pid into the group by writing the group's own
// cgroup.procs. On a real cgroup v2 filesystem the kernel gates this on
// write access to the common ancestor's cgroup.procs, which an account
// confined to a delegated subtree does not have for groups above it, so
// process-based supervisors that must work inside a delegated subtree use
// Supervise (self-migration) instead. Because the job group enables
// controllers in its own subtree_control, a process can never join the job
// group itself on a real host (the kernel refuses with EBUSY); Adopt remains
// for tests against plain directories and for callers with the needed
// ancestor access.
func (c *Cgroup) Adopt(pid int) error {
	return os.WriteFile(c.dir+"/cgroup.procs", []byte(strconv.Itoa(pid)), 0644)
}

// superviseJoinPoll is how often Supervise samples the group while waiting
// for the supervised process to migrate itself in.
const superviseJoinPoll = 10 * time.Millisecond

// Supervise starts a fresh trusted process and confirms it joined the group
// before the caller lets it do its work: the limits are already in place
// from EnterCgroup, the child migrates itself into a leaf under the group as
// its first action — the job group enables controllers in its own
// subtree_control, so the kernel refuses a direct join with EBUSY and the
// child must create and join a leaf, which needs write access to the group's
// own directory plus, by the kernel's common-ancestor rule, to the
// delegated parent's cgroup.procs — and Supervise waits, bounded, until a
// process is visible in the group's subtree.
//
// The two steps race only through the kernel's own visibility: a process
// that migrates and immediately allocates past the limit can be killed
// before the first sample sees it, and the kill would be misreported as a
// join failure. The supervised child therefore holds its allocation
// for at least superviseJoinPoll past its migration on its own.
func (c *Cgroup) Supervise(cmd *exec.Cmd) error {
	if err := cmd.Start(); err != nil {
		return err
	}
	deadline := time.Now().Add(5 * time.Second)
	for !CgroupPopulated(c.dir) {
		if time.Now().After(deadline) {
			// Distinguish an unjoined process from one the kernel killed
			// between migration and the first sample: if the group's own
			// counter recorded a kill, containment worked and attribution
			// must not call it a join failure.
			if oom, err := c.OOMKills(); err == nil && oom > 0 {
				return fmt.Errorf("process %d was killed by the group %s before the join was sampled (memory.events recorded %d oom_kill)", cmd.Process.Pid, c.dir, oom)
			}
			_ = cmd.Process.Kill()
			_ = cmd.Wait()
			return fmt.Errorf("process %d never joined the group %s", cmd.Process.Pid, c.dir)
		}
		time.Sleep(superviseJoinPoll)
	}
	return nil
}
