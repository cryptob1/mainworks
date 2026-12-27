# Resume a Builder in the local pilot

If an account runs out of credits, the trusted Builder wrapper should exit 75. A manual run stops. The loop retries after a delay and parks the item at three consecutive infrastructure failures. Restore capacity or select another approved account in the external wrapper, keep the project configuration unchanged and use `mw step ID` to resume a parked item. Mainworks rejects configuration changes while work is unfinished. Account selection and budget authority remain external.

The next Builder sees `MW_RESUMED=1`, the same title, criteria, original repair reason, previous submission when applicable, and a fresh detached checkout of the original base with recovered edits. Inspect `git status` and `git diff`, finish the work, run checks and commit. A wrapper that normally copies starter files should skip that step on resume. Edits from local commits, staged files and working files return as **unstaged changes**. Local commit history and staging choices are discarded. The Test Runner still integrates against current main and all subsequent checks still apply.

## What survives

1. Before launching the Builder the Coordinator writes a private marker next to the bare repository in `<repo>.mw-recovery/<work-id>/checkpoint.json`. The checkout is a sibling of the marker. Keep the parent directory writable and private. The ledger supplies the brief on every assignment. The marker binds the edits to the title, criteria and previous submission.
2. After a timeout, Builder crash or unsuccessful exit, the Coordinator compares the working files against the original base using a separate Git index. It atomically replaces the marker with the edits before removing the interrupted tree. A failed save leaves the active checkout available. The pilot limits saved edits to 32 MiB. If exceeded, move large generated files out of the active tree before retrying.
3. If the Coordinator itself dies, wait for the assignment lease to expire. Check that any detached child processes have stopped. The next claim on the same host recovers the marked tree before replacing it. This covers process loss on an intact filesystem. Disk loss, incomplete writes inside an edited file and background processes continuing to modify files remain risks.
4. After a successful submission the Coordinator waits for the ledger to accept the handoff before deleting the work item's recovery directory. A later rejection begins a fresh repair with the submitted commit available in `$HOME/previous`.

## Boundaries

Recovery carries regular file contents, executable bits and deletions. It skips ignored untracked files, symlinks, Git metadata, hooks, local config, the temporary home, common credential paths and recognized key or token patterns. Some legitimate files matching these filters may need recreation. Never place secrets in the checkout, brief or command output. Pattern matching cannot identify arbitrary credentials or sanitize code intentionally committed for submission. This feature is for trusted single-host projects. It does not provide isolation, cross-machine transfer or backup.

## Account failover

With named Builder accounts, a retry prefers an alias that already built the item, so ordinary rework keeps its context. When that alias is unavailable at resume, for example out of credit, dispatch tries the other eligible Builders in pool order. The new alias receives `MW_RESUMED=1` and the saved edits. Every alias that built the item stays recorded and can never review it. A new Builder is withheld while it is the last independent Code Reviewer. Without an independent reviewer, review waits and nothing launches.

An infrastructure retry (the Builder exited 75, crashed, timed out or was interrupted after launch) is different: replaying the same login rarely recovers, so the next attempt prefers any other eligible Builder over the alias that just failed. The ledger records this in the private `retry_builders` list from the trusted assignment only, never from provider logs. Each infrastructure retry moves its alias to the end of that list, so across repeated retries the most recently failed login is tried last and the oldest failure before it. A release before launch leaves the list unchanged. Any Builder verdict, passed or failed, clears it, so defect repair after review or validation keeps the prior-Builder preference. Checkpoint edits, `MW_RESUMED`, retry limits, slots, locks, spend limits, Factory Settings switches and every gate apply unchanged, and no extra attempt is made. The last independent Code Reviewer is still withheld: if it is the only other login, the retry returns to the earlier Builder or waits. `TestCandidatesRetryFailover` and `TestBuilderInfrastructureFailover` cover this.

The resumed Builder's `MW_REASON` starts with the failure summary, followed by the original repair instruction kept in the checkpoint. The interruption that caused the retry is not passed as the repair reason. The ledger keeps the raw reason.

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

## Retire obsolete Doctor feedback held in candidate QA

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
