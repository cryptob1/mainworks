# Rehearse an engine release and rollback

The optional `mw-release` command installs a Mainworks V3 **executable** on one trusted Linux host. It atomically switches a symlink and checks the activated revision. A running service keeps its existing executable until restarted. This adapter alone does not transfer an active writer, restart a service, reverse a database migration or prove that an older binary can safely read new data.

## Run the isolated trial

Run from the directory containing the engine’s `go.mod` (`v3/` in the combined repository or the root of a standalone checkout). Use Go 1.25+, Git, tar, Python 3 and a populated Go module cache. The trial builds offline. It exports the committed module at `HEAD` into a temporary repository, creates three disposable commits and tests a temporary installation. It never connects to a database or updates the original checkout.

```sh
MW_RELEASE_TRIAL=1 go test -count=1 -v -run '^TestEngineTrial$' ./cmd/mw-release
```

Expect `PASS` after these checks. Some commands inside the trial deliberately return errors.

1. Build the real `cmd/mw`, install the first revision, reject a missing named proof and verify the active binary with `version --json`.
2. Kill the disposable release process immediately after switching to the next version. Recover the recorded intent, repeat the interrupted handoff and verify the new version.
3. Reject a stale rollback and an invalid restore binary. Restore the first version, then reject a late retry of the withdrawn version.
4. Fail a third version's post-switch probe. Observe the first version restored automatically. Change the symlink outside the adapter and confirm an incorrect Live probe cannot pass.

The default `go test ./cmd/mw-release` uses a small local module with the same version command. The full trial exercises the engine from the current Git commit.

## Prove the service restart and data continuity

Run this separate Linux trial with `MW_TEST_DATABASE_URL` set to a **disposable** PostgreSQL URL on loopback. Its role needs permission to create and drop an isolated schema. Use a checkout with the running-version endpoint and a populated module cache. The test does not use the production project, ports, services or credentials.

```sh
MW_RELEASE_TRIAL=service go test -race -count=1 -v -run '^TestServiceTrial$' ./cmd/mw-release
```

The trial starts a temporary supervisor for one read-only `mw serve` on an ephemeral loopback port. After each symlink switch it stops its own previous child, waits for exit and launches the selected version. The independent [HTTP probe](../demo/rollout-service.py) requests uncached `/api/version`, reads the expected work through `/api/state` and rechecks the served revision. It writes the **HTTP response revision** into the receipt. Both HTTP checks must return 200. A running copy of the prior version cannot satisfy the next probe.

| Trial step | Serving process | Required observation |
|---|---|---|
| Install A | A | The CLI created one item in the disposable project. |
| Interrupt activation, recover and verify B | B | The second CLI adds another item. Both are readable. |
| Explicit rollback | A | The original version reads both items, including the write by B. |
| Reject C after it starts serving | C, then A | C serves both items before the simulated health failure. Automatic restoration restarts A, which must still serve both items. |

Expect five process starts with distinct PIDs followed by `PASS`. The test shuts down the final service and drops its temporary schema. The three builds are from distinct commits with identical application source and schema. This proves the trial supervisor and rollback path for schema-compatible versions. It does not exercise a production process manager, writer handoff or reversal of schema changes.

## Wire a disposable project

On a failed first activation the adapter removes the current link and runs the probe with `MW_DEACTIVATE=1`. The binary-only sample checks that the link disappeared. For a service, stop the supervised process and confirm the endpoint is offline. Any failure here keeps recovery pending. An automatic recovery allows another attempt at the same deployment. A deliberate rollback still fences the withdrawn revision.

Keep the adapter, probe and installation outside the candidate checkout. Build the adapter from a trusted release. The following paths are examples under a new private directory.

```sh
trial=$(mktemp -d)
mkdir -m 700 "$trial/engine"
go build -o "$trial/mw-release" ./cmd/mw-release
install -m 700 demo/rollout.sh "$trial/probe"
printf '%s\n' "$trial"
```

In the pilot's trusted Deploy command, replace `/absolute/trial` with the printed directory. Build in the detached checkout, with the output outside it. Supply the absolute Go tool path and configure the offline toolchain and cache in the trusted wrapper. The runner supplies a fresh HOME and a short PATH.

```sh
d=/absolute/trial
GOPROXY=off /absolute/path/to/go build -buildvcs=true -o "$HOME/mw" ./cmd/mw
"$d/mw-release" deploy -binary "$HOME/mw" -root "$d/engine" -probe "$d/probe"
```

Use a separate Live command.

```sh
d=/absolute/trial
"$d/mw-release" live -root "$d/engine" -probe "$d/probe"
```

The sample probe executes the installed binary and reads its embedded version. A real service needs trusted activation and probe logic that restarts the intended process idempotently, exercises the serving interface, and writes its actual full commit ID to the fresh file at `MW_OBSERVED_REVISION`. The executable path is `MW_ACTIVE_BINARY`. Probe diagnostics go to the private job log. Only Live probes receive the named proof inputs and output path from [operations](operations.md). The sample probe provides no named proofs. Set the project deadline above build time plus two probe deadlines. The default deadline is 30 seconds per probe, adjustable with `-timeout`.

## Recover a switch

Pause new assignments and let active writers finish. Read the private `engine/journal.json` and inspect `readlink "$trial/engine/current"`. Use the trusted deployment probe for recovery and rollback. First confirm the target version remains compatible with persistent state.

```sh
"$trial/mw-release" recover -root "$trial/engine" -probe "$trial/probe"
"$trial/mw-release" rollback -root "$trial/engine" -probe "$trial/probe" \
  -from "$ACTIVE_FULL_SHA" -to "$PREVIOUS_FULL_SHA"
```

Use **recover** only for a pending switch. It resumes before or after the rename and refuses an unrelated active link. Use **rollback** only for an exact active and previous pair. A failed deploy probe automatically restores and probes the last copy that passed Live. With no such baseline the failed activation is removed. A failed restoration leaves recovery pending. Failure of a later independent Live check remains visible for investigation and an explicit rollback decision.

The installation lock serializes local operations. The journal records the highest attempted revision before activation. A rollback leaves that fence intact, so the next deployment must descend from the withdrawn version. The command checks the Go build stamp and installed binary digest. These checks assume a trusted build and private directory. They cannot authenticate a compromised build host.

Rollback changes neither Git main nor release tags nor historical ledger events. Preserve the journal with the binaries, reconcile the active version against the ledger and ship corrections forward. Verify the restored service and data before resuming the writer. Retain the previous binary and journal until reconciliation completes. This trial does not establish production cutover readiness.

The first deployment uses the immutable tag `mw-ID`. When RepairLive routes a failed release back to the Builder, each subsequent deployment uses `mw-ID-repair-N`. Retrying the same deployment reuses its own tag. Previous tags stay intact.

## Restart a Linux dashboard with the release

An operator can use `scripts/dashboard-service` as the `mw-release` probe
for a dedicated systemd user unit. It manages only the dashboard. Keep the
Coordinator separate and use the [handoff procedure](cutover.md) for writer
changes. Upgrading a dashboard never switches database ownership.

1. Install the probe outside the checkout with Python 3. Run the release
   adapter as the user who owns the service. Configure a dedicated loopback
   port and a direct service process. For example, the service section
   might use

   ```ini
   [Service]
   EnvironmentFile=/srv/mainworks/dashboard.env
   ExecStart=/srv/mainworks/release/current serve -port 18754
   ```

   Set MW_DATABASE_URL and MW_PROJECT in the private environment file.
   Use the same release root for deploy, live and rollback. Reload the user
   manager after installing the unit.
2. Pass the absolute path of an executable wrapper as `-probe`. Pin the unit
   and port in the wrapper.

   ```sh
   #!/bin/sh
   exec /srv/mainworks/bin/dashboard-service mainworks-dashboard.service 18754
   ```

3. Rehearse on a disposable unit with its own database and port. Deploy A,
   deploy B, then roll back to A. Confirm the uncached `/api/version`
   response follows each switch. A repeat live probe should keep the same
   process ID. A rejected first activation must leave the port closed.

The probe checks the service executable and the revision returned by HTTP.
Use a separate protected ScenarioProducer for required application checks.
Keep the existing deployment and live gates enabled.

After installing a new engine, run the active release link by its path to check browser QA readiness, for example `/srv/mainworks/release/current qa-setup` (or `./current qa-setup` from the release root). Run it as the service user with the project's environment file loaded. It is read-only and changes no policy or sharing setting. See [Check readiness](qa.md#check-readiness).

## Upgrade a paused legacy installation

A transfer directory with a regular `./mw` and `./dashboard.env` run by the
`mw3-prod-PROJECT` and `mw3-coordinator-PROJECT` user units does not use
`mw-release`. Follow [Upgrade a paused V3 installation](upgrade.md) instead.
