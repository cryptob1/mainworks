# Resume a Builder in the local pilot

If an account runs out of credits, the trusted Builder wrapper should exit 75. A manual run stops. The loop retries after a delay and parks the item at three consecutive infrastructure failures. Restore capacity or select another approved account in the external wrapper, keep the project configuration unchanged and use `mw step ID` to resume a parked item. Mainworks rejects configuration changes while work is unfinished. Account selection and budget authority remain external.

The next Builder sees `MW_RESUMED=1`, the same title, criteria, original repair reason, previous submission when applicable, and a fresh detached checkout. Before the first submission, a resume merges saved edits onto current main using their original base. When edits overlap, the Builder receives both sides of text conflicts and a path list in `MW_REPAIR_CONFLICTS`. Resolve the markers before committing. An interrupted resolution stays on that base. A binary or delete/modify conflict or divergent history keeps the original base and saved files intact. Edits on top of an accepted submission also stay on their original repair base. If there are no edits after recovery, the Builder starts on current main and reconciles any prior submission there. A migration rehearsal stays pinned to its audited revision and stops if main moves. Inspect `git status` and `git diff`, finish the work, run checks and commit. A wrapper that normally copies starter files should skip that step on resume. Edits from local commits, staged files and working files return as **unstaged changes**. Local commit history and staging choices are discarded. The Test Runner still integrates against current main and all subsequent checks still apply.

## What survives

1. Before launching the Builder the Coordinator writes a private marker next to the bare repository in `<repo>.mw-recovery/<work-id>/checkpoint.json`. The checkout is a sibling of the marker. Keep the parent directory writable and private. The ledger supplies the brief on every assignment. The marker binds the edits to the title, criteria and previous submission.
2. After a timeout, Builder crash or unsuccessful exit, the Coordinator compares the working files against the tree the Builder started from using a separate Git index: the original base, or for a repair of an accepted submission the snapshot of the reconciled checkout recorded before the Builder started. It atomically replaces the marker with the edits before removing the interrupted tree. A failed save leaves the active checkout available. The pilot limits saved edits to 32 MiB, counting only the Builder's own changes. If exceeded, move large generated files out of the active tree before retrying.
3. If the Coordinator itself dies, wait for the assignment lease to expire. Check that any detached child processes have stopped. The next claim on the same host recovers the marked tree before replacing it. This covers process loss on an intact filesystem. Disk loss, incomplete writes inside an edited file and background processes continuing to modify files remain risks.
4. After a successful submission the Coordinator waits for the ledger to accept the handoff before deleting the work item's recovery directory. A later rejection begins a fresh repair checkpoint that reconciles the submitted commit onto current main, as described below.

## Repair of an accepted submission

In-progress recovery and repair of an accepted submission are separate. An interrupted attempt resumes from its saved edits as described above. When the ledger returns a submission it already accepted, for example after a rejected review or a failed test, the next build starts a new checkpoint bound to the same title, criteria and that submission, and prepares the checkout from it:

1. Check out current trusted main, exported as `MW_BASE`.
2. Apply the prior submission, exported as `MW_PRIOR_SUBMISSION`, with an ordinary Git three-way merge (`git merge --squash`). Normally Git uses the common ancestor. If main was rewritten and no longer descends from the accepted submission base, the Coordinator uses that exact Builder event’s base for the three-way merge. This carries only the submitted changes, including deletions. A later test base cannot substitute for the original. Saved edits resume against the same reconciliation they came from. When the prior submission already landed on main nothing is applied. HEAD stays at `MW_BASE` and the reconciled result is staged, so the submission remains one complete change directly on top of current main and its only parent is the base.
3. `MW_REPAIR_START` names the repair starting commit, which equals `MW_BASE`. The Builder adds its deliberate repair edits and commits them together with the staged reconciliation. A launcher that commits the whole tree and a launcher that applies a small incremental patch both submit the prior implementation plus the repair. See the shared protocol in [launcher-context.md](launcher-context.md).
4. A conflict is never accepted silently. Conflicted paths keep unmerged index entries; content conflicts also carry standard conflict markers labelled `HEAD` and the full prior submission ID, while modify/delete, rename/rename and directory/file conflicts have no markers. `MW_REPAIR_CONFLICTS` names a file listing them and the checkpoint records them. The Builder resolves, stages and commits. A plain `git commit` refuses while unmerged entries remain, so such an attempt ends unsuccessfully, its edits are saved like any interrupted attempt and nothing is submitted. `git commit -a` and `git add -A`, however, collapse unmerged entries into whatever the working tree holds, so Git alone does not stop a marker-less conflict, or one of Git's renamed conflict copies such as `x~HEAD`, from being committed. The Coordinator therefore checks the submitted commit against the recorded snapshot of the checkout as received. A submission fails while one of those paths still contains the closing marker line `>>>>>>> ` followed by `MW_PRIOR_SUBMISSION`, while a conflicted path is committed exactly as received (a modify/delete file left with main's content, which would silently drop the prior's intentional deletion, both rename/rename targets, or a directory/file conflict left as is), or while one of Git's renamed conflict copies is still committed. To keep a conflicted path exactly as received on purpose, for example main's edit of a file the prior submission deleted, write the path on its own line to the file named by `MW_REPAIR_KEEP`; the attempt log records each kept path for the independent review. Other marker-like lines, such as a documented merge conflict example, are legitimate content. A repair whose committed tree equals the clean reconciliation, or with conflicts the checkout as received, also fails, because it adds no deliberate repair edit. `git merge --abort` does not work after a squash merge, and `git reset` or a checkout of `MW_BASE` discards the reconciled prior work. To redo one conflicted path while its unmerged entries remain, use `git checkout -m -- <path>`.
5. `$HOME/previous` holds a checkout of the prior submission for reference. It is an ordinary writable checkout, so treating it as read-only is a convention. Nothing in it is submitted and launchers must not copy files from it.

An interrupted repair with saved edits resumes on the same base by repeating the same reconciliation from Git and then restoring the saved edits on top of it. The prior submission is staged again exactly as on the first attempt, so a launcher that commits with `git commit -a` still submits it, and prior files the recovery filters skip, such as `.env.example`, return from Git rather than from the saved edits. Before the Builder starts, and again on every resume before the saved edits return, the Coordinator records a snapshot of the reconciled checkout exactly as the Builder receives it, conflict marker files and directory/file victims such as `x~HEAD` included, using a scratch index and a private `objects` directory beside the marker; nothing from it enters the bare repository. The saved edits are measured against that snapshot, so they carry exactly what the Builder changed: deletions of prior files, files restored to their base content with `git checkout $MW_BASE -- <path>`, restored prior deletions and conflict resolutions all survive, while unchanged prior files and untouched conflicted paths are never saved and never count against the 32 MiB budget. Saved deletions are applied before any saved file is written, so a directory/file conflict resolved by keeping the file side, which deletes the reconciled directory and the renamed copy such as `x~HEAD`, resumes with the kept file in place; a directory that still holds files is never discarded and stops the restore loudly. A saved conflicted path whose recovered content no longer carries the closing marker is staged as resolved, while untouched conflicted paths (including marker-less modify/delete, rename/rename and directory/file conflicts) and paths that still carry the closing marker keep their unmerged entries. A restored file the reconciliation deleted returns untracked, so commit it with `git add -A`. Recorded conflicts and the reconciled tree are still checked at submission. As for any interrupted attempt, Builder edits to files the recovery filters skip are not recovered.

The ledger keeps the prior head, original criteria, rejection findings, epoch and checkpoint ownership unchanged, and the prior submission stays reachable under `refs/mw/submissions/`. The final head passes the Test Runner, review and validation independently like any submission. Nothing from the reconciliation enters the bare repository until the Builder's final head is submitted. Fake Builders in tests that rewrite identical bytes must make a distinct repair edit, because the prior implementation is already staged and resubmitting it unchanged fails. Fake Builders that resolve a conflict read main's side with `git show "$MW_BASE:<path>"`, because the working file carries the conflict markers.

`TestRepairReconcilesPriorSubmission`, `TestRepairResumeKeepsPriorWork`, `TestRepairExposesConflicts`, `TestRepairKeepsDeletionsAndMain`, `TestRepairAfterPriorLanded`, `TestRepairResumeKeepsRevertsToBase`, `TestRepairResumeKeepsUnresolvedModifyDelete`, `TestRepairResumeKeepsUntouchedConflicts`, `TestRepairResumeKeepsFileSideOfDirectoryConflict`, `TestRepairResumeLargePriorFile` and `TestRepairRefusesConflictsCommittedAsReceived` reproduce a prior implementation, a changed main and a tiny test fix on disposable synthetic Git repositories, for native and patch-based launchers, fresh and resumed, including reverts to base content, restored prior deletions, conflicts resolved by taking main, untouched and resolved modify/delete conflicts across resume, untouched content and directory/file conflicts that stay unmerged and unsaved across resume, directory/file conflicts resolved by keeping the file side in both directions across resume, a large prior file across repeated interruptions, and directory/file, modify/delete and rename/rename conflicts committed as received with `git commit -a`, which are refused while a path kept deliberately through `MW_REPAIR_KEEP` is accepted, and check the final submitted diff and that the submission's only parent is current main.

## Boundaries

Recovery carries regular file contents, executable bits and deletions. It skips ignored untracked files, symlinks, Git metadata, hooks, local config, the temporary home, common credential paths and recognized key or token patterns. Some legitimate files matching these filters may need recreation. Never place secrets in the checkout, brief or command output. Pattern matching cannot identify arbitrary credentials or sanitize code intentionally committed for submission. This feature is for trusted single-host projects. It does not provide isolation, cross-machine transfer or backup.

When a tracked regular UTF-8 text file already contains a recognized sensitive-looking line verbatim in the exact trusted starting tree (the original base or reconciled repair snapshot) and the Builder's own edits are non-sensitive, checkout capture preserves the safe edits using a compact, bounded base-anchored line reference (`Ref`). The checkpoint records only the trusted identity (brief, base, starting tree, epoch, blob SHA-256), strictly ordered original line ranges with their SHA-256 digests, and the non-sensitive inserted or replacement lines—never the matched bytes. Capture omits the file if the filename is private, the file is untracked or non-regular, any added, edited, copied, moved or cross-line-boundary bytes match `privateData`, or the file exceeds the reference bounds (2 MiB file size, 20,000 lines, 512 edit distance, 512 operations, 512 KiB stored replacement text, within the existing 32 MiB total edit limit). Restore reconstructs the file strictly from the immutable Git object store, never from a mutable working file, and fails closed if base, tree, brief, epoch, binding, blob digest, line digests or non-sensitive edit checks cannot be verified. Native scratch exports (`BuilderSnapshots`) remain at least as restrictive and continue to omit any file matching `privateData`.

## Native Builders on a scratch copy

Some Builders copy the checkout into disposable scratch, for example with `scripts/worker-scratch`, and edit only that copy. The Coordinator checkout then looks clean, so a SIGKILL, timeout, reboot or Coordinator restart would save nothing. `BuilderSnapshots` is the documented opt-in for such adapters. Without it nothing changes: no variable is set, no export directory exists and checkpoints keep their exact shape.

1. With `"BuilderSnapshots": true` in the project file each Builder assignment gets a private export directory beside its checkout, `<repo>.mw-recovery/<work-id>/export`, outside the tree, the temporary home and any scratch. Before launch the Coordinator replaces that directory and writes `binding.json` with the project repository, work ID, brief digest, original base, prior submission and assignment epoch. The Builder receives `MW_SNAPSHOT_DIR` and `MW_SNAPSHOT_BINDING`.
2. The reference adapter `scripts/scratch-snapshot` runs beside the native Builder. Every 30 seconds by default, and never less often than every 60, it compares the scratch copy with the starting tree through a temporary Git index and exports tracked changes, safe new files, executable bits and deletions. It writes a temporary file, syncs it, checks the binding again and renames it to `snapshot.json`, so an interrupted write keeps the previous complete snapshot. It changes nothing in scratch and rewrites nothing while the edits are unchanged. It skips ignored files, symlinks, Git metadata and the private names and contents listed under Boundaries, keeps at most 32 MiB of file data and reports omissions as counts only. It exits 3 once the binding changes or disappears, so a writer from an earlier assignment stops.
   For repairs the binding also names the reconciled tree in `repair_tree`. Compare against that tree using the Coordinator's private Git objects so a deliberate return to the main version survives a hard stop. Update the trusted snapshot adapter alongside the Coordinator. A missing tree or unrecognized binding cannot produce a replacement snapshot.
3. After a timeout, crash, SIGKILL or unsuccessful exit, and on the next claim after the Coordinator died, capture reads the checkout first. Only when the checkout holds no edits does it read `snapshot.json`. It refuses a snapshot whose binding differs in any field, which rejects stale writes from an earlier epoch, an incomplete or unreadable file, a symlink, any hash mismatch and more than 32 MiB of data. It filters names and contents again, writes the edits into the checkpoint and only then deletes the export directory, so a snapshot restores once. The next eligible Builder, with any account or adapter, receives `MW_RESUMED=1` and a fresh checkout of the original base with the edits unstaged. Its assignment detail records a count-only note such as `Restored 3 scratch snapshot files, 2 omitted for privacy or limits` or `Scratch snapshot ignored: written for another assignment`.
4. A successful submission removes the recovery directory with its export. A new brief replaces the export before launch.

Snapshots are recovery only. They never approve, test or credit work, never count as a submission and never skip the Test Runner, Code Reviewer, Validator or any other gate. Builder history, reviewer independence, retry limits and account failover apply unchanged. The setting stays outside the policy key like `LeadQA`, because it changes no check.

### Adopt scratch snapshots

1. Keep credentials out of scratch. The filters cannot recognize arbitrary secrets.
2. Wrap the native Builder so it starts the adapter after copying the checkout and stops it before bringing results back. On resume (`MW_RESUMED=1`) copy the restored checkout, which already holds the edits, instead of starter files.

```sh
. /opt/mainworks/v3/scripts/worker-scratch
worker_scratch /srv/mw-scratch || exit $?
cp -a . "$work/tree"
python3 -I /opt/mainworks/v3/scripts/scratch-snapshot --parent $$ "$work/tree" &
snapshot=$!
(cd "$work/tree" && native-builder) && status=0 || status=$?
kill -TERM "$snapshot"; wait "$snapshot" || :
[ "$status" = 0 ] || exit "$status"
# Bring the result back into this checkout and commit here as usual.
```

3. Add `"BuilderSnapshots": true` to the project file and restart the `mw` processes, which load the project once. A checkpoint written before the switch keeps its legacy behavior until its next assignment.
4. Prove it offline before relying on it: `python3 v3/tests/scratch-snapshot.py` and `v3/scripts/verify-runner`, which runs `TestScratchSnapshotSigkill`, `TestScratchSnapshotCoordinatorRestart`, `TestScratchSnapshotRejects`, `TestScratchSnapshotRepeatedInterrupt` and `TestScratchSnapshotLegacy` on disposable repositories and scratch copies. `TestScratchSnapshotRepeatedInterrupt` proves that repeated interruptions keep the newest complete export and that a missing export keeps the edits already restored. Neither touches a live service.
5. To stop, remove the setting and restart `mw`. Remaining export directories disappear with their recovery directories.

Clean up by hand only while no runner holds the work lock (`<repo>.mw-recovery/<work-id>.lock`). Removing `<repo>.mw-recovery/<work-id>/export` deletes only snapshots and the binding; never delete `checkpoint.json` while the work is unfinished.

Test Runner job homes, snapshot checks and isolated-test scratch are separate disposable directories with their own lifetime lock. Their disk floor for the selected trial profile and the recovery of directories a killed run left behind are described in [Run legacy checks offline](migration-checks.md#scratch-disk-floor-and-abandoned-scratch).

## Account failover

With named Builder accounts, a retry prefers an alias that already built the item, so ordinary rework keeps its context. When that alias is unavailable at resume, for example out of credit, dispatch tries the other eligible Builders in pool order. The new alias receives `MW_RESUMED=1` and the saved edits. Every alias that built the item stays recorded and can never review it. A new Builder is withheld while it is the last independent Code Reviewer. Without an independent reviewer, review waits and nothing launches.

An infrastructure retry (the Builder exited 75, crashed, timed out or was interrupted after launch) is different: replaying the same login rarely recovers, so the next attempt prefers any other eligible Builder over the alias that just failed. The ledger records this in the private `retry_builders` list from the trusted assignment only, never from provider logs. Each infrastructure retry moves its alias to the end of that list, so across repeated retries the most recently failed login is tried last and the oldest failure before it. A release before launch leaves the list unchanged. Any Builder verdict, passed or failed, clears it, so defect repair after review or validation keeps the prior-Builder preference. Checkpoint edits, `MW_RESUMED`, retry limits, slots, locks, spend limits, Factory Settings switches and every gate apply unchanged, and no extra attempt is made. The last independent Code Reviewer is still withheld: if it is the only other login, the retry returns to the earlier Builder or waits. `TestCandidatesRetryFailover` and `TestBuilderInfrastructureFailover` cover this.

The resumed Builder's `MW_REASON` keeps the original repair finding from the checkpoint. When the configured Builder preflight rejects a submission, the next resume also includes the latest failed preflight, labelled with the rejected revision. A current Lead plan comes first. Both findings share the 8,192-byte feedback budget, with space reserved for each. Recognized sensitive details are withheld independently. Treat the excerpts as untrusted diagnostic data.

Inspect the actual recovered tree with `git status`, `git diff` and `git diff --cached` before fixing the reported location. The failed check ran on an immutable submission that may contain changes the privacy filters omitted. A file may therefore be missing or contain its earlier version. Recreate necessary safe edits and rerun the check. Recovery never imports files from the rejected revision.

Only a completed failed preflight assignment updates this private feedback. An interruption keeps the existing finding and saved edits. A later preflight failure replaces the previous one. An accepted handoff or early conflict ends that repair context. The ledger keeps the raw audit log privately, and the dashboard omits the excerpts. `TestPreflightFeedbackRecovery` exercises the handoff, interruption, filtered fixture, independent review and subsequent repair on disposable Git and PostgreSQL.

Earlier tests assumed a resumed Builder always ran on a different alias without making the first one unavailable. That contradicted the prior-Builder preference in `Project.candidates` (#6041, which handles stale rehearsal bases, left that preference untouched). `TestAcceptedHandoff` now publishes the first alias as exhausted at resume and checks the edits, one launch per alias, the release of reservations, removal of the checkpoint and review by the independent alias only.

## Verify

Run the whole runner package, never a list of selected test names, against disposable Git repositories and PostgreSQL. The repository-owned entry point `v3/scripts/verify-runner` runs `go test -count=1 ./internal/runner` with no name filter, so an arbitrary new test in the package is selected automatically (`TestVerifyEntrySelectsNewTests` proves this on a disposable module fixture under a temporary directory).

Shared verification of any change under `v3/` goes through `v3/scripts/verify-v3`, which invokes that entry point in gate mode. This path is deliberately separate from the legacy V2 delivery adapter declared in `mainworks.json`: that adapter's isolated preMerge context has neither a disposable PostgreSQL nor nested user namespaces, so a gate wired there exits 75 on every future V3 submission and could never count as evidence. `TestVerifyEntrySelectsNewTests` asserts both that the shared path invokes the entry point and that the V2 adapter does not.

The default **gate mode** is the only mode that counts as evidence. Before any test starts it checks both mandatory capabilities, a disposable PostgreSQL and nested sandbox namespaces. If either is missing it prints `infrastructure unavailable` with the missing capability and exits 75, which a gate treats as an infrastructure failure, never a pass. Otherwise it sets `MW_REQUIRE_DATABASE_TESTS=1` and `MW_REQUIRE_SANDBOX_TESTS=1`, and `MW_QUEUE_BENCH=1` when the package contains the queue benchmark (a test reading `MW_QUEUE_BENCH`, such as `TestOrderedQueueSixtyThreeWaiting`), so the benchmark runs instead of skipping. Without the benchmark, as on the current base, that flag stays unset. Gate mode refuses test filters, runs verbosely and exits 75 if any test skipped other than the external `TestDashboardProducerTrial`. Exit 0 means the whole package ran and passed. Exit 1 means a test failed. `TestVerifyEntryGateRefusesMissingCapability`, `TestVerifyEntryGateRefusesSkips` and `TestVerifyEntryGateEnablesQueueBench` cover these paths.

`MW_VERIFY_MODE=partial` is for developers only. Missing capabilities turn into skips with a `PARTIAL run` warning and the run is labelled `not gate evidence`. An explicit `MW_REQUIRE_DATABASE_TESTS=1` or `MW_REQUIRE_SANDBOX_TESTS=1` still makes a missing capability fail. `MW_VERIFY_WITHOUT="database sandbox"` treats capabilities as missing, which can only make the gate refuse. `MW_VERIFY_PARALLEL` bounds concurrent tests, 2 by default, so the package's disposable clusters and bwrap sandboxes do not exhaust the host's user namespaces while other suites share the machine. The entry point defaults `CGO_ENABLED=0` because the package is pure Go.

Prerequisites for a gate run. All are mandatory except the external dashboard trial. A missing one makes the gate exit 75, never pass:

- `git` and `python3` on PATH. Each test creates its own bare repository with `demo/setup.py`.
- PostgreSQL. Set `MW_TEST_DATABASE_URL` to a disposable database, or install `initdb` and `pg_ctl` (or set `MW_TEST_POSTGRES_BIN`) so `internal/pgtest` starts a private cluster per test. The private cluster refuses to run as root.
- `/usr/bin/bwrap` able to create user, mount and network namespaces and read `/proc/self/ns/net`, for the rehearsal and migration check tests. Container nesting depth or exhausted `/proc/sys/user/max_*_namespaces` make this unavailable.
- Go module dependencies available offline, a populated module cache or vendor directory, as the gate image provides with its dependency bundle.
- `node` on PATH with the `playwright` package resolvable from `v3/scripts`, either from a parent `node_modules` or through `NODE_PATH` (for example `NODE_PATH=/node_modules` when the gate image mounts its dependencies there). `TestInteractiveRealBrowser` drives the shipped `qa-interactive-wrapper.cjs` and `qa-interactive.cjs` in a real browser and skips without them, so the gate exits 75 (seen at `interactive_test.go:419`).
- A Chromium for that test: `CHROMIUM` set to a system binary such as `/usr/bin/chromium`, or Playwright's own Chromium installed under `PLAYWRIGHT_BROWSERS_PATH` (default `~/.cache/ms-playwright`).
- `MW_QUEUE_BENCH=1` for queue benchmark coverage when the package contains it. Gate mode sets it automatically, so never allowlist the benchmark's skip. Set it yourself only for partial or direct `go test` runs.
- `TestDashboardProducerTrial` is an external trial and skips by default. It needs `MW_DASHBOARD_TRIAL_REPO`, a bare mirror whose main is the running V3 pilot, and `MW_DASHBOARD_TRIAL_PRODUCER`, an external ScenarioProducer observing that pilot. Its skip means the external trial was not exercised, not that it passed. Run it separately against those prerequisites and record the result.

Evidence for future work: on merged tree 82b7cc9da136 a gate run with fresh PostgreSQL, the dashboard trial repository and producer and offline nested bwrap passed 68 tests and exited 75 because `TestInteractiveRealBrowser` skipped. Adding Playwright under `/node_modules` and `CHROMIUM=/usr/bin/chromium` passed all 69 top-level tests with no skips in 94s. Combined offline with #6085, `MW_QUEUE_BENCH=1`, `NODE_PATH=/node_modules`, `CHROMIUM=/usr/bin/chromium`, a real dashboard producer and PostgreSQL passed all 82 top-level tests with no skips in 213s.

Record the command, commit and full `go test` output with each change to this package. Label any partial run as partial in the evidence.

## Recover a refused deployment with a verified descendant

A self-hosting project can deadlock in deployment. A merged revision passes its post-merge checks, but its deployment refuses (for example its dashboard refuses to start), the Deployer exits 75 and the item parks after three retries. A later merge that repairs the refusal can never ship, because parallel publication deploys strictly in publication order. Never retry the parked deployment blindly and never edit ledger rows. `mw recover-deploy` is the supported, paused recovery: it folds the parked merge and every later waiting merge into the deployment of the newest merge, with the same repair group semantics used after a failed live check.

It records the recovery in one transaction under the dispatch lock, or changes nothing. It refuses unless all of these hold:

- The project is paused and no work item has an owner, a lease or an interrupted assignment.
- No attention hold, unfinished failed release or pending live check (a `released` item) exists, no waiting merge already belongs to a repair, and every shared group of a waiting merge is complete and still merged.
- The parked item has exactly the given ID, epoch and merged candidate, passed its post-merge checks on that candidate, is the oldest waiting publication, parked through deployment retries alone, and its latest attempt is a recorded Deployer retry (exit 75). An interrupted or unknown outcome is observed first, never retried.
- The prior Live revision equals the one the ledger records as verified, which is the `MW_LEDGER_LIVE` the deployment receives.
- The repair is the newest waiting merge, its revision is exactly the current main (no drift), and the prior Live revision, the parked candidate and every later waiting merge form one ancestry chain to it in publication order. An unreadable main or unknown ancestry refuses.

On success each waiting merge keeps its history, failures, recoveries, conflicts and original revision (`included_revision`), joins the group `repair-ID-EPOCH` on the repair tip and records a `deploy-recovery` event with the note. The parked retries stay in its history and its retry budget restarts, as after a manual claim, because the combined deployment is a new attempt. Every included merge, the repair tip and any batch sibling already checked on the tip, drops its earlier post-merge check and any retry backoff or slot wait, so after `mw resume` whichever member is claimed first makes the Test Runner rerun the full post-merge checks on the combined revision, the Deployer deploys it once with `MW_LEDGER_LIVE` from the recorded Live revision, and each item then runs its own independent Live check. A failed check, a refused deployment or a failed Live check follows the normal repair, retry and rollback paths. Nothing is approved, no gate is skipped and no worker host changes.

### Bootstrap the CLI from the merged repair

The installed engine may predate this command, and the repair's dashboard is not deployed yet. Build the command line from the exact merged repair tip that passed its gates, outside every checkout, and run it as the Coordinator with its environment. Only the ledger changes; no service restarts and no dashboard is deployed by this step.

```sh
mw pause                         # with the installed engine
mw state                         # wait until nothing is assigned
mw attention                     # the parked item: ID, epoch, candidate and guidance
tip=$(git -C /srv/example/repo.git rev-parse refs/heads/main)
dir=$(mktemp -d)
git -C /srv/example/repo.git archive "$tip" v3 | tar -x -C "$dir"
(cd "$dir/v3" && GOPROXY=off CGO_ENABLED=0 go build -o "$dir/mw" ./cmd/mw)
set -a; . /srv/example/coordinator.env; set +a
"$dir/mw" recover-deploy PARKED_ID EPOCH CANDIDATE PRIOR_LIVE REPAIR_ID "$tip" 'Repair #6202 fixes the startup refusal of #6193'
"$dir/mw" resume
```

Before running the command, confirm independently with the production observe adapter that the environment still serves `PRIOR_LIVE`. A refusal names the condition that failed and leaves the ledger unchanged: fix that condition, refresh the IDs with `mw attention` and `mw state`, then run it again. Install the repaired engine through the normal [upgrade](upgrade.md) once it is live. `TestRecoverDeployFoldsWaitingMerges`, `TestRecoverDeploySharedBatchTip` and `TestRecoverDeployRefusesWithoutChange` rehearse this on disposable PostgreSQL and Git: several waiting merges, a repair tip merged in a shared batch, the combined check, deployment and Live checks, drift, an unknown outcome, an active assignment, holds, partial groups, broken ancestry, a failed Git read rolled back without change and a failed Live check rolled back through the repair path.

## Retire an accidental help request

`mw goal -h` and `mw goal --help` now print usage before any project file, database or model is touched. An older engine planned that exact flag as a goal: the Lead produced one work item that asks for a clarification no owner requested, and it parks in rework without a submission after three attempts. `mw retire-help` is the supported, paused remedy for that one item. It archives it only. It never deletes anything, never merges, approves or credits work, never infers a goal from a title or criteria and never runs by itself.

It records the retirement in one transaction under the dispatch lock, or changes nothing. It refuses unless all of these hold:

- The project is paused, no work item has an owner, a lease or an interrupted assignment, and no unfinished item depends on the item, waits behind it in the queue or links it as a hold repair.
- The item has exactly the given ID and epoch, is unowned and auto-parked in `ready` or `rework`, has no head, candidate or recorded Builder submission, and carries no attention hold, investigation, account wait, hold repair or Lead repair plan. It belongs to no group, rollback, recheck or publication.
- The one ledger goal that lists it is exactly the given flag, `-h` or `--help`, with nothing else in the text, and that goal lists only this item. A title, criteria or a goal that merely mentions the flag never counts.

On success the item moves to `archived` at the next epoch with its title, criteria, counters and every event unchanged, plus one `retired-accidental-help` Operator event with the note. The earlier reason stays in the archived reason and the goal record still lists the item. Other work is untouched and the project stays paused.

```sh
mw pause
mw state                         # wait until nothing is assigned; find the item whose goal is exactly -h
mw attention                     # the parked item: ID and epoch
mw retire-help WORK_ID EPOCH -h 'Typed mw goal -h by accident; no owner asked for this'
mw resume
```

Confirm in `mw state` that the item's goal is exactly the flag before running the command. A refusal names the failed condition and leaves the ledger unchanged. With an installed engine that predates this command, build the CLI from main as in the bootstrap above. `TestRetireAccidentalHelp`, `TestRetireAccidentalHelpRefusesWithoutChange`, `TestRetireHelpArgs` and `TestGoalHelpBeforeConfiguration` rehearse this on disposable PostgreSQL and offline: the observed `-h` item, a repeated retirement, pause and drain, stale epochs, owned, unparked, submitted, held, repaired, dependent and published items, real work, titles, longer, second and shared goals, and help answered without configuration while every other description still reaches configuration.

## Retire obsolete Doctor feedback held in candidate QA

When a repair follows a rejected review, the new Builder receives the original title and rejected submission ID alongside the diagnosis. The brief includes the original acceptance criteria verbatim when they fit in 1,200 bytes. For longer criteria, consult the linked source item. The private review transcript stays with the original work. Every repair still passes the normal checks and independent review.

The Factory Doctor commissions at most one Builder feedback brief per failing source work, recorded under the ledger goal `Doctor feedback for work N failure X`. Sometimes the source work fixes the rejection on its own: it passes code review, verifies live and its revision is on main, while the feedback item still waits in candidate validation on a QA attention hold that nothing will resolve. `mw supersede` refuses holds and validation, and `mw qa-retry` would rerun the obsolete submission. `mw retire-feedback` is the supported, paused procedure: it archives the obsolete submission only. It never merges, approves or credits it, never clears a gate and never infers the source from a title or criteria. Nothing closes automatically.

It records the retirement in one transaction under the dispatch lock, or changes nothing. It refuses unless all of these hold:

- The project is paused, no work item has a lease or an interrupted assignment, and no unfinished item depends on the feedback item, waits behind it in the queue or links it as a hold repair.
- The feedback item has exactly the given ID, epoch and head, sits unowned in `validation` with a QA attention hold, has no undecided investigation and no linked hold repair, and belongs to no group, rollback, recheck or publication.
- The one ledger goal that lists it, and only it, is a Doctor feedback goal naming exactly the given source work. A hold without that durable link is an ordinary QA hold: resolve it with `mw qa-retry`.
- The source work is cleanly live: no attention, no unfinished failed release and no owner. After its latest failure or conflict it passed code review, and a Validator Live check then passed on its current revision after the feedback item was commissioned.
- The given main revision is current main (no drift) and the source's Live revision is its ancestor. An unreadable main or unknown ancestry refuses.

On success the feedback item moves to `archived` at the next epoch with its head, candidate, attention text, hold markers and every event unchanged, plus one `retired-obsolete` Operator event with the note. The earlier reason stays in the archived reason. The Doctor never reissues the brief, because its goal still lists the archived item. The source work and every other item are untouched.

```sh
mw pause
mw state                         # wait until nothing is assigned
mw attention                     # the held feedback item: ID, epoch and head
tip=$(git -C /srv/example/repo.git rev-parse refs/heads/main)
mw retire-feedback FEEDBACK_ID EPOCH HEAD SOURCE_ID "$tip" 'Source #6210 fixed the rejection itself and verified live'
mw resume
```

Confirm independently that the source work's Live check covers what the feedback asked for before running the command. With an installed engine that predates this command, build the CLI from main as in the bootstrap above. A refusal names the failed condition and leaves the ledger unchanged. `TestRetireObsoleteFeedback`, `TestRetireObsoleteFeedbackRefusesWithoutChange` and `TestRetireFeedbackArgs` rehearse this on disposable PostgreSQL and Git: the archived evidence, a repeated retirement, pause and drain, dependents, owned, unheld and ordinary holds, investigations, pending repairs, publications, missing, foreign and shared links, unrelated, failing, unreviewed and not yet live sources, drift, stale inputs, a source off main and an unknown ancestry.

## Retire a held ordinary candidate obsoleted by Live replacement work

An ordinary feature held in candidate validation can otherwise stay there forever after explicit replacement work ships: `mw supersede` refuses holds and validation, `mw qa-retry` would rerun the obsolete submission and `mw retire-feedback` applies only to Doctor feedback. `mw retire-candidate` is the supported, paused procedure for exactly that case. It archives the obsolete submission only. It never merges, approves, credits or retries the old submission and never infers a replacement from a title, criteria or a moved base: the operator names the replacements explicitly.

It records the retirement in one transaction under the dispatch lock, or changes nothing. It refuses unless all of these hold:

- The project is paused, no work item has a lease or an interrupted assignment, and no unfinished item depends on the held item, waits behind it in the queue or links it as a hold repair.
- The held item has exactly the given ID, epoch, head and candidate, sits unowned in `validation` with a QA attention hold, has no undecided investigation and no linked hold repair, and belongs to no group, rollback, recheck, active queue binding or publication. A historical lane number left over from queue entry order does not refuse: the attention transition keeps it but it is not active membership. A queued hold rechecks on its own and a live-stage hold is not a candidate hold, so both refuse.
- The hold is not Doctor feedback: any durable Doctor feedback goal listing the item refuses, and that item goes through `mw retire-feedback` instead.
- At least one distinct replacement work is named by ID. Every named replacement is cleanly live: no attention, no unfinished failed release and no owner. After its latest failure or conflict it passed code review, and a Validator Live check then passed on its current candidate after that failure, its review and the item's recorded QA attention hold at the held epoch began (an attention hold recorded at a different epoch, or none at all, refuses).
- The given main revision is current main (no drift) and every replacement's Live revision is its ancestor. An unreadable main or unknown ancestry refuses.

The operator verifies the scope: before running the command, confirm independently that the named replacements really cover what the held submission set out to deliver, and say so in the note. The ledger checks the structural proofs; only the operator can confirm coverage.

On success the held item moves to `archived` at the next epoch with its head, candidate, attention text, hold markers and every event unchanged, plus one `retired-superseded` Operator event naming the replacements and their Live revisions. The earlier reason stays in the archived reason. The archived item never counts as Live, is excluded from holds and underway, and stays recorded as immutable evidence. Every replacement and all other items are untouched. No existing holds are migrated: each one is retired individually through this command.

```sh
mw pause
mw state                         # wait until nothing is assigned
mw attention                     # the held item: ID, epoch, head and candidate
tip=$(git -C /srv/example/repo.git rev-parse refs/heads/main)
mw retire-candidate HELD_ID EPOCH HEAD CANDIDATE REPLACEMENT_IDS "$tip" 'Verified Live replacement #6220 and #6221 cover the held work on current main'
mw resume
```

A refusal names the failed condition and leaves the ledger unchanged. `TestRetireHeldCandidate`, `TestRetireHeldCandidateRefusesWithoutChange`, `TestRetireHeldCandidateConcurrent` and `TestRetireCandidateArgs` rehearse this on disposable PostgreSQL and Git: the archived evidence with two replacements, a repeated retirement, pause and drain, dependents, owned, unheld, queued and live-stage holds, investigations, pending repairs, publications, a Doctor feedback hold, missing, duplicate, self-named and empty replacements, failing, unreviewed and not yet live replacements, live evidence before the hold, drift, stale inputs, a replacement off main and an unknown ancestry, plus two concurrent retirements where exactly one wins.

## Retire parked rework that live work covers

A Builder can exit without a submission until ordinary rework parks with an empty head, base and candidate. When a later change already went live on main and integrated what that item asked for, nothing moves it: `mw supersede` needs a real submission, `mw retire-feedback` covers Doctor feedback held in candidate QA only, and `mw step` would run the Builder again. `mw retire-covered` is the narrow, paused procedure for exactly one such item: it archives the item and records the live replacement. It never delivers, retries, merges or passes the item, never clears a gate and never matches items automatically or in bulk.

It records the retirement in one transaction under the dispatch lock, or changes nothing. It refuses unless all of these hold:

- The project is paused, no work item has a lease or an interrupted assignment, and no unfinished item depends on the item, waits behind it in the queue or links it as a hold repair.
- The item has exactly the given ID and epoch, sits unowned in `rework` parked by its limits, and has no head, base or candidate. An item with a current submission uses `mw supersede` instead, which is unchanged.
- It has no attention hold, investigation or account wait, no pending hold repair or Lead repair plan, no shared group, no legacy record, no queue binding, rollback, recheck, rehearsal or publication, no recorded Builder submission it no longer carries, and no Doctor feedback goal.
- The replacement is a different work item in this project that is cleanly live, with a Validator Live check passed on its current revision after the item was commissioned, and that revision is shared with no unfinished work.
- The given main revision is current main (no drift) and the replacement's Live revision is its ancestor. An unreadable main or unknown ancestry refuses.
- The scope confirmation is exactly `retire work ID epoch EPOCH as covered by work REPLACEMENT_ID`, and the note explains how the replacement covers the request.

On success the item moves to `archived` at the next epoch with its failure counts, retries and every event unchanged, plus one `retired-covered` Operator event naming the replacement, its Live revision, main, the confirmed scope and the note. The earlier reason stays in the archived reason. The replacement and every other item are untouched.

```sh
mw pause
mw state                         # wait until nothing is assigned; read the item's ID and epoch
tip=$(git -C /srv/example/repo.git rev-parse refs/heads/main)
mw retire-covered ID EPOCH REPLACEMENT_ID "$tip" "retire work ID epoch EPOCH as covered by work REPLACEMENT_ID" 'Live #6300 integrated this change; the browser check covers it'
mw resume
```

Retire one item at a time, and only after confirming independently, for example with a current browser check, that the replacement covers what the item asked for. With an installed engine that predates this command, build the CLI from main as in the bootstrap above. A refusal names the failed condition and leaves the ledger unchanged. `TestRetireCoveredRework`, `TestRetireCoveredReworkRefusesWithoutChange` and `TestRetireCoveredArgs` rehearse this on disposable PostgreSQL and Git, including the unchanged plain supersede path.

### Recover local Builders after a hard stop

For a dedicated Linux cgroup v2 service, first enable and test scratch snapshots.
For a scratch directory without Git metadata, give the private exporter
`--git-dir /path/to/trusted/base.git`. Keep that directory and the snapshot
destination outside the candidate sandbox. At restart, an unchanged checkout,
including files restored from a previous attempt, can receive the newest complete
export. New checkout edits take precedence.

Set `LocalBuilderAccounts` to the exact local Builder aliases whose entire
execution stays within that service cgroup. The default is empty. Exclude SSH,
detached launchers and workers that can leave the service cgroup. Every entry
must be a distinct alias listed in `BuilderAccounts`. Like `BuilderSnapshots`,
`LocalBuilderAccounts` stays outside the policy key and never changes release,
promotion, review independence or budget policy. Use a unique machine ID per
host. Leave the option off on cloned hosts with shared machine IDs.

The coordinator registers a 60-second heartbeat before launch, renews every 20
seconds and scans every 20 seconds. Renewals and results are fenced by the
existing assignment principal and epoch in the ledger; heartbeats never extend
the independent hard deadline (`Seconds` / `Lease()`). Graceful cancellation
(#6107) still stops the child process group, saves edits and releases the
assignment immediately through `Finish` without waiting for heartbeat expiry.

Reclaim fails closed and keeps the original hard deadline whenever any stop
condition is not proven:

- `BuilderSnapshots` is off or the assigned account is not in `LocalBuilderAccounts`.
- The host lacks a dedicated cgroup v2 `.service` path, 32-byte `/etc/machine-id` or 36-byte `boot_id`.
- The ledger is unreachable, the project is paused or the heartbeat was renewed before expiration.
- The silent Builder belongs to the same kernel boot and service cgroup inode (same generation), or another runner still holds the work lock (`EWOULDBLOCK`).
- The assignment moved to another stage, epoch or principal.

When a replacement loop confirms a different kernel boot or recreated service
cgroup on the same host and acquires the work lock, it expires only that stopped
Builder assignment. The next ordinary claim records a single recovery and
restores the scratch snapshot or checkout edits. `TestLocalBuilderLease`,
`TestLocalBuilderHardCrashRecovery`, `TestLocalBuilderGracefulCancel`,
`TestLocalBuilderHardDeadlineAndStaleRefusal`, `TestLocalBuilderFailClosed` and
`TestLocalBuilderConfig` cover these paths offline without touching live services.
