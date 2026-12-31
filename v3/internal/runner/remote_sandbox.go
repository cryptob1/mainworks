package runner

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"mainworks.local/v3/internal/gitops"
	"mainworks.local/v3/internal/job"
	"mainworks.local/v3/internal/ledger"
)

// Opt-in remote placement of the MigrationSandbox check sequence. The
// Coordinator selects the checks exactly as for local placement and sends
// only names and digests. The approved worker runs its own provisioned copy
// of each command, the pinned bundle and the same bubblewrap boundary through
// the existing snapshot-worker forced command and admission. No command,
// path, environment, account or credential travels on the wire.
const (
	sandboxKind   = "migration-sandbox"
	sandboxRunner = "Test Runner"
	sandboxFrame  = 256 << 10
)

var sandboxPrefix = []byte(`{"Kind":"` + sandboxKind + `"`)
var sandboxSHA = regexp.MustCompile(`^[0-9a-f]{64}$`)

// sandboxProjectName is a project binding on an approved worker. It only
// selects that machine's trusted directory and mirror for the project.
var sandboxProjectName = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,31}$`)

type sandboxCheck struct {
	Name, SHA256 string
}

type sandboxRequest struct {
	Kind, Project                          string
	Nonce, Policy, Context, Revision, Base string
	Worker, Coordinator                    string
	Checks                                 []sandboxCheck
	Dependencies                           string
	TempMiB                                int
	Scratch                                bool
	Proofs                                 []string
	ID, Epoch, Deadline                    int64
}

// sandboxReceipt names every check the worker launched, in order. Only a
// refusal before any launch lets the Coordinator try another slot.
type sandboxReceipt struct {
	Request sandboxRequest
	Verdict string
	Ran     []string
	Log     []byte
}

func (q sandboxRequest) valid() bool {
	now := time.Now()
	if q.Kind != sandboxKind || !sandboxProjectName.MatchString(q.Project) || !machineID.MatchString(q.Worker) || !machineID.MatchString(q.Coordinator) ||
		q.Worker == q.Coordinator || q.ID <= 0 || q.Epoch <= 0 || len(q.Nonce) != 26 ||
		(q.Context != "candidate" && q.Context != "historical") ||
		!snapshotSHA.MatchString(q.Revision) || !snapshotSHA.MatchString(q.Base) || len(q.Base) != len(q.Revision) ||
		!sandboxSHA.MatchString(q.Policy) || (q.Dependencies != "" && !sandboxSHA.MatchString(q.Dependencies)) ||
		q.TempMiB < 0 || q.TempMiB > 8192 || len(q.Checks) == 0 || len(q.Checks) > 64 ||
		q.Deadline <= now.UnixMilli() || q.Deadline > now.Add(time.Hour+time.Minute).UnixMilli() {
		return false
	}
	seen := map[string]bool{}
	for i, c := range q.Checks {
		last := i == len(q.Checks)-1
		if !sandboxSHA.MatchString(c.SHA256) || seen[c.Name] || last != (c.Name == sandboxRunner) ||
			!last && (!ledger.ValidProofName(c.Name) || strings.ContainsRune(c.Name, '/') || strings.HasPrefix(c.Name, ".")) {
			return false
		}
		seen[c.Name] = true
	}
	for _, name := range q.Proofs {
		if !ledger.ValidProofName(name) {
			return false
		}
	}
	return true
}

// consistent binds the receipt inventory to the request: launched checks
// are a prefix of the requested order and every verdict has its shape.
func (reply sandboxReceipt) consistent(q sandboxRequest) bool {
	if len(reply.Ran) > len(q.Checks) || len(reply.Log) > logLimit {
		return false
	}
	for i, name := range reply.Ran {
		if q.Checks[i].Name != name {
			return false
		}
	}
	switch reply.Verdict {
	case "refused":
		return len(reply.Ran) == 0
	case "passed", "nested":
		return len(reply.Ran) == len(q.Checks)
	case "failed":
		return len(reply.Ran) > 0
	case "retry", "timeout":
		return true
	}
	return false
}

// sandboxWorkers returns the operator's approved remote sandbox slots in
// order. Unset or blank keeps the default local placement.
func sandboxWorkers() ([]string, error) {
	value := strings.TrimSpace(os.Getenv("MW_SANDBOX_WORKERS"))
	if value == "" {
		return nil, nil
	}
	var workers []string
	for _, worker := range strings.Split(value, ",") {
		worker = strings.TrimSpace(worker)
		if !machineID.MatchString(worker) || slices.Contains(workers, worker) {
			return nil, errors.New("MW_SANDBOX_WORKERS must list distinct lowercase 32-character machine IDs of approved workers")
		}
		workers = append(workers, worker)
	}
	return workers, nil
}

// sandboxProject is this Coordinator's project binding on every approved
// worker, set by the operator in the trusted Coordinator environment. The
// worker compares it with its own forced command and never derives a path.
func sandboxProject() (string, error) {
	project := os.Getenv("MW_SANDBOX_PROJECT")
	if !sandboxProjectName.MatchString(project) {
		return "", errors.New("remote sandbox placement needs MW_SANDBOX_PROJECT, the project name bound on every approved worker: lowercase letters, digits and hyphens, at most 32")
	}
	return project, nil
}

// sandboxArgs is the one bubblewrap boundary of every source check and
// sandboxed Test Runner, local or on an approved remote worker. Exit 42
// identifies a check failure inside the sandbox.
func sandboxArgs(mount []string, scratch, dir, command string) []string {
	args := []string{"--unshare-all", "--unshare-user", "--disable-userns", "--die-with-parent", "--new-session",
		"--ro-bind", "/usr/bin", "/usr/bin", "--symlink", "usr/bin", "/bin", "--ro-bind", "/usr/lib", "/usr/lib", "--ro-bind", "/usr/share", "/usr/share",
		"--ro-bind", "/lib", "/lib", "--ro-bind-try", "/lib64", "/lib64", "--proc", "/proc", "--dev", "/dev"}
	args = append(args, mount...)
	if scratch != "" {
		args = append(args, "--bind", scratch, "/scratch")
	}
	return append(args, "--ro-bind", dir, "/work", "--remount-ro", "/", "--chdir", "/work", "--", "/bin/sh", "-c",
		`/bin/sh -ec "$1" || { code=$?; [ "$code" = 1 ] && exit 42; [ "$code" = 79 ] && exit 79; exit 75; }`, "check", command)
}

// sandboxTransport reaches one approved worker through the existing
// snapshot SSH configuration. The host alias mw-sandbox-<machine ID>-<project>
// carries that project's own key, whose forced command on the worker is
// mw snapshot-worker sandbox <project>.
var sandboxTransport = func(ctx context.Context, worker, project string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, "/usr/bin/ssh", "-F", "/etc/mainworks/snapshot-ssh.conf",
		"-T", "-a", "-x", "-oBatchMode=yes", "-oClearAllForwardings=yes",
		"-oStrictHostKeyChecking=yes", "-oIdentitiesOnly=yes", "-oConnectTimeout=5",
		"-oServerAliveInterval=5", "-oServerAliveCountMax=2", "--", "mw-sandbox-"+worker+"-"+project, "snapshot-worker")
	cmd.Dir = "/"
	cmd.Env = []string{"PATH=/usr/bin:/bin", "HOME=/nonexistent"}
	return cmd
}

type boundedOutput struct {
	data  bytes.Buffer
	limit int
}

func (b *boundedOutput) Write(p []byte) (int, error) {
	if b.data.Len()+len(p) > b.limit {
		return 0, errors.New("oversized sandbox receipt")
	}
	return b.data.Write(p)
}

func dispatchSandbox(ctx context.Context, q sandboxRequest) (sandboxReceipt, string, error) {
	var reply sandboxReceipt
	read, write, err := os.Pipe()
	if err != nil {
		return reply, "", err
	}
	defer read.Close()
	defer write.Close()
	// The remaining open pipe is the worker's disconnect signal.
	if _, err = write.Write(snapshotFrame(q)); err != nil {
		return reply, "", err
	}
	cmd := sandboxTransport(ctx, q.Worker, q.Project)
	out := boundedOutput{limit: sandboxFrame}
	var stderr logBuffer
	cmd.Stdin, cmd.Stdout, cmd.Stderr = read, &out, &stderr
	err = job.Run(cmd)
	if err != nil || ctx.Err() != nil || !snapshotDecode(out.data.Bytes(), &reply) ||
		!bytes.Equal(snapshotFrame(reply.Request), snapshotFrame(q)) || !reply.consistent(q) {
		return reply, stderr.String(), errors.New("transport interrupted or receipt invalid")
	}
	return reply, stderr.String(), nil
}

// remoteSandbox runs the selected checks and the Test Runner on the first
// approved worker that admits them. A refusal before any launch may move
// to the next slot. After launch an interrupted channel or invalid receipt
// stays inconclusive and the persisted marker blocks a duplicate dispatch.
func (p Project) remoteSandbox(ctx context.Context, a ledger.Assignment, r *ledger.Result, names []string, checkContext, revision string, workers []string) error {
	project, err := sandboxProject()
	if err != nil {
		return err
	}
	checks := p.sourceChecks()
	q := sandboxRequest{Kind: sandboxKind, Project: project, Policy: p.policyKey(), Context: checkContext, Revision: revision, Base: r.Base,
		Coordinator: localMachineID(), Proofs: a.Proofs, ID: a.ID, Epoch: a.Epoch}
	for _, name := range names {
		command := checks[name]
		if strings.TrimSpace(command) == "" {
			return errors.New("missing configured source check: " + name)
		}
		q.Checks = append(q.Checks, sandboxCheck{Name: name, SHA256: snapshotDigest(command)})
	}
	q.Checks = append(q.Checks, sandboxCheck{Name: sandboxRunner, SHA256: snapshotDigest(p.TestRunner)})
	if s := p.MigrationSandbox; s != nil {
		q.Dependencies, q.TempMiB, q.Scratch = s.SHA256, s.TempMiB, s.ScratchRoot != ""
	}
	deadline, ok := ctx.Deadline()
	if !ok || ctx.Err() != nil {
		return errors.New("remote sandbox placement needs a live assignment deadline")
	}
	// The worker stops early enough to attest its own deadline in a receipt.
	q.Deadline = deadline.Add(-testDeadlineMargin(time.Until(deadline))).UnixMilli()
	marker := fmt.Sprintf("%s.mw-sandbox-%d", p.Repo, a.ID)
	f, err := os.OpenFile(marker, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return errors.New("remote sandbox placement blocked by a pending attempt, reconcile it before retry")
	}
	if err = f.Close(); err != nil {
		return errors.Join(err, os.Remove(marker))
	}
	for _, worker := range workers {
		q.Worker, q.Nonce = worker, rand.Text()
		if worker == q.Coordinator {
			r.Detail += "\nApproved sandbox worker " + worker + " skipped: it is this Coordinator"
			continue
		}
		if !q.valid() {
			return errors.Join(errors.New("invalid or unavailable remote sandbox placement"), os.Remove(marker))
		}
		// Record the exact request before launch, so uncertainty survives
		// automatic retries and restarts.
		if err = writeSandboxMarker(marker, snapshotFrame(q)); err != nil {
			return errors.Join(err, os.Remove(marker))
		}
		start := time.Now()
		reply, stderr, err := dispatchSandbox(ctx, q)
		if err != nil {
			if msg := strings.TrimSpace(stderr); msg != "" {
				r.Detail += fmt.Sprintf("\nRemote sandbox on approved worker %s (stderr)\n%s", worker, msg)
			}
			return fmt.Errorf("remote sandbox on approved worker %s: %w, reconcile pending attempt %s before retry", worker, err, marker)
		}
		if reply.Verdict == "refused" {
			r.Detail += fmt.Sprintf("\nApproved sandbox worker %s refused before launch\n%s", worker, reply.Log)
			continue
		}
		if err = os.Remove(marker); err != nil {
			return err
		}
		r.Detail += fmt.Sprintf("\nRemote sandbox %s %s (%s) on approved worker %s\n%s", checkContext, revision,
			time.Since(start).Round(time.Millisecond), worker, reply.Log)
		if ctx.Err() != nil {
			return ctx.Err()
		}
		switch reply.Verdict {
		case "passed":
			return nil
		case "failed":
			r.Outcome = "failed"
			return fmt.Errorf("required check %s exited 1 inside the remote sandbox (exit 42)", reply.Ran[len(reply.Ran)-1])
		case "nested":
			r.Outcome = "slot"
			r.Detail += "\nWaiting: the Test Runner asked for the nested-worker route (exit 79), which remote sandbox placement does not forward. Keep this project on local placement until its route is reviewed.\n"
			return errors.New("remote sandbox Test Runner requested the nested-worker route")
		case "timeout":
			return errors.New("remote sandbox stopped at the attested assignment deadline before a verdict")
		default:
			return errors.New("remote sandbox check interrupted or infrastructure failure (exit 75)")
		}
	}
	if err = os.Remove(marker); err != nil {
		return err
	}
	// Nothing launched anywhere. The first such hold is uncharged, like busy exit 76.
	if !a.Slot && a.Retries == 0 {
		r.Outcome = "slot"
	}
	return errors.New("no approved sandbox worker admitted the verification before launch")
}

func writeSandboxMarker(path string, data []byte) error {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_TRUNC, 0600)
	if err != nil {
		return err
	}
	_, err = f.Write(data)
	return errors.Join(err, f.Sync(), f.Close())
}

// serveSandbox answers one canonical request on the snapshot worker.
// Only a request for the project this host is bound to may proceed. Any
// other is refused before the binding's files are read or anything runs.
func (h snapshotHost) serveSandbox(parent context.Context, line []byte, reader *bufio.Reader, out io.Writer, project string) error {
	var q sandboxRequest
	if !snapshotDecode(line, &q) || !q.valid() || q.Worker != h.identity {
		return errors.New("invalid sandbox request")
	}
	if q.Project != project {
		refused := sandboxReceipt{Request: q, Verdict: "refused",
			Log: []byte("sandbox worker refused before launch: this worker binding serves another project or none\n")}
		_, err := out.Write(snapshotFrame(refused))
		return err
	}
	ctx, cancel := context.WithDeadline(parent, time.UnixMilli(q.Deadline))
	defer cancel()
	lost := make(chan struct{})
	go func() { _, _ = reader.ReadByte(); close(lost); cancel() }()
	result := h.sandbox(ctx, q)
	select {
	case <-lost:
		return errors.New("coordinator disconnected, no receipt")
	default:
	}
	if parent.Err() != nil {
		return parent.Err()
	}
	if ctx.Err() != nil {
		result.Verdict = "timeout"
	}
	result.Request = q
	_, err := out.Write(snapshotFrame(result))
	return err
}

// sandbox runs the provisioned commands named by digest in request order.
// Every failure before the first launch is a refusal. After a launch the
// check's own exit maps to passed, failed (42), nested (79 at the Test
// Runner) or retry, and a memory kill from the cgroup is never a defect.
func (h snapshotHost) sandbox(ctx context.Context, q sandboxRequest) (result sandboxReceipt) {
	var diag logBuffer
	defer func() {
		if b := []byte(diag.String()); len(b) > 0 {
			if len(b) > logLimit {
				b = b[:fullRunes(string(b[:logLimit]))]
			}
			result.Log = b
		}
	}()
	refuse := func(err error) sandboxReceipt {
		fmt.Fprintf(&diag, "sandbox worker refused before launch: %s\n", err)
		return sandboxReceipt{Verdict: "refused"}
	}
	dir := h.config
	policy, err := job.ReadRegular(filepath.Join(dir, "policy"), 128)
	if err != nil || strings.TrimSpace(string(policy)) != q.Policy {
		return refuse(errors.New("sandbox policy mismatch"))
	}
	commands := make([]string, len(q.Checks))
	for i, c := range q.Checks {
		path := filepath.Join(dir, "checks", c.Name)
		if c.Name == sandboxRunner {
			path = filepath.Join(dir, "test-runner")
		}
		b, err := job.ReadRegular(path, 128<<10)
		if err != nil || len(b) == 0 || snapshotDigest(string(b)) != c.SHA256 {
			return refuse(fmt.Errorf("sandbox command mismatch for %s", c.Name))
		}
		commands[i] = string(b)
	}
	if err = verifySnapshotRepoOwnership(h.repo, os.Geteuid()); err != nil {
		return refuse(err)
	}
	lock, err := h.admit()
	if err != nil {
		return refuse(err)
	}
	defer lock.Close()
	if _, err = reclaimDisposable(h.scratch, checkPrefix, jobPrefix); err != nil {
		return refuse(err)
	}
	work, err := newDisposable(h.scratch, jobPrefix)
	if err != nil {
		return refuse(err)
	}
	defer func() {
		if e := work.Release(); e != nil {
			fmt.Fprintf(&diag, "sandbox worker kept its job directory for a later reclaim: %s\n", e)
		}
	}()
	tree := filepath.Join(work.Dir, "tree")
	if err = gitops.Checkout(ctx, h.repo, q.Revision, tree); err != nil {
		return refuse(err)
	}
	if ok, err := gitops.Ancestor(ctx, tree, q.Base, q.Revision); err != nil || !ok {
		return refuse(errors.New("missing sandbox history"))
	}
	sandbox := &MigrationSandbox{TempMiB: q.TempMiB}
	if q.Dependencies != "" {
		sandbox.Dependencies, sandbox.SHA256 = filepath.Join(dir, "dependencies"), q.Dependencies
	}
	mount, err := sandbox.mount(work.Dir)
	if err != nil {
		return refuse(err)
	}
	env := []string{"PATH=/usr/bin:/bin", "HOME=/tmp/home", "MW_REVISION=" + q.Revision, "MW_BASE=" + q.Base}
	if len(q.Proofs) > 0 {
		names, _ := json.Marshal(q.Proofs)
		env = append(env, "MW_PROOFS="+string(names))
	}
	result.Verdict = "retry"
	for i, c := range q.Checks {
		if ctx.Err() != nil {
			return result
		}
		scratchDir := ""
		var scratch *disposable
		if q.Scratch {
			if scratch, err = newDisposable(h.scratch, checkPrefix); err != nil {
				fmt.Fprintf(&diag, "sandbox worker: %s\n", err)
				return result
			}
			scratchDir = scratch.Dir
		}
		cmd := exec.CommandContext(ctx, "/usr/bin/bwrap", sandboxArgs(mount, scratchDir, tree, commands[i])...)
		cmd.Env = slices.Clone(env)
		if c.Name == sandboxRunner {
			cmd.Env = append(cmd.Env, "MW_CHECK_CONTEXT="+q.Context)
		}
		var output logBuffer
		cmd.Stdout, cmd.Stderr = &output, &output
		fmt.Fprintf(&diag, "Required check %s\n", c.Name)
		result.Ran = append(result.Ran, c.Name)
		code, runErr := h.run(cmd)
		_, _ = diag.WriteString(output.String())
		if scratch != nil {
			if e := scratch.Release(); e != nil {
				fmt.Fprintf(&diag, "Scratch kept for a later reclaim: %s\n", e)
			}
		}
		var ex *exec.ExitError
		switch {
		case runErr == nil && code == 0:
			continue
		case ctx.Err() != nil:
			return result
		case errors.As(runErr, &ex) && ex.ExitCode() == 42:
			result.Verdict = "failed"
		case errors.As(runErr, &ex) && ex.ExitCode() == gateNestedNeeded && c.Name == sandboxRunner:
			result.Verdict = "nested"
		case runErr != nil:
			fmt.Fprintf(&diag, "sandbox worker: %s\n", runErr)
		default:
			fmt.Fprintf(&diag, "sandbox worker: the sandbox itself exited %d\n", code)
		}
		return result
	}
	result.Verdict = "passed"
	return result
}
