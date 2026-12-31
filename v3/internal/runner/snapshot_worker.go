package runner

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"mainworks.local/v3/internal/gitops"
	"mainworks.local/v3/internal/job"
	"mainworks.local/v3/internal/loopwatch"
)

const snapshotMemoryLimit int64 = 8 << 30

type snapshotHost struct {
	identity, config, repo, scratch string
	admit                           func() (*os.File, error)
	run                             func(*exec.Cmd) (int, error)
}

// SnapshotWorker is a single forced SSH command. Its configuration is
// provisioned independently of Git and the Coordinator's request.
func SnapshotWorker(ctx context.Context, in io.Reader, out io.Writer) error {
	h := snapshotHost{localMachineID(), "/etc/mainworks/snapshot", "/srv/mainworks/snapshot.git",
		"/var/tmp/mw-snapshot", admitSnapshot, runSnapshotTree}
	return h.serve(ctx, in, out)
}

// SandboxWorker is the project-bound forced SSH command of an approved
// remote MigrationSandbox worker. The trusted forced command alone names the
// project: its provisioned policy, commands and bundle and its own mirror.
// Every binding on one machine shares the snapshot admission slot, floors,
// cgroup and scratch volume, so the machine still runs one check at a time.
func SandboxWorker(ctx context.Context, project string, in io.Reader, out io.Writer) error {
	if !sandboxProjectName.MatchString(project) {
		return errors.New("invalid sandbox project binding in the forced command")
	}
	h := snapshotHost{identity: localMachineID(), config: filepath.Join("/etc/mainworks/snapshot/sandbox", project),
		repo: filepath.Join("/srv/mainworks/sandbox", project+".git"), scratch: "/var/tmp/mw-snapshot",
		admit: admitSnapshot, run: runSnapshotTree}
	return h.serveBound(ctx, in, out, project)
}

func (h snapshotHost) serve(parent context.Context, in io.Reader, out io.Writer) error {
	return h.serveBound(parent, in, out, "")
}

// serveBound answers one request. An unbound host serves snapshot checks and
// refuses every sandbox request. A project-bound host serves only sandbox
// requests of its own project.
func (h snapshotHost) serveBound(parent context.Context, in io.Reader, out io.Writer, project string) error {
	// Large enough for one remote MigrationSandbox request frame.
	reader := bufio.NewReaderSize(in, 64<<10)
	frames := make(chan []byte, 1)
	go func() {
		line, err := reader.ReadSlice('\n')
		if err != nil {
			line = nil
		}
		frames <- line
	}()
	var line []byte
	select {
	case <-parent.Done():
		return parent.Err()
	case <-time.After(10 * time.Second):
		return errors.New("snapshot request timeout")
	case line = <-frames:
	}
	// The same forced command and admission serve the opt-in remote
	// MigrationSandbox sequence, selected only by the canonical frame kind.
	if bytes.HasPrefix(line, sandboxPrefix) {
		return h.serveSandbox(parent, line, reader, out, project)
	}
	if project != "" {
		return errors.New("a project-bound sandbox worker accepts only its own sandbox requests")
	}
	var q snapshotRequest
	if !snapshotDecode(line, &q) || !q.valid() || q.Worker != h.identity {
		return errors.New("invalid snapshot request")
	}
	ctx, cancel := context.WithDeadline(parent, time.UnixMilli(q.Deadline))
	defer cancel()
	go func() { _, _ = reader.ReadByte(); cancel() }()
	result := snapshotReceipt{Request: q, Verdict: "retry"}
	code, log, err := h.check(ctx, q)
	if ctx.Err() != nil {
		return ctx.Err()
	}
	var diag logBuffer
	if err != nil {
		fmt.Fprintf(&diag, "snapshot worker: %s\n", err)
	}
	if log != "" {
		_, _ = diag.Write([]byte(log))
	}
	if b := []byte(diag.String()); len(b) > 0 {
		if len(b) > logLimit {
			b = b[:fullRunes(string(b[:logLimit]))]
		}
		result.Log = b
	}
	if err == nil {
		switch code {
		case 0:
			result.Verdict = "passed"
		case 1:
			result.Verdict = "failed"
		}
	}
	_, err = out.Write(snapshotFrame(result))
	return err
}

func (h snapshotHost) check(ctx context.Context, q snapshotRequest) (code int, log string, err error) {
	policy, err := job.ReadRegular(filepath.Join(h.config, "policy"), 128)
	if err != nil || strings.TrimSpace(string(policy)) != q.Policy {
		return -1, "", errors.New("snapshot policy mismatch")
	}
	script, err := job.ReadRegular(filepath.Join(h.config, q.Phase), 128<<10)
	if err != nil || len(script) == 0 || snapshotDigest(string(script)) != q.Script {
		return -1, "", errors.New("snapshot script mismatch")
	}
	if err = verifySnapshotRepoOwnership(h.repo, os.Geteuid()); err != nil {
		return -1, "", err
	}
	lock, err := h.admit()
	if err != nil {
		return -1, "", err
	}
	defer lock.Close()
	if _, err = reclaimDisposable(h.scratch, checkPrefix); err != nil {
		return -1, "", err
	}
	work, err := newDisposable(h.scratch, checkPrefix)
	if err != nil {
		return -1, "", err
	}
	defer func() { err = errors.Join(err, work.Release()) }()
	tree := filepath.Join(work.Dir, "tree")
	if err = gitops.Checkout(ctx, h.repo, q.Revision, tree); err != nil {
		return -1, "", err
	}
	ok, err := gitops.Ancestor(ctx, tree, q.Base, q.Revision)
	if err != nil || !ok {
		return -1, "", errors.New("missing snapshot history")
	}
	cmd := exec.CommandContext(ctx, "/bin/sh", "-ec", string(script))
	cmd.Dir = tree
	cmd.Env = []string{"PATH=/usr/local/bin:/usr/bin:/bin", "HOME=" + work.Dir,
		"MW_REVISION=" + q.Revision, "MW_BASE=" + q.Base, fmt.Sprintf("MW_ID=%d", q.ID), "MW_PHASE=" + q.Phase}
	if slots := os.Getenv("MW_TEST_SLOTS"); slots != "" {
		n, err := strconv.Atoi(slots)
		if err != nil || n < 1 || n > 16 {
			return -1, "", errors.New("invalid MW_TEST_SLOTS on snapshot worker")
		}
		cmd.Env = append(cmd.Env, "MW_TEST_SLOTS="+slots)
	}
	if doctor := os.Getenv(loopwatch.DoctorEnv); doctor != "" && filepath.IsAbs(doctor) {
		cmd.Env = append(cmd.Env, loopwatch.DoctorEnv+"="+doctor)
	}
	var output logBuffer
	cmd.Stdout, cmd.Stderr = &output, &output
	code, err = h.run(cmd)
	return code, output.String(), err
}

func verifySnapshotRepoOwnership(repo string, wantUID int) error {
	info, err := os.Stat(repo)
	if err != nil {
		return fmt.Errorf("snapshot repository %s unavailable: %w", repo, err)
	}
	if !info.IsDir() {
		return fmt.Errorf("snapshot repository %s is not a directory", repo)
	}
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return fmt.Errorf("snapshot repository %s ownership metadata unavailable", repo)
	}
	if int(st.Uid) != wantUID {
		return fmt.Errorf("snapshot repository %s ownership mismatch: owned by uid %d, worker runs as uid %d (mount or mirror must be owned by worker execution account)", repo, st.Uid, wantUID)
	}
	return nil
}

// A separate outer slot avoids deadlocking a bound suite which already
// takes mw-test.lock. Dedicate this worker to one snapshot at a time.
func admitSnapshot() (*os.File, error) {
	return admitSnapshotAt(
		fmt.Sprintf("/run/user/%d/mw-snapshot.lock", os.Getuid()),
		"/var/tmp/mw-snapshot",
		"/proc/pressure/io",
		"/proc/meminfo",
		"/proc/pressure/memory",
		statfsSpace,
	)
}

func admitSnapshotAt(lockPath, scratchDir, ioPSIPath, memInfoPath, memPSIPath string, diskSpace func(string) (uint64, error)) (*os.File, error) {
	lock, err := fileLock(lockPath, syscall.LOCK_NB)
	if err != nil {
		return nil, fmt.Errorf("snapshot slot busy or lock unavailable: %w", err)
	}
	ok := false
	defer func() {
		if !ok {
			lock.Close()
		}
	}()
	free, err := diskSpace(scratchDir)
	if err != nil || free < uint64(workerScratchFloor) {
		return nil, errors.New("snapshot disk space below 32 GiB floor or unreadable")
	}
	ioPSI, err := parsePSIAvg10(ioPSIPath, "some")
	if err != nil || ioPSI > 20 {
		return nil, errors.New("snapshot I/O pressure above 20% or unreadable")
	}
	availBytes, err := parseMemAvailableBytes(memInfoPath)
	if err != nil || availBytes < uint64(snapshotMemoryLimit) {
		return nil, errors.New("snapshot available memory below 8 GiB or unreadable")
	}
	memPSI, err := parsePSIAvg10(memPSIPath, "full")
	if err != nil || memPSI >= 1 {
		return nil, errors.New("snapshot memory pressure at or above 1% or unreadable")
	}
	ok = true
	return lock, nil
}

func parsePSIAvg10(path, kind string) (float64, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return 0, err
	}
	for _, line := range strings.Split(string(b), "\n") {
		fields := strings.Fields(line)
		if len(fields) >= 2 && fields[0] == kind && strings.HasPrefix(fields[1], "avg10=") {
			v, err := strconv.ParseFloat(strings.TrimPrefix(fields[1], "avg10="), 64)
			if err != nil || v < 0 || v > 100 {
				return 0, errors.New("invalid pressure reading")
			}
			return v, nil
		}
	}
	return 0, errors.New("missing pressure reading")
}

func parseMemAvailableBytes(path string) (uint64, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return 0, err
	}
	for _, line := range strings.Split(string(b), "\n") {
		fields := strings.Fields(line)
		if len(fields) >= 2 && fields[0] == "MemAvailable:" {
			if len(fields) >= 3 && fields[2] != "kB" {
				return 0, errors.New("unexpected MemAvailable unit")
			}
			kb, err := strconv.ParseUint(fields[1], 10, 64)
			if err != nil || kb > 1<<50 {
				return 0, errors.New("invalid MemAvailable value")
			}
			return kb * 1024, nil
		}
	}
	return 0, errors.New("missing MemAvailable")
}

func snapshotCgroupParent() (string, error) {
	parent, set := os.LookupEnv("MW_SNAPSHOT_CGROUP_PARENT")
	if !set {
		return "/sys/fs/cgroup/mw-snapshot", nil
	}
	if parent == "" || !filepath.IsAbs(parent) || parent != filepath.Clean(parent) {
		return "", errors.New("invalid MW_SNAPSHOT_CGROUP_PARENT")
	}
	return parent, nil
}

func cgroupV2SelfPath(body string) (string, bool) {
	for _, line := range strings.Split(body, "\n") {
		if strings.HasPrefix(line, "0::") {
			return strings.Trim(strings.TrimPrefix(line, "0::"), "/"), true
		}
	}
	return "", false
}

func verifyWorkerInCgroupParent(parentRel, selfCgroupBody string) error {
	if parentRel == "" {
		return errors.New("snapshot cgroup parent must be a dedicated delegated subtree, not the cgroup root")
	}
	selfRel, ok := cgroupV2SelfPath(selfCgroupBody)
	if !ok {
		return errors.New("snapshot worker has no cgroup v2 path in /proc/self/cgroup")
	}
	if !strings.HasPrefix(selfRel, parentRel+"/") {
		return fmt.Errorf("snapshot worker process cgroup /%s is not in a sibling leaf under delegated parent /%s", selfRel, parentRel)
	}
	return nil
}

func runSnapshotTree(cmd *exec.Cmd) (int, error) {
	parent, err := snapshotCgroupParent()
	if err != nil {
		return -1, err
	}
	return runSnapshotTreeIn(cmd, parent, snapshotMemoryLimit)
}

func runSnapshotTreeIn(cmd *exec.Cmd, parent string, limit int64) (code int, err error) {
	parentRel, err := job.CgroupRelative(parent)
	if err != nil {
		return -1, err
	}
	selfCgroup, err := os.ReadFile("/proc/self/cgroup")
	if err != nil {
		return -1, fmt.Errorf("read /proc/self/cgroup: %w", err)
	}
	if err = verifyWorkerInCgroupParent(parentRel, string(selfCgroup)); err != nil {
		return -1, err
	}
	cg, err := job.EnterCgroup(parent, "mw-test-"+rand.Text(), limit)
	if err != nil {
		return -1, err
	}
	defer func() {
		err = errors.Join(err, cg.Release())
	}()
	path := filepath.Join(cg.Path(), "check")
	if err = os.Mkdir(path, 0700); err != nil {
		return -1, err
	}
	leaf, err := os.Open(path)
	if err != nil {
		return -1, err
	}
	defer leaf.Close()
	runErr := job.RunInLeaf(cmd, leaf)
	if err = cg.Kill(); err != nil {
		return -1, err
	}
	n, err := cg.OOMKills()
	if err != nil {
		return -1, fmt.Errorf("snapshot memory evidence unavailable: %w", err)
	}
	if n != 0 {
		if limit == snapshotMemoryLimit {
			return -1, fmt.Errorf("snapshot check killed by 8 GiB memory limit (oom_kill=%d)", n)
		}
		return -1, fmt.Errorf("snapshot check killed by memory limit (oom_kill=%d)", n)
	}
	if runErr == nil {
		return 0, nil
	}
	if ex, ok := runErr.(*exec.ExitError); ok && ex.ExitCode() == 1 {
		return 1, nil
	}
	return -1, runErr
}
