// mw-test executes a Test Runner assignment on one trusted Docker host.
package main

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"mainworks.local/v3/internal/job"
)

// Exit codes on the wire. retry asks the Coordinator for an infrastructure
// retry. hostSkipped is one host's explicit refusal before launch, and as
// the final verdict slotBusy reports that every eligible host declined only
// because all of its Test Runner slots were held: a capacity wait. Internal
// slotDeclined marks one host whose admission found every slot held.
const (
	retry        = 75
	hostSkipped  = 76
	slotBusy     = 76
	slotDeclined = 77
	memoryLow    = 80
	oomKilled    = 81
)

// launchMargin is the least remaining budget in which a new placement may
// start. Nothing launches closer to the deadline than this.
const launchMargin = 200 * time.Millisecond

// admissionStart is the private one-byte stdout frame the trusted host
// supervisor sends only after it verified the container start, before any
// candidate output. mw-test strips exactly this first frame per placement
// and records the admission; candidate output passes through verbatim. The
// byte is never passed into the container, so a candidate can neither mint
// nor suppress an admission.
const admissionStart = '\x03'

// startFrame wraps one placement's stdout writer. It consumes at most the
// single admission frame, reports Started atomically, and forwards every
// remaining byte unbuffered and verbatim. It never inspects or waits on
// candidate output beyond the one byte it was built to strip.
type startFrame struct {
	out    io.Writer
	report func()
	p      *job.TestProgress
	mu     sync.Mutex
	seen   bool
}

func (w *startFrame) Write(b []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if len(b) == 0 {
		return 0, nil
	}
	if !w.seen {
		w.seen = true
		if b[0] == admissionStart {
			w.p.Started = true
			w.report()
			n, err := w.out.Write(b[1:])
			return n + 1, err
		}
	}
	return w.out.Write(b)
}

// admissionLock is overridden only when linking disposable test binaries.
var admissionLock string

var (
	hostName   = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9._-]*$`)
	imageID    = regexp.MustCompile(`^([a-z0-9][a-z0-9./:_-]*@)?sha256:[0-9a-f]{64}$`)
	revisionID = regexp.MustCompile(`^[0-9a-f]{40}([0-9a-f]{24})?$`)
	size       = regexp.MustCompile(`^[1-9][0-9]*[kKmMgG]$`)
	suiteID    = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_./:@+-]{0,127}$`)
)

type config struct {
	rootlessHost                                   string
	image, memory, scratch, revision, script, lock string
	cpus, minFree, maxPSI                          int
	slots                                          int
	timeout                                        time.Duration
	// cgParent is the operator-configured delegated cgroup v2 parent on the
	// local test host. Empty keeps the historical container limits only.
	cgParent string
	cgLimit  int64

	// reused is the validated MW_REUSED_SUITES JSON array, passed as data.
	reused string
}

// maxSlots bounds the per-host admission slots an operator may configure.
const maxSlots = 16

// slotCount reads the operator's per-host slot count from the Coordinator
// environment, never from a candidate or a host alias. An absent variable
// resolves to two slots so a capable host runs two heavy test jobs at once;
// an explicit 1 keeps the established serial behavior. Anything else is a
// configuration fault the operator must fix.
func slotCount(raw string) (int, error) {
	if raw == "" {
		return 2, nil
	}
	n, err := strconv.ParseUint(raw, 10, 8)
	if err != nil || n < 1 || n > maxSlots {
		return 0, fmt.Errorf("MW_TEST_SLOTS must be empty or an integer from 1 to %d", maxSlots)
	}
	return int(n), nil
}

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	code := runContext(ctx, os.Args[1:], os.Getenv("MW_REVISION"), os.Getenv("MW_REUSED_SUITES"), os.Stdout, os.Stderr, admissionLock)
	stop()
	os.Exit(code)
}

// reusedSuites validates MW_REUSED_SUITES as data: an empty string, or a JSON
// array of distinct suite IDs. The validated value travels into the container
// environment verbatim, never through a shell or eval.
func reusedSuites(raw string) (string, error) {
	if raw == "" {
		return "", nil
	}
	var ids []string
	if err := json.Unmarshal([]byte(raw), &ids); err != nil {
		return "", fmt.Errorf("MW_REUSED_SUITES must be a JSON array of suite IDs")
	}
	seen := map[string]bool{}
	for _, id := range ids {
		if !suiteID.MatchString(id) || seen[id] {
			return "", fmt.Errorf("MW_REUSED_SUITES must list distinct suite IDs")
		}
		seen[id] = true
	}
	canonical, _ := json.Marshal(ids)
	return string(canonical), nil
}

func run(args []string, revision, reused string, stdout, log io.Writer, lock string) int {
	return runContext(context.Background(), args, revision, reused, stdout, log, lock)
}

func runContext(parent context.Context, args []string, revision, reused string, stdout, log io.Writer, lock string) int {
	start := time.Now()
	slots, err := slotCount(os.Getenv("MW_TEST_SLOTS"))
	if err != nil {
		fmt.Fprintln(log, err)
		return retry
	}
	reusedList, err := reusedSuites(reused)
	if err != nil {
		fmt.Fprintln(log, err)
		return retry
	}
	c := config{lock: lock, slots: slots, reused: reusedList}
	f := flag.NewFlagSet("mw-test", flag.ContinueOnError)
	f.SetOutput(log)
	hosts := f.String("hosts", "local", "ordered comma-separated SSH aliases or local")
	f.StringVar(&c.rootlessHost, "rootless-host", "", "SSH alias using the gy-compute rootless Docker socket")
	f.StringVar(&c.image, "image", "", "preloaded image@sha256:digest or sha256:imageID")
	f.IntVar(&c.cpus, "cpus", 2, "CPU limit")
	f.StringVar(&c.memory, "memory", "2g", "memory limit including tmpfs")
	f.StringVar(&c.cgParent, "cgroup-parent", "", "delegated cgroup v2 parent on the local host for per-job memory containment and verified OOM attribution; empty keeps container limits only")
	f.StringVar(&c.scratch, "scratch", "1g", "tmpfs limit")
	f.DurationVar(&c.timeout, "timeout", 5*time.Minute, "placement and execution deadline")
	f.IntVar(&c.minFree, "min-free-gib", 10, "minimum free GiB on /home")
	f.IntVar(&c.maxPSI, "max-psi", 20, "maximum Linux I/O some avg10 percentage")
	if err := f.Parse(args); err != nil {
		return retry
	}
	if f.NArg() != 1 || strings.TrimSpace(f.Arg(0)) == "" || !imageID.MatchString(c.image) || !revisionID.MatchString(revision) ||
		c.cpus < 1 || !size.MatchString(c.memory) || !size.MatchString(c.scratch) || c.timeout < time.Second || c.timeout > time.Hour ||
		c.minFree < 0 || c.maxPSI < 0 || c.maxPSI > 100 {
		fmt.Fprintln(log, "Expected MW_REVISION, a pinned image, valid limits and one shell command after --")
		return retry
	}
	c.revision, c.script = revision, f.Arg(0)
	limit, limitErr := memoryBytes(c.memory)
	if limitErr != nil {
		fmt.Fprintln(log, "Invalid memory limit:", limitErr)
		return retry
	}
	if c.cgParent != "" {
		if c.cgParent != filepath.Clean(c.cgParent) || !filepath.IsAbs(c.cgParent) {
			fmt.Fprintln(log, "cgroup-parent must be a canonical absolute path on the local test host")
			return retry
		}
		c.cgLimit = limit
	}
	deadline := time.UnixMilli(start.Add(c.timeout).UnixMilli())
	if raw := os.Getenv(job.TestDeadlineEnv); raw != "" {
		ms, err := strconv.ParseInt(raw, 10, 64)
		if err != nil {
			fmt.Fprintln(log, "Invalid "+job.TestDeadlineEnv)
			return retry
		}
		if d := time.UnixMilli(ms); d.Before(deadline) {
			deadline = d
		}
	}
	ctx, cancel := context.WithDeadline(parent, deadline)
	defer cancel()
	deadline, _ = ctx.Deadline()
	// One budget covers Git, probes, admission and execution. No placement
	// starts once the assignment is cancelled or too little time remains.
	open := func() bool { return ctx.Err() == nil && time.Until(deadline) >= launchMargin }
	if !open() {
		fmt.Fprintln(log, "Test Runner budget ended before placement")
		return retry
	}
	head, err := exec.CommandContext(ctx, "git", "rev-parse", "--verify", "HEAD").Output()
	if err != nil || strings.TrimSpace(string(head)) != revision {
		fmt.Fprintln(log, "Checkout HEAD differs from MW_REVISION")
		return retry
	}
	list := strings.Split(*hosts, ",")
	for _, host := range list {
		if !hostName.MatchString(host) {
			fmt.Fprintln(log, "Invalid host alias")
			return retry
		}
	}
	var progress job.TestProgress
	report := func() { progress.Write(os.Getenv(job.TestProgressEnv)) }
	// stopped ends placement without another launch. Cancellation is an
	// interruption. A budget that ran out while every eligible host reported
	// only occupied slots is a capacity wait. Anything else is a retry.
	stopped := func(other bool) int {
		progress.Attempt = 0
		progress.Started = false
		if parent.Err() == context.Canceled {
			report()
			fmt.Fprintln(log, "Test Runner slot wait cancelled before launch")
			return retry
		}
		if progress.Waiting == 0 || other {
			report()
			fmt.Fprintln(log, "Test Runner budget ended before launch")
			return retry
		}
		progress.Busy = true
		report()
		fmt.Fprintln(log, "Every eligible Test Runner host has all its slots busy")
		fmt.Fprintf(log, "Slot wait %d ms, nothing launched\n", time.Now().UnixMilli()-progress.Waiting)
		return slotBusy
	}
	for delay := 250 * time.Millisecond; ; delay = min(2*delay, 4*time.Second) {
		other := false
		shortage := false
		for _, host := range list {
			if !open() {
				return stopped(other)
			}
			if !c.ready(ctx, host, log) {
				other = true
				continue
			}
			if !open() {
				return stopped(other)
			}
			progress.Attempt = time.Now().UnixMilli()
			progress.Started = false
			report()
			// Strip the trusted supervisor's admission frame from this
			// placement's stdout only; the candidate never sees it.
			code := c.execute(parent, ctx, host, &startFrame{out: stdout, report: report, p: &progress}, log, deadline)
			switch code {
			case memoryLow:
				shortage, other = true, true
				progress.Attempt = 0
				progress.Started = false
				continue
			case oomKilled, job.CgroupOOMExit:
				progress.Revision, progress.Cause = revision, job.OutOfMemory
				report()
				if code == job.CgroupOOMExit {
					return code
				}
				fmt.Fprintln(log, "Docker reported an OOM kill. Unfinished cases are unjudged.")
				return retry
			case job.TestTimeoutExit:
				if parent.Err() != nil || time.Now().Before(deadline) {
					return retry
				}
				progress.Revision, progress.Cause = revision, job.ExecutionTimeout
				progress.Deadline = deadline.UnixMilli()
				report()
				fmt.Fprintln(log, "Execution timeout. Unfinished cases are unjudged.")
				return job.TestTimeoutExit
			}
			// Only an explicit refusal before launch permits another
			// placement. A lost or ambiguous response after a possible
			// launch ends placement and is never retried here.
			if code != slotDeclined && code != hostSkipped {
				if progress.Waiting != 0 {
					fmt.Fprintf(log, "Slot wait %d ms before final attempt\n", progress.Attempt-progress.Waiting)
				}
				return code
			}
			progress.Attempt = 0
			progress.Started = false
			other = other || code == hostSkipped
		}
		if other {
			if shortage && parent.Err() == nil {
				progress.Revision, progress.Cause = revision, job.MemoryShortage
			}
			report()
			fmt.Fprintln(log, "No eligible Test Runner host")
			return retry
		}
		if progress.Waiting == 0 {
			progress.Waiting = time.Now().UnixMilli()
			fmt.Fprintln(log, "Waiting for a free Test Runner slot")
		}
		report()
		pause := min(delay, time.Until(deadline)-launchMargin)
		if pause <= 0 {
			return stopped(false)
		}
		timer := time.NewTimer(pause)
		select {
		case <-ctx.Done():
			timer.Stop()
			return stopped(false)
		case <-timer.C:
		}
	}
}

func quote(s string) string { return "'" + strings.ReplaceAll(s, "'", "'\\''") + "'" }

// memoryBytes parses the configured -memory limit (k, m or g) into bytes.
var sizeValue = regexp.MustCompile(`^([1-9][0-9]*)([kKmMgG])$`)

func memoryBytes(s string) (int64, error) {
	m := sizeValue.FindStringSubmatch(s)
	if m == nil {
		return 0, fmt.Errorf("invalid size %q", s)
	}
	n, err := strconv.ParseInt(m[1], 10, 64)
	if err != nil || n <= 0 {
		return 0, fmt.Errorf("invalid size %q", s)
	}
	unit := map[string]int64{"k": 1 << 10, "m": 1 << 20, "g": 1 << 30}[strings.ToLower(m[2])]
	if n > (1<<63-1)/unit {
		return 0, fmt.Errorf("size %q overflows bytes", s)
	}
	return n * unit, nil
}

func hostCommand(ctx context.Context, host, script string) *exec.Cmd {
	if host == "local" {
		return exec.CommandContext(ctx, "/bin/sh", "-c", script)
	}
	return exec.CommandContext(ctx, "ssh", "-T", "-oBatchMode=yes", "-oConnectTimeout=3", "-oServerAliveInterval=5", "-oServerAliveCountMax=2", "--", host, "/bin/sh -c "+quote(script))
}

func (c config) docker(host string) string {
	if host != "" && host != "local" && host == c.rootlessHost {
		return "sudo -n -u gy-compute -H docker -H unix:///run/user/1001/docker.sock"
	}
	return "docker"
}

// Run the same pressure and image checks during placement and under the lock.
func (c config) probe(host string) string {
	return fmt.Sprintf(`export LC_ALL=C
free=$(df -Pk /home | awk 'END {print $4}')
psi=$(awk '/^some / {print substr($2,7)}' /proc/pressure/io)
status=$(%s image inspect --format '{{if .Config.Volumes}}volumes{{else}}ready{{end}}' %s) || exit 76
test "$status" = ready || exit 76
awk -v free="$free" -v psi="$psi" 'BEGIN {
  if (free !~ /^[0-9]+$/ || psi !~ /^[0-9]+([.][0-9]+)?$/ || psi > 100) exit 1
  printf "free=%%.1fGiB io.some.avg10=%%.2f%%%%\n", free/1048576, psi
  exit !(free >= %d * 1048576 && psi <= %d)
}' >&2 || exit 76
`, c.docker(host), quote(c.image), c.minFree, c.maxPSI)
}

func (c config) ready(parent context.Context, host string, log io.Writer) bool {
	ctx, cancel := context.WithTimeout(parent, 6*time.Second)
	defer cancel()
	cmd := hostCommand(ctx, host, c.probe(host))
	cmd.Stderr = log
	cmd.WaitDelay = time.Second
	if err := cmd.Run(); err != nil {
		fmt.Fprintf(log, "Skip %s: unavailable, under disk pressure, or pinned volume-free image unavailable\n", host)
		return false
	}
	return true
}

// Only the test command's explicit exit 1 becomes a defect. Reserve 42 for
// this verdict on the wire so a failed shell, SSH or Docker setup cannot vote.
const inside = `mkdir /tmp/src && cd /tmp/src && tar -xf - && cat >/dev/null || exit 75
printf '\001' || exit 75
/bin/sh -ec "$1" </dev/null
case $? in 0) exit 0;; 1) exit 42;; *) exit 75;; esac`

func (c config) command(host string, deadline time.Time, name, cgRel, cgDir string) string {
	cgArgs := ""
	preamble := inside
	if cgRel != "" {
		preamble = `printf '\002' || exit 75
` + inside
		cgArgs = "--cgroup-parent=" + quote(cgRel) + " "

	}
	// An in-container deadline survives a disconnected SSH client. The host
	// also bounds Docker startup and removes the named container on interruption.
	// Lock the host inode before sampling again and hold it through container
	// cleanup. The host shell and its children retain the lock over SSH loss.
	// Slot one keeps the established lock path so single-slot hosts, older
	// wrappers and the isolated gate wrapper contend on the same inode as
	// before. Extra slots number sibling locks in the same runtime directory,
	// so both adapters and every project on one host account share one
	// capacity pool. The assignment takes the first free slot and rechecks
	// pressure and the image while holding it; only a full host is skipped.
	admit := fmt.Sprintf(`slots=%[1]d
base=%[2]s
if test -z "$base"; then base="/run/user/$(id -u)/mw-test.lock"; fi
dir=$(dirname "$base") || exit 76
if ! test -w "$dir"; then
  echo %[3]s >&2
  exit 76
fi
umask 077
if ! command -v flock >/dev/null 2>&1; then
  echo %[3]s >&2
  exit 76
fi
k=1
while test "$k" -le "$slots"; do
  if test "$k" -eq 1; then lock="$base"; else lock="$dir/mw-test-$k.lock"; fi
  exec 9>>"$lock" || exit 76
  flock -n -x -E 77 9 && break
  test "$?" -eq 77 || exit 76
  exec 9>&-
  k=$((k+1))
done
if test "$k" -gt "$slots"; then
  echo %[4]s >&2
  exit 77
fi
if ! timeout -s KILL 6 /bin/sh -c %[5]s; then
  echo %[6]s >&2
  exit 76
fi
available=$(awk '/^MemAvailable:/ {print $2}' /proc/meminfo) || exit 76
case "$available" in ''|*[!0-9]*) exit 76;; esac
if ! awk -v free="$available" -v limit=%[10]s 'BEGIN {
  unit=tolower(substr(limit,length(limit))); n=substr(limit,1,length(limit)-1)
  exit !(free >= n * (unit=="g" ? 1048576 : unit=="m" ? 1024 : 1))
}'; then
  echo 'Insufficient available host memory before launch' >&2; exit 80
fi
now=$(date +%%s%%3N) || exit 75
case "$now" in ''|*[!0-9]*) exit 75;; esac
left=$((%[8]d - now))
if ! test "$left" -gt %[9]d; then
  echo 'Test Runner budget ended before launch' >&2
  exit 75
fi
backstop=$((left + 2000))
budget=$(printf '%%d.%%03d' "$((backstop / 1000))" "$((backstop %% 1000))") || exit 75
echo %[7]s >&2
`, c.slots, quote(c.lock), quote("Skip "+host+": admission lock unavailable"), quote("Skip "+host+": Test Runner slot unavailable"),
		quote(c.probe(host)), quote("Skip "+host+": locked pressure or image check failed"),
		quote(fmt.Sprintf("Running on %s revision=%s image=%s", host, c.revision, c.image)), deadline.UnixMilli(), launchMargin.Milliseconds(), quote(c.memory))
	// Retain Docker state through inspection and hold the slot through removal.
	return admit + fmt.Sprintf(`exec python3 -I -c %[3]s %[13]d %[2]s %[14]s %[1]s run -i --name %[2]s --pull=never --init --no-healthcheck %[15]s--log-driver=none \
 --network=none --read-only --cap-drop=ALL --security-opt=no-new-privileges --user=65534:65534 --pids-limit=256 \
 --cpus=%[4]d --memory=%[5]s --memory-swap=%[5]s --ipc=none --tmpfs=/tmp:rw,exec,nosuid,nodev,mode=1777,size=%[6]s \
 --workdir=/tmp --env HOME=/tmp --env MW_REVISION=%[7]s --env MW_REUSED_SUITES=%[12]s --entrypoint=/bin/sh %[8]s \
 -c 'exec timeout -s KILL "$@"' sh %[9]s /bin/sh -c %[10]s sh %[11]s`,
		c.docker(host), name, quote(hostSupervisor), c.cpus, c.memory, c.scratch, c.revision, quote(c.image), `"$budget"`, quote(preamble), quote(c.script), quote(c.reused), deadline.UnixMilli(), quote(cgDir), cgArgs)
}

func (c config) execute(parent, ctx context.Context, host string, stdout, log io.Writer, deadline time.Time) int {
	// Never start a placement after cancellation or near the deadline.
	if ctx.Err() != nil || time.Until(deadline) < launchMargin {
		fmt.Fprintln(log, "Test Runner budget ended before launch on "+host)
		return retry
	}
	name := "mw-test-" + rand.Text()
	// Per-job memory containment, owned by this trusted adapter before any
	// untrusted process starts. Configured containment never falls back to
	// an unbounded run: setup on the delegated parent must succeed, or the
	// attempt is an infrastructure retry before launch.
	var cg *job.Cgroup
	var cgRel string
	if c.cgParent != "" {
		if host != "local" {
			// Skip this host and let the placement continue with the next
			// host in the list instead of failing the whole attempt: the
			// operator configured containment for the local test host, so a
			// remote host in front of it in -hosts is skipped, not a hard
			// retry.
			fmt.Fprintln(log, "Skip "+host+": cgroup containment runs on the local test host only; keep -cgroup-parent unset for remote hosts or run the adapter on the host itself")
			return hostSkipped
		}
		if _, err := job.CgroupRelative(c.cgParent); err != nil {
			fmt.Fprintln(log, "Skip "+host+": memory containment unavailable:", err)
			return retry
		}
		group, err := job.EnterCgroup(c.cgParent, name, c.cgLimit)
		if err != nil {
			fmt.Fprintln(log, "Skip "+host+": memory containment unavailable:", err)
			return retry
		}
		cg = group
		rel, relErr := job.CgroupRelative(cg.Path())
		if relErr != nil || rel == "" {
			cg.Release()
			if relErr == nil {
				relErr = fmt.Errorf("group %s resolves to the cgroup mount root; the container cannot join it by --cgroup-parent", cg.Path())
			}
			fmt.Fprintln(log, "Skip "+host+": memory containment unavailable:", relErr)
			return retry
		}
		cgRel = rel
	}
	var cgDir string
	if cg != nil {
		cgDir = cg.Path()
	}
	code := c.place(parent, ctx, host, stdout, log, deadline, name, cgRel, cgDir)
	if cg == nil {
		return code
	}
	// The kernel counter survives the runtime removing its nested scope.
	// Read it before removing our group, including after deadline cleanup.
	oom, oomErr := cg.OOMKills()
	if err := cg.Release(); err != nil {
		fmt.Fprintln(log, "cgroup cleanup failed", err)
		return retry
	}
	if parent.Err() != nil {
		return retry
	}
	if oomErr != nil {
		fmt.Fprintln(log, "cgroup memory.events unreadable; refusing to attribute this attempt:", oomErr)
		return retry
	}
	if oom > 0 {
		fmt.Fprintf(log, "Verified OOM: the job cgroup recorded %d kernel out-of-memory kill(s) in memory.events; no verdict\n", oom)
		return job.CgroupOOMExit
	}
	return code
}

func (c config) place(parent, ctx context.Context, host string, stdout, log io.Writer, deadline time.Time, name, cgRel, cgDir string) int {
	// The host stops execution at deadline. Collection and cleanup remain
	// bounded by the caller's cancellation and hard limit.
	collect, cancel := context.WithDeadline(parent, deadline.Add(5*time.Second))
	defer cancel()
	archive := exec.CommandContext(collect, "git", "--no-replace-objects", "archive", "--format=tar", c.revision)
	var archiveError strings.Builder
	archive.Stderr = &archiveError
	pipe, err := archive.StdoutPipe()
	if err != nil {
		fmt.Fprintln(log, err)
		return retry
	}
	if err = archive.Start(); err != nil {
		fmt.Fprintln(log, err)
		return retry
	}
	cmd := hostCommand(collect, host, c.command(host, deadline, name, cgRel, cgDir))
	cmd.Stdin, cmd.Stdout, cmd.Stderr = pipe, stdout, log
	cmd.Cancel = func() error { return cmd.Process.Signal(syscall.SIGTERM) }
	cmd.WaitDelay = 4 * time.Second
	err = cmd.Run()
	pipe.Close()
	archiveErr := archive.Wait()
	if collect.Err() != nil {
		return retry
	}
	if cmd.ProcessState != nil {
		switch code := cmd.ProcessState.ExitCode(); code {
		case hostSkipped, slotDeclined, memoryLow:
			return code
		case job.TestTimeoutExit, oomKilled:
			if archiveErr == nil {
				return code
			}
		}
	}
	// A late ordinary exit cannot attest either completion or expiry.
	if ctx.Err() != nil {
		fmt.Fprintln(log, "Test Runner interrupted", ctx.Err())
		return retry
	}
	if archiveErr != nil {
		fmt.Fprintln(log, "Archive transfer failed", archiveErr, archiveError.String())
		return retry
	}
	if err == nil {
		return 0
	}
	if cmd.ProcessState != nil && cmd.ProcessState.ExitCode() == 42 {
		return 1
	}
	fmt.Fprintln(log, "Test Runner interrupted", err)
	return retry
}
