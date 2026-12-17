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
docker save "$IMAGE" | ssh omarchypc docker load
docker save "$IMAGE" | ssh vish-msi sudo -n -u gy-compute -H docker -H unix:///run/user/1001/docker.sock load
ssh omarchypc docker image inspect --format '{{.Id}}' "$IMAGE"
```

Each host must report the same full ID. A host that reports another ID, for example under a different image store, cannot use this pin. Leave it out of `-hosts`.

Run from a disposable checkout of the candidate, locally or over SSH.

```sh
MW_REVISION="$(git rev-parse HEAD)" /absolute/path/bin/mw-test \
  -hosts local -image "$IMAGE" -cpus 2 -memory 4g -scratch 2g -timeout 10m -- mw-go-test
```

Use `-hosts omarchypc,vish-msi,local` for SSH placement. In the project `TestRunner`, write the full ID literally. `mw-go-test` requires UID and GID 65534, checks that the candidate `go.mod` and `go.sum` equal the image copies, copies the seed to a fresh `/tmp/mw-go-cache` and runs `go test -count=1 -mod=readonly ./internal/dashboard ./internal/guide` in `/tmp/src/v3` with `GOPROXY=off`. The adapter supplies no network and a read-only root. The test exit status passes through, so a failing test or a candidate compile error reports a defect. A missing candidate, a dependency mismatch or an unusable seed exits 75 for retry.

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
