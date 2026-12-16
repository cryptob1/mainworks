## Compute management

The self-hosted Mainworks engine dashboard is on tailnet port 8451. Its `/api/version` endpoint reported revision `e50c95a` on December 14 before the Factory tab upgrade. Port 8449 serves the separate invoice pilot and 8450 serves the math pilot. Check the engine revision after publication before relying on the new navigation.

[Open Factory → Machines](https://vishrog.tail3739e3.ts.net:8451/factory?tab=machines) to compare the three hosts. In a Dec 13 sample OmarchyPC showed 1.5% busy CPU and 76% I/O pressure. A process can hold a worker slot while it waits for a disk. Linux pressure measures all workloads. This reading cannot attribute the wait to Mainworks or identify a specific disk.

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

On vishrog, five paired runs of the same pinned image evaluated the 24 frozen CLI inputs. Both paths passed all five independent checks. The elapsed interval includes launching the job and collecting stdout. It excludes image preparation, cluster startup and the common oracle. Each run used one CPU and 512 MiB. These are small samples under changing host load. They do not predict fleet throughput.

| Execution | Seconds in run order | Median |
|---|---|---|
| Direct Docker | 2.252, 1.097, 3.177, 6.626, 7.155 | 3.177 s |
| K3s v1.35.5 in k3d, two local nodes | 7.575, 4.752, 5.202, 4.501, 9.720 | 5.202 s |

Keep direct Docker for now. The short-job trial did not show enough benefit to justify operating a cluster. We removed the test cluster. Revisit for sustained parallel queues or multiple control hosts. The V3 Test Runner then streamed the exact Git source for c93f811 to the isolated Docker service on vish-msi and passed all 11 tests. The first choice, omarchypc, lacked the pinned image and was skipped. The probe must report both a suitable image and healthy disk conditions before placement.

### Why the machine can be full while the CPU looks idle

During one OmarchyPC sample, seven V2 trial containers for a single checkout had 139 PostgreSQL processes between them, including database background processes. They ran distinct commands within their deadlines. Other projects were also compiling. Cortex database sessions waited on write-ahead log operations while its Coordinator repeatedly missed its watchdog deadline. Its HTTP health probe still returned success. This establishes contention and a monitoring gap. It does not isolate the effect of one particular trial.

A separate legacy cache cleanup finished and free space rose above 280 GiB. I/O pressure remained high. Free bytes, CPU utilization and time stalled on storage answer three different questions. V3 limits temporary storage on remote tests. Each execution account admits one heavy assignment across projects using `mw-test` or `mw-gate-isolated` and rechecks pressure and image availability while holding the slot. A busy slot triggers the next host choice. If all hosts decline, the Test Runner returns 75 for retry. A transport failure after a possible launch also returns 75 and ends that placement attempt.

Use the same execution account for all projects on each host. The host needs flock and a writable user runtime directory. The isolated local gate also checks Linux I/O pressure before launch. If the 10-second average exceeds 20% or cannot be read, it returns a retry. The runner opens `/run/user/<uid>/mw-test.lock` automatically. Keep the file in place while runners are active. This covers V3 jobs using that account. V2 trials, other users and unrelated processes still contribute to measured pressure.

### Failure drills on real containers

| Trial | Observed result |
|---|---|
| Extract into a deliberately tiny 4 KiB scratch filesystem | The disposable filesystem filled. Exit 75 requested a retry without consuming the host disk. |
| Run past a two-second deadline | The container stopped. The Test Runner returned 75. |
| Test explicitly signals a defect | Exit 1 reached the Coordinator as a failed check. |
| Make the first Docker endpoint unavailable before dispatch | The Test Runner skipped that endpoint. All 11 tests passed on vish-msi. |
| Disconnect our own SSH client after the remote job started | The adapter returned 75, launched no second copy and the original container disappeared after its bounded run. |

These drills used a private revision and pinned image. They show recovery from setup and transport errors. A process that itself translates a runtime resource error into exit 1 still looks like a code defect. The command must classify its own failures accurately.

### How disk pressure differs from disk growth

On December 13 a Homewise batch gate had eight containers running on OmarchyPC. A ninth container belonged to another trial. One minute of Linux I/O pressure showed at least one task stalled for 76% of the interval, even with 419 GiB available. Lowering the active installation’s admission limits did not shrink a running batch. A worker limit alone cannot bound the processes that a worker starts.

The Docker Test Runner requires an existing pinned image. It streams committed files into a disposable filesystem in memory, caps scratch space at 1 GiB and total memory at 2 GiB by default, disables container logs and removes the container on exit. It does not build a new warm image for each revision. The isolated local gate mounts the candidate read-only and gives it a separate 512 MiB temporary filesystem. Each job can still use multiple processes inside its allocation. Large suites must be sized or split to fit.

The trade-off is lower peak concurrency for heavy tests sharing one account. Builders can continue in parallel. The slot does not bind other accounts, old V2 trials, arbitrary commands or Docker build services. Existing volumes, images, workspaces and backups remain separate. Do not count Docker’s reported reclaimable bytes as space already recovered. Check free space, actual writes, time stalled, and time to a verified delivery separately.

In a real contention drill, another Docker check skipped an occupied slot. The fallback machine required interactive authorization so the check returned a retry. The next attempt passed all 11 checks after the original job released the slot. This demonstrates admission and retry. It does not demonstrate that V3 has reduced production disk pressure.
