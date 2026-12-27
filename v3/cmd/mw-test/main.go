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
	"regexp"
	"strconv"
	"strings"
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
)

// launchMargin is the least remaining budget in which a new placement may
// start. Nothing launches closer to the deadline than this.
const launchMargin = 200 * time.Millisecond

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
	deadline := start.Add(c.timeout)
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
			report()
			code := c.execute(ctx, host, stdout, log, deadline)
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
			other = other || code == hostSkipped
		}
		if other {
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
/bin/sh -ec "$1" </dev/null
case $? in 0) exit 0;; 1) exit 42;; *) exit 75;; esac`

func (c config) command(host string, deadline time.Time) string {
	name := "mw-test-" + rand.Text()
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
now=$(date +%%s%%3N) || exit 75
case "$now" in ''|*[!0-9]*) exit 75;; esac
left=$((%[8]d - now))
if ! test "$left" -gt %[9]d; then
  echo 'Test Runner budget ended before launch' >&2
  exit 75
fi
budget=$(printf '%%d.%%03d' "$((left / 1000))" "$((left %% 1000))") || exit 75
echo %[7]s >&2
`, c.slots, quote(c.lock), quote("Skip "+host+": admission lock unavailable"), quote("Skip "+host+": Test Runner slot unavailable"),
		quote(c.probe(host)), quote("Skip "+host+": locked pressure or image check failed"),
		quote(fmt.Sprintf("Running on %s revision=%s image=%s", host, c.revision, c.image)), deadline.UnixMilli(), launchMargin.Milliseconds())
	return admit + fmt.Sprintf(`trap 'timeout -s KILL 3 %[1]s rm --force %[2]s >/dev/null 2>&1 || true' EXIT
trap 'exit 75' HUP INT TERM
timeout -s KILL %[3]s %[1]s run --rm -i --name %[2]s --pull=never --init --no-healthcheck --log-driver=none \
 --network=none --read-only --cap-drop=ALL --security-opt=no-new-privileges --user=65534:65534 --pids-limit=256 \
 --cpus=%[4]d --memory=%[5]s --memory-swap=%[5]s --ipc=none --tmpfs=/tmp:rw,exec,nosuid,nodev,mode=1777,size=%[6]s \
 --workdir=/tmp --env HOME=/tmp --env MW_REVISION=%[7]s --env MW_REUSED_SUITES=%[12]s --entrypoint=/bin/sh %[8]s \
 -c 'exec timeout -s KILL "$@"' sh %[9]s /bin/sh -c %[10]s sh %[11]s
case $? in 0) exit 0;; 42) exit 42;; *) exit 75;; esac`,
		c.docker(host), name, `"$budget"`, c.cpus, c.memory, c.scratch, c.revision, quote(c.image), `"$budget"`, quote(inside), quote(c.script), quote(c.reused))
}

func (c config) execute(ctx context.Context, host string, stdout, log io.Writer, deadline time.Time) int {
	// Never start a placement after cancellation or near the deadline.
	if ctx.Err() != nil || time.Until(deadline) < launchMargin {
		fmt.Fprintln(log, "Test Runner budget ended before launch on "+host)
		return retry
	}
	archive := exec.CommandContext(ctx, "git", "--no-replace-objects", "archive", "--format=tar", c.revision)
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
	cmd := hostCommand(ctx, host, c.command(host, deadline))
	cmd.Stdin, cmd.Stdout, cmd.Stderr = pipe, stdout, log
	cmd.WaitDelay = time.Second
	err = cmd.Run()
	pipe.Close()
	archiveErr := archive.Wait()
	if cmd.ProcessState != nil {
		switch code := cmd.ProcessState.ExitCode(); code {
		case hostSkipped, slotDeclined:
			return code
		}
	}
	// A cancelled or expired assignment is an interruption, never a verdict.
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
