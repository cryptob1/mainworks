# Run one test job on a local or remote Docker host

`mw-test` is an optional Test Runner command for a trusted Linux pilot. The Coordinator still owns the assignment and the result. Only this job can move to another host. Building, review, validation, merge and release use their existing commands.

## Set up a disposable trial

1. Build with `go build -o bin/mw-test ./cmd/mw-test`. Use the absolute executable path in the project's `TestRunner` field.
2. Preload the same Linux test image on every eligible Docker daemon. Pin the complete `repository@sha256:…` digest or the full local image ID `sha256:…`. The adapter never pulls images. Use an image without declared volumes, with dependencies already installed and with `/bin/sh`, `mkdir`, `tar`, `cat` and `timeout -s KILL` in PATH. Test as UID and GID 65534.
3. Use only machines approved to receive the repository contents. Verify SSH host keys and noninteractive access ahead of time. The Coordinator uses a temporary HOME and does not forward an SSH agent. Both the local host and ordinary SSH aliases such as `worker-east` use `docker`. The exact alias `worker-west` uses `sudo -n -u gy-compute -H docker -H unix:///run/user/1001/docker.sock`. Missing authorization makes that host unavailable.
4. Set the project time limit above the container deadline plus six seconds per placement probe and at least fifteen seconds for transport and cleanup. Finish outstanding work before editing project commands. Use a separate pilot project for comparison.

For a direct trial in a disposable checkout, set `IMAGE` to the pinned identifier and replace the executable path and test command as appropriate.

```sh
MW_REVISION="$(git rev-parse HEAD)" /absolute/path/bin/mw-test \
  -hosts worker-east,worker-west,local -image "$IMAGE" \
  -cpus 2 -memory 2g -scratch 1g -timeout 5m \
  -min-free-gib 10 -max-psi 20 -- 'node --test'
```

In the project command, write the pinned identifier literally and omit the `MW_REVISION` assignment. The Coordinator supplies the candidate commit. The argument after `--` is one trusted shell command.

## How placement works

The default host is `local`. The adapter probes the supplied list in order, recording available space on `/home` and Linux I/O pressure (`some avg10`, the percentage of time at least one task waited for I/O over the last ten seconds). By default it skips hosts below 10 GiB free or above 20% pressure. Unreachable machines, missing readings, missing images and images declaring volumes are also skipped. The first passing host receives the job. Free space on `/home` is a proxy and may differ from Docker's backing filesystem. This check makes no reservations across projects.

The adapter verifies that HEAD matches the full candidate ID. It pipes `git archive` of that ID into the container over standard input. Uncommitted files, Git metadata, credentials from the Coordinator environment and host mounts are excluded. Git archive honors `export-ignore` and `export-subst` and does not expand submodules. Use the adapter only when the archive includes all required test inputs. Never commit secrets or put credentials in command arguments.

The container has no external network, a read-only root filesystem, a 256-process limit and a bounded writable tmpfs under `/tmp`. Tests run in `/tmp/src` with HOME set to `/tmp`. Scratch space counts toward the memory limit. Docker must support the configured CPU and memory controls. Check cgroup support and Docker warnings on each host before relying on limits.

## Slot contention and installed runners

Each execution account shares one exclusive `flock` per configured slot across projects and both adapters. Set `MW_TEST_SLOTS=1` for a serial host. A host whose slots are all held yields immediately to the next configured host. Only a complete round in which every eligible host reported occupied slots starts a wait. The adapter then rechecks the ordered list after 250 ms, doubling to at most four seconds. Git, probes, admission and execution share one budget: the earlier of `-timeout` and the assignment deadline the Coordinator passes in `MW_TEST_DEADLINE_MS`, which reserves up to five seconds (or half of a shorter remaining limit) to collect the verdict and clean up before the hard stop. No placement starts after cancellation or within 200 ms of that deadline, and the host shell checks the remaining budget again under the lock. Pressure, free space and the pinned image are rechecked under the lock as before. Keep host clocks synchronized and install GNU `date` and `timeout` and util-linux `flock` with `-E` support on every host.

Factory shows an active all-busy wait as a capacity wait, not as running work. The Testing detail card has a separate Test Runner timing block with the slot wait, the execution time and a fixed safe reason, on phone and desktop widths. Short activity histories render inline so every entry is visible on a phone; longer histories keep their own scroller and say how many entries it holds. The Coordinator passes the private progress path only to a direct, operator-owned `mw-test` command outside the candidate repository, and stores it outside the candidate checkout and the job `HOME`. Custom runners and gate wrappers never receive that channel. They keep the existing exit 76 handling, and Factory shows their slot capacity as unknown. Both paths share the same retry budget: only the first all-busy report on an assignment is uncharged, and later reports count toward the retry limit that auto-parks the item after three. An interruption after a wait stays an infrastructure result. Output text is never permission to repeat a command.

To upgrade an installed runner, pause dispatch and drain running assignments. From a trusted V3 release, build both binaries outside the checkout with `go build -o /tmp/mw-test ./cmd/mw-test` and `go build -o /tmp/mw ./cmd/mw`, then install them at the existing operator-owned paths and restart every `mw loop` and the dashboard service. Never commit the built binaries. Keep existing SSH host keys, approved aliases, image pins, lock files, `MW_TEST_SLOTS` and project gates unchanged. An older `mw-test` still refuses immediately and reports no timing. Before resuming dispatch, run `go test ./cmd/mw-test -run 'TestSlotContention|TestFullHostRefuses|TestSingleSlotCompatibility'` and `go test ./internal/runner -run 'TestCoordinatorOneSlotRunsSerially|TestIsTrustedMWTest|TestCustomRunnerCannotSpoofSlot|TestNestedRouteClearsProgressAndTiming|TestTrustedAdapterSlotWaitParks'`. These tests use disposable locks and fake hosts and change no live host.

## Results and interruption

- Exit 0 means the test passed. An explicit test exit 1 reports a defect.
- Exit 78 is reserved for a confirmed execution timeout. The Coordinator also requires a private `MW_TEST_PROGRESS` receipt with `Cause` equal to `execution-timeout`, the exact `Revision`, a placement `Attempt` and an elapsed `Deadline` in Unix milliseconds. A bare exit, a progress timestamp, test output and a suite summary cannot establish expiry. Unfinished cases remain unjudged and provide no suite receipts. The ledger records `execution-timeout`, closes the automatic retry budget and releases the lane. Inspect the command and budget before authorizing a fresh isolated run through the usual parked-work recovery path.
- Exit 76 means every listed host still reported only occupied Test Runner slots (`MW_TEST_SLOTS`, default two) when the budget ended. Nothing ran. For the first such report the Coordinator waits one minute without charging an attempt, then counts further 76 reports toward the retry limit, which auto-parks the item after three. See [Per-host slot capacity](compute.md#per-host-slot-capacity).
- Exit 82 reports an increased kernel `oom_kill` count under `-cgroup-parent`. The Test Runner requires the matching private `oom` receipt for that candidate. It records an infrastructure retry with no verdict.
- Other test exits, cancellation, setup expiry, memory shortage, Docker-reported OOM, unavailable hosts and uncertain transport or cleanup return 75 for bounded infrastructure recovery. A possible launch ends placement. A disconnected job may still be running.

Install Python 3 with its standard library on each trusted Docker host. The operator account needs Docker `inspect` and `rm` access on the same endpoint as `run`. Upgrade the Coordinator and adapter together using the procedure above. Keep the project deadline above the adapter budget with the documented transport and cleanup margin. The outer deadline remains a hard stop. Losing the supervisor before it can attest the cause leaves the attempt unjudged.

Under the slot lock, the adapter checks Linux `MemAvailable` against the requested memory. This reading cannot reserve RAM. Keep the Docker CPU, memory, swap, PID and scratch limits enabled. Verify cgroup enforcement on every worker. The host watches the absolute deadline after the trusted archive preamble, checks Docker state before forced removal of a running container, and checks `OOMKilled` on exit before forced removal. A job-specific OOM event takes precedence over elapsed time. Missing or ambiguous state cannot certify a timeout. The image still enforces its own deadline on disconnect. Check for leftover `mw-test-` containers after a daemon or host outage.

Exercise the offline paths with `go test ./cmd/mw-test -run 'TestHostTerminationEvidence|TestVerdicts|TestSlotContention'` and `go test ./internal/runner -run 'TestExecutionDeadlineLedger|TestCoordinatorDeadlineLatencyTimeout|TestCustomRunnerCannotSpoofSlot|TestTrustedAdapterSlotWaitParks'` with disposable PostgreSQL available for the ledger tests. Keep the full verification gate unchanged.

Run `go test -race ./cmd/mw-test` for real Git and tar tests using simulated Docker and SSH. These tests do not establish that a particular daemon enforces limits or that a fleet improves throughput.

## Let the V3 candidate gate use approved Docker workers

The V3 candidate gate (`scripts/v3-candidate-gate.ts`, see `v3-candidate-gate.md`) is not `mw-test`. It runs the installed release trial from the operator's `ScenarioProducer`. By default the whole trial runs on the producer machine. The gate never reads `mw-test` `-hosts` lists, `MW_FLEET` (the dashboard telemetry list read by `v3/internal/fleet`), the Mainworks `hosts.json` registry, candidate files or secrets to find workers. Only the trusted producer script names workers, with `MW_CANDIDATE_HOSTS`. The gate passes those aliases as the trial's `remote.hosts`, so the existing Docker shard and E2E case execution over SSH runs there. It adds no scheduler, transport or dependency.

### Operator setup

1. Choose machines approved to receive the repository contents. The trial sends its image through the shim when a worker lacks it.
2. Use the existing host shim, `mainworks-host-shim`. Its script is `src/host-shim-script.ts` and its verb checks are in `src/host-shim.ts`. Install or refresh it with `mainworks host add YOU@HOST` (`src/cli/hosts.ts`), or on a host with no SSH login run the script from `mainworks host prepare` once with sudo. Either creates the unprivileged `gy-compute` account with rootless Docker and writes the producer key into `~gy-compute/.ssh/authorized_keys` as a `restrict,command=` line that runs only `mainworks-host-shim`. The gate needs no `hosts.json` entry and changes neither the key line nor the shim. As an administrator on the worker, check that every key line in that file starts with `restrict,command=` and names `mainworks-host-shim`.
3. In the producer account's `~/.ssh/config`, add one protected alias per worker:

```
Host worker-east-compute
    HostName worker-east
    User gy-compute
    BatchMode yes
    StrictHostKeyChecking yes
```

4. Preconfigure the worker's host key. Copy `/etc/ssh/ssh_host_ed25519_key.pub` from the worker over a trusted channel and add it as `worker-east <key>` to the producer's `~/.ssh/known_hosts`. Add the same line to the `known_hosts` beside `hosts.json` in the Mainworks machine directory (`ownerMachineDirectory` in `src/hosts.ts`, or `MAINWORKS_CLUSTER_HOME` when set). Trial probes pass that file with `StrictHostKeyChecking=accept-new`, so a preloaded key means nothing is accepted on first use. Check with `ssh-keygen -F worker-east`.
5. Check the alias with `ssh -G worker-east-compute | grep -E '^(user|hostname|batchmode|stricthostkeychecking) '`. It must print `user gy-compute`, the worker host name, `batchmode yes` and `stricthostkeychecking true`.
6. Probe each alias through the shim with `ssh -o BatchMode=yes worker-east-compute probe`. The shim answers from the `probe)` branch of `src/host-shim-script.ts`, the reading `probeHost` in `src/hosts.ts` parses. A valid reading exits 0 and prints `shim` with a 64-character hex digest, a `verbs` line including `probe:3` and `run-shard:6`, `user` with a nonzero UID and no `docker` group, and `cores`, `load`, `runs` and `compose` lines. `mainworks-no-docker` or `docker-hung` means Docker is not answering. A refusal or nonzero exit means the alias is not ready. Never run `ssh … true`, `docker ps` or any other command against a shim-only host. The shim refuses them, so the refusal says nothing about the worker.
7. Write the list literally in the producer's candidate branch, separated by spaces:

```sh
if [ "$MW_ENVIRONMENT" = candidate ]; then
    (cd /opt/mainworks && MW_CANDIDATE_HOSTS='worker-east-compute' node --disable-sigusr1 --import tsx scripts/v3-candidate-gate.ts "$verified_sha") || exit $?
fi
```

Keep `--disable-sigusr1` in this command, so SIGUSR1 never starts the gate's inspector. See [Node SIGUSR1 inspector activation](testing.md#node-sigusr1-inspector-activation).

Each entry must start with a letter or digit, contain only letters, digits, `.`, `_` and `-`, have at most 63 characters and appear once. Options such as `-oProxyCommand=…`, `user@host`, ports, URLs, paths, commas, tabs, `..` and the names `local` and `localhost` are refused. One invalid entry makes the installed command exit 75 before it creates a checkout or starts any trial. Put the user in the SSH alias, never in the list. Never build the list from a command, a candidate file or a secret.

### Restricted compute SSH on port 2222

On Linux workers where Tailscale SSH handles port 22, `host prepare` installs **mainworks-sshd.service** as the sole owner of TCP 2222, using `/etc/ssh/sshd_mainworks_config`. Substitute the configured compute port throughout. Add `Port 2222` to the producer alias above and pin `[worker-east]:2222` in both known-hosts files using the independently verified host key. Check `ssh-keygen -F '[worker-east]:2222'` and `ssh -G worker-east-compute` before connecting.

`useradd` can leave the password locked. Without PAM, sshd can reject that account before checking its public key. The isolated daemon uses `UsePAM yes` for the system sshd account and session checks. Only public keys authenticate. Password and keyboard-interactive login stay off. Expiry and other PAM access restrictions still apply. Never unlock the account, set a password, bypass PAM policy or remove the per-key `restrict,command=` shim. A host without PAM-enabled OpenSSH and a working `/etc/pam.d/sshd` policy is unsupported. Keep it out of the approved list.

**Upgrade**

1. Drain the worker and keep a separate administrative console available. Record the current compute unit enablement and save its unit and config in a root-only backup. Inspect `sudo ss -ltnp 'sport = :2222'`, `systemctl show -p MainPID mainworks-sshd.service` and `systemctl list-unit-files --type=service` for competing boot units. Check `systemctl cat` for each suspected unit, including failed or restarting legacy daemons.
2. On a port ownership conflict, match the PID to its unit and verify its executable, config, port and allowed users. Have the administrator disable and stop only a confirmed obsolete compute-only unit, including any activating socket. Leave general SSH and Tailscale SSH running. If ownership is uncertain or general SSH uses the port, stop the migration and resolve the allocation with the owner. Do not leave two compute units enabled for the same port.
3. Generate a fresh `mainworks host prepare` script from the trusted release with the existing producer identity. Review and run it with sudo on the worker for both new and existing installations. A helper-only refresh does not replace the daemon config. Preparation checks the candidate with `sshd -t` and `sshd -T`, enables and restarts the authoritative unit and verifies listener ownership. Check that all authorized keys still force their respective restricted shims.

**Read-only verification after reboot**

On the worker console, check `systemctl is-enabled mainworks-sshd.service`, `systemctl is-active mainworks-sshd.service` and repeat the PID and socket checks above. Every listener on 2222 must belong to the unit's nonzero MainPID. Inspect `sudo sshd -T -f /etc/ssh/sshd_mainworks_config` for `Port 2222`, `UsePAM yes`, `PubkeyAuthentication yes`, `AuthenticationMethods publickey`, `PasswordAuthentication no`, `KbdInteractiveAuthentication no` and `AllowUsers gy-compute`. OpenSSH may print directive names in lowercase. The username must match exactly. Check `journalctl -b -u mainworks-sshd.service` locally for bind failures or account denials.

From the producer account, run `ssh -o BatchMode=yes -o StrictHostKeyChecking=yes -o ControlPath=none worker-east-compute probe`. Require exit 0 and the shim, user and Docker readings in step 6 before restoring the alias to `MW_CANDIDATE_HOSTS`. A passing candidate can have fallen back to local execution. Keep the same validation gates throughout.

**Daemon rollback**

Drain and remove the alias from the producer list. Restore the saved compute config and unit, validate with `sudo sshd -t -f /etc/ssh/sshd_mainworks_config`, reload systemd and restore the previous enablement and running state of the single selected compute service. For a new install with no previous service, disable and stop only `mainworks-sshd.service` and remove its generated unit and config before reloading systemd. Leave credentials, host keys and general SSH unchanged. An older config may again refuse a locked account. Keep that worker out of rotation until the probe succeeds.

Run the offline installation and security fixtures with `node --import tsx --test tests/hosts-compute-sshd.test.ts tests/host-prepare-tailscale-ssh.test.ts tests/host-security.test.ts` from the repository root.

### Local fallback

An unset or blank `MW_CANDIDATE_HOSTS` keeps the whole trial on the producer machine. The gate passes an empty host list and a host reader that answers no host. The trial's E2E compute-lane lookup may still see names from `hosts.json`, but it reads them through that reader, so no machine receives a probe, shard or case. With hosts configured, the gate passes exactly those aliases and a reader that probes only them. Any other name the trial asks about is reported away without contact. A named host that is unreachable, busy, too hot, overloaded or dropped mid-run hands its shards and cases back to the producer machine. The verdict rules do not change. Every required case must still run and pass, protected cases still stop the gate and the candidate revision is still checked.

### Verification

In the Mainworks checkout run `node --disable-sigusr1 --import tsx --test tests/v3-candidate-gate.test.ts`, `npm run typecheck` and `npm run build`. The tests cover the default path, configured aliases, the reader refusing ambient names through `computeLaneHosts`, malformed lists, the installed command's exit 75 and failing trials. One test drives the real `runMergeTrial` with `MW_FLEET` and a host registry set, unset and configured, and checks the hosts consulted and dispatched to. `tests/merge-trial-counts-remote-proofs.test.ts` shows a shard dispatched to a named host through the shim. Then probe each alias as above and run the producer once on a known candidate. The gate prints `Candidate gate passed` with the commit and cases, and the producer continues to the observer.

### Rollback

Remove the `MW_CANDIDATE_HOSTS=…` assignment from the producer script or set it to an empty string. The next run stays on the producer machine. Nothing else needs undoing. Leave the alias, host key and shim in place for other users. To retire a worker, delete its alias block and its `restrict,command=` line in `~gy-compute/.ssh/authorized_keys`. Trial containers are removed when their trial ends. After a worker outage, check for leftovers as an administrator on the worker console, never through the shim alias.

## Reuse trusted Go compiler layers

`v3/docker/go-test.Dockerfile` builds a fast Test Runner image for the V3 dashboard and guide Go tests. It runs through the unchanged `mw-test` adapter. It is a subset: keep every existing protected gate, history check and release requirement.

The BuildKit stages use the pinned Go base from `mainworks.trial.Dockerfile`. The first stage copies only `v3/go.mod` and `v3/go.sum` and downloads modules, so BuildKit reuses that layer until either file changes. The second stage copies `v3` to `/tmp/src/v3` and runs `go build ./...` to seed the compiler cache. The build never runs tests. The final stage keeps the module cache, the compiler cache seed at `/opt/mw-go/seed`, copies of `go.mod` and `go.sum` and the `mw-go-test` command. It has no source checkout, Git metadata, credentials or declared volumes and runs as UID and GID 65534.

Only the operator builds the image, from a clean checkout of a trusted released main commit. `RELEASE` is that full commit ID.

```sh
git -C /path/to/trusted/clone fetch origin
git -C /path/to/trusted/clone merge-base --is-ancestor "$RELEASE" origin/main
git -C /path/to/trusted/clone worktree add --detach /tmp/mw-go-test-build "$RELEASE"
cd /tmp/mw-go-test-build
test -z "$(git status --porcelain --ignored)"
DOCKER_BUILDKIT=1 docker build -f v3/docker/go-test.Dockerfile \
  --iidfile /tmp/mw-go-test.iid -t "mw-go-test:$RELEASE" .
IMAGE="$(cat /tmp/mw-go-test.iid)"
```

The context is the repository root. `v3/docker/go-test.Dockerfile.dockerignore` limits it to `v3` and excludes environment files, keys, `v3/bin` and `v3/.local`.

The final stage copies `go.mod` and `go.sum` with mode `0444`, so UID 65534 can read them even if the trusted checkout was created under a private umask such as `077`. Before distributing, smoke test from the build worktree that the image user can read both files and that they match the release. Both commands must succeed silently. A failure means every candidate would exit 75 as a dependency mismatch, so do not distribute that image.

```sh
docker run --rm --network none --read-only --user 65534:65534 --entrypoint cat "$IMAGE" /opt/mw-go/go.mod | cmp - v3/go.mod
docker run --rm --network none --read-only --user 65534:65534 --entrypoint cat "$IMAGE" /opt/mw-go/go.sum | cmp - v3/go.sum
```

Preload the image by its full ID on every eligible daemon. The adapter never pulls it.

```sh
docker save "$IMAGE" | ssh worker-east docker load
docker save "$IMAGE" | ssh worker-west sudo -n -u gy-compute -H docker -H unix:///run/user/1001/docker.sock load
ssh worker-east docker image inspect --format '{{.Id}}' "$IMAGE"
```

Each host must report the same full ID. A host that reports another ID, for example under a different image store, cannot use this pin. Leave it out of `-hosts`.

Run from a disposable checkout of the candidate, locally or over SSH.

```sh
MW_REVISION="$(git rev-parse HEAD)" /absolute/path/bin/mw-test \
  -hosts local -image "$IMAGE" -cpus 2 -memory 4g -scratch 2g -timeout 10m -- mw-go-test
```

Use `-hosts worker-east,worker-west,local` for SSH placement. In the project `TestRunner`, write the full ID literally. `mw-go-test` requires UID and GID 65534, checks that the candidate `go.mod` and `go.sum` equal the image copies, copies the seed to a fresh `/tmp/mw-go-cache` and runs `go test -count=1 -mod=readonly ./internal/dashboard ./internal/guide` in `/tmp/src/v3` with `GOPROXY=off`. The adapter supplies no network and a read-only root. The test exit status passes through, so a failing test or a candidate compile error reports a defect. A missing candidate, a dependency mismatch or an unusable seed exits 75 for retry.

### Cache trust and invalidation

- Later runs trust the seed. Never build the image from a candidate, a Builder checkout or a dirty tree. Builders receive no Docker access.
- Go keys compiler outputs by source content, toolchain, settings and directory. Changed candidate packages recompile in the private copy. Unchanged packages reuse the seed. `-count=1` disables cached test results. Nothing is written back to the image.
- The seed only matches candidates at `/tmp/src/v3` with the image's Go settings.
- A candidate that changes `go.mod` or `go.sum` exits 75. Build a new image after that change is released and replace the pin. Rebuild after releases for speed. An older image stays correct but compiles more.
- Updating the Go base requires the same digest in both Dockerfiles. `go test ./cmd/mw-test` enforces the match.
- Remove retired images by ID on each host. Run `docker builder prune` to drop BuildKit layers you no longer trust.

### Limitations

This path covers only two packages. It does not run `go vet`, `-race`, Node, Chromium or PostgreSQL. Database-backed cases skip because the container cannot reach a database. Size scratch and memory for the seed plus new compiler output. Measure the seed with `docker run --rm --entrypoint du "$IMAGE" -sh /opt/mw-go/seed`. Exhausting tmpfs during the test exits 1 and reads as a defect.

`go test ./cmd/mw-test` checks the pinned base, stage layout, context filter and command without Docker. On a Docker host, `docker image inspect --format '{{json .Config.Volumes}} {{.Config.User}}' "$IMAGE"` must print `null 65534:65534`.

Hostnames in the examples are placeholders. If one SSH host uses the
gy-compute account and its rootless Docker socket at UID 1001, add
`-rootless-host worker-west` to the mw-test command, substituting its SSH
alias. Other hosts use their default Docker endpoint. Before upgrading a
host that relied on built-in share limits, copy its existing limits to
`~/.mainworks/shares.json` under the compute account. The two examples in
`deploy/shares/` use anonymous hostnames. Keep site-specific copies outside Git.

### Worker storage and image reuse

Source `v3/scripts/worker-scratch` from the trusted Bash wrapper and call
`worker_scratch "$root" || exit 76` before accepting input. Use a private
scratch parent per installation and keep descriptor 6 open for the job.
The helper sets `work`, cleans it on exit and reclaims abandoned job
directories when their PID is gone and the directory lock is free. Below
32 GiB free, return busy so dispatch can try another eligible worker.

Upgrade the [candidate worker](candidate-worker.md) and the remote host
helper to use `receive-image:5`. Older helpers still receive full archives.
An installed catalog uses its release manifest for identity. The known Go
toolchain recipe also keys on the base image ID, module and ignore files.
Other Dockerfiles keep their checkout-specific behavior.

For warm images, the helper advertises cached OCI blobs, checks each reused
digest and verifies the loaded image ID. The transfer cache has a 3 GiB
limit per installation. Inventory drops blobs idle for a day or when the
disk reserve needs room. Docker's own layer store is separate. Cleanup
protects active runs and shared tags, keeps recent images and ages out
older owned warm tags beyond the newest eight across families.

On the worker's admin console, select the compute user's Docker socket.
Compare `df -h`, `docker system df -v` and `docker buildx du` before
removing retired images. Shared layers count toward multiple image sizes.
Check running jobs, pins and rollback needs before removing individual tags.

A worker also checks for old warm images and transfer blobs when preparing
a cached image, once per hour of activity. It skips a busy transfer cache.
Idle workers do this on their next run. A failed warm image commit triggers
cleanup of the temporary tag even if Docker reported an error after writing it.

The local low-disk cleanup can reclaim generated Go toolchain images labeled
`org.mainworks.cache=go-toolchain-v1`. It runs when heavy jobs are idle
and preserves container references and protected images. Older unlabeled
repository images still need operator inspection.

On a local host with a delegated cgroup v2 subtree, add `-cgroup-parent /sys/fs/cgroup/mw-test` to bind each job to its own cgroup group and verify out-of-memory kills from the kernel counter instead of exit codes or text. See [per-job cgroup memory containment](compute.md#per-job-cgroup-memory-containment).

## Git history for the self-hosted full suite

Some checks inspect the commit that changed a file and its parent. Sending only
first-parent commits and the tips of merged branches loses that evidence.
For a trusted worker approved to receive **history**, install the same reviewed
`v3/scripts/mw-history` outside both checkouts. Use it only on the trusted
sides of the existing transfer, before running a candidate in isolation.

Run `mw-history pack "$MW_REVISION" "$MW_BASE"` in the Coordinator's complete
bare repository. Send stdout over the existing authenticated channel to
`mw-history unpack "$MW_REVISION" "$MW_BASE"` in a new empty worker directory.
Take both IDs from the assignment. Require both commands to succeed. A failed
transfer or an unsupported window means no test verdict. Discard the partial
checkout and use a complete local checkout if available before starting tests.

The self-hosted selector needs up to 1,000 matching first-parent merges. The
packet includes side branches down to the same cutoff, marking only the actual
boundary commits as shallow. The limits are 300–2,000 first-parent steps,
16,000 commits and 128 boundary commits. The base must be among the first 65
first-parent commits. Checks requiring older history still run locally.
The receiver verifies reachability, the expected count, cutoff, checkout and
base lockfile. These checks do not replace the Test Runner or its evidence.

### Offline slow-tick proof

The operator must install the reviewed `mw-history` on both ends before
dispatching the full suite. Following the #6258 transport procedure, include
the sanitized main ancestor `e9ee131bd60bc65672c075528ccf1f2d9d59f2d1`
with tree `5d92580c88c29e5f30c98889510d590e5f4c1dc1` in the normal pack.
The sender checks ancestry against the assigned base. Outside the window
this adds one shallow commit with its complete tree, within the same limits.
Keep the pins in the installed script. Never accept a candidate fixture list,
restore pre-cleanup history or give the offline worker remote access.

With the usual dependencies installed and `SHARD` unset, run this diagnostic
in the isolated unpacked checkout from the repository root.

```sh
node --import tsx tests/helpers/run-tests.ts --file-timeout 1100000 tests/slow-tick-repeat-receipt.test.ts
```

Retain the output showing the sanitized commit and tree, twenty consecutive
passes, twenty zero exits, zero skips and the log digests. Require the source
and altered-log negatives to pass too. The default 300000 ms targeted run
defers the integration case. Leave gate budgets unchanged. Historical GY-1907
receipts and the #6293 failed-attempt binding remain separate evidence.
