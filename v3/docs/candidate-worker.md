# Install and update the trusted candidate worker

The candidate branch of the operator's `ScenarioProducer` runs
`scripts/v3-candidate-gate.ts` from an installed Mainworks release, the
**candidate worker** (see [the candidate gate](v3-candidate-gate.md)).
`scripts/mw-candidate-worker` installs that worker from a verified local
bundle, records its revision and content digest, switches it atomically,
checks it at activation and before each candidate run, and rolls it back.

Engine installs are separate and unchanged. `mw-upgrade`
([upgrade](upgrade.md)) and `mw-release` ([rollout](rollout.md)) keep
managing the V3 engine. The worker tool never downloads anything, runs a
candidate, contacts a host, restarts a service or reads credentials.
Local and SSH validation work as before: the gate stays on the trial host
unless `MW_CANDIDATE_HOSTS` names approved SSH aliases.

## Layout

Create one private directory owned by the producer's user, for example
`mkdir -m 700 /opt/mainworks-candidate`. The tool keeps

- `releases/REVISION/tree/`, one unpacked worker per release with its files
  made read-only, and `releases/REVISION/worker.json` with its revision,
  content digest and manifest digest,
- `current`, a relative symlink to the active release,
- `state.json`, the active and previous worker records, any interrupted
  switch and a short history,
- `lock`, which serializes changes: a plan and a preflight share the read
  lock and run together, while apply, rollback and recover need the
  exclusive lock and are refused while either of them holds it.

The content digest covers every path, file type, executable bit, link
target and byte of the tree, including `node_modules`.

## 1. Package a release on a trusted build host

Use a reviewed release commit in a clean checkout. Install dependencies
from the lock file and write the revision into the tree.

```sh
rev=$(git rev-parse HEAD)
work=$(mktemp -d)
git archive HEAD | tar -x -C "$work"
(cd "$work" && npm ci)
printf '%s\n' "$rev" > "$work/REVISION"
bundle=$HOME/bundles/worker-$rev
mkdir -p -m 700 "$bundle"
tar -C "$work" -cf "$bundle/worker.tar" .
cd "$bundle" && sha256sum worker.tar > SHA256SUMS && sha256sum SHA256SUMS
```

Record `$rev` and the manifest digest in the change record, separately from
the bundle. The bundle holds only `worker.tar` and `SHA256SUMS`. Copy it to
the trial host as the producer's user. Install `scripts/mw-candidate-worker`
from a reviewed revision outside the worker root, such as
`/opt/mainworks-ops/bin/mw-candidate-worker`. It needs Python with safe
`tarfile` extraction filters (3.12, or a patched 3.8 or later).

## 2. Plan and apply

```sh
/opt/mainworks-ops/bin/mw-candidate-worker plan --root /opt/mainworks-candidate \
  --bundle "/srv/incoming/worker-$rev" --manifest "/srv/incoming/worker-$rev/SHA256SUMS" \
  --manifest-sha256 MANIFEST_DIGEST --revision "$rev"
```

The plan checks the root, that the active worker still matches its record,
the manifest digest and archive hash, that the bundle holds nothing else,
that every archive member is a regular file, directory or link that stays
inside the tree, that the tree holds the gate, its diagnostics and
`package.json`, and that `REVISION` names `$rev`. It prints the change and
leaves the installation unchanged. A plan changes nothing, so it takes
only the shared read lock: it runs alongside a concurrent preflight, and
a concurrent apply or rollback waits for neither — it is refused while
any reader holds the lock.

Repeat with `apply` to install. The tool unpacks into a staging directory,
moves it to `releases/$rev/`, records the switch as pending, points
`current` at it and checks it at activation: the link, the release record,
`REVISION`, the content digest read through `current`, and a self-check
that starts the installed gate with `--node` (default `/usr/bin/node`),
`--disable-sigusr1` and no candidate input. A `node` that rejects the flag,
older than 22.14 or 23.7, fails the self-check. The gate must load its modules and refuse with exit 75
and `Expected a V3 candidate checkout`. It creates no checkout and starts
no trial. On success the old worker becomes the recorded previous worker.
On any failure the tool points `current` back at the old worker, verifies
it the same way and exits 1. The rejected release stays under `releases/`
for inspection. Applying the active revision again changes nothing.

Apply between candidate runs. A running plan or preflight holds a shared
lock, so an apply that starts during it is refused. A run that has already entered
`current/tree` keeps its worker until it ends.

## 3. Migrate the producer from a fixed directory

An older producer runs the gate from a fixed directory, for example
`/opt/mainworks-worker-e79ea8`, and keeps that release after `main` gains
newer candidate failure diagnostics. To migrate:

1. Install the trusted release with plan and apply as above. The old
   directory is untouched.
2. Change the candidate branch of the producer script to check the worker
   first and run it through `current`. Write the root path literally, so
   the preflight can check the script.

   ```sh
   if [ "$MW_ENVIRONMENT" = candidate ]; then
       /opt/mainworks-ops/bin/mw-candidate-worker preflight --root /opt/mainworks-candidate --expect "$worker_sha" || exit 75
       (cd /opt/mainworks-candidate/current/tree && node --disable-sigusr1 --import tsx scripts/v3-candidate-gate.ts "$verified_sha") || exit $?
   fi
   exec /opt/mainworks-ops/observe
   ```

   Set `worker_sha` from the worker's release record and `verified_sha`
   from the last trusted release record, as before. Never take either
   from the proposed change.
   Keep this exact Node invocation on one line for producer preflight. The fixed `--disable-sigusr1` prevents SIGUSR1 from starting
   the gate's inspector. See [Node SIGUSR1 inspector activation](testing.md#node-sigusr1-inspector-activation).
3. Check the script once with
   `mw-candidate-worker preflight --root /opt/mainworks-candidate --expect "$worker_sha" --producer /absolute/path/to/producer`.
4. Keep the old directory until a candidate run has passed with the new
   worker. To return to it, restore the previous producer script.

Later updates need only plan, apply and the new `worker_sha`.

## 4. Diagnostics

`preflight` exits 0 when the active worker matches its record and, with
`--expect`, the trusted release. Otherwise it prints one line per problem
on stderr and exits 1. The producer turns that into 75, so V3 retries the
run instead of judging the candidate.

| Line starts with | Meaning | Action |
|---|---|---|
| `missing:` | No worker is installed. | Run plan and apply. |
| `stale: the active worker is` | A release other than the trusted one is active. | Apply the trusted release or correct `worker_sha`. |
| `stale:` … `fixed worker directory` | The producer names a pinned directory such as `worker-e79ea8`. | Migrate the producer as in section 3. |
| `stale:` … `release directory` | The producer names `releases/REVISION` directly. | Run through `current/tree`. |
| `mismatch: current points to` | The link was changed outside the tool. | Restore the recorded link. |
| `mismatch: worker` | The release record, `REVISION` or content differs from the recorded digest. | Treat it as tampering. Inspect, then reinstall from a verified bundle. |
| `mismatch:` … `does not run` | The producer does not use `current/tree`. | Fix the producer script. |
| `mismatch:` … `without node --disable-sigusr1` | The producer starts the gate without the flag, so SIGUSR1 could start its inspector. | Add the flag as in section 3. |
| `interrupted:` | An apply or rollback stopped during the switch. | Run `recover`. |

`plan`, `apply`, `rollback` and `recover` exit 1 when a check refuses
before any change or a failed switch was undone, and 3 when restoring the
previous worker also failed. After exit 3, `state.json` keeps the pending
switch and `readlink current` shows the active link. Keep stderr in the
private operator log.

## 5. Roll back

```sh
/opt/mainworks-ops/bin/mw-candidate-worker rollback --root /opt/mainworks-candidate
```

Rollback requires the recorded worker to be active and the previous
release to match its digest. It points `current` back, runs the same
activation checks and makes the previous worker active. The withdrawn
release stays installed. Only one previous worker is recorded, so a second
rollback is refused. Set `worker_sha` in the producer to the restored
revision, or the preflight reports it as stale.

`recover` finishes an interrupted switch by restoring and verifying the
worker that was active before it.

### Picking up the trial checkout naming fix (#6003)

The protected producer runs the gate from the pinned worker under
`current/tree`, checked by `preflight --expect "$worker_sha"` before each
candidate run. Trial checkouts are named by that release's own copy of
`src/install/worktree-root.ts`, so `mw-upgrade`, `mainworks upgrade` or a
master restart alone does not change them. To pick up the fix:

1. Package a release from a reviewed commit that contains it (section 1)
   and record its revision and manifest digest.
2. Run `plan`, then `apply` between candidate runs (section 2). The
   activation self-check must pass.
3. Set `worker_sha` in the producer to the new revision and check it with
   `preflight --expect "$worker_sha" --producer ...` (section 3, step 3).
   Until then preflight reports `stale:` and the producer exits 75.
4. Verify on the next candidate run that its trial checkout is named
   `mainworks-trial-<item-key>_<SESSION8>` — a readable item key with an
   underscore before the eight-hex session id, e.g.
   `mainworks-trial-batch-gate_13d0aa55` — not
   `mainworks-trial-batch-gate-...`.

Never edit an installed release under `releases/`. To back out, roll back
(section 5) and restore `worker_sha`. Directories left under the legacy
name are still recognized and removed by the same cleanup rule. This fix
changes no live deployment.

## Test

From `v3/`, run the disposable check. It uses a temporary root, a fake
`node` and generated bundles. It covers install, update, tampered bundles
and archives, a failed activation with restoration, stale and mismatched
workers and producer scripts, rollback and recovery, and the lock rules:
a plan runs alongside a preflight under the shared lock, both are refused
against an exclusive writer, and a shared reader still blocks apply.

```sh
python3 tests/mw-candidate-worker.py
```
