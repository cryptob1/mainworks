// One disposable cgroup v2 memory containment group for one test job.
//
// The trusted supervisor (the Coordinator's Test Runner adapter) owns the
// limit, the memory.events counters and the termination cause. The group is
// created and bounded before any untrusted process joins it, and it is
// removed again on every exit path, including the descendant groups a
// container runtime nests under it and the cancellation path where the
// Coordinator stops the adapter itself. OOM attribution reads the kernel's
// memory.events counter, never an exit code or text a candidate could
// produce.
//
// The owning adapter is identified by the group's own directory name, which
// ends in the adapter's pid: a cgroup v2 filesystem allows creating child
// directories and writing existing control files, but never creating new
// regular files, so an owner mark inside the group cannot exist on a real
// host. The name survives every kernel and needs no extra state.
package job

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// ErrCgroupDelegation reports that the operator-configured parent is not a
// delegated cgroup v2 subtree with the controllers the contained runtime
// needs enabled. The job must not start without containment.
var ErrCgroupDelegation = errors.New("cgroup v2 memory delegation missing on the configured parent")

// ErrCgroupBusy reports that the group could not be removed because
// processes still live in it or its descendants after a bounded kill and
// drain.
var ErrCgroupBusy = errors.New("cgroup group still holds processes after the bounded drain")

// cgroupPrefix names every job group this package creates.
const cgroupPrefix = "mw-test-"

// requiredControllers are the controllers the contained runtime command
// needs in its leaf: the adapter launches the container with --memory plus
// its own --cpus and --pids-limit, and runc writes cpu.max and pids.max
// whenever the kernel exposes those files in the leaf scope — failing the
// whole run with a write error when it does not, because a leaf scope
// without the controller has no such file at all. Containment is therefore
// only real, and the run only possible, when the job group offers all three
// to its children through its own cgroup.subtree_control.
var requiredControllers = []string{"memory", "cpu", "pids"}

// MkdirCgroup lets offline tests create the virtual controller files that
// the kernel supplies atomically on a real cgroup v2 filesystem.
var MkdirCgroup = os.Mkdir

// Cgroup holds one created group under an operator-configured delegated
// parent. The zero value is not usable; use EnterCgroup.
type Cgroup struct {
	dir      string
	baseline int
}

// EnterCgroup creates the group <parent>/<name>-<pid> — the adapter's own
// pid in the name is the owner mark, because a cgroup v2 filesystem has no
// create operation for regular files — and bounds its total memory (RAM
// plus swap) to limitBytes: memory.max is limitBytes and swap is disabled
// outright, so the group can never exceed limitBytes of memory. It records
// the current memory.events oom_kill counter as the baseline. It performs
// every check before the group accepts processes, so containment exists
// from before untrusted code starts. Any failure leaves no group behind.
// Groups left behind by an adapter the Coordinator had to kill outright are
// reaped here first, so cancellation cleanup is complete even for the one
// exit a process cannot run code on.
func EnterCgroup(parent, name string, limitBytes int64) (*Cgroup, error) {
	if parent == "" || name == "" || limitBytes <= 0 {
		return nil, errors.New("cgroup group needs a parent, a name and a positive memory limit")
	}
	if !filepathClean(parent) {
		return nil, errors.New("cgroup parent must be a canonical absolute path")
	}
	controllers, err := os.ReadFile(parent + "/cgroup.controllers")
	if err != nil {
		return nil, fmt.Errorf("%w: %s: %v", ErrCgroupDelegation, parent, err)
	}
	// The parent must delegate every controller the runtime command sets:
	// memory for the bound this package verifies, cpu and pids because the
	// adapter launches the container with --cpus and --pids-limit and the
	// runtime refuses to start when its leaf lacks those files. Missing any
	// of the three fails before launch; nothing runs unbounded or half
	// bounded.
	for _, want := range requiredControllers {
		if !hasCtrlToken(string(controllers), want) {
			return nil, fmt.Errorf("%w: %s does not offer the %s controller; enable it in the parent's own cgroup.subtree_control (echo +%s)", ErrCgroupDelegation, parent, want, want)
		}
	}
	// A child only gets memory.* files when the parent's own subtree has
	// the controller enabled by the operator's delegation setup.
	subtree, err := os.ReadFile(parent + "/cgroup.subtree_control")
	if err != nil {
		return nil, fmt.Errorf("%w: %s: %v", ErrCgroupDelegation, parent, err)
	}
	for _, want := range requiredControllers {
		if !hasCtrlToken(string(subtree), want) {
			return nil, fmt.Errorf("%w: enable %s in %s/cgroup.subtree_control (echo +%s) so children inherit it", ErrCgroupDelegation, want, parent, want)
		}
	}
	ReapStaleCgroups(parent)
	dir := parent + "/" + name + "-" + strconv.Itoa(os.Getpid())
	if err = MkdirCgroup(dir, 0755); err != nil {
		return nil, fmt.Errorf("create cgroup group %s: %w", dir, err)
	}
	// Delegate to the runtime's leaf before any process can join.
	if err = enableSubtree(dir); err != nil {
		os.RemoveAll(dir)
		return nil, err
	}
	baseline, err := oomKills(dir)
	if err != nil {
		os.RemoveAll(dir)
		return nil, err
	}
	if err = writeLimit(dir, "memory.max", limitBytes); err != nil {
		os.RemoveAll(dir)
		return nil, err
	}
	// Swap disabled: the kernel charges RAM against memory.max and allows
	// no swap at all, so RAM plus swap stays within limitBytes. Setting
	// swap.max to the limit would double the budget instead.
	if err = writeLimit(dir, "memory.swap.max", 0); err != nil {
		os.RemoveAll(dir)
		return nil, err
	}
	return &Cgroup{dir: dir, baseline: baseline}, nil
}

// enableSubtree enables memory, cpu and pids — every controller the runtime
// command will set — in the group's own cgroup.subtree_control, and verifies
// the result. The kernel accepts only "+name" tokens on this file and
// reports enabled controllers back without the prefix, so verification
// strips it.
func enableSubtree(dir string) error {
	controllers, err := os.ReadFile(dir + "/cgroup.controllers")
	if err != nil {
		return fmt.Errorf("%s: read cgroup.controllers: %w", dir, err)
	}
	var tokens []string
	for _, want := range requiredControllers {
		if !hasCtrlToken(string(controllers), want) {
			return fmt.Errorf("%s: %w: missing %s controller", dir, ErrCgroupDelegation, want)
		}
		tokens = append(tokens, "+"+want)
	}
	if err := os.WriteFile(dir+"/cgroup.subtree_control", []byte(strings.Join(tokens, " ")+"\n"), 0644); err != nil {
		return fmt.Errorf("%s: enable controllers in cgroup.subtree_control: %w", dir, err)
	}
	b, err := os.ReadFile(dir + "/cgroup.subtree_control")
	if err != nil {
		return fmt.Errorf("%s: verify cgroup.subtree_control: %w", dir, err)
	}
	for _, want := range requiredControllers {
		if !hasCtrlToken(string(b), want) {
			return fmt.Errorf("%s: %w: cgroup.subtree_control reports %q after enabling %s", dir, ErrCgroupDelegation, strings.TrimSpace(string(b)), want)
		}
	}
	return nil
}

// ownerPid reads the owning adapter's pid from one group's directory name:
// the suffix after the last dash. ok=false for a name this package did not
// create.
func ownerPid(name string) (int, bool) {
	if !strings.HasPrefix(name, cgroupPrefix) || name == cgroupPrefix {
		return 0, false
	}
	i := strings.LastIndexByte(name, '-')
	if i < len(cgroupPrefix)-1 {
		return 0, false
	}
	pid, err := strconv.Atoi(name[i+1:])
	if err != nil || pid <= 0 {
		return 0, false
	}
	return pid, true
}

// ReapStaleCgroups removes job groups under parent whose owning adapter no
// longer runs: the one path that leaks a group is the Coordinator killing
// the adapter with SIGKILL before its cleanup runs, and the next attempt
// reaps what that attempt could not. The owner is read from the group's
// directory name, so the reaper works on a real cgroup v2 filesystem. A
// group whose owner pid still exists — including a concurrent, actively
// running adapter — is never touched, and a directory this package did not
// name is left alone. The reap is best effort: a group that cannot be
// removed here still fails the later attempt closed through the ordinary
// cleanup path.
func ReapStaleCgroups(parent string) {
	entries, err := os.ReadDir(parent)
	if err != nil {
		return
	}
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		pid, ok := ownerPid(e.Name())
		if !ok {
			continue // foreign or not a job group; leave it alone
		}
		if err := syscall.Kill(pid, 0); !errors.Is(err, syscall.ESRCH) {
			continue // alive (or unreadable): a live or concurrent owner
		}
		stale := Cgroup{dir: parent + "/" + e.Name()}
		_ = stale.Release()
	}
}

// Path is the group directory. A container runtime joins processes here
// before it starts them.
func (c *Cgroup) Path() string { return c.dir }

// OOMKills returns how many kernel out-of-memory kills the group recorded
// beyond the baseline taken at creation.
func (c *Cgroup) OOMKills() (int, error) {
	n, err := oomKills(c.dir)
	if err != nil {
		return 0, err
	}
	if n < c.baseline {
		return 0, fmt.Errorf("oom_kill counter regressed in %s", c.dir)
	}
	return n - c.baseline, nil
}

// cgroupDirs lists the group directory and every descendant group below it,
// parents before children. A container runtime nests its own child scope
// under the job group, so cleanup and draining must cover both.
func cgroupDirs(root string) ([]string, error) {
	dirs := []string{root}
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			if errors.Is(err, fs.ErrNotExist) {
				return nil
			}
			return err
		}
		if d.IsDir() && p != root {
			dirs = append(dirs, p)
		}
		return nil
	})
	return dirs, err
}

// CgroupPopulated reports whether any process lives anywhere in the
// group's subtree. A container runtime places the container in its own
// child scope under the job group, so the job group's own cgroup.procs
// stays empty even when containment works; the supervisor must look at
// every descendant to verify the container really joined.
func CgroupPopulated(dir string) bool {
	dirs, err := cgroupDirs(dir)
	if err != nil {
		return false
	}
	for _, d := range dirs {
		if b, err := os.ReadFile(d + "/cgroup.procs"); err == nil && len(strings.Fields(string(b))) > 0 {
			return true
		}
	}
	return false
}

// killGroup signals every live pid in one group's cgroup.procs.
func killGroup(dir string) error {
	b, err := os.ReadFile(dir + "/cgroup.procs")
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		return err
	}
	for _, f := range strings.Fields(string(b)) {
		pid, perr := strconv.Atoi(f)
		if perr != nil || pid <= 0 {
			return fmt.Errorf("invalid pid %q in %s", f, dir)
		}
		if kerr := syscall.Kill(pid, syscall.SIGKILL); kerr != nil && !errors.Is(kerr, syscall.ESRCH) {
			return fmt.Errorf("kill %d in %s: %w", pid, dir, kerr)
		}
	}
	return nil
}

// Kill stops every process in the group and its descendants now: cgroup.kill
// where the kernel offers it (it covers the whole subtree), otherwise
// SIGKILL to each live pid in every cgroup.procs, deepest first.
func (c *Cgroup) Kill() error {
	if c.dir == "" {
		return nil
	}
	return killTree(c.dir)
}

// killTree kills one group subtree, descendants included.
func killTree(dir string) error {
	// Write cgroup.kill only where the kernel already exposes it (5.14+); a
	// plain filesystem must not gain a pretend kill file.
	if _, err := os.Stat(dir + "/cgroup.kill"); err == nil {
		if err := os.WriteFile(dir+"/cgroup.kill", []byte("1"), 0644); err == nil {
			return nil
		}
	}
	dirs, err := cgroupDirs(dir)
	if err != nil {
		return err
	}
	// Descendants first, so a runtime child scope cannot reparent escapees.
	for i := len(dirs) - 1; i >= 0; i-- {
		if err := killGroup(dirs[i]); err != nil {
			return err
		}
	}
	return nil
}

// Release kills any remaining processes in the group and its descendants,
// drains the whole subtree within a bounded window and removes every group
// directory bottom-up. It must be reachable from every exit path, including
// cancellation.
func (c *Cgroup) Release() error {
	if c.dir == "" {
		return nil
	}
	dir := c.dir
	c.dir = ""
	dirs, err := cgroupDirs(dir)
	if err != nil {
		return fmt.Errorf("%s: %w", dir, err)
	}
	live := func() bool {
		for _, d := range dirs {
			b, err := os.ReadFile(d + "/cgroup.procs")
			if err != nil {
				continue
			}
			if anyLivePid(string(b)) {
				return true
			}
		}
		return false
	}
	if live() {
		if err := killTree(dir); err != nil {
			return fmt.Errorf("%s: %w", dir, err)
		}
	}
	deadline := time.Now().Add(2 * time.Second)
	for live() {
		if time.Now().After(deadline) {
			var listed []string
			for _, d := range dirs {
				if b, err := os.ReadFile(d + "/cgroup.procs"); err == nil && len(strings.Fields(string(b))) > 0 {
					listed = append(listed, d+": "+strings.TrimSpace(string(b)))
				}
			}
			return fmt.Errorf("%s: %w: %s", dir, ErrCgroupBusy, strings.Join(listed, "; "))
		}
		time.Sleep(20 * time.Millisecond)
		if err := killTree(dir); err != nil {
			return fmt.Errorf("%s: %w", dir, err)
		}
	}
	// The groups' control files are kernel-virtual and never block removal;
	// on cgroupfs the unlink error is ignored either way, and on a plain
	// filesystem they unlink silently. Nothing else is created inside the
	// group, so once every process has left, the removal below is the
	// fail-closed signal when it cannot complete.
	for _, d := range dirs {
		for _, f := range []string{"cgroup.controllers", "memory.max", "memory.swap.max", "memory.events", "memory.events.local", "cgroup.subtree_control", "cgroup.procs", "cgroup.kill"} {
			os.Remove(d + "/" + f)
		}
	}
	// A cgroup directory disappears only once every process left it and the
	// runtime removed its own subgroups. Remove bottom-up so descendant
	// scopes cannot keep the job group alive. The runtime's own subgroup
	// removal (rm --force) is asynchronous: rmdir can report EBUSY for a moment
	// while the daemon tears down its scope, so each removal retries within
	// a short bounded window before failing closed — a spurious
	// infrastructure retry over a teardown race is worse than a moment's
	// wait, and a group that genuinely cannot go away still fails the
	// attempt closed.
	for i := len(dirs) - 1; i >= 0; i-- {
		if err := removeGroupDir(dirs[i]); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return fmt.Errorf("%s: %w", dirs[i], err)
		}
	}
	return nil
}

// removeGroupDir removes one group directory, retrying a busy removal
// within a bounded window: a container daemon removes its own child scope
// asynchronously after the container exits, so an otherwise-empty job group
// can transiently refuse rmdir with EBUSY.
func removeGroupDir(dir string) error {
	deadline := time.Now().Add(time.Second)
	for {
		err := os.Remove(dir)
		if err == nil || errors.Is(err, fs.ErrNotExist) {
			return err
		}
		if time.Now().After(deadline) {
			return err
		}
		time.Sleep(25 * time.Millisecond)
	}
}

// anyLivePid reports whether any listed pid still exists. A real kernel
// drops dead pids from cgroup.procs itself; keeping this check here also
// makes the bounded drain correct when the file is slow to update.
func anyLivePid(procs string) bool {
	for _, f := range strings.Fields(procs) {
		pid, err := strconv.Atoi(f)
		if err != nil || pid <= 0 {
			continue
		}
		switch kerr := syscall.Kill(pid, 0); {
		case kerr == nil:
			return true
		case errors.Is(kerr, syscall.ESRCH):
			// Dead; keep checking any other listed pid.
		default:
			return true // exists but unreachable for signals
		}
	}
	return false
}

func writeLimit(dir, file string, limit int64) error {
	path := dir + "/" + file
	if err := os.WriteFile(path, []byte(strconv.FormatInt(limit, 10)), 0644); err != nil {
		return fmt.Errorf("bound %s: %w", path, err)
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return fmt.Errorf("verify %s: %w", path, err)
	}
	if strings.TrimSpace(string(b)) != strconv.FormatInt(limit, 10) {
		return fmt.Errorf("verify %s: kernel reports %q", path, strings.TrimSpace(string(b)))
	}
	return nil
}

func oomKills(dir string) (int, error) {
	b, err := os.ReadFile(dir + "/memory.events")
	if err != nil {
		return 0, fmt.Errorf("read %s/memory.events: %w", dir, err)
	}
	f := strings.Fields(string(b))
	for i := 0; i+1 < len(f); i += 2 {
		if f[i] == "oom_kill" {
			n, err := strconv.Atoi(f[i+1])
			if err != nil {
				return 0, fmt.Errorf("parse %s/memory.events oom_kill %q: %w", dir, f[i+1], err)
			}
			return n, nil
		}
	}
	return 0, fmt.Errorf("parse %s/memory.events: no oom_kill counter", dir)
}

func hasCtrlToken(s, want string) bool {
	for _, t := range strings.Fields(s) {
		if strings.TrimPrefix(t, "+") == want {
			return true
		}
	}
	return false
}

func filepathClean(p string) bool {
	return strings.HasPrefix(p, "/") && p == filepath.Clean(p)
}

// CgroupV2 reports the cgroup v2 mount point from a /proc/self/mountinfo
// body, or ok=false when the host runs cgroup v1 or none at all.
func CgroupV2(mountinfo string) (string, bool) {
	for _, line := range strings.Split(mountinfo, "\n") {
		f := strings.Fields(line)
		for i, part := range f {
			if part == "-" && i+1 < len(f) && f[i+1] == "cgroup2" && len(f) >= 5 {
				return f[4], true
			}
		}
	}
	return "", false
}

// ProcMountInfo reads /proc/self/mountinfo. A variable keeps the real
// kernel read replaceable in tests.
var ProcMountInfo = func() (string, error) {
	b, err := os.ReadFile("/proc/self/mountinfo")
	return string(b), err
}

// CgroupRelative maps a group directory under the local cgroup v2 mount to
// the path a container runtime must receive. Docker's cgroupfs driver
// resolves --cgroup-parent relative to its cgroup root, never as an
// absolute filesystem path, so the supervisor passes the root-relative
// form. A group outside the cgroup v2 mount, or a host without one, is an
// error: the container would land somewhere else than the group whose
// memory.events the supervisor reads.
func CgroupRelative(path string) (string, error) {
	info, err := ProcMountInfo()
	if err != nil {
		return "", fmt.Errorf("read mountinfo: %w", err)
	}
	root, ok := CgroupV2(info)
	if !ok {
		return "", fmt.Errorf("no cgroup v2 mount on the test host: cannot place the container in %s", path)
	}
	if path != root && !strings.HasPrefix(path, root+"/") {
		return "", fmt.Errorf("group %s is not under the cgroup v2 mount %s", path, root)
	}
	rel := strings.TrimPrefix(path, root)
	return strings.Trim(rel, "/"), nil
}
