# Run one test job on a local or remote Docker host

`mw-test` is an optional Test Runner command for a trusted Linux pilot. The Coordinator still owns the assignment and the result. Only this job can move to another host. Building, review, validation, merge and release use their existing commands.

## Set up a disposable trial

1. Build with `go build -o bin/mw-test ./cmd/mw-test`. Use the absolute executable path in the project's `TestRunner` field.
2. Preload the same Linux test image on every eligible Docker daemon. Pin the complete `repository@sha256:…` digest or the full local image ID `sha256:…`. The adapter never pulls images. Use an image without declared volumes, with dependencies already installed and with `/bin/sh`, `mkdir`, `tar`, `cat` and `timeout -s KILL` in PATH. Test as UID and GID 65534.
3. Use only machines approved to receive the repository contents. Verify SSH host keys and noninteractive access ahead of time. The Coordinator uses a temporary HOME and does not forward an SSH agent. Both the local host and ordinary SSH aliases such as `omarchypc` use `docker`. The exact alias `vish-msi` uses `sudo -n -u gy-compute -H docker -H unix:///run/user/1001/docker.sock`. Missing authorization makes that host unavailable.
4. Set the project time limit above the container deadline plus six seconds per placement probe and at least fifteen seconds for transport and cleanup. Finish outstanding work before editing project commands. Use a separate pilot project for comparison.

For a direct trial in a disposable checkout, set `IMAGE` to the pinned identifier and replace the executable path and test command as appropriate.

```sh
MW_REVISION="$(git rev-parse HEAD)" /absolute/path/bin/mw-test \
  -hosts omarchypc,vish-msi,local -image "$IMAGE" \
  -cpus 2 -memory 2g -scratch 1g -timeout 5m \
  -min-free-gib 10 -max-psi 20 -- 'node --test'
```

In the project command, write the pinned identifier literally and omit the `MW_REVISION` assignment. The Coordinator supplies the candidate commit. The argument after `--` is one trusted shell command.

## How placement works

The default host is `local`. The adapter probes the supplied list in order, recording available space on `/home` and Linux I/O pressure (`some avg10`, the percentage of time at least one task waited for I/O over the last ten seconds). By default it skips hosts below 10 GiB free or above 20% pressure. Unreachable machines, missing readings, missing images and images declaring volumes are also skipped. The first passing host receives the job. Free space on `/home` is a proxy and may differ from Docker's backing filesystem. This check makes no reservations across projects.

The adapter verifies that HEAD matches the full candidate ID. It pipes `git archive` of that ID into the container over standard input. Uncommitted files, Git metadata, credentials from the Coordinator environment and host mounts are excluded. Git archive honors `export-ignore` and `export-subst` and does not expand submodules. Use the adapter only when the archive includes all required test inputs. Never commit secrets or put credentials in command arguments.

The container has no external network, a read-only root filesystem, a 256-process limit and a bounded writable tmpfs under `/tmp`. Tests run in `/tmp/src` with HOME set to `/tmp`. Scratch space counts toward the memory limit. Docker must support the configured CPU and memory controls. Check cgroup support and Docker warnings on each host before relying on limits.

## Results and interruption

- Exit 0 means the test passed. An explicit test exit 1 reports a defect.
- Other test exits, an unavailable fleet, a timeout or a lost connection return 75 for retry. Once execution starts, the adapter never launches a second copy on another host. A disconnected job may still be running.
- The container runs its own deadline even after an SSH disconnect. Docker auto-removes it on exit. A host-side timeout and exit trap also request removal by unique name. A dead host or an unresponsive daemon can prevent immediate cleanup. Check for leftover `mw-test-` containers after an outage.

Run `go test -race ./cmd/mw-test` for real Git and tar tests using simulated Docker and SSH. These tests do not establish that a particular daemon enforces limits or that a fleet improves throughput.
