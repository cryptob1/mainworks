# Run legacy checks offline

Each source check and the Test Runner get separate network and mount namespaces, a read-only candidate at `/work`, and a fresh 512 MiB temporary filesystem at `/tmp`. Projects that need offline packages can set `MigrationSandbox` alongside `RehearsalChecks` or `MigrationChecks`.

From 3.1.50-dev, configuring `MigrationSandbox` puts **every candidate Test Runner** in this boundary, including fresh work without `source_checks`, speculative candidates and combined batches. Fresh production work runs only the Test Runner. Resumed work still requires its recorded list of configured migration checks, in order. Rehearsal runs the configured checks in sorted order. Historical runs retain their default sandbox even without explicit sandbox settings. Ordinary projects without a sandbox keep their existing Test Runner placement.

The Test Runner receives `MW_REVISION` for the exact candidate, `MW_BASE`, any `MW_PROOFS` and `MW_CHECK_CONTEXT` (`candidate` or `historical`). Source checks receive no context selector. There is no host retry after setup or command failure. Inside the boundary exit 1 maps to 42 for a defect, other nonzero exits map to infrastructure 75 except 79, which retains the [nested-worker route](premerge.md#automatic-dispatch-to-the-nested-worker-host) at the Test Runner only. A missing host holds the slot. A missing or mismatched bundle stops verification before launch.

The sandbox never sees the Coordinator's private suite receipt path. If `TestFlows` applies, a sandbox success alone cannot prove the suites and verification stops with a configuration fault. Use a reviewed operator adapter on the explicit 79 route that implements the [receipt contract](premerge.md#adapter-contract). It must independently verify the whole selection on the same candidate and write the receipt outside candidate control. The stock nested wrapper alone does not forward those variables. Routed results carry no reusable local runner identity.

```json
{
  "MigrationSandbox": {
    "Dependencies": "/private/mainworks/deps.tgz",
    "SHA256": "<64 lowercase hex digits from sha256sum>",
    "ScratchRoot": "/private/mainworks/scratch",
    "TempMiB": 2048
  }
}
```

The operator prepares a dependency bundle from the approved lockfile. Include only files the candidate is allowed to read. Exclude credentials, private caches and host configuration. For a Node project, build the bundle in a clean directory containing the approved package manifests and an available offline npm cache.

```sh
npm ci --offline --ignore-scripts --no-audit --no-fund
sha256sum package-lock.json > lock.sha256
tar -czf deps.tgz node_modules package-lock.json lock.sha256
sha256sum deps.tgz
```

Before running checks, the runner copies the bundle into the private job directory and verifies its SHA256. Missing or changed bytes stop the job before any check runs. Every check gets that same copy mounted read-only at `/dependencies`. A project that needs only more temporary space may omit both bundle fields. The upper limit is 8192 MiB per check. The bundle path, digest and size setting are part of the project policy hash.

Some installer tests require a checkout on disk. Set the optional `ScratchRoot` to an existing private directory on a dedicated filesystem with a disk quota. The runner mounts a new empty subdirectory at `/scratch` and removes it after each check. The size setting above limits only `/tmp`. When the bundle is present, the runner provides a local user entry for embedded PostgreSQL without sharing the host account list.

## Scratch disk floor and abandoned scratch

Isolated-test scratch has one configured floor, shared by the runner and `scripts/worker-scratch`: the 30 GiB validation minimum plus 2 GiB of working room, 34359738368 bytes. There is no separate setting for it and nothing disables it. Before any candidate, checkout or check of a verification, the runner selects the trial profile the assignment actually runs under, reclaims abandoned runner scratch and then holds the trial scratch volume of that profile to its floor. The sandboxed profile, which runs every candidate when `MigrationSandbox` is configured and every historical check, writes the `/scratch` directory of each check under `ScratchRoot` when it is set, so the runner measures that volume with `statfs`. Every profile keeps its job home, checkout and snapshot checks in the runner's temporary directory (`$TMPDIR`, default `/tmp`); they hold no trial scratch and are not held to a trial floor. The ordinary profile and a fresh candidate under the approved legacy isolated policy run a trusted adapter that places the trial itself, and that adapter's configured floor on the volume it actually uses stays authoritative: `worker-scratch` on the selected worker, remote or local, before it accepts the checkout, and `mw-test`'s `-min-free-gib` on its hosts, which skips a host under disk pressure. The runner never overrides that decision with its own temporary directory, whose free space can differ either way. Below the floor the verification waits as an infrastructure wait: the runner's own check, or the busy exit 76 of `worker-scratch`, which holds on the slot path like any busy host, records the volume with its measured available and required bytes, charges no defect or retry, keeps the submission and approves nothing, and a busy status never counts as a passed suite. Once space is above the floor the next attempt runs every check unchanged, so a real failure, including a product defect present at the same time, still fails the work. The decision comes only from trusted measurement, never from candidate output: a test that prints `No space left on device` and exits 1 is an ordinary failure. A failed measurement is an ordinary infrastructure retry. Never lower the floor to push work through; free space instead.

Every disposable directory the runner creates, the job home and checkout (`mw-job-*`), snapshot checks and `/scratch` directories (`mw-check-*`), has a producer-owned lifetime lock: a sibling `<dir>.lock` that the runner holds with `flock` from creation until the command and its process group exited and the directory is removed. The lock file also carries the ownership marker, outside the directory, so a sandboxed check bound at `/scratch` cannot reach it. On normal exit, error or timeout the runner removes the directory, then its lock file while still holding it, and only then drops the lock. If creating the lock or its marker fails, the runner removes the still empty directory first and the lock file only after the directory is gone; a directory it cannot remove keeps a lock file whose marker no reclaimer accepts.

A run killed before cleanup leaves the directory and an unlocked lock file behind. Each later assignment reclaims such a directory, in the temporary directory and in a configured `ScratchRoot`, only when the lock file is a regular file owned by the runner user, can be locked without waiting, which proves no live owner, is still the file at that path once locked, and carries this runner's marker naming exactly that directory. Removal never follows symlinks, never crosses into another filesystem for any file or directory and refuses any directory with a mount point at or below it in `/proc/self/mountinfo`; an unreadable mount table preserves everything. Everything else is preserved: directories whose lock an active or overlapping runner holds, unknown or legacy directories without a lock, foreign markers, symlinked directories or lock files, mounted targets, and durable evidence or databases kept outside these disposable names. A preserved mounted target keeps its lock file and is retried after it is unmounted. What each assignment reclaimed, and any proven runner directory it had to preserve, appears in the assignment's detail.

`worker-scratch` applies the same ownership rules on the selected worker. Each `job.<pid>.<random>` directory it hands out is locked with `flock` on the directory before its sibling marker `<dir>.owner` is written, and the descriptor stays open in the worker shell and in every child it starts, so the lock lasts until the trial and its children exited; on exit the shell removes the directory and then the marker. A later call reclaims a directory only when its marker is a regular file of the worker user naming exactly that directory, the directory is a real directory of that user, its creating process is gone, its lock can be taken without waiting and no mount point sits at or below it in the mount table; an unreadable mount table preserves everything and removal never crosses filesystems. Unmarked directories, including those an earlier `worker-scratch` created without a marker, held, foreign, symlinked and mounted ones and everything else under the scratch parent are preserved for the operator. A marker whose directory is already gone is removed.

Candidate content cannot keep its scratch alive: a directory whose owner permission bits a check removed, including `chmod 000` on an empty subdirectory or on `/scratch` itself, regains them through its parent before it is opened, using a descriptor that never follows symlinks and only for a directory of the runner user on the same filesystem. A cleanup that still fails is recorded in the assignment detail and the directory keeps its lock file for a later reclaim, but it never replaces the check's own exit status, so a real test failure still fails the work and a pass is not turned into a retry.

Install the runner and `scripts/worker-scratch` only from an approved build, and source `worker-scratch` from its installed path in each trusted worker adapter, never from a candidate checkout. Recovery runs inside them with the runner or worker user's own permissions and needs no extra privileges. To recover by hand, `flock -n <dir>.lock true` for a runner directory, or `flock -n <dir> true` for a `worker-scratch` directory, succeeds only when no runner owns it; never remove a directory whose lock is held, and leave anything without a lock file or marker to the operator. This change performs no production cleanup and no remote mutation. In a source checkout, `go test ./internal/runner -run 'Disposable|Scratch|MountInfo|TrialProfile|LegacyAdapter|Statfs'` from `v3/` covers interrupted cleanup, unreadable directories, overlapping runners, killed owners, stale lock descriptors, mounted targets, profile selection, adapter admission that stays authoritative when this host's temporary directory differs, the shared `worker-scratch` floor and its reclaim on temporary synthetic roots with a fake `df`, low space through the ledger and resumption above the floor; gate evidence still runs the whole package.

For a check that writes build output, start its command with the following setup. Run it again in each separate check.

```sh
mkdir /scratch/repo
cp -a /work/. /scratch/repo/
cd /scratch/repo
tar -xzf /dependencies node_modules lock.sha256
sha256sum -c lock.sha256 || exit 75
npm run typecheck
```

The example covers type checking only. Preserve the original test suite, required scenarios and release checks separately. Run the complete policy in rehearsal before handoff. Update the bundle and policy together whenever dependencies change.

Extract only `node_modules` and `lock.sha256`. The bundle also carries the approved `package-lock.json` for the trusted check below. Extracting it would overwrite the candidate's lockfile, and `sha256sum -c` would then always pass. Keeping the candidate's bytes keeps the digest gate meaningful.

## Run the sandbox on an approved remote worker

Projects such as OHuck and Cortex verify inside `MigrationSandbox`, so the preflight and post-merge snapshot worker (#6323) alone cannot move their checks. The Coordinator can place this same check sequence on an approved remote Linux worker such as `gopro`. Placement is opt-in and set only in the trusted Coordinator environment. Without `MW_SANDBOX_WORKERS` every check runs locally exactly as above.

The remote path reuses the snapshot worker setup: `/etc/mainworks/snapshot-ssh.conf`, the `mw snapshot-worker` forced command in its project-bound `sandbox <project>` form, the repository ownership check, the one-at-a-time admission lock with the 32 GiB disk, I/O pressure and memory floors, the `/var/tmp/mw-snapshot` scratch volume, and the 8 GiB cgroup with kernel OOM evidence. Each project keeps its own trusted binding on the worker, so OHuck and Cortex can share one machine. The Coordinator still selects the checks: fresh work runs only the Test Runner, resumed work its recorded source checks in order (#6193), and historical or rehearsal work the sorted configured checks. The worker runs them in that order under the same bubblewrap boundary, with a fresh job directory and a fresh `/scratch` per check that it removes afterwards, and stops at the first failure. There is no host fallback and no local retry.

Only identifiers cross the wire: the project name, the bound policy digest, each selected check name with the SHA-256 of its command, the bundle SHA256, the size and scratch settings, the work ID, epoch, exact revision and base, both machine IDs and a deadline. The worker only compares the project name with its own forced-command binding and never derives a path from it. No command, path, environment, account, database URL or SSH material travels. The worker runs its own provisioned copies after comparing every digest, and the candidate sandbox receives only `PATH`, `HOME=/tmp/home`, `MW_REVISION`, `MW_BASE`, any `MW_PROOFS` and, for the Test Runner only, `MW_CHECK_CONTEXT`.

### Provision an approved worker

1. Use a worker already approved to receive each project's repository, with bubblewrap at `/usr/bin/bwrap`. Record its `/etc/machine-id`. Choose one lowercase name per project, letters, digits and hyphens, at most 32 characters, for example `ohuck` and `cortex`.
2. Give every project its own mirror at `/srv/mainworks/sandbox/<project>.git`, owned by the worker execution account and synchronized only from that project's repository like snapshot checks, including the `refs/mw/candidates/*` refs. Never share a mirror, objects or alternates between projects.
3. As an administrator, create `/etc/mainworks/snapshot/sandbox/<project>/` for every project, owned by root and readable but not writable by the worker account. Write `policy` with that project's bound policy digest from the read-only query in this document, `test-runner` with its exact `TestRunner` bytes, `checks/NAME` with the exact bytes of every configured source check and, when the project pins a bundle, `dependencies` with that project's approved bundle. Copy from the reviewed project file, never from a candidate.
4. Never put SSH keys, agents, database URLs, account files or other credentials in those directories, the bundles or the mirrors. The candidate sandbox cannot reach the worker account's environment either way.
5. Generate a dedicated key per project on its Coordinator and add one line per project to the worker account's `authorized_keys`, for example `command="/usr/local/bin/mw snapshot-worker sandbox ohuck",restrict ssh-ed25519 AAAA... ohuck-sandbox`. That forced command alone binds the project, its policy, commands, bundle and mirror. A request naming another project, or a sandbox request on the plain `snapshot-worker` key, is refused before anything is read or launched, and a project-bound key accepts no preflight or post-merge request. All bindings on one machine share its admission lock, floors, cgroup and scratch volume, so the machine still runs one verification at a time. Adding a binding only adds files and a key line: the existing snapshot-worker key, local defaults and running workers stay untouched, and nothing restarts.
6. On each Coordinator, add one alias per worker and project to `/etc/mainworks/snapshot-ssh.conf` named `mw-sandbox-<machine-id>-<project>` with the worker host, its execution account, `IdentitiesOnly yes`, that project's identity file and a pinned host key.

### Outcomes

| Receipt | Ledger result |
|---|---|
| Every requested check launched and passed | The Test Runner passed. `TestFlows` still fails closed without a trusted receipt, as locally. |
| A check exited 1 (42 inside the boundary) | Failed, charged as a defect. |
| Any other exit, a sandbox setup failure or a kernel OOM kill | Infrastructure retry with the worker diagnostics, never a defect. |
| The worker stopped at its own deadline, set a margin before the assignment deadline | Retry without a verdict. |
| Test Runner exit 79 | Slot hold. The nested route is not forwarded; keep such projects local until reviewed. |
| Refusal before any launch: request for another project, policy or command digest mismatch, busy slot, admission floor, missing revision or history, bundle SHA256 mismatch | The next listed worker is tried. If none admits it, the first hold is an uncharged slot wait and later ones count as retries. Nothing ran. |
| Interrupted channel, or a missing, malformed or mismatched receipt or inventory after dispatch | Inconclusive retry. The work keeps the marker `<repo>.mw-sandbox-<work ID>` and every later attempt refuses to dispatch until an operator reconciles it. |

The receipt must echo the exact request, name the launched checks as a prefix of the requested order and carry a verdict of matching shape. A passing receipt must list every requested check.

To reconcile a marker, read the request it holds, confirm on the worker console that no `mw-job-*` directory or sandbox process for that work remains, then remove the marker. Never remove it while the worker may still be running the check.

### Roll out and roll back

1. Pause dispatch and let assignments settle. Back up as in [upgrade](upgrade.md). Nothing in the project file or ledger changes.
2. Provision the worker as above and compare each provisioned file's `sha256sum` with the reviewed project values.
3. Rehearse offline from `v3/` with `go test ./internal/runner -run 'TestRemoteSandbox|TestSandboxWorker|TestSandboxBoundary'`. It runs fresh and resumed work through pass, assertion failure, infrastructure exit, OOM, a worker-attested deadline, a refusal moving to a second slot, all slots refusing, a tampered bundle, a lost channel, a mismatched receipt and a truncated inventory, and proves no duplicate dispatch and that credentials in the transport environment never reach a check. It also runs two projects on one worker through their own bindings, refuses swapped and cross-project requests and a held shared admission slot before launch, stops a running check at the worker's own deadline, and refuses a missing revision or a base outside the revision's history before launch.
4. Set `MW_SANDBOX_WORKERS=<machine-id>[,<machine-id>]` in preference order and `MW_SANDBOX_PROJECT=<project>` in the trusted environment of that project's Coordinator processes only, and restart them. Resume and check the private report for `on approved worker` and the expected `Required check` lines.

To roll back, pause, wait for assignments, reconcile any marker, unset `MW_SANDBOX_WORKERS` (a blank value also keeps local placement) and restart. The next verification runs locally. Leave the worker files for later use, or remove that project's key line, `sandbox/<project>` directory and mirror; other projects' bindings keep working. This change applies no live configuration.

## Migrate a dual-path Test Runner before adoption

### Existing binding with unfinished work

An operator can retain the original dual-path policy while the queue finishes. This exception is only for a reviewed production `MigrationChecks` project whose entire fresh branch already launches a trusted offline isolation adapter. The operator must verify that every fresh path enters that boundary before executing candidate code, including setup, scripts and tests. Check the adapter and its dependencies outside the checkout, absolute executable paths, network isolation, read-only candidate, pinned inputs, slot controls, suite receipts and nested routing. Reject any branch that runs candidate code on the host or can pass with a build alone. The engine cannot establish these properties by parsing shell text.

1. Disable automatic adoption. With the previous working release pause dispatch, wait for assignments and publication to settle, record the unfinished IDs, stages, epochs and heads and back up as in [upgrade](upgrade.md). Leave the project JSON, wrappers and ledger unchanged.
2. Obtain the existing full lowercase policy digest through a read-only query of `SELECT policy FROM mw3_projects WHERE repo = '/canonical/absolute/repo.git'` using the resolved bare repository path. Require exactly one row. Independently review the unchanged project and the installed adapter before approving that digest. Never compute approval automatically from incoming configuration.
3. Set `MW_LEGACY_ISOLATED_POLICY` to that exact 64-character value in the trusted project-specific environment of the Coordinator, dashboard, operator and administrative CLI before starting the new release. Keep it outside candidate and Builder control. Follow the paused upgrade procedure. Check the startup diagnostic, `mw state`, the served revision and the recorded queue. An absent binding, different digest, changed command or unrelated project must stop startup. Never insert or update a binding to make this pass.
4. Fresh individual, speculative and combined candidates run the entire original adapter in the disposable checkout as on the previous release. The adapter owns fresh offline inputs and isolation. Historical assignments retain the separate `/work` namespaces and verified migration bundle. There is no retry through the other branch. Check the private report for `approved legacy isolated full gate` and the actual suite evidence before continuing dispatch.
5. For rollback of the engine alone, pause and wait for assignments to settle, restore the previous working engine through the normal rollback procedure, remove the compatibility environment setting and verify the same policy and unfinished work. Keep the original project and adapter intact. The compatibility startup path changes no stored policy or work. Once the queue is fully live, pause and remove the setting before adopting the explicit policy below.

The [first suite rollout](testing.md#first-trusted-suite-rollout-on-a-bound-project) can retain this exact adapter even with archived history, and the reversible [early review](early-review.md#approved-legacy-isolated-projects) opt-in can toggle `EarlyReview` on the same terms. Only `extend-suites` and `extend-early-review` accept separate current and proposed legacy policy approvals: the current `MW_LEGACY_ISOLATED_POLICY` must match the exact bound digest, the proposed `MW_LEGACY_ISOLATED_NEXT_POLICY` must name the staged policy by its full digest, and the staged file may differ from the bound one only in the fields that command owns (suites for `extend-suites`, `EarlyReview` for `extend-early-review`). Ordinary loading and all other extensions remain strict. The paused binding swap requires a new runtime approval before restart. Never reuse the previous digest for the extended policy.

Rehearse both fresh and resumed work before extending. Historical `/work` checks still cannot write private receipts. If a new required suite applies there, verify that the existing trusted route can deliver its receipt or defer rollout. Keep local reuse attestation unset for adapters that can move execution to another host.

For a separately reviewed adapter that implements the private progress protocol, the operator can also set `MW_LEGACY_TEST_PROGRESS_POLICY` to the same approved digest in the Coordinator environment. This enables `MW_TEST_PROGRESS` and `MW_TEST_DEADLINE_MS` only on the fresh branch. Keep both values outside sandboxes and remote requests. The adapter must enforce containment before local execution, measure the job's own kernel OOM counter and attest a kill with exit 82, or attest an execution deadline with exit 78. Both require a matching private receipt for the candidate. Unknown interruptions remain infrastructure retries. Remove the extra setting when rolling back the adapter.

Rehearse on a disposable Linux host with local PostgreSQL and bubblewrap from `v3/` using `MW_REQUIRE_DATABASE_TESTS=1 MW_REQUIRE_SANDBOX_TESTS=1 go test -count=1 ./internal/runner -run 'TestLegacyIsolatedUpgrade|TestMigrationSandbox|TestSandboxUpgradeAndMissingBundle'`. The rehearsal opens and reopens the original binding with unfinished work, rejects unauthorized upgrades, runs an isolated full gate through success, assertion failure, infrastructure failure and capacity holds, and checks historical dependency tampering. Repeat with the actual reviewed adapter and a buildable failing test on a disposable installation before approving production. A worker must never change host settings or install an adapter.

### New projects and planned policy changes

Audit the project JSON, legacy `Verifier` and every wrapper before publishing to an automatic feed. In particular, the self-hosting Mainworks command used `/work` for a historical build and the host `isolated-test` branch for the full fresh gate. Both runs now start in `/work`. The loader refuses production sandbox commands containing `/work`, `PWD` or `pwd` and shell branching together. This conservative check can flag harmless guards and cannot inspect external adapters or indirect shell expressions. Review the actual commands even if loading succeeds.

Keep the previous release and timer disabled for upgrades until the full gate is qualified. Finish all work under the old policy, pause, back up the configuration and confirm every item is live. Changing `TestRunner` changes policy. Never change the binding with unfinished work. Prefer running the complete offline gate in both contexts. If it needs an independent capable host, provision `TestRunnerNested` with an absolute operator-owned offline wrapper for the **entire** previous full gate, including pinned inputs, slot controls, isolation, suite receipts and assertion handling. A trusted project command can request that route before executing any candidate code. For example, replace the historical placeholder with the existing approved historical command before installing this policy.

```sh
case "${MW_CHECK_CONTEXT-}" in
  candidate) exit 79 ;;
  historical) /usr/bin/approved-historical-check ;;
  *) exit 75 ;;
esac
```

The wrapper gets the exact checkout and revision. It must provision and verify its own pinned dependencies inside its isolation boundary. It cannot assume the first namespace's `/dependencies` survives routing. Never run candidate commands directly on the host. A missing context must stop, including on an older engine. Keep dispatch paused while installing the reviewed policy and engine through the [upgrade procedure](upgrade.md). Restart all readers of the project file and confirm `mw state` accepts the binding. Restore the old policy with the old engine on a paused, fully drained rollback.

First rehearse on disposable projects with the new binary. Confirm the historical branch still runs every recorded check. For a fresh submission, introduce a failing test that still builds and require a full gate failure, then verify the corrected candidate passes all original suites. Check missing inputs, receipts and host capacity fail closed. Keep the old installation if equivalent coverage cannot be demonstrated.

## Nested V3 rehearsal inside a split shard

`tests/v3-repository-migration.test.ts` builds V3 and runs the complete `go test ./...` as a new, independent Go build and gate. When the outer gate runs that file inside a [`mw-gate split`](premerge.md) shard, the rehearsal's child environment copy drops the outer controls `NODE_TEST_CONTEXT`, `MW_GATE_NESTED` and `MW_GATE_SPLIT`, so inner `mw-gate` fixtures such as `TestBaselineVerdicts` resolve their own selection instead of the outer shard's inventory. Only that child copy changes: `process.env`, the outer worker's routing, slice, coverage and receipt, baseline classification, the Go build and test and the migration checks stay as they are. There is no global environment change and no change to policy, adapters, time limits, selection or retries. An outer assignment that still reached an inner gate fails closed and is never credited. From `v3/`, `go test ./cmd/mw-gate -run 'TestSplitOuterAssignmentNeverReachesAnInnerGate|TestSplitShardWithNestedGateKeepsReceiptIntegrity'` proves this offline with a real valid assignment for a different inventory: the inherited assignment fails closed, the isolated nested gate runs its full inventory, and outer receipts still verify exactly once per shard. The operator re-proves the full positive and negative two-host trial before activation.

## Trusted npm integrity check

Any lockfile change makes `sha256sum -c` exit 75, an infrastructure retry. That is right for a dependency update, but Mainworks #5989 only removed the integrity field of the unchanged `node_modules/zod` 4.4.3, and the four-item batch kept retrying instead of returning the item to its Builder. Projects that follow this npm offline pattern can run a trusted check that tells the two apart. The installed `mw` binary compares the candidate's `package-lock.json` with the approved lockfile inside the pinned bundle. It reads both files as data and never executes candidate code.

Run it at the start of the native `TestRunner`. That is the step adaptive batching shares, so a failure splits the batch and normal isolation reruns each member alone. Do not add it to `RehearsalChecks`: rehearsal projects always run individually and tag rehearsal releases. Replace `npm test` with the project's existing Test Runner command:

```json
{
  "ReleaseStrategy": "adaptive",
  "TestRunner": "/usr/local/bin/mw npm-integrity-check <64 lowercase hex digits from sha256sum deps.tgz> package-lock.json /private/mainworks/deps.tgz\nnpm test"
}
```

This host-path example applies only without `MigrationSandbox`. Inside the sandbox use `/dependencies` and a trusted executable available under `/usr/bin`, never a candidate executable or a private host path. The check verifies the bundle SHA256 from its own arguments on every run, then the bundled `lock.sha256` against every byte of the bundled `package-lock.json`. Nothing is extracted or rebuilt. The Test Runner command and pinned digest are part of project policy.

- Exit 0: every package path in the approved lockfile keeps its version, resolved artifact and integrity checksum. The rest of the Test Runner continues.
- Exit 1, a test failure: the candidate removed or changed the integrity checksum of a package path whose version and resolved artifact still match the approved lockfile. The output names each package path, version and approved checksum and tells the Builder to restore them.
- Exit 75, an infrastructure problem: the bundle is missing, differs from the pinned SHA256, is not a readable archive, lacks `package-lock.json` or `lock.sha256`, or its `lock.sha256` does not match. A genuine dependency update, meaning a package path added, removed or moved to another version or resolved artifact, also exits 75 because the bundle is stale for that change. The job retries without blame and the output lists the affected paths with repair guidance: rebuild `deps.tgz` from the approved lockfile on main with the recipe above and update the digest in the policy. Never build a bundle from candidate input.

When a candidate both removes a verified checksum and changes dependencies, the removal is reported so the Builder can fix it first. Findings print package paths, versions and checksums, never resolved URLs. Any URL-like value appears as `[url]`, because the output reaches the ledger and the Builder reason.

Verify the installed runner in an approved checkout of main before changing the policy:

```sh
SHA=$(sha256sum /private/mainworks/deps.tgz | cut -d' ' -f1)
/usr/local/bin/mw npm-integrity-check "$SHA" package-lock.json /private/mainworks/deps.tgz; echo "exit $?"
/usr/local/bin/mw npm-integrity-check; echo "exit $?"
```

The first command prints a `clean` summary and `exit 0`. The second prints usage and `exit 75`. In a source checkout, `go test ./internal/runner -run NpmIntegrity` from `v3/` covers clean, removed checksum, dependency update, invalid bundle and mixed batch outcomes with offline fixtures. The mixed batch test needs the test database like the other batch tests.

## Migrate the snapshot-check status handler

Mainworks #279 (event 6302): both approved hosts refused capacity for 15 minutes, no check ran, and the trusted router returned 75. The identical `Preflight` and `PostMerge` snapshot checks wrapped the trusted tar / full-check / tee producer pipeline with `|| exit 1`, so the pipeline surfaced exit 1 and the operator was charged a third code failure for infrastructure. From this release the reviewed operator migration `mw repair-check-status NEW_PROJECT.json` moves a bound project to the corrected policy. Everything else — commands, success path, remaining checks, thresholds, environment and project settings — must stay byte-identical; the proposal is accepted only when the two snapshot checks remain identical to each other and pipefail is active at the trusted pipeline: a standalone `set -euo pipefail` (the installed OpenSDR form) or legacy `set -o pipefail` directive line before the trusted pipeline, or the exact wrapped first line `exec /bin/bash -ec 'set -euo pipefail` of the installed approved command (a mention in a comment, a directive only after the pipeline, or a later `set +o pipefail` before the pipeline is refused, because PIPESTATUS would no longer be protected), and the single change replaces the `|| exit 1` suffix of the one trusted pipeline line with the pinned handler that captures `PIPESTATUS` immediately. The trusted line is the exact reviewed pipeline `tar -cf - . | "$root/full-check" "$MW_ID" "$base" "$MW_REVISION" |& tee "$log"` ending in the status suffix; the matcher pins this line byte for byte (not a loose grep), and the reviewed approved command may carry further `|| exit 1` occurrences on other lines, which stay untouched. The pinned handler is:

```sh
tar -cf - . | "$root/full-check" "$MW_ID" "$base" "$MW_REVISION" |& tee "$log" || { codes=("${PIPESTATUS[@]}"); (( codes[0] == 0 && codes[2] == 0 && codes[1] == 1 )) && exit 1; exit 75; }
```

The handler checks the whole three-stage vector: only pack=0, worker=1, log=0 is a genuine worker assertion and stays a failed check (exit 1). Every other nonzero outcome — pack, log, worker 75, signal, transport faults and any simultaneous combination such as (1,0,0), (0,0,1), (1,75,0), (0,1,1) or (0,1,2) — is infrastructure exit 75. A successful pipeline falls through and every remaining check runs. There is no log parsing, no verdict from candidate output, no retry budget change and no blind retry.

Plan, apply and recover on a paused, fully drained ledger:

1. **Verify.** Independently review the bound project (read-only policy query) and the proposal against this section. The swap refuses ambiguous, unrelated or partial changes, and ordinary `extend-checks` keeps refusing replacements of existing checks.
2. **Pause.** `mw pause`, then confirm with `mw state` that nothing is assigned and no lease is active. The drain allows only idle `ready`/`building`/`rework`/`queued`/`held` rows with no candidate, outstanding release, publication, repairs or recheck; archived and live rows — including archived imports parked for history — never hold the drain. Back up as in [upgrade](upgrade.md).
3. **Apply.** `mw repair-check-status NEW_PROJECT.json`. The transactional swap compares the bound digest, swaps the binding and records one `repair-check-status` row in `mw3_policy_history`. Work items, Builders, counters, gates, epochs and failures stay untouched and the project stays paused.
4. **Switch and resume.** Point every Coordinator, dashboard, operator and CLI process at the new project file, confirm `mw state` accepts the binding, then resume.
5. **Roll back.** On a paused, fully drained ledger, apply the same command with the original project file: the swap is exact in both directions on the one trusted line, the history row names the exact old and new digests for review, and any other edit stays refused. Ordinary `Bind` stays strict and never accepts a policy change with unfinished work.

Behavior after the migration, proven by `TestRepairCheckStatusBashBehavior` and the full three-stage vector test `TestRepairCheckStatusVectorBash` (real Bash, all 27 combinations) in `internal/runner`: success continues all remaining checks; assertion 1 with healthy pack and log stays failed; worker 75 and transport, pack and log faults exit 75; simultaneous faults exit 75; and no result ever passes without the pipeline's evidence. These two tests prove Bash exit behavior only — not ledger accounting. The ledger outcomes are proven separately by `TestRepairCheckStatusLedgerOutcomes`, which drives the migrated Preflight command through `Project.snapshotCheck` on disposable work against a real database and asserts, for every subtest, the exact pipeline exit code and the outcome `Project.snapshotCheck` itself records: an isolated log fault (healthy worker, failing tee) and simultaneous faults with a live worker assertion (prod 1 with a failing tee or failing pack, and worker 75 with a failing tee) finish as retries, as do worker 75, signal, pack and missing-worker-evidence faults, all with the failure budget unchanged (no defect charge, bounded ledger backoff, no verdict); a genuine worker assertion 1 with healthy pack and log charges one failed check; and the old `|| exit 1` template charging exit 75 as a defect is pinned as the reason for the migration. `TestRepairCheckStatusTransportLedgerOutcomes` proves the remote path: a lost transport receipt finishes as a retry with no defect charge and the pending attempt stays fenced with no blind rerun. `TestRepairCheckStatusAcceptsOpenSDRTemplate` pins the installed standalone `set -euo pipefail` template in both directions, and `TestRepairCheckStatusAcceptsWrappedOpenSDRTemplate` pins the exact wrapped installed form — first physical line `exec /bin/bash -ec 'set -euo pipefail` with the wrapper quote closed at the very end and a further bare directive after the pipeline — in both directions, refusing the sole directive only after the pipeline, a commented directive, a `set +o pipefail` before the pipeline (which really would let a worker 75 fall through as success under Bash), a different wrapper shell and an altered command. The `cmd/mw` ledger test `TestRepairCheckStatus` proves the policy-swap side — unpaused refusal, drained-guard refusals, the transactional binding swap, history rows and the CLI rollback — not the Bash or accounting outcomes.
