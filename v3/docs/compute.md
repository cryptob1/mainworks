## Compute management

### Offloading bound Preflight and PostMerge checks

Unset `MW_SNAPSHOT_WORKER` keeps local execution. Set it on every dispatch
process to the trusted worker's lowercase 32-character `/etc/machine-id`.
An empty, invalid or local identity refuses placement. Both checks move
together. TestRunner, publication, deployment and project bindings stay intact.

Use a dedicated Linux worker with a unique machine ID, synchronized clock,
Git, a private `/var/tmp/mw-snapshot` with at least 32 GiB free, a writable
user runtime directory and a delegated cgroup v2 parent
(`MW_SNAPSHOT_CGROUP_PARENT`, defaulting to `/sys/fs/cgroup/mw-snapshot`) with
`memory`, `cpu` and `pids` enabled in the empty parent's `cgroup.subtree_control`,
`cgroup.kill` and `clone3` `CLONE_INTO_CGROUP` placement. By the Linux cgroup v2
common-ancestor rule, `mw snapshot-worker` itself must run inside a sibling leaf
under that delegated parent; running directly from an `sshd` session scope
outside the delegation fails closed before launching any check. Each
check runs under a fixed 8 GiB cgroup memory limit (never raised automatically).
One outer slot serializes snapshots. Admission requires at least 32 GiB free on
`/var/tmp/mw-snapshot`, `/proc/pressure/io` `some avg10` at most 20 percent,
`MemAvailable` at least 8 GiB and `/proc/pressure/memory` `full avg10` below
1 percent; unsuitable or unreadable readings refuse placement with no verdict
and no local fallback. Before enabling placement, complete offline memory and
shard sizing for the actual bound Preflight and PostMerge suites (including
inline browser sandboxes and parallel shards) within the 8 GiB limit.
Preserve the original offline sandbox, browser, full suite, nested slot locks
and all immutable dependencies at their reviewed absolute paths. Only approve
scripts that isolate candidate code and classify setup failures separately from
exit 1. Set `MW_TEST_SLOTS` (1-16) and optional `MW_DOCTOR` (absolute path) in
the worker's operator-owned forced-command environment, never on the wire.
Expose the Coordinator's complete bare repository read-only at
`/srv/mainworks/snapshot.git` (for example a `ro,nosuid,nodev,noexec` NFSv4 or
SSHFS mount) so `refs/mw/submissions/<sha>` created right before Preflight and
`refs/mw/candidates/<sha>` / `refs/heads/main` for PostMerge are live. The
exposed `/srv/mainworks/snapshot.git` directory (or an operator-owned bare
mirror at that path) must be owned by the worker execution account's UID (for
example via matching UID/NFSv4 ID mapping, SSHFS `uid=` mapping or a local
mirror owned by the worker account), because Git runs with
`GIT_CONFIG_NOSYSTEM=1` and `GIT_CONFIG_GLOBAL=/dev/null` and refuses
foreign-owned repositories (`safe.directory` is intentionally not injected).
Before checkout, worker admission verifies that `/srv/mainworks/snapshot.git`
is owned by the worker's effective UID; on mismatch it fails closed with a
`retry` receipt (no verdict consumed) and an explicit `ownership mismatch`
diagnostic naming both UIDs. A
one-time clone or `main`-only mirror cannot work; if using a separate bare
mirror, sync `refs/heads/main`, `refs/mw/submissions/*` and
`refs/mw/candidates/*` via a trusted operator-owned channel before dispatch
with no credentials or candidate-controlled fetch destinations in checks. A
missing revision or base history fails closed with a retry receipt and reason.
Keep the reviewed project policy digest in `/etc/mainworks/snapshot/policy`
and the exact decoded script bytes in `preflight` and `post-merge` there.
Protect these files and all adapters against writes by the execution account.

Pin the worker host key, dedicated identity and destination for `mw-snapshot`
in operator-owned `/etc/mainworks/snapshot-ssh.conf`. Restrict that key to
a forced command with forwarding and PTY disabled that starts the installed
`mw snapshot-worker` inside a sibling leaf of the delegated parent. For a
systemd user-slice layout (no root helper in SSH), enable lingering
(`loginctl enable-linger <user>`), delegate `cpu io memory pids` to
`user@.service` (`Delegate=cpu io memory pids`), configure a user slice
`mw-snapshot.slice` with `MemoryAccounting=yes`, `CPUAccounting=yes` and
`TasksAccounting=yes`, set `XDG_RUNTIME_DIR=/run/user/<uid>` and
`MW_SNAPSHOT_CGROUP_PARENT=/sys/fs/cgroup/user.slice/user-<uid>.slice/user@<uid>.service/mw-snapshot.slice`
in the forced-command environment, and run:
`systemd-run --user --scope --quiet --slice=mw-snapshot.slice -- /usr/local/bin/mw snapshot-worker`.
When using the default `/sys/fs/cgroup/mw-snapshot` instead, the forced command
must enter a sibling leaf under `/sys/fs/cgroup/mw-snapshot` (for example
`/sys/fs/cgroup/mw-snapshot/worker`) before execing `mw snapshot-worker`.
Give the worker no database, signing, deployment or provider secrets.
Use SSH client-alive limits on the server to detect a disconnected Coordinator.

Before enabling live placement, run the real-kernel cgroup placement rehearsal
from inside a sibling leaf of the delegated parent and require a passing run
(not skipped):

```sh
systemd-run --user --scope --quiet --slice=mw-snapshot.slice -- \
  env MW_SNAPSHOT_CGROUP_PARENT=/sys/fs/cgroup/user.slice/user-<uid>.slice/user@<uid>.service/mw-snapshot.slice \
  go test -count=1 -v ./internal/runner -run '^TestRealSnapshotCgroupPlacement$'
```

After gates, pause dispatch, drain active leases, stop loops and configure all
dispatchers consistently. Restart and resume. The operator verifies both
phases on disposable work against worker logs and checks the desktop stays idle.
An interrupted or invalid response leaves `<Repo>.mw-snapshot-<ID>-<phase>`
beside the bare repository. Pause and drain before reconciling that attempt.
Confirm the worker has stopped, inspect its logs and verify cleanup before
removing the matching marker to authorize another assignment. A missing
receipt provides no verdict. Never clear pending markers automatically.
For reversal pause and drain again, remove the setting and restart before resume.

The self-hosted Mainworks engine dashboard is on tailnet port 8451. Its `/api/version` endpoint reported revision `e50c95a` on December 14 before the Factory tab upgrade. Port 8449 serves the separate invoice pilot and 8450 serves the math pilot. Check the engine revision after publication before relying on the new navigation.

Open Factory → Machines to compare the three hosts. In a Dec 13 sample worker-east showed 1.5% busy CPU and 76% I/O pressure. A process can hold a worker slot while it waits for a disk. Linux pressure measures all workloads. This reading cannot attribute the wait to Mainworks or identify a specific disk.

**Experiment design.** Trial [K3s](https://github.com/k3s-io/k3s) for disposable Test Runner jobs. Keep the local runner as the baseline and fallback for future assignments. No cluster is installed by V3. A dedicated command handles remote jobs. The machine dashboard is read-only.

| Option | Benefit | Cost or limitation |
|---|---|---|
| Local runner | Already works and has minimal setup | One control host and a bounded number of concurrent jobs |
| [Docker Swarm](https://docs.docker.com/engine/swarm/services/) | CPU and memory reservations, familiar Docker operations | Still need a way to address scratch space, pressure and evidence |
| [K3s](https://docs.k3s.io/installation/requirements) | Kubernetes Jobs, resource requests and limits, placement and cleanup | Operate a cluster, manage images, network and storage, measure extra disk writes |

**Assignment boundary.** Mainworks chooses what must run and which result counts. Submit one immutable revision, pinned test image, command, timeout and CPU, RAM and [ephemeral storage budget](https://kubernetes.io/docs/concepts/configuration/manage-resources-containers/). The scheduler chooses a host. Return the assignment ID, actual host, revision, timing and evidence. The Coordinator rejects superseded results. [Kubernetes Jobs](https://kubernetes.io/docs/concepts/workloads/controllers/job/) can start the same program twice. Keep merge, deployment, account budget and approval authority outside the jobs.

**Trial.** Use the same test image and frozen math inputs on one local host and then on the fleet. Compare cold and warm runs, p50 and p90 wait, completion time, disk bytes written, image retention, pressure and manual recoveries. Test a lost node, a duplicate result and a full scratch volume. Adopt only if the queue improves without lost work, duplicate accepted results, incorrect approvals or sustained storage pressure. Do not infer speed from idle CPUs.

**Instrument definitions.** CPU busy excludes idle and I/O wait over a one-second sample. The second dial is the [Linux I/O pressure](https://docs.kernel.org/accounting/psi.html) ten-second average for at least one task stalled. Amber means a one-minute average of 20% or more, or home disk usage of 90% or more. These are provisional display thresholds. The memory bar excludes available memory. Disk covers /home. Missing hosts show no reading.

## Trial result · December 13

On build-host, five paired runs of the same pinned image evaluated the 24 frozen CLI inputs. Both paths passed all five independent checks. The elapsed interval includes launching the job and collecting stdout. It excludes image preparation, cluster startup and the common oracle. Each run used one CPU and 512 MiB. These are small samples under changing host load. They do not predict fleet throughput.

| Execution | Seconds in run order | Median |
|---|---|---|
| Direct Docker | 2.252, 1.097, 3.177, 6.626, 7.155 | 3.177 s |
| K3s v1.35.5 in k3d, two local nodes | 7.575, 4.752, 5.202, 4.501, 9.720 | 5.202 s |

Keep direct Docker for now. The short-job trial did not show enough benefit to justify operating a cluster. We removed the test cluster. Revisit for sustained parallel queues or multiple control hosts. The V3 Test Runner then streamed the exact Git source for c93f811 to the isolated Docker service on worker-west and passed all 11 tests. The first choice, worker-east, lacked the pinned image and was skipped. The probe must report both a suitable image and healthy disk conditions before placement.

### Why the machine can be full while the CPU looks idle

During one worker-east sample, seven V2 trial containers for a single checkout had 139 PostgreSQL processes between them, including database background processes. They ran distinct commands within their deadlines. Other projects were also compiling. Cortex database sessions waited on write-ahead log operations while its Coordinator repeatedly missed its watchdog deadline. Its HTTP health probe still returned success. This establishes contention and a monitoring gap. It does not isolate the effect of one particular trial.

A separate legacy cache cleanup finished and free space rose above 280 GiB. I/O pressure remained high. Free bytes, CPU utilization and time stalled on storage answer three different questions. V3 limits temporary storage on remote tests. Each execution account shares test slots across projects. A runner checks resources again after taking a slot. A transport failure after a possible launch returns 75 and ends that placement attempt.

Use the same execution account for all projects on each host. The host needs flock and a writable user runtime directory. The isolated local gate also checks Linux I/O pressure before launch. If the 10-second average exceeds 20% or cannot be read, it returns a retry. The runner opens `/run/user/<uid>/mw-test.lock` automatically. Keep the file in place while runners are active. This covers V3 jobs using that account. V2 trials, other users and unrelated processes still contribute to measured pressure.

### Per-host slot capacity

A capable host can run more than one heavy test job at once. Set `MW_TEST_SLOTS` in the Coordinator environment to the number of simultaneous jobs the weakest configured host should admit. Empty or unset resolves to two slots. An explicit 1 keeps the historical serial behavior. `TestLanes: 1` or `mw loop -workers 1` reduces contention within one project, but another project behind the same account can still hold the host lock, so a free Coordinator lane can still meet a busy host. The count must be an integer from 1 to 16. Invalid values including `0`, `99` and `+2` are a configuration fault: both adapters refuse to run and return 75 before contacting Docker, and Factory Settings shows the fault instead of clamping the value. The variable is read only from the Coordinator environment, never from a candidate, proposal or host alias. The Coordinator forwards it to `mw-test`, `scripts/mw-gate-isolated` and `scripts/mw-gate-nested`, so every project behind the same account shares one capacity pool per host.

Slot one keeps the established `/run/user/<uid>/mw-test.lock`. Additional slots use `mw-test-<k>.lock` in the same directory. The runner tries the next configured host in order after an explicit refusal before launch. When every eligible host reports only occupied slots, an upgraded mw-test waits with backoff, starting at 250 ms and doubling to at most four seconds, and rechecks the hosts in order within the assignment deadline. It never starts a placement after cancellation or within 200 ms of the deadline. If the budget ends while every host is still busy, it exits 76 and nothing runs. The Coordinator records the first such report on an assignment as an uncharged one-minute wait for capacity, not as a failed check. If the slots stay busy, each further 76 counts as an infrastructure retry, and after three the item auto-parks like any other retry limit, so a permanently full host or a leaked lock shows in `mw attention` instead of waiting silently. This holds for both `mw-test` and custom runners. Any other all-host decline, including a mix of busy slots with an unreachable host, disk or I/O pressure, a missing image, a missing `flock` or an unwritable lock directory, returns 75 for an infrastructure retry. A possible launch, a dropped connection or an ambiguous response ends placement and is never retried on another host. See [setup and upgrade](remote.md#slot-contention-and-installed-runners). Upgrade all wrappers together so each project uses the same locks.

Factory Settings shows both the project limit (`TestLanes`) and the number of slots shared by all projects on a host (`MW_TEST_SLOTS`). With three lanes and two free slots on one machine, two tests can start there. A third can run on a second eligible machine if a worker is available. Set the environment variable on each Coordinator loop and dashboard service, then restart those processes. Check free RAM and disk space before raising capacity. Each `mw-test` job defaults to 2 GiB of memory and 1 GiB of scratch space.

**Reproducible measurement.** Run the overlap proof that ships with the adapters, then measure on real hardware:

```sh
cd v3
go test ./cmd/mw-test -run 'TestTwoSlotsOverlap|TestBusyHostFallsBackToSpare|TestFullHostRefuses|TestCancellationFreesSlot|TestSingleSlotCompatibility|TestSlotExpansionKeepsIORefusal' -v
go test ./cmd/mw-gate -run TestWrapperSlots -v
go test ./internal/runner -run 'TestRunnerForwardsSlots|TestCoordinatorTwoSlotOverlap' -v
```

`TestTwoSlotsOverlap` fails unless two independent jobs hold two different locks at the same time; `TestBusyHostFallsBackToSpare` holds both default slots on the first host and proves the Coordinator's ordered host list moves the job to a free configured host without duplicate execution, and that releasing one lock admits the next job on the freed slot; `TestFullHostRefuses` proves a third job launches nothing while every slot is busy; `TestCancellationFreesSlot` proves a killed assignment frees its slot for the next job without a duplicate execution; the remaining tests prove explicit-1 compatibility with the established lock, that invalid counts refuse to run, and that I/O refusal survives extra slots. `TestCoordinatorTwoSlotOverlap` proves the overlap through the real Coordinator execute path and the real mw-test adapter with the forwarded environment. On a real host, measure with two concurrent assignments of one pinned revision and image: start both, record each adapter's `Running on` line and the interval from start to exit, and compare wall time against the same two jobs run with an explicit `MW_TEST_SLOTS=1`. Overlap is confirmed when the second `Running on` line appears while the first job is still running, and per-job wall time degrades by less than the queue wait it removes. Watch the Machines tab during the trial: if I/O pressure stays above the amber line, set the count back to 1. Do not infer capacity from idle CPU.

The shipped wrapper trial `v3/benchmarks/host_slots.py` exercises the real `mw-gate` binary and both shipped wrappers on an idle disposable Linux host: three disposable independent checkouts in the mixed profiles `(isolated, isolated, nested)`, `(isolated, nested, isolated)` and `(nested, nested, nested)`. In every profile two jobs overlap on two slots, the third is refused with the slot-unavailable code while both slots are held, and it passes after release. Run it with `python3 v3/benchmarks/host_slots.py` on a host with Bubblewrap and nested-Bubblewrap support; it builds `mw-gate` itself and needs nested `bwrap` for the `mw-gate-nested` profile.

### Failure drills on real containers

| Trial | Observed result |
|---|---|
| Extract into a deliberately tiny 4 KiB scratch filesystem | The disposable filesystem filled. Exit 75 requested a retry without consuming the host disk. |
| Run past a two-second deadline | The container stopped. The Test Runner returned 75. |
| Test explicitly signals a defect | Exit 1 reached the Coordinator as a failed check. |
| Make the first Docker endpoint unavailable before dispatch | The Test Runner skipped that endpoint. All 11 tests passed on worker-west. |
| Disconnect our own SSH client after the remote job started | The adapter returned 75, launched no second copy and the original container disappeared after its bounded run. |

These drills used a private revision and pinned image. They show recovery from setup and transport errors. A process that itself translates a runtime resource error into exit 1 still looks like a code defect. The command must classify its own failures accurately.

### How disk pressure differs from disk growth

On December 13 a Homewise batch gate had eight containers running on worker-east. A ninth container belonged to another trial. One minute of Linux I/O pressure showed at least one task stalled for 76% of the interval, even with 419 GiB available. Lowering the active installation’s admission limits did not shrink a running batch. A worker limit alone cannot bound the processes that a worker starts.

The Docker Test Runner requires an existing pinned image. It streams committed files into a disposable filesystem in memory, caps scratch space at 1 GiB and total memory at 2 GiB by default, disables container logs and removes the container on exit. It does not build a new warm image for each revision. The isolated local gate mounts the candidate read-only and gives it a separate 512 MiB temporary filesystem. Each job can still use multiple processes inside its allocation. Large suites must be sized or split to fit.

The trade-off is lower peak concurrency for heavy tests sharing one account. Builders can continue in parallel. The slot does not bind other accounts, old V2 trials, arbitrary commands or Docker build services. Existing volumes, images, workspaces and backups remain separate. Do not count Docker’s reported reclaimable bytes as space already recovered. Check free space, actual writes, time stalled, and time to a verified delivery separately.

In a real contention drill, another Docker check skipped an occupied slot. The fallback machine required interactive authorization so the check returned a retry. The next attempt passed all 11 checks after the original job released the slot. This demonstrates admission and retry. It does not demonstrate that V3 has reduced production disk pressure.

## Per-job cgroup memory containment

On a local Linux host, add `-cgroup-parent /sys/fs/cgroup/mw-test` to the direct, operator-owned `mw-test` command before `--`. Use an already delegated, dedicated cgroup v2 subtree. The adapter needs permission to create and remove groups, configure their controllers, read hierarchical `memory.events` and kill descendants. The parent must offer and enable `memory`, `cpu` and `pids`. Verify `cgroup.controllers` and `cgroup.subtree_control` at the parent. Prefer a kernel with `cgroup.kill` (Linux 5.14 or newer). Otherwise the account must be able to signal every container UID.

Use a local Docker daemon with cgroup v2 and the cgroupfs driver. Check both with `docker info`. The daemon must resolve the requested parent under the same cgroup root, and the adapter must see the daemon's host PIDs. A systemd driver uses slice names and is unsupported. With containment configured, remote entries in `-hosts` are skipped. Without it, the Docker memory, swap, CPU and PID limits still apply.

Each attempt creates a fresh group, enables the controllers for Docker's child scope, verifies `memory.max` against `-memory`, disables swap and reads the initial `oom_kill` count. The supervisor starts only the pinned image's trusted preamble. It checks the container's init PID from Docker against `cgroup.procs` in the bounded subtree before releasing the Git archive. A failed setup or placement check withholds candidate code and returns an infrastructure retry.

The kernel's hierarchical `oom_kill` count takes precedence over an apparent assertion or expired execution budget. It can include a host-wide OOM kill, so check host pressure as well as the job's memory needs. Exit 82 and a private receipt bound to the candidate identify the verified cgroup kill to the Test Runner. The ledger records a bounded infrastructure retry with no verdict or code-failure charge. Three retries park the work. The recurring incident is `infra-oom`. Exit 137 and candidate output cannot certify a cause. See [results and interruption](remote.md#results-and-interruption) for Docker state and deadline handling.

Cleanup runs on cancellation too. The Coordinator gives the adapter process group six seconds after SIGTERM before escalating. The supervisor removes the named container, reads the counter and kills, drains and removes remaining groups bottom-up. Missing counter evidence or failed group cleanup prevents a verdict. If an adapter is killed outright, the next attempt reaps `mw-test-<random>-<adapter-pid>` groups whose owning process has gone.

### Offline rehearsal

Run from `v3` with disposable PostgreSQL available and `MW_TEST_DATABASE_URL` unset.

```sh
go test -race ./cmd/mw-test ./internal/job -skip TestRealMemoryExhaustion
go test ./internal/runner -run 'TestVerifiedOOM|TestUncontainedExit|TestForgedOOM|TestForgedVerified|TestContainedAdapterFlag|TestExecutionDeadlineLedger|TestCoordinatorDeadlineLatencyTimeout'
go test ./internal/diagnose ./internal/doctor -run 'TestParseVerifiedOOM|TestTriageVerifiedOOM'
```

These tests use a simulated runtime. For a real kernel rehearsal, use a disposable delegated subtree with all three controllers enabled. Run from a sibling leaf under that parent with permission to migrate across their common ancestor. The parent itself must be empty. Setting the variable from outside the delegation is insufficient.

```sh
MW_CGROUP_PARENT=/sys/fs/cgroup/mw-test go test -count=1 -v ./internal/job -run '^TestRealMemoryExhaustion$'
```

The helper joins a leaf inside a 2 MiB group before allocating 64 MiB. Require a passing run with a measured kernel kill and successful removal. A skip leaves enforcement unverified. On the intended runtime, also verify Docker placement with a disposable assignment and check for leftover containers and job groups after cancellation. Keep host configuration unchanged during the rehearsal.
