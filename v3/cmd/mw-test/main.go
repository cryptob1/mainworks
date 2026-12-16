// mw-test executes a Test Runner assignment on one trusted Docker host.
package main

import (
	"context"
	"crypto/rand"
	"flag"
	"fmt"
	"io"
	"math"
	"os"
	"os/exec"
	"regexp"
	"strings"
	"time"
)

const (
	retry         = 75
	hostSkipped   = 76
	admissionLock = ""
)

var (
	hostName   = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9._-]*$`)
	imageID    = regexp.MustCompile(`^([a-z0-9][a-z0-9./:_-]*@)?sha256:[0-9a-f]{64}$`)
	revisionID = regexp.MustCompile(`^[0-9a-f]{40}([0-9a-f]{24})?$`)
	size       = regexp.MustCompile(`^[1-9][0-9]*[kKmMgG]$`)
)

type config struct {
	image, memory, scratch, revision, script, lock string
	cpus, minFree, maxPSI                          int
	timeout                                        time.Duration
}

func main() {
	os.Exit(run(os.Args[1:], os.Getenv("MW_REVISION"), os.Stdout, os.Stderr, admissionLock))
}

func run(args []string, revision string, stdout, log io.Writer, lock string) int {
	c := config{lock: lock}
	f := flag.NewFlagSet("mw-test", flag.ContinueOnError)
	f.SetOutput(log)
	hosts := f.String("hosts", "local", "ordered comma-separated SSH aliases or local")
	f.StringVar(&c.image, "image", "", "preloaded image@sha256:digest or sha256:imageID")
	f.IntVar(&c.cpus, "cpus", 2, "CPU limit")
	f.StringVar(&c.memory, "memory", "2g", "memory limit including tmpfs")
	f.StringVar(&c.scratch, "scratch", "1g", "tmpfs limit")
	f.DurationVar(&c.timeout, "timeout", 5*time.Minute, "container deadline")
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
	head, err := exec.Command("git", "rev-parse", "--verify", "HEAD").Output()
	if err != nil || strings.TrimSpace(string(head)) != revision {
		fmt.Fprintln(log, "Checkout HEAD differs from MW_REVISION")
		return retry
	}
	for _, host := range strings.Split(*hosts, ",") {
		if !hostName.MatchString(host) {
			fmt.Fprintln(log, "Invalid host alias")
			return retry
		}
		if !c.ready(host, log) {
			continue
		}
		code := c.execute(host, stdout, log)
		// Only an explicit refusal before launch permits host fallback.
		if code != hostSkipped {
			return code
		}
	}
	fmt.Fprintln(log, "No eligible Test Runner host")
	return retry
}

func quote(s string) string { return "'" + strings.ReplaceAll(s, "'", "'\\''") + "'" }

func hostCommand(ctx context.Context, host, script string) *exec.Cmd {
	if host == "local" {
		return exec.CommandContext(ctx, "/bin/sh", "-c", script)
	}
	return exec.CommandContext(ctx, "ssh", "-T", "-oBatchMode=yes", "-oConnectTimeout=3", "-oServerAliveInterval=5", "-oServerAliveCountMax=2", "--", host, "/bin/sh -c "+quote(script))
}

func docker(host string) string {
	if host == "vish-msi" {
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
`, docker(host), quote(c.image), c.minFree, c.maxPSI)
}

func (c config) ready(host string, log io.Writer) bool {
	ctx, cancel := context.WithTimeout(context.Background(), 6*time.Second)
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

func (c config) command(host string) string {
	name := "mw-test-" + rand.Text()
	seconds := int(math.Ceil(c.timeout.Seconds()))
	// An in-container deadline survives a disconnected SSH client. The host
	// also bounds Docker startup and removes the named container on interruption.
	// Lock the host inode before sampling again and hold it through container
	// cleanup. The host shell and its children retain the lock over SSH loss.
	admit := fmt.Sprintf(`lock=%[1]s
if test -z "$lock"; then lock="/run/user/$(id -u)/mw-test.lock"; fi
if ! test -w "$(dirname "$lock")"; then
  echo %[2]s >&2
  exit 76
fi
umask 077
exec 9>>"$lock"
if ! flock -n -x 9; then
  echo %[3]s >&2
  exit 76
fi
if ! timeout -s KILL 6 /bin/sh -c %[4]s; then
  echo %[5]s >&2
  exit 76
fi
echo %[6]s >&2
`, quote(c.lock), quote("Skip "+host+": admission lock unavailable"), quote("Skip "+host+": Test Runner slot unavailable"),
		quote(c.probe(host)), quote("Skip "+host+": locked pressure or image check failed"),
		quote(fmt.Sprintf("Running on %s revision=%s image=%s", host, c.revision, c.image)))
	return admit + fmt.Sprintf(`trap 'timeout -s KILL 3 %[1]s rm --force %[2]s >/dev/null 2>&1 || true' EXIT
trap 'exit 75' HUP INT TERM
timeout -s KILL %[3]d %[1]s run --rm -i --name %[2]s --pull=never --init --no-healthcheck --log-driver=none \
 --network=none --read-only --cap-drop=ALL --security-opt=no-new-privileges --user=65534:65534 --pids-limit=256 \
 --cpus=%[4]d --memory=%[5]s --memory-swap=%[5]s --ipc=none --tmpfs=/tmp:rw,exec,nosuid,nodev,mode=1777,size=%[6]s \
 --workdir=/tmp --env HOME=/tmp --env MW_REVISION=%[7]s --entrypoint=/bin/sh %[8]s \
 -c 'exec timeout -s KILL "$@"' sh %[9]d /bin/sh -c %[10]s sh %[11]s
case $? in 0) exit 0;; 42) exit 42;; *) exit 75;; esac`,
		docker(host), name, seconds+5, c.cpus, c.memory, c.scratch, c.revision, quote(c.image), seconds, quote(inside), quote(c.script))
}

func (c config) execute(host string, stdout, log io.Writer) int {
	ctx, cancel := context.WithTimeout(context.Background(), c.timeout+15*time.Second)
	defer cancel()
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
	cmd := hostCommand(ctx, host, c.command(host))
	cmd.Stdin, cmd.Stdout, cmd.Stderr = pipe, stdout, log
	cmd.WaitDelay = time.Second
	err = cmd.Run()
	pipe.Close()
	archiveErr := archive.Wait()
	if cmd.ProcessState != nil && cmd.ProcessState.ExitCode() == hostSkipped {
		return hostSkipped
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
