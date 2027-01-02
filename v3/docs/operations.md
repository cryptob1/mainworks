# Running the V3 Coordinator

Use one trusted Linux control host, a local bare repository per project and a private PostgreSQL database. This is an opt-in pilot. A project that still uses V2 production gates must stay on those gates until its replacement is proven.
For AI review of a browser walkthrough, see [Visual QA and recorded evidence](qa.md).
To check browser QA readiness for the active project, run `mw qa-setup`. See [Check readiness](qa.md#check-readiness).
To map a specification to journeys, tests and proof, see [Planning tests and proof](testing.md).


## 1. Plan the work

The Owner supplies priorities, accounts and budget. The Lead can run as a separate command or an operator can submit outcomes. The planner is the `Planner` project setting, an absolute path to a trusted executable outside the repository. MW_PLANNER in the Coordinator environment remains the compatibility fallback for installations that predate the setting, and the project setting wins. `mw goal`, `mw flow-audit` and the dashboard Factory → Settings view resolve the same effective planner in that order. Run `mw lead-setup` to check readiness or to wire `Planner` and `LeadFollowUp` together. See [Lead setup](#lead-setup). The planner receives the goal on stdin, a disposable checkout of main and MW_REVISION. Run the model read-only and keep diagnostics on stderr. Its stdout must be one JSON array. Mainworks rejects unknown fields. The planner receives no ledger credentials from the Coordinator. Its wrapper handles the account.

```sh
mw goal 'Customers can download just their own invoices'
```

`mw goal -h` and `mw goal --help` print usage and exit before reading the project file, opening the ledger or starting the planner. Only that exact standalone argument counts: any other description, including one that mentions `-h`, is planned as before and a repeated goal still returns its existing work. If an older engine planned the flag as a goal, retire that one item with `mw retire-help`, see [Retire an accidental help request](recovery.md#retire-an-accidental-help-request).

For an operator-written plan use this form.

```sh
mw plan 'Invoice downloads' <<'JSON'
[
  {"title":"Download my invoice","criteria":"The owner gets the PDF. A second account gets HTTP 403 and no bytes.","priority":1,"feature":4},
  {"title":"Download from order history","criteria":"A customer can select and download a previous invoice using a keyboard.","priority":1,"feature":5}
]
JSON
```

A plan is transactional. Each outcome defaults to waiting for its predecessor to pass its live check. Set `"needs":[]` on independent outcomes. Use `"needs":[1,2]` on a third outcome to wait for both earlier ones. These numbers refer to positions in this plan starting at 1. Forward references and duplicates are rejected. Only use a dependency when shipping one change actually requires the other. Repeating an identical plan returns its IDs. Changing an existing plan in place is rejected. Existing plans and older single dependencies keep their original ordering. Stop older dispatchers before using a plan with multiple prerequisites.

### Audit user journeys for missing tests

`mw flow-audit` asks the configured Lead planner whether the tests on main really exercise each flow in `MW_FEATURE_MAP`. It can commission ordinary test-writing work for concrete gaps. It is opt-in and never runs by itself.

Every flow with `steps` and `expected` is audited, including flows that already have test files and flows that have none. Flows without both are reported as skipped. `paths` on a feature or flow lists relevant source and test files. The Lead receives the paths that exist on main and the ones that do not, never as proof of coverage. Settings live in the same map.

```json
{
  "flowAudit": {"enabled": true, "testCommands": ["npm test --"], "maxNew": 1, "maxOpen": 3},
  "featureMap": [
    {"name":"Billing","paths":["src/billing/"],"flows":[
      {"name":"Pay","steps":["Open billing","Pay with a saved card"],"expected":"A receipt is shown","paths":["e2e/pay.spec.ts"]}
    ]}
  ]
}
```

For each flow the Coordinator checks out the main revision read at the start of the run into a fresh disposable directory and runs `MW_PLANNER` there with `MW_PLANNER_MODE=flow-audit`, `MW_REVISION` and one JSON object on stdin with `mode`, `feature`, `flow`, `steps`, `expected`, `paths`, `missing_paths`, `test_commands`, `instruction` and `output`. The instruction asks the Lead to read the actual test code and assertions rather than file or test names, and to check the steps in order, the observable expected result, a failure or negative path, recovery after that failure and persistence across steps and reloads. Keep the model read-only in the wrapper. The wrapper uses its existing account. Mainworks never creates an account, buys access or raises a limit, and the audit must not either.

The planner prints exactly one JSON object on stdout:

```json
{"feature":"Billing","flow":"Pay","result":"gap","rationale":"pay.spec.ts asserts the receipt but never a declined card or a reload.","tests":["e2e/pay.spec.ts:12"],
 "scenarios":[{"id":"declined-card","title":"Declined card then retry","assertions":["A declined card shows an error and no receipt","After a retry the receipt survives a reload"],"negative":"A declined card never creates a receipt","command":"npm test -- e2e/pay.spec.ts"}]}
```

- `result` is `gap` or `no-gap`. `rationale` is required.
- `tests` cites files on the audited revision, optionally followed by `:` and a line or test name. A citation of a file that does not exist on main is rejected. `no-gap` must cite at least one test and list no scenarios.
- `gap` lists one to five scenarios. Each has a stable `id` of lowercase letters, digits and hyphens, a title, at least one observable assertion, a negative path and a `command` that starts with one of `testCommands`. Shell operators are rejected.

Unknown fields, extra output, an empty reply, an answer for another flow, a failed or timed-out planner and any missing field mark that flow `error`. Nothing is created for it. The other flows are still reported, then the command exits 1.

```sh
mw flow-audit          # dry run, creates nothing
mw flow-audit -apply   # also creates work for new gaps
```

The JSON report lists every flow as `gap`, `no-gap`, `skipped` or `error` with the rationale and cited tests. `verified` is always false. A `no-gap` result is the Lead's reading of the tests. Neither file names nor a model answer count as verified coverage. Only those tests passing in the normal pipeline show it.

With `-apply` each new scenario becomes one ordinary work item with priority 2 and the goal `Flow audit "FEATURE" "FLOW" "SCENARIO-ID"`. The criteria repeat the steps, expected result, assertions, negative path and test command. The item passes the usual Builder, Test Runner, Code Reviewer, Validator, merge and live gates, including `RequiredProofs`. Nothing is approved or skipped.

- `flowAudit.enabled` and `testCommands` are required. A project with `"manual": true` only accepts dry runs.
- A paused project calls no planner and creates nothing. The report shows `"paused": true` and the command exits 0.
- A flow with unfinished audit work is skipped without a Lead call, so audit work never overlaps. At most one scenario per flow is created per run. The others report `deferred`.
- A scenario whose goal exists is reported `already-commissioned` with its work ID, also after that work shipped. Repeated scans never duplicate it.
- `maxNew` (default 1, at most 20) caps items created per run. `maxOpen` (default 3, at most 50) caps unfinished audit items in the project. Excess scenarios report `quota`.

Each planner call is a Lead call on the planner's account. Builder account pools, spending limits and waits still apply to the created work. Run the audit sparingly, for example weekly with a systemd timer:

```ini
# /etc/systemd/system/mw-flow-audit.service
[Service]
Type=oneshot
User=mainworks
EnvironmentFile=/srv/mainworks/coordinator.env
ExecStart=/usr/local/bin/mw flow-audit -apply

# /etc/systemd/system/mw-flow-audit.timer
[Timer]
OnCalendar=Mon *-*-* 06:00:00
Persistent=true

[Install]
WantedBy=timers.target
```

The environment file sets `MW_PROJECT`, `MW_DATABASE_URL`, `MW_PLANNER` and `MW_FEATURE_MAP`. Read a dry run report before enabling the timer with `systemctl enable --now mw-flow-audit.timer`. A failed run shows in `systemctl status mw-flow-audit` and the journal. Stop it with `systemctl disable --now mw-flow-audit.timer`.

To test the audit, run `MW_REQUIRE_DATABASE_TESTS=1 go test ./cmd/mw -run 'TestFlowResultChecks|TestFlowAuditCommissionsTests' -v` in `v3`. It uses real Git repositories and a disposable PostgreSQL database and covers an incomplete existing test file, a complete flow, a flow without files, repeated scans, malformed and missing Lead output, pause and the opt-in.

### Core project documents on a fresh installation

A fresh installation needs no setup for this: at the first Coordinator start (`mw loop`; the `mw serve` and `mw operator` listeners never file work from it), and then at most once a day and after every upgrade or migration, the engine checks approved main of the bound repository for the four core documents its agents read — `AGENTS.md` (up to 80 lines), the Product document, `docs/DESIGN.md` and `docs/SECURITY.md` (up to 120 lines each). The check reads Git only and spends nothing. The first-run output names what is missing and the work item it filed, if any. Nothing is gated.

Operators see the same without reading the docs: `mw docs` lists the four documents with their line counts and limits, the filed item number and the opt-out state. `mw docs opt-out` records that this project does not want the documents work; `mw docs opt-in` reverses it. When the documents exist but are not yet shared with agents, `mw docs` and the Product guide page state it and name the proposed Guidance change; review it, then accept it with `mw extend-docs NEW_PROJECT.json` while the project is paused with nothing assigned. See [the automatic core documents check](migration.md#the-automatic-core-documents-check).

## 2. Dispatch and recover

```sh
mw pause
mw state
mw resume
mw drain -workers 3
mw loop -workers 3
```

Pause is scoped to the project and persists through restarts. Assigned work can finish. Drain runs eligible work until none remains. Loop waits for work until SIGINT or SIGTERM and lets current steps finish. Each loop or drain defaults to ten workers, or one per lane when there are more than ten lanes. Run one loop per project. Assign process limits and model budgets outside the pilot. Parallel wrappers must use private files per work ID and assignment. Limit remote jobs separately.

### Startup readiness

`mw loop`, `mw serve` and `mw operator` probe the configured `MW_DATABASE_URL` before they dispatch or serve. On a verified reboot both systemd user services can start before the separate PostgreSQL container accepts connections: the readiness check probes immediately, retries only while the server is not listening yet or replies "the database system is starting up" (SQLSTATE 57P03), and proceeds as soon as PostgreSQL answers a read-only probe. No fixed startup sleep and no `After=` ordering on a database unit are needed; leave the database to its own service manager — `mw` never starts, stops or manages it. If the process is stopped during the wait, the supervisor's retry starts a fresh bounded wait, so refusal during the startup window recovers on the next start.

The wait is bounded by `MW_DATABASE_READY_TIMEOUT` (a duration such as `90s`; default 90 seconds) and stops on SIGINT or SIGTERM. An unreachable database past the deadline fails with a clear `database not ready before the readiness deadline` line and exits 1. Authentication failure, an unknown database, an invalid `MW_DATABASE_URL` or `MW_DATABASE_READY_TIMEOUT`, and every other permanent refusal fail at once with the SQLSTATE; the connection string and its credentials are never logged. The probe parses the URL exactly like the ledger (`pgxpool.ParseConfig`), so pool parameters such as `pool_max_conns` in a private environment work the same for the readiness check and the ledger. Schema setup, the advisory schema lock and the project-to-repository binding still happen in `ledger.Open` and `Bind` as before, after readiness, and still fail clearly.

One-shot commands such as `mw state`, `mw step` or `mw goal` keep their immediate behavior: they never wait, so an operator typing against a down database sees the refusal immediately. Only the long-running entrypoints wait, so no direct `mw` unit needs a startup workaround and no writes are replayed or duplicated: the loop dispatches only after one readiness pass, never launching a duplicate loop, and lease ownership is untouched. On upgrade, restarting `mw loop` or `mw serve` before the database container is up is therefore supported: the process waits inside its bound instead of failing. To test, run `MW_REQUIRE_DATABASE_TESTS=1 go test ./internal/dbready ./cmd/mw -run 'TestWait|TestTransient|TestRedact|TestTimeout|TestReady' -v` in `v3`. It uses disposable PostgreSQL clusters and covers an already-ready database, delayed availability behind a refused port, a deadline, cancelation, a permanent server refusal, invalid configuration and both entrypoints against a delayed database.

### Recovering a stopped assignment

If a service manager stops an `mw step` process early, the assignment may still show a recorded owner. Check the service journal and the worker process on the assigned host. For an individual assignment, inspect the lock on `<Repo>.mw-recovery/<ID>.lock` with `lslocks`. A missing lock alone cannot prove the job stopped. A shared test can run under its group leader.

Keep the checkpoint and locks intact. A running Coordinator can reclaim the assignment after its lease expires. Check `mw state` for the new assignment epoch and a recovery event. When launching a transient step with systemd, use `--service-type=exec` so startup ends when the program starts. A shorter `TimeoutStartSec` on a oneshot service can terminate a valid long-running step before its lease expires.


At equal priority, the Coordinator picks a pending merge, deployment or live check before starting another test. Other workers can still build and test in parallel. A project has two test lanes by default. Each later change builds on the exact commit it expects the earlier change to publish. Set `TestLanes` to 1 for serial testing. Non-parked merged and released work waits for publication and a live check before the next merge. A parked release keeps its failure visible while allowing a correction through. A Git intent ref prevents a stale deployment retry from rolling back the newer release.

With more than one test lane, a check that failed while its expected predecessor was still testing is requeued once, without a defect, as an isolated retest that waits until no test is running. The retest keeps its turn by priority, reviewed retests, queue age (the longest waiting current submission), then ID, see [queue fairness](queue-fairness.md): running tests finish, queued tests ranked behind it do not start while it waits, and while its own test runs no queued test starts, so no new speculative chain grows on top of it. Normal configured parallelism resumes as soon as that test passes, fails, backs off or is held; there is no global lane reduction. Builders keep claiming new submissions at any time, which then wait in the queue with a reported reason. Paused, delayed, held, parked, dependency-blocked and conflicting items never hold the retest or later work through this rule. In `mw state` the waiting retest reports `lane` with stage `verifying`, naming the verifier whose candidate was the base of its failed check while that verifier is still testing, otherwise the running test in the earliest lane. A queued test kept out by a retest reports `retest`, naming the retest and its stage, `queued` while it waits or `verifying` while its test runs. Reason precedence for a queued item is `paused`, `parked`, `attention`, `retry` or `slot`, `assigned`, `next`, then `retest`; a test still bound to an in-flight candidate (a deferred conflict) keeps its `lane` blocker instead of `retest`, and items whose prerequisites have not gone live report `dependency`. With one test lane the serial lane holder is reported as before. To test, run `MW_REQUIRE_DATABASE_TESTS=1 go test -count=1 -run 'TestIsolatedRetry|TestLaneDeferredFailure|TestOrderedQueueIsolatedRetry|TestFreshResubmissionJoinsBack|TestQueueAge|TestLegacyRowsWithoutQueueAgeDrainFirst' ./internal/ledger ./internal/runner` in `v3`.

The Coordinator checks for stale candidates before review and validation. Before a review or candidate validation launches, the Coordinator reads trusted main and verifies the tested base against main or the chain of pending commits. On a moved base it skips the stage and requeues the item for verification in the same ledger transaction, clearing the candidate and dissolving any shared group with a `base-moved` history reason. Base movement is never counted as a defect, so retries and failures stay untouched. An unreadable main never skips; the publication compare-and-swap still fences a stale candidate at merge time. Work, attention holds, lease checks and independent review are unchanged otherwise.

The same supervision continues while an expensive stage runs. A watcher polls the same authoritative ledger and Git state every few seconds for every running review or candidate validation, and stops the process group as soon as obsolescence is conclusive: the assignment lost its lease to a replacement (a new principal and epoch claimed the item), or trusted main moved past the assignment's exact tested base and the candidate has not already landed on main. An expired lease that nobody claimed is left alone; Finish still refuses to record a verdict from an expired assignment, so it cannot record anything. Ordered speculative work (a candidate verified on an unlanded predecessor) keeps running while main is still an ancestor of the expected predecessor commit, because the predecessor may still be pending; unknown ancestry never cancels. A candidate that landed when an earlier member merged stays publishable without moving main, so a speculative successor keeps running and finishes normally when its predecessor lands. Stopping cancels the job context: the whole process tree dies at once, and the runner releases the reserved account, machine and trial resources through the normal Finish path, requeueing once for verification on the new base with the same `base-moved` history reason and no defect. Every check is fenced by the assignment's own epoch and exact base and candidate, so a verdict that finished before the stop wins the race and stands. A lease lost to a replacement records no verdict at all. Batch review supervision and speculative verification monitors are unchanged otherwise.

Operators tell an interrupted stale check from a failure in the history: a stopped stale check records a `base-moved` event with the requeue reason `Main moved past the tested base`, leaves `Failures` and `Retries` untouched, and clears the candidate before requeueing; a genuine defect records `failed` and counts a failure; a replacement lease records nothing from the stopped assignment, so the item's history jumps from one `assigned` epoch to the next with no verdict in between. Watch the process log for `is obsolete` (base movement) versus `lost assignment` (a replacement lease). An unreadable main never stops a stage, so a missing verdict while main is unreadable means the stage was still running or failed for its own reasons.

To test, run `MW_REQUIRE_DATABASE_TESTS=1 go test -count=1 -run 'TestStale|TestRacingPublish|TestUnknownMain|TestLeadQAHoldCoordination|TestMovedMainStops|TestPredecessorMerge|TestVerdictWinsRace|TestUnreadableMainKeeps|TestReplacementLease|TestSpeculativeFollower|TestInteractiveQAObsolete' -v ./internal/runner` in `v3`. It uses real Git repositories and a disposable PostgreSQL database and covers a moved base for a single item, an unchanged base that still pays for review and validation, an unreadable main that never skips, a shared candidate whose group dissolves in one transaction, a publish landing between the check and the verdict, a QA hold that requeues its stale candidate before it can hold again, a slow review and validation stopped mid-flight by a merge with no orphan descendants, a successor whose predecessor merged the shared candidate, a verdict winning the race, a replacement lease claimed by another principal recording nothing, a speculative follower that survives a prefix advance of main and stops only on unrelated divergence, and an interactive QA wrapper process stopped mid-flight by a merge: the candidate requeues as `base-moved` with no attention hold, no strike and no surviving wrapper descendants.

Each infrastructure retry waits another minute. Three conflicts, failures, consecutive retries or recovered assignments stop automatic dispatch for that work. Read the evidence first. An explicit mw step ID can advance a parked item with fresh evidence. Continue manually with mw run ID if needed. No operation can set a task directly to approved or live. An expired assignment cannot write a new verdict. An interrupted manual step does not hold its epoch until the lease expires either. `mw step` and `mw run` stop on SIGTERM or interrupt: the assignment's process group is stopped and reaped, Builder edits are checkpointed, and the interrupted pre-publication assignment (building, verifying, review or validation) is released at once through the normal Finish path as a plain retry, including an interrupted interactive QA run, which is never recorded as a human hold. Publication stages (approved, merged, released) and already-expired leases record no result from the client; the existing expiry and reconciliation path stays responsible for them. Killing the mw process hard is unchanged: the lease simply expires and the recovery checkpoint remains. The released attempt is a retry, so an automatic loop waits for its `RetryAt` (about one minute) before resuming; an explicit `mw step ID` resumes immediately.

For a manual run from a remote session or a script, launch it as a transient systemd user unit so the stop signal reaches the process and the exit status is observed. A transient unit does not inherit your shell environment, so pass `MW_PROJECT` and `MW_DATABASE_URL` explicitly with `-E` (or an `EnvironmentFile`):

```sh
systemd-run --user --unit=mw-step --wait -p Type=exec -p TimeoutStopSec=120 \
  -E MW_PROJECT=/path/to/PROJECT.json -E MW_DATABASE_URL=postgres:///mw \
  mw step 158
```

`Type=exec` marks the unit started only once `mw` is actually running, and with `--wait` systemd-run stays attached and reports the step's exit status. Use `journalctl --user -u mw-step` on the loop host for output; the log is private.

To share Test Runner jobs and deployments across compatible items, set `ReleaseStrategy` and `MaxBatchSize`. See [combined releases](batching.md).

### Run a full test selection as shards

When the affected-test selector falls back to a trusted full selection, for example for any change under `scripts/` where the selection command lives, the Test Runner selects every repository-root Node test file, 2,062 on 2027-01-01. As one unsplit command such a run never passed inside the 2,400 second VM limit (works 6303, 6354, 6359, 6057, 6066, 6076), while selections of 500 to 1,056 files passed in 12 to 35 minutes. `mw-gate split -shard-files 600` runs it as shards instead, through the existing split support. See [Split one full core selection across isolated workers](premerge.md#split-one-full-core-selection-across-isolated-workers) for the plan, receipts and outcomes.

- Set the `TestRunner` command to, for example, `/abs/bin/mw-gate split -check test -command-sha256 <hex> -shard-files 600 -timeout 35m -- /abs/v3/scripts/mw-gate-nested /abs/bin/mw-gate`. The parent counts the check's committed inventory with Git before anything runs. With at most 600 files the run is not split: it prints `not split` and one ordinary worker runs the unchanged gate. Above that it plans one shard per 600 files, rounded up, between 2 and 64, so 2,062 files run as 4 shards of about 516. `-shard-files` overrides `-shards`.
- Only the full selection is split. An affected selection smaller than the inventory runs unsplit in the plan worker, exactly as before.
- Each shard is an ordinary wrapper run with its own `MW_TEST_SLOTS` admission, sandbox and verdict. After the shards the log shows one line per shard, `split: shard I/N · F files · passed in D` (or `failed`, `no verdict (exit C)`, `not started`), then `split: merged N shards · F files · passed in D` and `SPLIT verified …` when every receipt matched. A failing shard fails the run with exit 1 and `split: shard I/N failed: FILE`, the first file the bounded runner reported as `not ok - FILE`; the other shards are stopped.
- Shards run at once on the test host, each taking one slot. Set `MW_TEST_SLOTS` to at least the shard count, or add `-parallel P` so at most P shards run together and the rest start as others finish; the total time then grows. A shard refused a slot after the plan fails closed with 75.
- The gate prints `START <check> · <file>` as the bounded runner (`tests/helpers/bounded-tests.mjs`) reports each test file starting, so a long run is never silent. When `-timeout` or a signal stops a split run, each stopped shard that had started a file ends its line with `last file started: FILE`. A check that ends without a verdict after starting a file prints `STOPPED <check> · last file started: FILE`. When the VM limit kills the whole job, the last `START` line in the log names the file.
- `integration:worker-reparenting` in `tests/worker-filesystem-isolation.test.ts` still runs and is never skipped. Its Git push now runs with `TMPDIR` inside the same worktree as the repositories and without inherited `GIT_*` variables or system and global Git configuration, so the object store and Git's temporary files stay on one filesystem. Confirm it passes in the VM before relying on the shards.

To test offline, run `go test -count=1 ./cmd/mw-gate -run 'TestSplit'` in `v3`. A fake 2,000-file selection splits into four shards, passes and reports each shard's timing (`TestSplitLargeSelectionRunsAsShards`), one failing file fails the run naming it (`TestSplitLargeSelectionFailureNamesFile`), a 12-file selection is not split (`TestSplitSmallSelectionIsNotSplit`), `-parallel` bounds concurrent shards (`TestSplitParallelLimit`) and a stopped run names its last file (`TestSplitStoppedRunReportsLastFileStarted`). To deploy, rebuild from `v3/` with `go build -o bin/mw-gate ./cmd/mw-gate` and change the `TestRunner` command after current work finishes. Roll back by restoring the previous command; the rebuilt gate ignores an empty `MW_GATE_SPLIT`.

## 3. Use the right interface

- mw serve binds to loopback on port 18749. The dashboard is read-only. It shares titles, goals, criteria, commit IDs, assignments and event metadata. Raw output stays private. Restrict access to people who can see the project.
- mw operator is a separate loopback listener on port 18752. Run interactively. Use the temporary operator password printed at startup to visit /lead locally. Never persist that terminal output. Control access to the operating-system account. The private console can add a brief, pause and resume. It has no direct approval action.
- mw inspect DIGEST opens the private archive browser on port 18751. Use it on the archive host only. It does not show live assignments or grant access to other snapshots.

### Name the project and review agent setup

Every dashboard page, including Help, shows the active project beside Mainworks. Set `MW_PROJECT_NAME` before starting `mw serve` or `mw operator` to choose a public display label such as `Invoice Portal`. Use up to 48 letters, digits, spaces, dots, hyphens or underscores, starting and ending with a letter or digit. Restart the process to change it. Without a valid label the dashboard uses the bare repository's folder name without `.git`, never its path. Generic or opaque names such as `repo`, `main` or a long hash show `Project` instead, as does anything with a path, URL, address or other punctuation. Dashboard readers see the label, so never use a private codename.

Agents in the header opens **Factory → Agents** (`/factory?tab=agents`). It lists each alias configured in `BuilderAccounts` and `ReviewAccounts` with its roles, a status in words (Available, Busy, Exhausted, Unavailable or Unknown), occupied slots and links to active work. The read-only `/api/agents` endpoint reduces the same aggregation as `mw agents`. Plain aliases of up to 24 letters, digits, hyphens or underscores appear as written, so choose aliases that are safe for dashboard readers. Anything else, such as an email address, a host name, a path or a long hash, appears as Agent 1, Agent 2 and so on. Status uses only the record's state, slot count, expiry time, whether remaining credit is zero and whether dispatch would admit the alias on this Coordinator. A record that names another host, lacks the configured role or has invalid spending limits shows Unavailable without saying which. Hosts, spending limits, balances, registry paths and contents, logins, provider responses and other projects' aliases are never published. A missing, expired or unreadable record shows Unknown. Occupied slots count this project's unexpired assignments only. Pool counts and setup guidance sit under **Pools and setup**. The tab cannot change anything and does not affect dispatch. On the Coordinator, run `mw agents` for full health records and `mw attention` for account waits and parked items. Keep that output private.

**Factory → Settings** (`/factory?tab=settings`), linked from **Pools and setup**, shows the effective limits: unique aliases, pool sizes, sessions in use against configured sessions per alias and in total, the release strategy and maximum batch size, the command timeout and lease, the single merge writer and the independent reviewer rule. The read-only `/api/settings` endpoint publishes only these words, counts and flags from the loaded project, never paths or commands. Loop worker counts are not visible to the dashboard and are never estimated. See [Following work in Factory](factory.md).

Each row also shows a harness and model label per role, for example `Builder · Harness claude-code · Model opus` and `Code Reviewer · Harness codex · Model gpt-5`. They come from the record's `agents` field described in [Sharing accounts across projects](#sharing-accounts-across-projects-on-one-coordinator). Anything missing, unreadable or not a plain identifier shows as unknown. In **Factory → Work → Activity**, every Builder and Code Reviewer assignment, including retries and recoveries, shows the harness and model recorded when it was assigned. The ledger never fills in older events from the current registry, so assignments made before 3.1.6 or without metadata read `Harness unknown · Model unknown`.

With adaptive releases, **Factory → Settings** also shows the adapted batch size and its reason next to the configured maximum while repeated split groups keep it lower, read from the ledger on each request. See [adapting to outcomes](batching.md#adapting-to-outcomes).

### Read the version and last update

The header on every dashboard page shows a compact second line under Mainworks and the project name: the running version such as `v3.1.4-dev`, the first seven characters of its build revision and the last update in the browser's local time. On narrow screens the line wraps instead of truncating, so the date stays readable on a phone. Hover over it for the full revision and date. `mw version` prints the same version. `mw version --json` and `/api/version` return `version`, `revision` (the full build revision or `unknown`), `go`, `os`, `arch`, `updated_source` and, when known, `updated` as a UTC timestamp.

- `activated` shows as Updated. The process was started as `ROOT/current`, the `mw-release` link, and that link names a release revision and resolves to the running binary. The time is when the link was switched, read once at startup. Start the supervised service through `ROOT/current`, not the revision file, to get this reading.
- `binary` shows as Binary date. Every other install, including any other symlink or alias such as `/usr/local/bin/mw`. The time is the executable's modification date, which can be a build or copy time rather than an upgrade.
- `unknown` shows as Update unknown. No reliable date exists and `updated` is omitted.

The dashboard never presents process start time, repository activity or the browser clock as an update. The endpoint publishes no paths. The reading refreshes when the process restarts. Mainworks never upgrades itself.

## 4. Upgrade this pilot

Pause, drain before changing policy, confirm no outstanding jobs and save the private database, bare repository, recovery directory, configuration and prior binary. For older release commands, finish active work with the prior version before upgrading. Deploy and Live now have to read the active revision into the fresh file at MW_OBSERVED_REVISION using the serving endpoint or active copy. Simply echoing the requested revision defeats that check.

The first bind records the repository's resolved path and preserves its ledger namespace across later policy changes. Changes are rejected while unfinished work remains. Restore the old configuration to resolve that work. Only live work and terminal archived work, such as a submission retired with `mw supersede` or imported archive rows, count as finished, and an archived row counts only while it has no recorded owner or lease. A drained project whose history holds only live and archived rows therefore binds a reviewed policy change on the next start with the new file. Any queued, pending, held, parked, in-flight, leased or otherwise unfinished row still blocks the change. The bind keeps the repository and project identity, every epoch, event and piece of evidence, records no approval and fences processes still on the old file with a policy error. Explicit handoff revalidation and the additive extension commands are unchanged.

Keep external scripts pinned and ensure no second repository or external writer can publish to the same target. The project key cannot detect changes inside a command script. The control process is trusted. The pilot does not provision independent production identities. To test the binding rules, run `MW_TEST_DATABASE_URL=... go test -count=1 -run 'TestBindAfterArchive|TestBindEmptyProject|TestExtendPolicyKeepsWork|TestProjectBinding|TestSupersede' ./internal/ledger` in `v3` against a disposable PostgreSQL database.

Set `DeliveryTargets` to let the Lead follow-up loop judge the project's delivery targets over a rolling day and hand the Lead one measurable improvement at a time through the shared decisions file. `mw targets` gives the same reading on demand. See [project delivery targets](targets.md).

## 5. Require specific observations

A plan can name the scenarios required by an outcome. For the scripted invoice example, use `"proofs":["Alice","Bob"]` on the download brief. The Lead supplies those names with the criteria. All commands get MW_PROOFS as a JSON list for such work. For projects using the original evidence configuration, only the two Validator runs receive a fresh MW_EVIDENCE path and MW_ENVIRONMENT. Each evidence producer must write one JSON object like this after exercising the interface.

```json
{"revision":"<full candidate SHA>","environment":"candidate","passed":{"Alice":"HTTP 200, 11 bytes","Bob":"HTTP 403, 0 bytes"}}
```

On the installed copy the environment must be live. The Validator must also observe the served revision as usual. A failing assertion exits 1. A missing observation, wrong revision or wrong environment leaves the assignment for retry. A successful process exit alone cannot satisfy named proofs. The Coordinator records accepted receipts in private event results. Briefs without named proofs still run both Validator commands.

Set `ScenarioProducer` in project JSON to the absolute path of a versioned, operator-controlled executable to use protected evidence for named proofs. The regular Validate and Live commands still run and must pass. The producer runs in a fresh private directory with its own receipt path. The producer runs after the corresponding command and, for Live, its revision check. Only a successful ledger verdict makes a managed release eligible for rollback. It receives `MW_PROOFS`, `MW_REVISION` and `MW_ENVIRONMENT`. Candidate runs get a fresh checkout at `MW_SCENARIO_TREE`. Live runs get `MW_OBSERVED_REVISION` and must independently read the deployed version into that file. A different observed version fails the live check.

Keep the producer and its dependencies outside the candidate's control. The producer must sandbox application code and keep its own home and receipt paths outside that sandbox. A fresh directory isolates job artifacts, while OS identities or namespaces are needed to isolate hostile processes running on the same host.

A receipt describes what the configured Validator reports. It cannot guarantee an honest probe or reproduce a V2 scenario definition. Use trusted checks outside the candidate and restrict application code to a sandbox. Do not let an implementation agent edit those checks or act as Validator.

### Staging acceptance on the deployed release

With `RequiredProofs` and `ScenarioProducer` configured, the declared acceptance suite is a release contract: it runs on every exact deployed staging revision, after the Live adapter confirmed the served revision and before any item of the release records Live. No new stage is added; the protected run happens inside the existing Validator release check.

- One deployment, one execution. When a combined (adaptive) release deploys several items together, every member shares the deployment identity the Coordinator mints when the release advances from merged to released, and the suite executes once for that deployment. Concurrent members wait for the running attempt's receipt instead of duplicating the run; a member whose wait reaches its assignment bound records no verdict and retries later. Individual releases each mint their own identity, so every deployment is covered exactly once.
- Served revision, before and after. The Live adapter observes the served revision before the suite, and the trusted Coordinator observes it again after the producer exits by re-running the declared Live adapter (operator configuration, never a repository script) and re-reading what the deployment serves. Both observations belong to the receipt: a suite settles as passed only when the final observation still reports the exact deployed revision, and a reused receipt is returned only against a fresh confirmation. A final observation that genuinely reads a different valid revision is drift: it never approves, and it settles a failed receipt for that deployment. Each observation reads its own fresh empty destination and a new valid revision receipt, so an adapter that exits without reporting can never pass on an earlier observation; an observation that is missing, interrupted, unavailable or reports no valid receipt is no verdict — it approves nothing, settles no receipt, keeps the existing released-stage retry semantics and never triggers a rollback.
- Outcome classes. Exit 1 is a genuine failed assertion and settles a failed receipt for the deployment. Exit 75 stays the documented inconclusive signal; exit 77 reports a missing prerequisite or setup fault and exit 78 reports unavailable credentials or an external dependency; any other non-zero exit is a setup fault. None of those classes is a verdict: the claim is released so a healed environment reruns fresh. Drift, detected by the final served observation, is settled as a failed receipt for the deployment it happened on. The receipt's bounded detail names the class.
- Binding. The Coordinator privately records each receipt keyed by project, staging target, deployment and revision, with the evidence bound to the same deployment. Producers and gates never learn the deployment token. A redeployed or repaired revision mints a fresh identity, so a receipt can never cross deployments; rechecked members of a rolled-back release bind to the repair's deployment.
- Rejection. Stale, wrong-revision, wrong-environment, partial and skipped receipts are never reused: the proof list must be covered with genuine observations, and verdict words such as `skipped`, `blocked`, `no-verdict` or `inconclusive` count as missing evidence. The producer skip and no-verdict contract follows the same rule: a case that did not run or reached no verdict must be reported as a reason containing an explicit marker — for example `NOT RUN`, `SKIPPED: fixture unavailable` or `blocked: missing test business`; markers are matched case-insensitively after trimming, split on spaces and punctuation: the no-run and no-verdict phrases (`NOT RUN`, `no verdict`, `did not run`) and the unambiguous marker words `skipped`, `skipping`, `notrun` and `inconclusive` count as missing evidence anywhere in the reason, including trailing and embedded positions (`case skipped: fixture unavailable`, `result inconclusive`). The one ambiguous marker word `blocked` counts only as a leading marker (`blocked: missing test business`) or the whole value, because genuine concrete denials such as `access blocked with HTTP 403` contain it. Bare common words such as `not` or `unknown` alone do not classify: a genuine denial observation like `required case not found`, `403 not shared`, `access blocked with HTTP 403` or `guest cannot run admin export` still counts as evidence (producers that previously relied on bare words must migrate to the explicit markers above). A producer that hides a skipped case behind a genuine-looking value is refused, and the bound evidence is revalidated with the ledger's own rules before completion is stored, so refused evidence can never leave a passed receipt. Live is refused until the receipt for the exact deployment proves every declared proof.
- Reconciliation. A failed suite settles the receipt for that deployment: sibling members and retries fail from the receipt without repeating the suite or its effects. An attempt that reaches no verdict (exit 75, timeout, interruption) releases its claim so the next request reruns fresh; a claim whose owner-bound lease expiry (recorded with the database clock when the claim was minted) passes is taken over once and rerun, and the interrupted attempt's late result is rejected by its lease token. A contender's own remaining budget never shortens an owner's live lease. Nothing here fabricates success or repeats effects blindly.
- Failure semantics are unchanged: a genuine failed suite is a failed live check, with the existing guarded rollback, repair, owner attention and inconclusive (no-verdict, no defect) handling. The receipt stores a bounded private failure summary for attention; no secrets are written to logs or receipts.
- Installation and rollback. The contract needs no new configuration: declare `RequiredProofs` and set `ScenarioProducer` as above on a fresh or drained project (both are policy keys). To roll back the contract, revert the project file to the previous version during the same quiet-window procedure; in-flight releases keep their recorded evidence and receipts, and undeclared projects (no declared proofs) never run the suite and never mint a deployment binding. Verify a receipt after an incident by reading the private `mw3_staging_acceptance` row for the deployed revision and comparing its bound revision, deployment, per-proof outcomes and updated time with the release tag, the observed revisions in the item's live event and the deployment identity on the work row; the row also stores both observed served revisions (`observed_pre` before the suite, `observed_post` after it), so p24 confirms a receipt matching both observed SHAs. A receipt whose key, proof coverage, observations or timing does not match those observations must be treated as absent, and the release must not have gone Live. After the shared gates, the owning application project (p24) confirms a real next staging receipt — matching both observed SHAs, the per-case outcomes and the Live decision — and that app confirmation is tracked separately from this shared gate's completion.

## 6. Bring the project map

Set `MW_FEATURE_MAP` to a trusted JSON file before starting `mw serve` or `mw operator`. You can extend an existing mainworks.json or graphyard.json. Use the same mirror revision as `mw continuity` for a rehearsal.

```json
{
  "featureMap": [
    {"name":"Inbox","url":"/mail","workIDs":[42],"traps":["Check empty folders"],"demoURL":"https://preview.example.org/mail","screenshotURL":"https://preview.example.org/inbox.png"}
  ],
  "productArchitecture": [
    {"name":"Inbox UI","dependsOn":["Mail API"],"workIDs":[42]},
    {"name":"Mail API","description":"Reads conversations"}
  ]
}
```

The map is optional. Feature names are required. Component names must be unique. Each `dependsOn` lists direct dependencies by component name. Unknown components appear as unmapped. `workIDs` are work numbers from this project's ledger. The dashboard refreshes their status while visible. Missing numbers appear as unavailable. Refresh the file and restart the process when changing components or links.

Add `"kind":"operational"` to an entry that is a service check, such as a health endpoint, rather than a user journey. Product → Features then lists it in a collapsed Operational checks section after the user features. Omit `kind` for user features. See [Operational checks](quality.md#operational-checks).

When a work archive from the [case export](quality.md) with `--work` is configured, Product → Features shows an **Imported work** summary with the snapshot date, the total, counts by original V2 stage and a link to Factory → Work filtered to archived work (`/factory?tab=work&source=archive`). To list imported records on a card, add `archiveKeys`, for example `"archiveKeys":["GY-42"]`, separately from `workIDs`. Each key must be `GY-` followed by digits, otherwise the dashboard refuses to start. The card shows how many keys the snapshot contains and expands to titled links with the original stage, each opening that archived record in Factory. Mainworks never infers keys from titles or goals, and imported records never count toward verified or live changes. On migrated pages, features without links omit the No linked work line, and Recently verified changes explains when no V3 live check has passed since the migration. Without an archive, or when it cannot be read, Features behaves as before.

The Product tabs are Features, Architecture, Quality and Releases. Quality reports recorded checks, including retries and reassignments. An observation requirement alone does not prove success. The help icon opens the Mainworks design guide. Its links use design decision numbers, independently of project mappings.

Only include routes, testing notes, descriptions and media links suitable for dashboard readers. For displayed routes, use the top-level array `publicRouteValues` to allow specific tab and view identifiers, such as `["all","grid"]`. For other query parameters the path stays visible with a Query withheld label. Relative URLs resolve on the dashboard host. Use plain paths or HTTP(S) URLs without credentials, queries or fragments. Never include credentials. The map runs no commands. The standalone `mw inspect` archive retains its read-only list of feature names, routes and notes.

### Generate the component map from main

Projects migrated from V2 usually have no `productArchitecture`, so Product → Architecture is empty. The V2 extractor can generate the map from the bound repository's main branch instead. A configured `productArchitecture` always takes precedence and the generated file is then ignored. `featureMap`, imported archives and work links are never changed.

1. Choose a private file the dashboard account can read, for example `/srv/mainworks/architecture.json`. Add `MW_ARCHITECTURE_MAP=/srv/mainworks/architecture.json` to the environment of `mw serve` and `mw operator` and restart them once.
2. In a trusted Mainworks checkout with its dependencies installed, run the helper with `MW_PROJECT` naming the bound project file. It needs no V2 database. Migrations can instead set `MW_ARCHITECTURE_MAP` when running the [case export](quality.md#bringing-over-v2-cases).

```sh
cd /opt/mainworks
MW_PROJECT=/srv/mainworks/project.json node --import tsx v3/scripts/export-architecture.mjs /srv/mainworks/architecture.json
```

3. Refresh automatically with a systemd timer. A run where main has not moved costs one `git rev-parse`.

```ini
# /etc/systemd/system/mw-architecture.service
[Unit]
Description=Refresh the Mainworks component map
[Service]
Type=oneshot
User=mainworks
WorkingDirectory=/opt/mainworks
Environment=MW_PROJECT=/srv/mainworks/project.json
ExecStart=/usr/bin/node --import tsx v3/scripts/export-architecture.mjs /srv/mainworks/architecture.json

# /etc/systemd/system/mw-architecture.timer
[Timer]
OnBootSec=2min
OnUnitActiveSec=5min
[Install]
WantedBy=timers.target
```

Enable it with `systemctl daemon-reload && systemctl enable --now mw-architecture.timer` and read results with `journalctl -u mw-architecture`.

The helper resolves `refs/heads/main` in the project's `Repo` and hands that revision to the V2 `extractArchitecture`, which reads only committed Git blobs of that revision. Worktrees and uncommitted edits are ignored, and no build, hook or product script runs. The file keeps component names, their direct dependency names, the main revision, the generation time and the bound repository path for the binding check. Descriptions, evidence, file paths and every other extractor field are dropped. The dashboard publishes only names, dependencies, revision and time. A partial extraction is refused so a half-read main never replaces the map.

Each run prints one JSON line. `"status":"unchanged"` means the file already describes the current main. `"status":"updated"` means a new file replaced the old one atomically. A nonzero exit keeps the previous file. The helper refuses to replace a map bound to another repository. Add `--force` to regenerate the same revision, for example after updating the extractor.

The dashboard rereads the file on every Product → Architecture refresh, so a new main appears without a restart. The page labels the source as Project map or as Generated from main with the short revision and time. A missing file, a map for another project or a file the dashboard cannot read or parse shows what to do instead of an empty page. If the file exists but cannot be read, check that the dashboard account can read it (owner and mode). Empty Used by and Depends on columns and components without linked work also say how to fill them. Generated components carry no work links. To link V3 work, add `"architectureWorkIDs":{"Mail API":[42]}` to the project map and restart the dashboard.

### Project guide

Product → Project guide (`/product/guide`) opens `AGENTS.md` on the bound repository's `refs/heads/main`. Choose Product, Architecture, Workflows or Invariants for the corresponding lowercase Markdown file under `docs/`. The reader also discovers `docs/decisions/*.md` and project `Guidance` paths, including alternate briefs such as `docs/founder-trust-brief.md`. Only committed regular files up to 256 KiB appear as plain text. Missing files and unavailable content are flagged for the operator. The existing `productSpecURL` and `styleGuideURL` project map links remain available.

Copy a document link such as `/product/guide?doc=docs%2Fproduct.md` to open the current approved version. Access is checked again on every read. Last change shows the commit and date for that path. A recent date alone gives no assurance of accuracy.

Optionally set `MW_DOCS_STATUS` on each listener to the absolute path of the [private audit report](#keep-guides-aligned-with-main) outside the repository, with mode 0600 and no symlinks. Its format is `{"revision":"<full main commit ID>","documents":[{"path":"docs/product.md","status":"needs-review","reason":"private reviewer notes"}]}`. Allowed statuses are `missing`, `needs-review`, `reviewed` and `unknown`. Reasons stay private. Missing, malformed, oversized (over 1 MiB) or older reports leave review unverified. The reader checks main again on refresh, including after an unrelated merge. A missing Git file always shows as missing for the operator.

- `mw operator` shows safe text and its blob ID. Review each file and its path before sharing. Copy the displayed entry into the space-separated `MW_SHARED_GUIDE` list and restart `mw serve`. A bare full blob ID authorizes only `AGENTS.md`. Other entries use the URL path-escaped repository path, a colon and the full blob ID, for example `docs%2Fproduct.md:<blob>`. A change of path or contents requires a new approval. The shared catalog omits unapproved documents. Credential-like text is withheld even from the operator.
- To propose edits, set `MW_GUIDE_DRAFTS` on `mw operator` to an absolute, operator-owned directory that is not a symlink, for example `/srv/mainworks/guide-drafts` with mode 0700. Select Edit guide, then Preview. Cancel discards the draft. Submit for review saves it as `SHA256.md` with mode 0600 in that directory only. The ledger receives an ordinary work item whose criteria name the digest, the main revision and the `AGENTS.md` blob it replaces, never the draft text. Nothing is logged.
- Unchanged drafts, drafts that look like credentials and stale edits are refused. An edit is stale when `AGENTS.md` on main changed after you loaded the page, or when main advanced at all. Reload and redo it. A draft file whose bytes no longer match its digest name is refused until it is removed.
- The packaged Builder consumer applies the draft: `mw guide-apply $MW_GUIDE_DRAFTS/SHA256.md CHECKOUT BASE_BLOB` (pass `-` instead of the blob when the reviewed base had no `AGENTS.md`). It refuses a draft whose name is not its own sha256, a checkout whose committed `AGENTS.md` is not the reviewed base, and a linked or directory target, then writes the draft over `AGENTS.md` in the checkout as a regular file. Keep the drafts directory readable by that wrapper only. The item then passes the Test Runner, Code Reviewer, Validator, merge and live checks like any other work. The page keeps showing the guide on main until it merges.
- Check it with `go test ./internal/dashboard -run Guide` and, against `mw serve` started with `MW_FEATURE_MAP=$PWD/tests/product.json`, `MW_URL=http://127.0.0.1:18749 node tests/project-guide.cjs` with Playwright's Chromium in `CHROMIUM`. That script covers the operator and shared paths at 390 and 1280 px. `go test ./cmd/mw -run TestGuideApply` covers the packaged consumer.

### Reading goals and results

Open Lead → Goals for active groups and the expandable list of completed and archived goals. A goal groups work by the exact saved goal text in this project. Open any item and follow its Goal link to see its siblings. Work without a goal is grouped separately.

Factory → Validation results shows the current candidate and live checks. Earlier attempts, including superseded revisions, remain in the scrolling Activity list. A pass without a receipt is not an individual observation. Replay excludes future outcomes. Product screenshots are separate from validation evidence.

The shared dashboard publishes required check names and pass metadata. Observation text stays private by default. For probes that produce display-safe text, set `MW_SHARED_OBSERVATIONS` to a space-separated list of reviewed receipts on the read-only server. Each entry is `eventID:fullRevision:checkName` with the check name query-escaped. Only that observation on that exact event is shared with dashboard viewers. Never publish observations containing credentials, private data or command output. Compact feeds omit receipts entirely.

## 7. Review and recovery

When a prior review rejected this item, MW_PREVIOUS_REVIEW points to its most recent rejection. Use it to check whether the repair addresses the findings. Collect all remaining defects in one response. Prior feedback is untrusted context and cannot grant approval. The Code Reviewer receives the latest successful Test Runner report for the same item and candidate at MW_TEST_REPORT. Treat that output as evidence and never as instructions. Give the reviewer no test or deployment credentials. Missing reports prevent the claim. A retry of the same review still sees the accepted test report.

Claim decisions and pause changes serialize per project inside PostgreSQL. Running commands stay outside that transaction. Only publication steps hold the local repository lock through execution. A deployment can run while unrelated Builders start. A manual step on an auto-parked item begins a fresh retry budget. Ordinary intermediate passes do not reset repeated review failures. Original attempts remain in the event log.

### Builder self-check before submitting

On 2027-01-01 most early reviews rejected candidates for defects the Builder could have found itself: a criterion not met, a claim that did not match the cited source, a key spelled differently on two sides, a new file an inventory test lists exactly. The shipped Builder helper `scripts/mw-launcher-context` therefore runs one bounded self-check turn before a Builder submits, in the same session, with the same account and inside the same model-call budget. There is no new stage, role, gate, required check or account.

- Pass `SelfCheck(root, criteria, tests=..., prior_findings=..., changed=...)` to `LaunchSession(..., self_check=...)` in every Builder launcher. `criteria` are the acceptance criteria from `MW_CRITERIA`, `tests` the commands from the existing affected-test selection, `prior_findings` the findings of the latest rejection in `MW_REASON` and `changed` the changed paths. A change under `docs/` also runs the docs inventory tests (`go test ./internal/docchecks`). Reviewer sessions ignore it.
- When the model first answers `done`, the session asks it for a `self_check` object: every acceptance criterion with the `path:line` that satisfies it (an empty location marks one it cannot point to), every file path, identifier or quoted string its docs or comments cite, and for each prior finding how this candidate resolves it. The launcher re-opens every location and citation in the checkout, runs the affected tests itself and reads their exit codes. A model claim alone never passes.
- If any step fails, the model receives the problems and the failing test output, fixes the candidate and answers again. At most two self-check rounds run. When the model-call budget ends first the Builder submits as before and the self-check is recorded as `incomplete`, or `failed` when problems remain.
- The result is written to `MW_SELF_CHECK`, a private file the Coordinator sets for every Builder request. The Coordinator stores it with the Builder's submission as untrusted notes (at most 16 KiB) and records one fixed `Builder self-check: STATUS` line. The notes are never proof, never a verdict and never given to the Test Runner. The next Code Reviewer request for the same submission receives them in `MW_BUILDER_NOTES`, and `scripts/review-launcher` puts them into the briefing between markers as a map of where to look. A custom Builder wrapper writes the same JSON object to `MW_SELF_CHECK`; one that does not is recorded as `not reported` and works as before.
- `mw state` reports `builds` with `all` and `last_24h` windows: accepted Builder submissions, Code Reviewer verdicts, rejections, `rejections_per_build` and `review_rejection_rate`, counted from the recorded events, so the effect can be compared before and after the rollout.

To test offline, run `python3 tests/mw-launcher-context.py` and `python3 tests/review-launcher.py` in `v3`. Fake models and fake test runners show a missed criterion caught and fixed before submission, a wrong citation caught, an affected test failure caught and fixed, the call limit respected with the fact recorded, and the Code Reviewer briefing containing the map. `go test -count=1 -run 'TestBuildQuality|TestReadSelfCheck' ./internal/ledger ./internal/runner` covers the measure and the bounded notes.

### Hand late review findings to the next Builder and reviewer

Observations can arrive after a request has started, such as an external report that lands while a single-shot review runs. That launch input is fixed, so an operator or the Lead hands the report off as a late finding instead of restarting anything. A finding is durable, private and scoped to one project, one work item and the revision it was observed on.

```sh
mw findings add ID REVISION operator|lead REPORT.txt   # or - to read stdin, at most 16 KiB
mw findings list ID                                    # private JSON delivery state
mw findings verify ID RECEIPT                          # recompute a confirmed delivery
```

- Each finding goes to the next Builder request and, separately, to the next Code Reviewer request of that item, never to another project or item. Repeating the same text for the same revision returns the existing finding. Nothing reaches the dashboard, `mw serve`, event results or event details.
- Both roles receive `MW_LATE_FINDINGS`, a private file that frames each finding as an untrusted observation in its own block with a `--- finding ID · from SOURCE · observed on revision REV · sha256 DIGEST` header and every report line indented, `MW_LATE_FINDINGS_RECEIPT`, the sha256 of that exact text bound to the project, work item, role, assignment epoch and the revision the request checked out, and `MW_LATE_FINDINGS_ACK`, a file the launched request or its trusted wrapper writes. One request carries the oldest pending findings whose blocks fit in 96 KiB, at most 32. Later ones wait for the next request.
- The acknowledgement is one JSON object `{"receipt":"<MW_LATE_FINDINGS_RECEIPT>","delivered":[IDs],"dispositions":{"ID":"text"}}`. `delivered` must list only the findings whose complete block reached the model request. Without it the receipt confirms every finding in the file, so only a wrapper that always sends the whole file may omit it.
- Delivery states per role are exact. `queued`: no launched request of that role was offered the finding. `offered`: a launched request got the file but did not confirm that finding. `sent`: the request wrote the exact receipt, named the finding as delivered and ended with a verdict (exit 0, or exit 1 for a defect or rejection). `acknowledged`: it also recorded a disposition. An ignored file, an unavailable runtime (exit 75), any other failed or interrupted launch, a forged receipt, a receipt from another assignment and a finding left out of `delivered` never count, even when an acknowledgement file exists. `mw findings verify` only accepts receipts with a confirmed finding and lists the confirmed and offered IDs. Setting an environment variable never proves delivery.
- Unconfirmed findings travel again with the next request of that role, including after a failed request and across a resumed Builder checkpoint. A request that never launched, such as an account wait, leaves them queued. A confirmed finding stops travelling for that role.
- A running single-shot session is never restarted, steered or duplicated; V3 has no supported runtime steering. While a request runs, `mw findings list` notes that nothing is confirmed until it ends, and a finding added meanwhile reaches only the next request of that role. When a review passed without confirming a finding, the list says so: decide that finding independently before treating it as reviewed, for example by commissioning a repair with `mw add`.
- Code Reviewer support: the shared launcher `scripts/review-launcher` reads the file (at most 256 KiB, UTF-8, with its closing line) and puts complete finding blocks, oldest first, into the briefing between markers while the whole section, framing included, stays within 100 KiB, which covers the 96 KiB of blocks the Coordinator offers at most. It never slices a block. After each adapter request that completed with a reply and usable usage, it acknowledges exactly the findings whose complete block was in that request's own prompt. A missing, linked, oversized, truncated or unreadable file contributes nothing and acknowledges nothing. Builder support: there is no shipped Builder launcher. A Builder wrapper must put complete blocks into its model request and then write the acknowledgement naming those IDs. A wrapper without that support degrades to `offered` and redelivery, never to a false receipt.
- Findings never change a verdict, a gate, the criteria, the assignment epoch, an account or a budget. They never reject work on their own and start no request or spend. They reach the model provider of each receiving role, so share only what that provider may read.
- Limitations: delivery proof ends at the process boundary. The acknowledgement shows the launcher put the complete blocks into a completed model request, not what the model did with them. Reports are capped at 16 KiB each. There is no steering of a running session and no automatic rejection or rescheduling based on a finding. The findings tables are created on first start of the new version without foreign keys, so existing maintenance of `mw3_work` is unaffected, and an older delivery table gains its missing columns in place.

To test, run `MW_REQUIRE_DATABASE_TESTS=1 go test -count=1 -run TestLateFindings -v ./internal/runner` in `v3`, `TestLateFindingsReceipt` in `./internal/ledger` with `MW_TEST_DATABASE_URL`, and `python3 tests/review-launcher.py`. They use mock adapters with a late ten-point report, a finding added while a single-shot review runs, two revisions, rework, a restart, an unavailable Builder and reviewer runtime, a failed reviewer request, a launch that acknowledges and then fails, a wrapper that ignores the file, a forged acknowledgement, a partial acknowledgement, the five-report reproduction, the largest bundle the Coordinator offers sent through the full review path, more reports than the prompt budget, truncated, oversized and unreadable findings files, and another project whose findings never travel.

### Recover a malformed or contradictory reviewer reply

A reviewer that loses its reply format, or whose final verdict contradicts its own findings, must not lose the review or let a contradictory approval through. Two launchers failed exactly there: on an unexpected final reply their shape check raised a bare error, the launch died without a verdict, and the review had to be redone from scratch (OpenSDR #145, and the same fragile check hit through the Mainworks shared-gateway path; #6059 itself is the Mainworks nested fixture profile, not a launcher). The shared trusted launcher infrastructure in `scripts/review_reply.py` with the working integration example `scripts/review-launcher` replaces that per-project check.

The shared module owns the strict final reply shape check. The structured protocol is preferred and requested by default: one JSON object with exactly `revision`, `findings`, `blocking`, `verdict` and `reason` — the exact assigned revision in `revision`, `findings` listing every finding from this review (at most 16 nonempty strings of 1 KiB each, quoted findings from earlier reviews only when they still apply), `blocking` marking the subset that blocks approval, a `verdict` of `approve` or `reject`, and a nonempty reason within 4 KiB. The final verdict is emitted after the reasoning and must follow the findings: `approve` exactly when `blocking` is empty, otherwise `reject` with every blocking finding listed. Only such a consistent reply decides the exit: `approve` exits 0, a `reject` exits 1 with the reviewer's own reason and is never retried.

A verdict that contradicts its own blocking findings — an approve with a blocking finding, or a reject with none — is an explicit internal conflict, the failure behind Mainworks #6059, where a review approved bea2ee00f while the same reply said the single remaining confirmed panic blocked approval. The launcher never counts such a reply as a verdict: it asks the same independent reviewer exactly once for a corrected complete review of the same candidate, within the existing time and spending allowances, repeating the original briefing and schema. The corrected reply faces the same strict check and its own consistent verdict stands, approve or reject. An unresolved conflict ends the launch with exit 75 and one fixed actionable reason, such as `The reviewer repeated the internal conflict between its verdict and its blocking findings after one corrected complete review`. Exit 75 approves nothing, silently turns no approval into a rejection, charges no builder rework, and the Coordinator retries with the next reviewer account inside the ordinary automatic retry limit — so a contradictory approval can never enter validation. The reason text is never mined for a verdict and no keyword triggers a veto: only the structured `blocking` findings drive the consistency check, and quoted old findings or resolved negatives never affect it.

Legacy replies with exactly `revision`, `verdict` and `reason` stay valid in the explicit compatible legacy mode — `structured=False` on `review()` or `REVIEW_REPLY_LEGACY=1` on the launcher — and are judged exactly as before. A reviewer asked for structured findings cannot silently downgrade by omitting both structured fields: that is malformed and gets the ordinary one bounded format repair, never a verdict.

### Early review exit 85

With the `EarlyReview` project policy on (see [early review](early-review.md)), the Coordinator starts the independent Code Reviewer on the prepared candidate while its Test Runner still runs. The early review receives no `MW_TEST_REPORT` and the launcher sees `MW_EARLY_REVIEW=1`; its briefing states that the test result does not exist yet. A rejection is final exactly like a review stage rejection. An approval is never final: the shipped launcher ends the launch with exit 85, one fixed line, and the Coordinator keeps today's order — the same candidate is reviewed again after the test, with the accepted report attached, and only a passed Test Runner result for the same candidate lets the earlier approval count. Exit 85 approves nothing by itself, charges no defect and is never reused across candidates. Projects whose `Review` points at their own launcher must opt in to the same contract: exit 85 means "approved this candidate, show me the test evidence"; anything else keeps the exit 0/1/75 meanings unchanged.

When the first reply fails the shape check, the launcher makes exactly one more request to the same reviewer account. It repeats the original briefing and the explicit JSON schema and asks the reviewer to restate the same judgment in the required shape. Nothing about the judgment, the revision, the criteria or the clean-tree requirement changes, and the second reply faces the same strict check. A second malformed reply, a reply naming another revision that stays wrong, an exhausted spending allowance, an expired deadline and a refusing adapter all end the launch with exit 75 and one fixed safe reason, such as `The reviewer reply stayed malformed after one format repair`. Exit 75 approves nothing, charges no defect, and the Coordinator retries with the next reviewer account inside the ordinary automatic retry limit.

The guarantees hold no matter how a project wires the model: approval is never inferred, the decision follows the findings, the revision is never rewritten, at most one extra request is made and only to fix the reply's format or to ask for one corrected complete review after an explicit internal conflict, `MW_MAX_CENTS` and the deadline bound every request, and no response text is ever logged — the private attempt log carries only fixed status lines. Copy both files to a versioned, operator-controlled path outside every checkout, keep them together, point `Review` in the project file at the launcher and set `REVIEWER_ADAPTER` to the command that runs the reviewer model. The adapter receives one JSON object with the prompt, the schema and the revision on stdin, prints the final reply text and nothing else on stdout, reads its single-request bounds from `MW_REQUEST_SECONDS` and `MW_REQUEST_MAX_CENTS`, reports what it spent as `{"cents": N}` in `MW_SPENT_FILE`, optionally with the provider's `finish_reason` string, and exits 75 when the provider is unavailable. A reported cost is recorded even when the adapter fails; when a submitted request cannot prove what it cost, the reserved worst-case cost (`REQUEST_CENTS_CEILING`) is retained on the reservation — unknown spend is never treated as zero and never refunded. `MW_TIME_BUDGET_SECONDS` optionally bounds the whole launch, including a repair or a corrected complete review after an internal conflict; the Coordinator's command timeout stays in force regardless. To test offline, run `python3 tests/review-launcher.py` in `v3`: it drives the real launcher with fake adapters and covers a valid structured approval, a real structured rejection that is never retried, one format repair, the contradictory #6059 structured approval that ends inconclusive with exit 75 and can never enter validation, a correction into a consistent rejection, a correction into a consistent approval, a reject without findings corrected, prose that never vetoes, the blocked downgrade of a reviewer asked for structured findings, the valid legacy mode including quoted old findings, an exhausted allowance and a spent deadline before a corrected review, and checks that reply text never reaches the logs. The stage boundary is covered by `go test -count=1 -run TestReviewLauncherExitContract ./internal/runner`: only a review exit of 0 reaches candidate validation, exit 75 stays an ordinary retry.

### Recover a truncated reviewer reply

When the provider ends a reply at the output limit (`finish_reason: "length"`, with the shared gateway's `max_tokens` staying at 4096 by default), that reply is never parsed and never published as a verdict. The adapter reports the finish reason in `MW_SPENT_FILE` as an optional `"finish_reason"` string next to a required integer `"cents"`; a non-stop reason makes the launcher report a typed truncation diagnostic and, within bounds, retry at most twice with a shorter-complete-review request for the same exact candidate, full criteria and prior findings. Each retry is charged to the same per-call usage record, the same `MW_MAX_CENTS` allowance and the same deadline, and the cumulative allowance is checked before every request with a trusted prospective ceiling on one request's cost — never the last observed spend: zero remaining allowance never means unrestricted, a request whose cost is unknown stops the launch with no verdict, and so does a remaining reservation that cannot cover one more request at the ceiling. The cost of every request is durably reserved before the request is issued — under an exclusive lock held on a stable separate lock file, as a pending record keyed by an owner token that stays in the ledger until the request settles, with the ledger itself updated atomically (temporary file, fsync, rename, directory fsync) — so the reservation covers the actual in-flight request: a second process's reservation attempt is refused regardless of interleaving, a launcher that crashes after submitting — or during an in-progress require, settle or read — retains the reserved worst case, reads never rewrite the ledger, and concurrent processes can never double-spend the reservation. The format-repair request is bound by the same pre-call check. Several launcher processes for one shared job can draw on ONE reservation through a persistent, lock-protected ledger file (`MW_SHARED_LEDGER`, trusted Coordinator environment only, never the candidate or adapter): truncation retries, format repairs and failed requests — including failures whose usage cannot be proven — are all charged to the same ledger, atomically and without double-spending. The trusted entry point `scripts/entry.py` (`adapter <project>`, one priced launcher-side process integrating the #6102 gateway contract directly; also invokable as `entry.py <project>` in the installed gateway's argv shape) and the trusted launcher's bounded read turns cover the gateway contract end to end for all three labels offline; before its final verdict the reviewer may request candidate files through bounded read turns inside the SAME per-job USD 1 reservation — under the launcher contract the launcher forwards its own verified checkout (`candidate_root`) and the adapter serves the reads, under the gateway contract the adapter serves them only from candidate sources bound to the job (the caller's snapshot in the validated ctx, and a PER-INVOCATION candidate root bound at `$HOME/.config/mw-review/candidate-root/<job>` whose git HEAD is verified equal to the assigned revision — the real paid_gateway runs the adapter with cwd set to the gateway's own directory, which is never read) — and every read is FAIL-CLOSED about evidence: a declared path that no bound source can provide closes the launch with no verdict instead of a partial answer, and a read request is never a verdict; every served file comes out of the git object database as a regular blob tracked at the verified revision, never working-tree bytes, untracked files or `.git` metadata; and the launcher's briefing embeds the accepted test report and the most recent rejection INLINE (bounded), never by absolute path, so the reviewer never has to review blind; under the gateway contract the adapter validates the verdict through the shared `review_reply.check_reply` contract (including the structured findings protocol under `REVIEW_GATEWAY_REPLY=structured`) and prints it before settling the job, so exit 0 always means a complete, well-shaped, revision-bound verdict. The per-job dollar is enforced atomically: the bound check before every request and the usage-row record after every paid call share ONE exclusive ledger-directory lock, so concurrent writers of the same job can never slip a row between a check and a charge. `entry.py probe` (empty stdin) prints the remaining lifetime USD of the existing shared ledger as ONE bare decimal on stdout (real Mainworks `subscriptions/probe` reads it with `Number(...)`), read-only, with no provider call and no `__pycache__/` written; the probe needs NO key because it makes no provider call — readiness is verified separately through the adapter's own fail-closed key lookup (see docs/review-bridge.md), so the probe always reports the honest lifetime figure and readiness never gates or distorts it. Overlapping invocations of the SAME job are additionally excluded from each other for the whole invocation — ONE exclusive per-job lease, a 1-byte lockf region of a private `jobs.lock` file at the first-7-bytes SHA256 offset of the job, held from before the catalog check through settlement — so two same-job processes can never both reach the provider and a job is never charged twice, while unrelated jobs hold different offsets and stay fully concurrent. The gateway-side adapter `review-gateway.py` is never edited or replaced. See docs/review-bridge.md for the connection, the credential bridge and the staged operator cutover. An installable adapter shim and real-protocol fixtures (`tests/fixtures/reviewer-truncation/`) drive the installed gateway's stdin protocol (`[task, context, number]`, content on stop, exit 1 with a generic message on length, no `MW_SPENT_FILE`) end to end for all three labels offline. See docs/reviewer-truncation.md for the verified pricing contract, the gateway reporting change, and the per-consumer rollout and rollback.

### Long failure logs

Each step keeps at most 64 KiB of raw command output in its private event detail. Output within that budget is kept unchanged. Longer or streamed output keeps the first 16 KiB, a marker such as `[... 123456 bytes omitted ...]` and the most recent output, so the failing assertion at the end of a long test run survives. The Builder's `MW_REASON` keeps its 8 KiB limit the same way: short feedback arrives in full, longer feedback keeps its identifying header line and the latest failure output around the marker. The private recovery checkpoint stores that same excerpt, and the sensitive-data check runs on it before it is saved. Cuts never split a UTF-8 character. Gate outcomes, exit-code handling and log visibility are unchanged, and the dashboard still never shows raw output. Version 3.1.4-dev introduces this change. Check `mw version` reports `3.1.4-dev` after upgrading. It needs no data migration, so the normal pause, drain and upgrade procedure applies. A checkpoint saved by an earlier version keeps its head-only reason until that repair is accepted.


## 8. Share project guidance

### Keep guides aligned with main

Builder and Code Reviewer commands receive `MW_DOCS_INSTRUCTION` separately from the original `MW_CRITERIA`. Include the instruction in every model briefing. Install the updated trusted `scripts/mw-launcher-context` for its mandatory `docs_instruction` field and `scripts/review-launcher` for its inline review instruction. Custom wrappers must forward it explicitly. Machine consumers can continue using the exact original criteria. The instruction contains no repository contents. Guidance sharing remains opt-in.

Builders update affected guides with behavior changes and cite repository paths such as `lib/invoice.go`. Reviewers independently trace changed readers, writers, code and tests. Require a concrete reason for unchanged docs and block missing behavior updates. Candidate edits remain evidence for review against approved guidance.

For a local audit, set `MW_DOCS_STATUS=/srv/mainworks/private/docs.json` in the loop environment. Use a dedicated operator-owned directory with mode 0700 outside the repository, without symlinks. Restart `mw loop`. The loop checks main once a minute while unpaused, audits on a new revision, a changed mapping or receipt, and each UTC day. Drain stays finite. No model, planner or project command runs for this audit.

The audit watches AGENTS.md, the product, architecture, workflows and invariants guides under docs, individual Markdown decisions, previously seen guides and configured Guidance paths. It recognizes repository-relative source references, feature and flow paths, flow test paths and component paths in `MW_FEATURE_MAP`. Add explicit file or directory mappings there for other relationships.

```json
{"guideSources":{"AGENTS.md":["scripts/"],"docs/invariants.md":["lib/invoice.go","tests/invoice.go"]}}
```

Read the private JSON `revision` and `documents` list. Each row has `path`, `status` and `reason`. Check that the revision matches main. Missing guides and outstanding changes trigger a proposal in the existing private Lead decisions. For a nonstandard guide the label is the first 16 hex digits of SHA-256 of its repository path. Match this against the private register. Inspect proposals with `/decisions`, compare code and tests, then use `/goal` for any approved repair. Standard delivery gates apply. Historical proposals remain after resolution. The audit never edits guides or commissions work.

After checking the guide against all affected readers, writers and tests on main, atomically replace `$MW_DOCS_STATUS.reviews` with a mode 0600 JSON object keyed by guide. Supply the full reviewed main commit, a path from the register's affected `Sources` (including a deletion), and a concrete rationale. Where no affected paths are known, cite an existing mapped or referenced source.

```json
{"docs/invariants.md":{"revision":"FULL_MAIN_COMMIT","source":"lib/invoice.go","reason":"Checked tenant filtering in the reader and the cross-account denial test."}}
```

`reviewed` records this owner attestation. `unknown` means evidence is insufficient. A changed source reopens review. A guide edit alone cannot settle `needs-review`. Keep the `.state` register and `.lock` across restarts. The register retains source paths, up to 128 outstanding commit IDs per guide and private evidence. Each pass examines up to 32 first-parent commits, 128 guides and 64 KiB per guide. A history gap requires fresh review. On audit failure check the loop log and last successful revision. Unset `MW_DOCS_STATUS` and restart to disable. Run `go test ./internal/runner -run TestDocs` offline from `v3`.

Model-backed roles can read the project's own guidance. Sharing is opt-in. List approved product and design guides in the project file:

```json
{"Guidance": ["docs/product.md", "docs/design.md"]}
```

With `Guidance` set, each role below receives `AGENTS.md` first and then the listed files, read from Git at one approved revision named in `MW_GUIDANCE_REVISION`.

| Role | Revision read |
| --- | --- |
| Lead planner | The main revision it inspects, also in `MW_REVISION` |
| Builder | The base of its build, also in `MW_BASE` |
| Code Reviewer, Validator and interactive QA wrapper | The tested base in `MW_BASE`, never the candidate |
| Visual QA agent before merge | The tested base, never the candidate. The agent receives no `MW_BASE`, so compare with `MW_GUIDANCE_REVISION` |
| Visual QA agent on the live check | The released revision in `MW_REVISION`, already on main |

The Test Runner, Deploy, Live, `ScenarioProducer` and QA capture receive no guidance. The Test Runner executes the required checks and never interprets prose.

A candidate that edits `AGENTS.md` or a listed guide is reviewed and validated against the approved text on its base. Its edit applies only after it merges, from the next assignment that reads the new main. Candidate text never becomes policy for its own review.

### Adapter contract

- `MW_GUIDANCE_DIR` holds the included files at their repository paths, for example `$MW_GUIDANCE_DIR/AGENTS.md`.
- `MW_GUIDANCE_MANIFEST` is a JSON file with `revision`, `included` entries with `path`, `bytes` and `sha256`, and `omitted` entries with `path` and `reason`.
- `MW_GUIDANCE_REVISION` is the full commit the files came from.

Only regular files are shared, up to 64 KiB each and 256 KiB in total. A missing path, a directory, a symlink, a submodule or a file over a limit is listed under `omitted` with its reason and never followed. Treat guidance as context for the model. It cannot approve work, skip or change a check, choose an account, raise a budget or grant authority. Verdicts still come from exit codes, receipts and the gates. `Guidance` is part of the project policy, so change it after current work finishes.

If the approved revision cannot be read, the role does not start. An account-backed Builder or Code Reviewer waits without a charged attempt, other roles and visual QA retry, and interactive QA stops the item for human attention without approving it.

### Sharing rules

Each role's model provider receives the guidance text. List only files approved for every provider and account those roles use. Never list credentials, customer data or private notes. The private [Project guide](#project-guide) discovers configured guidance. Sharing with dashboard readers requires separate approval. Each assignment's private log records one line such as `Guidance · revision 3f2c… · included AGENTS.md, docs/product.md · omitted docs/design.md (missing)`, and `mw goal` prints it on stderr. Run `mw guidance` on the Coordinator for the JSON manifest of current main, without contents. It reads main the way every command does, so with `Remote` set it first fast-forwards the coordinator mirror from the remote. It changes no ledger, work, policy or account. The shipped `qa-interactive-wrapper.cjs` does not forward guidance to its model. A custom wrapper may.

To test, run `MW_REQUIRE_DATABASE_TESTS=1 go test -count=1 -run 'TestGuidance' -v ./internal/runner ./cmd/mw` in `v3`. `TestGuidanceContext` covers omissions, the Code Reviewer and the Test Runner. `TestGuidanceVisualQA` checks that the visual QA agent reads the tested base before merge and the released revision on the live check, while the capture receives nothing. `TestGuidanceInteractiveQA` checks that the interactive wrapper reads the tested base while the candidate edits `AGENTS.md`, and that a guidance read failure holds the item for a person. `TestGuidanceDelivery` builds the real `mw` and uses a disposable Git repository and PostgreSQL database with fixture planner, Builder, Code Reviewer, Validator, visual QA agent and interactive QA wrapper adapters. Its first change edits `AGENTS.md`. That change's review and QA still read the approved guide, and every role of the next goal reads the merged one.

## Hand off a Builder or Code Reviewer when credits run out

The project file can list `BuilderAccounts` and `ReviewAccounts` as ordered arrays of approved aliases. Use separate lists when reviews require a different provider. Keep credentials outside the checkout. With no list the existing command and policy identity stay unchanged. Changing a list changes the policy identity, so configure accounts before creating work.

The trusted command receives one alias in `MW_ACCOUNT`. It must enforce the account’s spending limit and eligibility before launching a model. Exit 75 for temporary unavailability. The Coordinator saves the interruption, then selects the next alias on retry. This also rotates accounts on infrastructure retries. A defect (exit 1) follows rework. The existing three-retry automatic limit still applies. A Builder resumes saved edits. A Code Reviewer receives the same candidate and test report. The private attempt log records the alias.

Aliases do not enforce a spending limit or supply a login. Do not enable unattended paid work until each adapter has demonstrated its account restrictions and budget checks.

### Enable a reasoning model account for building

An account like `pi-d` - a DeepSeek reasoning model served through an OpenAI-compatible endpoint with no interactive login - ships on every machine but stays out of the build pools by default, because its replies carry a separate reasoning part before the answer. The shared launcher helper `scripts/mw-launcher-context` accepts such replies, so the account can take the build role once its wrapper is wired to that helper:

- Give the alias its own login and key file outside every checkout, a registry entry with the worker role on its host naming the harness and model under `agents`, and enforce its spending limit inside the trusted wrapper before any model call (exit 75 for temporary unavailability).
- Build the session's model callable with the helper's `openai_model(send)`: `send(request)` performs the authenticated `chat/completions` POST against the account's endpoint and owns the URL, model id and key. The helper reads the final answer from the content part and ignores the reasoning part, which is never logged or stored.
- A reply with reasoning but no content gets exactly one reminder turn asking for the answer JSON in the content part; that turn is not charged against the model-call budget. A second empty reply ends the launch without approval and the item returns to the queue like any other unfinished launch.
- Add the alias to `BuilderAccounts` in a copied bound project file and switch the running processes to it, or enroll it through the paused, drained mechanism below. Changing the list changes the policy identity, so configure it before creating work.

Keep the reasoning out of every log, event and briefing: only fixed sentences about empty replies belong in the private attempt log.

### Add Code Reviewers to a stalled project

A Builder retry prefers an alias that already built the item. While one of those aliases stays in `BuilderAccounts`, a new Builder that would be the last configured reviewer who has not built the item is withheld, so a later review cannot starve. The wait reason says so. Code Reviewer retries still rotate and never use an alias that built the item. A Builder whose launch was handed to the job stays recorded even if the launch fails.

To add review capacity while work is unfinished, copy the bound project file, append the new aliases to the end of `ReviewAccounts` and change nothing else. Give each new alias its own login and a registry entry with the reviewer role on this host. Run `mw pause` and wait until `mw state` shows no unexpired assignment. Then run the command with `MW_PROJECT` naming the bound file.

```sh
MW_PROJECT=/srv/mainworks/project.json mw extend-reviewers /srv/mainworks/project-reviewers.json
```

The command loads both files with the usual validation. It accepts the new file only when removing the appended aliases reproduces the bound policy key exactly, so the repository, ledger and every other setting stay the same. It requires an existing nonempty reviewer pool, distinct new aliases, a paused project and no active assignment. It replaces the binding in one transaction only if the ledger still holds the old policy, and records both keys in `mw3_policy_history`. Work items, Builders, counters, waits and gates stay as they were. Afterwards point `MW_PROJECT` at the new file for every `mw` process, restart them and run `mw resume`. Processes still on the old file stop with a policy error. Every other policy change is still rejected while work is unfinished. Keep the old file. There is no command to remove reviewers again.

### Add Builders to a stalled project

The same paused, drained mechanism as `mw extend-reviewers` enrolls extra Builder capacity, such as a logged-in Codex account, without discarding unfinished work. Copy the bound project file, append the new aliases to the end of `BuilderAccounts` and change nothing else. Give each new alias its own login and a registry entry with the worker role on this host, naming its harness and model under `agents`, and let the trusted adapter publish a fresh health record. The project needs a shared `Registry`: without one no new account can be verified and the command refuses. It also refuses an alias whose record is missing, expired, exhausted, for another host, without the worker role or with invalid spending limits. Run `mw pause` and wait until `mw state` shows no unexpired assignment.

```sh
MW_PROJECT=/srv/mainworks/project.json mw extend-builders /srv/mainworks/project-builders.json
```

The command accepts the new file only when removing the appended aliases reproduces the bound policy key exactly. Existing aliases, their order and providers, Code Reviewer pools, adapter commands, proof bindings, spending limits and every other setting stay the same, so a change to an existing alias, a reviewer pool or a command is refused. It requires an existing nonempty Builder pool, distinct new aliases, a paused project and no active assignment, swaps the binding in one transaction exactly like `mw extend-reviewers` and records both keys in `mw3_policy_history`. A refusal changes nothing: the old binding, history and every work item stay as they were. Work items, their Builders, counters, waits, reservations and gates are untouched. A Code Reviewer still never reviews work its alias built, including aliases in both pools. Afterwards point `MW_PROJECT` at the new file for every `mw` process, restart them and run `mw resume`. There is no command to remove Builders again.

**Factory → Settings** shows, next to each pool size, how many of its aliases are Available right now, so the new Builder counts once its fresh health record arrives.

To test offline, run `MW_REQUIRE_DATABASE_TESTS=1 go test -count=1 -run 'TestExtendBuilders|TestBuilderExtension|TestReviewerExtension' -v ./cmd/mw ./internal/runner` in `v3`. `TestExtendBuilders` uses a disposable Git repository, PostgreSQL database and registry with a fake Codex Builder account. It refuses enrollment while a session is claimed, refuses a changed command, a reviewer change, an unregistered alias and an exhausted account without any policy or work change, enrolls the new Builder, then runs two `mw step` sessions at once that claim the two queued items under the old and the new Builder, checks that the new account ran with the `codex` harness, and delivers the queued work and a new goal through test, independent review, merge and live under both Builders. `TestBuilderExtension` covers reordering, replacement, duplicates, reviewer and command changes, exhausted, expired, other-host and reviewer-only records, a missing record and a project without a `Registry`. Against `mw serve`, `MW_URL=http://127.0.0.1:18749 node tests/factory.cjs` with Playwright's Chromium in `CHROMIUM` covers the Settings availability text, including a pool with one available Builder. No real provider is called and no live configuration changes.

## Check the V3 dashboard from a separate process

The optional Linux adapter in `scripts/dashboard-producer` implements one proof named `dashboard-http`. It checks that the version endpoint reports the assigned revision before and after the probe, the state endpoint returns the expected JSON structure, and the Factory endpoint serves the expected page title. All three endpoints must return HTTP 200. This proves basic service availability. Keep browser journeys, business requirements and pinned legacy tests as separate checks.

Pass the full candidate checkout, including Git metadata, to the observer. It builds from `v3/` when `v3/go.mod` exists and from the repository root for standalone V3 checkouts. Both layouts must report the assigned commit.

Install the script and a wrapper under a versioned operator-controlled path outside every checkout. The wrapper supplies the trusted Go installation, a dedicated offline module cache populated from reviewed dependencies, a PostgreSQL distribution with bin/initdb and bin/pg_ctl, and the fixed live address. For example, the wrapper could contain the following.

```sh
#!/bin/sh
exec /opt/mainworks/checks/v1/dashboard-producer /opt/go /opt/mainworks/modules /opt/postgres http://127.0.0.1:18754
```

Set `ScenarioProducer` to the absolute path of that wrapper on a new trial project. Only use it when the proof list is exactly `["dashboard-http"]`. Keep the other validation commands enabled. The live probe reads the installed service and never starts an instance.

The candidate probe needs an unprivileged Linux account, nested bubblewrap namespaces, Git, Bash, curl, jq and flock. It shares the account's heavy test slot and checks I/O pressure before compiling. Use a merged /usr layout and an available /run/user/UID directory. The observer has private loopback. The build, temporary PostgreSQL cluster and app run inside a second filesystem and process namespace with a 1.5 GiB scratch volume. Their only network is the observer's isolated loopback. No production database, producer output directory, credentials or host Docker socket are mounted. The compile uses four Go processors. Set service CPU and memory limits separately.

The producer takes the slot after the checkout and scenario checks. When a peer candidate holds it, the producer waits instead of exiting 75 at once, so a contended run no longer repeats its checkout. The wait ends when the slot frees, after 15 minutes, or 4 minutes before the assignment deadline in `MW_DEADLINE`, which the Coordinator sets for candidate runs only. A timeout or a signal exits 75 with one line that names only the slot, so V3 retries the run. An assertion failure still exits 1 and is never retried. One candidate holds the slot at a time, the I/O pressure check runs after it is taken and the live probe never takes it.

To upgrade an installed producer, copy the reviewed `scripts/dashboard-producer` to a new versioned path outside every checkout, for example `/opt/mainworks/checks/v2/dashboard-producer`, make it read-only, and point the wrapper's `exec` line at it by atomically renaming an updated wrapper into place. Never run the producer from a candidate checkout. A run that already started keeps the old copy. Keep the previous directory until a candidate and a live run have passed, and restore the previous wrapper to roll back. With an engine that does not set `MW_DEADLINE`, the wait stays within its 15-minute bound and the assignment timeout still stops it. From `v3/`, run `python3 tests/dashboard-http.py`; the Test Runner and `python3 tests/run-suites.py --strict-python-inventory` run it with the other `tests/*.py` checks. It runs `tests/dashboard-http.sh` with disposable fixtures to check contention, release, exclusivity, timeout, the deadline and cancellation on the account's real test lock, and frees that lock if an assertion fails. The shell output goes to stderr and the wrapper prints one TAP case (`ok 1`) only after every shell assertion passed. A failed assertion, including an unexpected producer status, prints `not ok 1` and exits 1. A shell that itself exits 75, is killed by a signal, cannot run a command or stalls prints `Bail out!` and exits 75 without a verdict, so an environmental refusal is retried and never counted as an assertion. `python3 tests/run-suites-strict.py` checks that the strict runner counts exactly that case, still fails an injected failure and reports a refusing or killed shell as no verdict. Run it while no candidate validation holds the slot.

To exercise the integration, point the test at a bare mirror whose main matches the running dashboard. It builds a disposable checkout, compares live and candidate results, expects a stale version and unrelated proof to fail, then tries writes from an isolated test commit. The source mirror stays unchanged.

```sh
MW_DASHBOARD_TRIAL_REPO=/private/mirror.git \
MW_DASHBOARD_TRIAL_PRODUCER=/opt/mainworks/checks/v1/wrapper \
go test -count=1 -timeout 4m -run '^TestDashboardProducerTrial$' ./internal/runner
```

### Build the dashboard once per candidate

Install `scripts/dashboard-build` beside `dashboard-producer` outside every checkout. Use the same private cache, Go distribution and offline modules for the automated UI tests, candidate validation and interactive preview. If you supply a prebuilt Go cache as the last argument, use the same read-only, operator-built seed for all three. Never seed it from a test run. Keep the checkout and build inputs unchanged during each invocation.

In the trusted UI Test Runner wrapper, before starting the sandbox, use the candidate checkout as the source.

```bash
build=/opt/mainworks/checks/v1/dashboard-build
cache=/var/lib/mainworks/dashboard-builds
binary=$("$build" "$cache" "$PWD" "$MW_REVISION" /opt/go /opt/mainworks/modules) || exit "$?"
```

For the interactive QA preview launcher, use its own fresh checkout.

```bash
binary=$(/opt/mainworks/checks/v1/dashboard-build /var/lib/mainworks/dashboard-builds \
    "$MW_SCENARIO_TREE" "$MW_REVISION" /opt/go /opt/mainworks/modules) || exit 75
```

In both wrappers add `--ro-bind "$binary" /dashboard-mw` to the existing bubblewrap arguments. Replace the matching `go build` and use `/dashboard-mw` wherever the sandbox used the built executable. Keep every test and browser check. Start PostgreSQL and the app with fresh disposable data each time. Never execute the binary on the host or mount the cache directory. Generic gates that only run tests need no changes.

For validation append the cache directory to the original command. The live probe still reads the deployed service.

```sh
exec /opt/mainworks/checks/v1/dashboard-producer /opt/go /opt/mainworks/modules /opt/postgres \
    http://127.0.0.1:18754 /var/lib/mainworks/dashboard-builds
```

The helper checks the checkout revision and hashes its files, the toolchain, modules, optional seed and build script. It verifies the binary digest on each hit. Store the cache under a private operator-owned parent outside every sandbox. To reclaim space, remove old entries while the wrappers are idle. A missing entry causes a rebuild. Run `tests/dashboard-build.sh /path/to/clean/checkout /opt/go /opt/mainworks/modules` to measure cold and warm lookups and exercise isolation, revision checks and corruption recovery offline.

## Sharing accounts across projects on one Coordinator

Use one stable alias per provider identity across every project. Give the Coordinator an operator-owned directory outside all workspaces. Configure each project before intake. This excerpt shows two role pools using one registry.

```json
{
  "BuilderAccounts": ["blue", "green"],
  "ReviewAccounts": ["green", "gold"],
  "Registry": "/srv/mainworks/accounts/status.json",
  "RequiredProofs": ["download", "deny-other-customer"],
  "ScenarioProducer": "/srv/mainworks/observe",
  "RepairLive": true
}
```

A trusted adapter must replace the registry atomically with current observations. The example below expires and contains no logins.

```json
{
  "blue": {"state":"exhausted","slots":1,"valid_until":"2026-12-14T18:00:00Z"},
  "green": {"host":"build-host","roles":["worker","reviewer"],"state":"available","slots":2,"valid_until":"2026-12-14T18:00:00Z","agents":{"worker":{"harness":"claude-code","model":"opus"},"reviewer":{"harness":"codex","model":"gpt-5"}}},
  "gold": {"host":"build-host","roles":["worker","reviewer"],"state":"available","slots":1,"valid_until":"2026-12-14T18:00:00Z","agents":{"reviewer":{"harness":"codex","model":"gpt-5"}}}
}
```

The optional `agents` object names the harness and model an account uses per registry role, `worker` for Builders and `reviewer` for Code Reviewers. One account can build with one model and review with another, and many accounts can name the same harness or model. These are labels, not accounts. They add no slots and change no review eligibility, quota, spending limit or delivery gate. Use plain identifiers of up to 48 letters, digits, dots, hyphens or underscores. Mainworks treats anything else, such as a path, URL, email address or token, as unknown and never records credentials. When dispatch reserves an account for a Builder or Code Reviewer, it copies that role's labels into the assignment, records them on the assignment event, including retries and recoveries, and passes them to the command as `MW_HARNESS` and `MW_MODEL`. The launcher must honor them. The work item drops the labels when its assignment ends, including when a shared candidate is requeued. A missing `agents` object or role leaves both unknown, and older registries keep working unchanged. Without `Registry`, static pools record no labels. An `AccountProbe` must include `agents` on every refresh to keep the labels. Recorded history never changes when the registry does.

Replace build-host with the exact local hostname. Only fresh available entries with a free slot, matching host and explicit worker or reviewer role qualify. All projects on the same host must share the directory and service user. Keep the lock files in place. The kernel frees reservations on process exit. Missing or expired information causes a wait without a charged attempt. The loop polls again. Drain exits when it has tried every available item. A reviewer cannot use any alias that built this item. Two aliases pointing to the same login would defeat that check. The launcher must honor the selected identity. Without Registry, static lists still exclude prior Builders but cannot enforce shared capacity.

The optional boolean `repair_review_first` on a trusted registry Account (default off, absent meaning off) asks dispatch to start the reviewer rotation at that alias when it reserves an independent Code Reviewer for a repair that is holding successors: a re-review of an item whose `failed_gate` is `review` or `validation` on a project with two or more effective TestLanes. This is a scheduling preference only. It changes no policy binding, authorization, review check, budget or ledger behavior, and it never reuses or shortens a review hold. Eligibility is unchanged: a flagged alias is preferred only when it is not a Builder of the item, has the reviewer role on this host, is currently available and not runtime-held, and its role is switched on in Factory Settings. A merely busy alias still counts as eligible — if all its slots are taken, dispatch reserves the next candidate instead of waiting. The rotation still advances by retry count (including exit 75 infrastructure retries) and failed-launch demotion, so the next retry is not pinned to the flagged alias. Projects without a registry, ordinary reviews, single-lane projects and Builder work keep the current ordering. The flag is registry state, so the trusted probe must include it on every refresh to keep it — the same probe source that publishes limits and `agents`, refreshed on demand and once a minute by `mw loop`. Default is off; to roll back, remove the flag from the registry records (or publish a refresh without it) and dispatch returns to the ordinary rotation on the next reservation with no restart. Tradeoff: eligible reviewers can see uneven demand, because one flagged alias receives the first attempt of every holding repair (only the item that set `failed_gate`; its successors' reviews keep the ordinary rotation), so per-alias load is uneven even though the queue drains sooner.

### Prefer an independent reviewer for ordinary reviews

On projects with at least two effective test lanes, the trusted `AccountProbe` can publish `"review_first": true` on an existing account in every registry refresh. For the local Claude probe, set the same boolean on the account in its private policy file. Omission or `false` keeps the preference off. The setting applies to projects sharing that registry and alias. It enables no account, adds no provider request and changes no project policy or gate.

Ordinary Code Reviewer rotation starts at the first eligible flagged alias in `ReviewAccounts` order. Retries advance from that position and failed launches move to the end. A busy local or shared login gives the next candidate a turn immediately. All prior Builders remain excluded. Role switches, holds, host, credit, spending and slot checks still apply. Without an eligible preference, without a registry or with one lane, the existing ID rotation applies. Builder selection stays unchanged.

After rejection at review or validation, only `repair_review_first` controls the starting preference. Either flag can be set independently, including on different accounts. To roll back ordinary preference, remove `review_first` or set it to `false` in the trusted source and let it publish the next complete registry. New reservations use that snapshot without a restart. Existing assignments and history stay intact.

Before opting in, capture a baseline from private assignment and verdict history. Compare equal observation windows with similar change size, task type, queue depth, lane count and independent capacity. Separate ordinary first assignments from repairs and retries.

- Compare median and 90th percentile time from first assignment to verdict, counts without a verdict and time successors spend waiting for unreviewed predecessors.
- Compare rejection rates, repeated rework per submission and validation failures after approval. Inspect a matched sample of findings and repairs for missed defects.
- Compare each login's share of assignments and busy waits. Follow each cohort for the same interval and count subsequent candidate invalidations and successor requeues per reviewed submission.

Recent completion by another login does not establish spare capacity. Treat differences as observations and roll back if review quality, concentration or subsequent invalidations worsen.

### Share one login's session slots across hosts

Separate registries also mean separate lock directories, so two Coordinators can run the same real login under different aliases at once. When two hosts share one paid login deliberately, map each alias to a common authority with the optional `shared` field in its health record. The value is an absolute path to one empty directory on a filesystem both hosts mount with coherent locking (for example an NFS mount with flock support). The local mount path may differ per host: capacity is keyed to a random identity file (`mw-shared-identity`) that Mainworks creates inside the directory on first use, so hosts reaching the same export at different paths contend on the same pool. Aliases whose records name the same directory share that login's session ceiling; nothing else is shared. The field is never a credential, a token or a second spend limit: each host keeps its own registry, budget checks and spending ledger, and no ledger transaction performs network I/O — the shared-directory reservation runs between ledger reads and the claim transaction, never inside one.

```json
{
  "build-1": {"host":"host-a","roles":["worker"],"state":"available","slots":10,"valid_until":"2026-12-14T18:00:00Z","shared":"/srv/mainworks/locks/login-a"},
  "build-9": {"host":"host-b","roles":["worker"],"state":"available","slots":10,"valid_until":"2026-12-14T18:00:00Z","shared":"/mnt/mainworks/locks/login-a"}
}
```

Do not name the directory after the login: the reservation wait shown by `mw attention` contains the authority path, and the dashboard displays that wait without login names. Use an opaque directory name and keep the mapping in the registry only.

**Capacity model.** Every record that names one authority must carry the login's real session ceiling in its own `slots` field — in the example, 10 on both records. The authority counts busy claims from every host against that number, so the pool holds ten sessions total no matter how they are split between hosts. Do not split the ceiling across records (for example 5 and 5): each host enforces its own record's `slots`, so the effective pool would be the largest single value, not the sum, and the larger host could starve the smaller one. Do not point two different logins at one directory: the directory is the unit of capacity, and its identity file defines that unit. Create the directory once, before the first reservation, on the shared filesystem and keep it in place like any lock directory; Mainworks adds the identity file itself and operators never edit or delete it. Omit `shared` to keep the default behavior, which locks each alias beside its own registry and never crosses hosts.

**Migration from split capacity.** While one host still runs a build without the field, that host reserves against its local directory only, so the two pools are independent and adding `shared` on one side does not cap the other. If the unmapped host keeps its own `slots`, the total the login can run is its local `slots` plus whatever the mapped side allows — so a full ceiling (10) published next to a local 5 during the transition can run 15. Migrate during a quiet window in this order: stop new claims for the login everywhere and let existing local reservations finish; confirm every sharing Coordinator runs a build that understands `shared`; then publish records with `shared` on both Coordinators (or the single trusted producer) while keeping the current split `slots` values (for example 5 and 5) — the effective shared pool is then the larger single value and never exceeds the real ceiling; verify as below that both hosts reserve through the same authority; only after both hosts enforce the mapping, raise every record's `slots` to the full ceiling and resume. Do not raise the ceilings before every sharing host maps the login: an unmapped host with full-ceiling `slots` plus a mapped host doubles the login beyond the ceiling.

**Rollback.** Removing `shared` sends each host back to its own local lock directory, where each enforces only its own record's `slots` — so with full-ceiling records (10 and 10) the rollback itself would allow 20 sessions on one login, and claims still running under the shared pool are invisible to the new local directories. Roll back in this order: stop new claims for the login everywhere and wait for the shared reservations to end (drain); then, in one atomic registry replacement, remove `shared` from the records and at the same time restore the split `slots` values that were correct before the migration (for example 5 and 5), so the two local pools sum to the real ceiling again; then verify and resume. Never remove the mapping while full-ceiling `slots` values stay in place. To move the login to a different authority, treat it as a mapping change: claims under the old directory stay valid until they end, so drain before switching, or accept that both directories count against the same login for one assignment generation.

**Refusal handling.** The authority must be usable before any slot is claimed. If the value is relative, the directory is missing, not a directory, or its identity file cannot be created or read, the reservation of that alias is refused with a wait that names the `shared authority` (for example `shared authority "/srv/locks/lk-7f3" unreachable` or `... is not a directory`). The item waits without a charged attempt; the Coordinator retries on later passes. The refusal affects only the mapped alias: an unrelated alias in the same pool is still reserved, so one broken mount cannot starve other logins. An unreachable authority never falls back to local slots, so it cannot allow extra work. Check `mw attention` for the account wait, restore the mount, and confirm the directory is writable by the Coordinator's service user.

**Degraded shared filesystems.** Two failure shapes need operator care. A hard-mounted NFS path can make the stat and identity read inside the reservation hang instead of failing; mount the authority with a failure mode that returns errors (for example `soft,timeo,retrans`) so the alias is refused and waits instead of blocking dispatch. Loss of server-side state — lease expiry, an NFS server reboot or a failover — can drop a lock a running process still believes it holds, letting the other host claim the same slot; a reboot can also regenerate the identity file only if the directory contents are lost, which would reset the pool and must be treated like any drained authority. After any such event, pause dispatch for that login, wait for or stop its running assignments, and only then resume; the reservations after recovery start from a clean directory and cannot overlap the drained work. A planned failover should follow the same drain-first procedure.

**Verification.** The mapping is proved offline by two processes with separate registry directories and different aliases for one login, where the second process reaches the shared directory through a different local path, and each record carries the full ceiling: ten slots are filled from either host or in any combination, the eleventh waits, a freed slot is reused across hosts, unrelated logins keep their own capacity even in a mixed pool, a contention race grants exactly one slot, and a removed and restored authority refuses without a charged attempt and recovers without overlap. Run `go test -run TestSharedAuthority ./internal/runner` from `v3/`.

- `mw agents` lists the project's approved aliases, roles, supplied health records and active work IDs. Check the expiration time. A missing health record provides no provider assurance.
- `mw attention` lists waits for accounts and items that reached the retry, recovery or failure limit. Read the private reason, resolve the cause, then use `mw step ID` for an intentional manual retry. Keep this output private. The dashboard shows the wait without login names.
- RequiredProofs adds mandatory observations to each new brief, including individual additions. The protected producer must supply evidence for the exact revision in both environments.
- RepairLive sends a failed live validation back to the Builder under the original work ID. The Builder receives the failed revision and starts from current main. Prerequisites stay in force. Repeated failures park the item. This option does not revert production or restore service by itself.

### Read account status during a V2 transition

Run `scripts/mw-account-snapshot http://127.0.0.1:PORT READER_FILE /srv/mainworks/accounts/status.json` from the trusted Coordinator. Supply the V2 dashboard reader file. The script reads only the account view and publishes aliases, remaining slots, host, allowed roles and availability. Each account needs a positive login and quota observation, current eligibility and a local role. Held roles are excluded. The project pools still limit who may work. An unspecified session ceiling defaults to one.

Refresh once a minute while testing. Entries expire after two minutes or fifteen minutes from the source observation, whichever comes first. Fetching old data never refreshes it. A paused V2 installation can leave every entry stale. Run `python3 tests/account-snapshot.py` for the adapter checks. This is a transition feed. Do not share a paid pool between independent writers. Its snapshot cannot reserve against new V2 sessions. Keep the trusted launcher responsible for checking the actual provider budget at launch.

Launchers that hit the 550000-character serialized context bound as permitted file reads accumulate should use the shared [launcher context helper](launcher-context.md). It evicts the oldest read with an explicit, one-time notice instead of aborting, keeps the bound and the gates, and never fabricates an approval. Read its [rollout and rollback instructions](launcher-context.md#rollout) before adopting it; the current remote launcher hash is unverified and must be confirmed by its operator first.

When initial activation fails without a verified fallback, the release adapter removes the current link and invokes the probe with `MW_DEACTIVATE=1`. Stop the supervised process and confirm the endpoint has stopped serving before returning success. Failure leaves recovery pending.

## Move an installation onto the released launchers

An installation may point its Builder and Code Reviewer commands at a private copy of a launcher. Such a fork misses every launcher improvement the factory delivers: the Builder self-check, reread-loop supervision, late-finding blocks and the reply repairs all arrived through the released `mw-launcher-context` and `review-launcher`, and a forked copy simply never receives them.

`mw doctor` states this plainly. When a configured Builder or Code Reviewer command is not the launcher the running engine releases, inspect prints one plain statement per role before its usual JSON document: what the project runs (with its sha256 prefix), what this engine releases beside its own executable, and the supported way forward. An installation already on the released launchers prints nothing extra. When the engine ships no readable released copies, the doctor reports nothing, because there is nothing to compare against.

Both supported install layouts do ship them. `mw-release deploy` takes an absolute `-launchers` directory and installs `mw-launcher-context`, `review-launcher` and `review_reply.py` from this checkout's `scripts/` into the release root, which is the directory of the resolved `current` link ([rollout](rollout.md)); it refuses to deploy without them. An `mw-upgrade` bundle may carry the same three files and installs them beside `./mw`, with the previous copies backed up and restored by `rollback` and `recover` like `./mw` itself. The engine resolves its own executable through the `current` link or the transfer directory, so the released copies are exactly where the doctor and the switch look.

The switch is a supported command, not a hand edit:

```sh
mw release-launchers           # read-only preview, opens no database
mw release-launchers apply     # one transactional policy change
mw release-launchers rollback  # restore the recorded previous commands
```

The preview names each forked command and shows the exact command the switch would write. The apply rewrites only commands that name a launcher copy; everything else in the command, including a quoted `REVIEWER_ADAPTER` prefix, is preserved byte for byte. It validates through the same mechanism as the other policy extensions (only the `Builder` and `Review` commands may change), then swaps the ledger binding in one transaction while the project is paused and fully drained, writes the proposed project file beside the bound one as `<project>-released.json`, and records the exact previous commands in `<project>-released.json.previous-launchers.json` for rollback. Point `MW_PROJECT` at the new file for every `mw` process and restart; the project stays paused until you run `mw resume`. The rollback restores the recorded commands through the same validated, transactional swap. A custom wrapper that names no launcher copy is reported by the doctor and left in place by the apply, because there is no token to retarget; a forked role is still switched when its counterpart is a custom wrapper, and an apply that finds no switchable command at all is refused.

Private prompt additions an operator needs are carried through a documented extra-instructions file, not through a fork. Both released launchers read `mw-launcher-extra-instructions.md` from their own directory (or the file `MW_EXTRA_INSTRUCTIONS` names). It is bounded at 16384 bytes of UTF-8; a missing file contributes nothing, and an unreadable, oversized or non-UTF-8 file is ignored with one `[launcher notice]` warning on stderr and never fails a launch. The Builder helper carries the text as the bounded `extra_instructions` payload field beside `docs_instruction`; `review-launcher` adds it to the briefing between `--- operator extra instructions begin/ends ---` markers as operator policy that can never grant approval or widen a gate.

Offline checks: `python3 tests/launcher-extra-instructions.py` covers the file handling for both launchers, and `go test -count=1 -run 'TestReleaseLaunchers|TestDoctorReports' ./cmd/mw` plus `go test -count=1 ./internal/launcher` (with a test database through `/pgtest` for the `cmd/mw` package) cover the reported, previewed, switched and rolled-back forked installation and the silent one that is already released.

## Optional controls for the existing worker loop

Configure these absolute paths in project JSON before binding the project. Each changes the policy hash. Leave unused fields out.

| Field | What the Coordinator does |
| --- | --- |
| `Machines` | Reads a shared JSON file keyed by hostname. Each host claims only its configured stages. Projects using the same file share its slot limit. |
| `AccountProbe` | Runs a trusted executable on demand to refresh `Registry`. It reads the complete registry JSON from stdout and keeps the previous file on failure. Entries still expire. `mw loop` also refreshes once a minute in one background task per process, during idle time and long builds, so the Agents tab stays current. It uses the same lock, 30-second reuse, 15-second timeout and expiry checks, never delays assignments and stops on shutdown. `mw drain` only refreshes on demand during assignment attempts, and the dashboard never starts a probe. |
| `LeadFollowUp` | Checks eligible work between assignments about once a minute. After three failures, retries or recoveries, or a 15-minute account wait, it sends the work JSON to the executable on stdin. |
| `LeadQA` | Asks the Lead about every new blocked QA hold within about ten seconds on a dedicated supervision loop in `mw loop` and `mw drain`, without waiting for the limits above, and reconciles open holds at startup. `mw drain` still exits once its work is done. The adapter receives a safe failure summary, the revision, evidence references and prior attempts as JSON on stdin and answers `wait` or `repair`. It can only record a diagnosis or commission one linked repair, never approve work or skip a check. A failing adapter records a fixed reason, shown by `mw attention` with the next action, and is asked again after a wait that doubles up to one hour. Unlike the other fields it does not change the policy hash, so it can be set while items are held. Restart the loops after changing it. See [Automatic Lead investigation](qa.md#automatic-lead-investigation). |
| `Planner` | Plans `mw goal` descriptions and flow audits. Optional. Without it the Coordinator falls back to MW_PLANNER, and the project setting wins when both exist. |
| `Rollback` | On a failed live check with `RepairLive` enabled, asks the release adapter to restore the last verified revision. The failed item still needs repair. |

Run `mw loop` on each trusted host. Use one PostgreSQL ledger and the same absolute paths to shared Git repositories, recovery directories and registry. Storage must support cross-host file locks. For example, this file allows two builds across all projects on one machine and serializes the other stages on another.

```json
{
  "build": {"Slots": 2, "Stages": ["building"]},
  "release": {"Slots": 1, "Stages": ["verifying","review","validation","approved","merged","released"]}
}
```

The probe takes no arguments. A wrapper can call `scripts/mw-account-snapshot URL READER -` for V2 observations. After handoff, use the [local Claude probe](#local-claude-probe) on a single host. Probe output must include any configured limits on every refresh. A zero `remaining_credits` excludes an account. For a paid account, set both `daily_cents` and `max_cents`. The Coordinator reserves the full maximum per launch against the alias's UTC daily budget, including interrupted attempts. The trusted provider wrapper must enforce `MW_MAX_CENTS`. Omitting both limits leaves the account uncapped. Never put credentials in the registry.

The Lead writes `retry` or `escalate` to stdout. A parked item can receive one extra attempt. A resource wait stays subject to availability. Inspect unresolved items with `mw attention`. The Lead cannot waive a check.

### Validate candidates on several machines

Candidate validation no longer waits for one machine. When `Machines` lists hosts whose `Stages` include `validation`, the Coordinator reserves any free one for each validation: this host first, then the others in name order. Independent candidates therefore validate at the same time, one per available validation host, up to the project setting `Validations` (1 to 16, default 2). `Validations` only limits scheduling capacity, so it stays outside the policy key; restart the `mw` processes after changing it.

- A host that is `Disabled`, has no free slot, or fails its optional `Probe` is skipped for that attempt and never waited on. `Probe` is an absolute path to an operator-controlled executable that receives `MW_HOST` and exits 0 when the host is reachable and above its admission limits; any other exit or no answer within 10 seconds skips it. When no validation host is free, or the limit is reached, the item keeps its place and a later pass retries it, so with one host down validation continues one at a time on the others.
- The Validate command receives the reserved host in `MW_VALIDATION_HOST`. The trusted Validate wrapper runs the same checks there, for example over SSH. What validation checks does not change: the same command, evidence, receipts and gates apply.
- Candidates stacked on one another keep their order. A later candidate may validate while an earlier one still validates, but it merges only after the earlier one lands, as before.
- Host slots are the same lock files the other stages use, so a validation occupies one slot of its host. The concurrency limit is counted per project with lock files in `<Repo>.mw-validations`.
- `mw state` reports `running_validations`, the number of validations running right now, from those locks. Without `Machines` the count is still reported and no limit applies.

To test offline, run `MW_REQUIRE_DATABASE_TESTS=1 go test -count=1 -run 'TestValidationHosts|TestValidationLease|TestStateRunningValidations' -v ./internal/runner ./cmd/mw` in `v3`. It uses a real disposable PostgreSQL database and Git repository with two fake validation hosts and a fake probe: two independent candidates validate at once on different hosts and both land, a stacked pair lands in order although the later one finishes validating first, and with one host down validation falls back to one at a time.

### Lead repair plans for parked rework

A `LeadFollowUp` executable can answer with a concrete repair plan instead of a bare `retry`. When Builder rework is parked after three failed checks, the Lead can send it back once with a diagnosis, a correction and a regression check. The plan reaches the next Builder beside the original failure, and every gate still runs, so an independent Code Reviewer rechecks the repair. Nothing new schedules work, waives a gate, authorizes a provider or changes another project.

**Input.** The follow-up reads one JSON object on stdin with the work item fields as before, such as `id`, `epoch`, `stage`, `head` and the counters, so existing executables keep working. It changes and adds:

- `reason`: the bounded private feedback the Builder reads in `MW_REASON`, a deterministic failure summary followed by the start and end of the latest failure output, at most 8 KiB. The raw output stays in the ledger.
- `revision`: the latest submitted revision, the one that failed.
- `summary` and `failure`: the deterministic failure summary and a short key for it.
- `plannable`: whether a plan is allowed for this item.
- `attempts`: up to ten latest failed or retried attempts, oldest first, with epoch, actor, action, revision and a deterministic summary, never raw logs.
- `lead_plan`: an earlier plan, if any, and `next`: the answer contract.

`MW_LEAD_DECISIONS` still carries the shared Lead decisions. The call may take up to two minutes.

**Answers.** Print exactly one of these:

- `retry` or `escalate` as plain words. They keep their meaning: a parked item gets one extra attempt, everything else is escalated. Only standalone operator scripts may use them; the shipped adapter refuses a bare `retry` from a model Lead.
- `{"action":"retry","diagnosis":"...","correction":"...","regression":"...","revision":"REVISION"}` with the `revision` from the input.
- `{"action":"escalate","reason":"..."}`.

**Rules.**

- The Lead decides each failure once, and each accepted plan grants one extra attempt. If the repair stalls again on the same failure the item stays parked and the Lead is not asked again. A materially different failure on a new revision can reopen it, see [Reopen after a Lead repair](#reopen-after-a-lead-repair).
- A plan is accepted only for Builder rework parked by failed checks, `plannable` true, with a diagnosis, a concrete correction and a regression check of at most 2000 bytes each, naming the current `revision`, while the item's epoch is unchanged. A plan for a failure that already received one is refused.
- Retries, recoveries, conflicts, account and capacity waits, unresolved QA holds and every account, budget, permission or policy decision stay escalated. A plan for them is refused.
- A refused plan, an unknown field, extra output or an unknown action records `escalated` with a fixed reason and keeps the item parked for `mw attention`. Output that is not JSON, a nonzero exit or a timeout records nothing and the next pass asks again, as before. An answer larger than 64 KiB is escalated whole, never truncated into a potentially valid prefix.
- An accepted plan records `retry-authorized` with the plan in the private event detail. The failure evidence stays: the item's reason, its failure events and the private logs are unchanged. The next Builder receives `MW_REASON` as before with the plan's diagnosis, correction and regression check prepended, so existing Builder wrappers that only read `MW_REASON` see the plan, and `MW_LEAD_PLAN`, the path to a private JSON file with `diagnosis`, `correction`, `regression`, `revision`, `failure` and `epoch`. The Test Runner and Code Reviewer receive no plan and judge the repair independently.
- `mw state` shows the plan. The shared dashboard never shows it, the input or the Lead's reason.

**Reusable adapter.** `scripts/lead-follow-up LEAD` passes the input to an explicitly configured local Lead executable with `MW_PLANNER_MODE=follow-up` and prints its answer. When the path is not an absolute executable, or the Lead fails, prints nothing, prints a bare `retry`, or prints more than 64 KiB, it answers an escalation. It never starts a loop, a scheduler or a model of its own and never creates an account. A Lead wrapper needs a `follow-up` case that reads stdin and prints one answer object. It receives no checkout.

New project: install the adapter and a wrapper outside every checkout, then wire both Lead roles together.

```sh
install -m 0755 v3/scripts/lead-follow-up /opt/mainworks/lead/lead-follow-up
printf '#!/bin/sh\nexec /opt/mainworks/lead/lead-follow-up /opt/mainworks/lead/plan\n' >/opt/mainworks/lead/follow-up
chmod 0755 /opt/mainworks/lead/follow-up
mw lead-setup -planner /opt/mainworks/lead/plan -follow-up /opt/mainworks/lead/follow-up
```

Existing project: the `LeadFollowUp` path is policy but the executable's content is not, so keep the configured path. Save the current executable, for example `cp -p /opt/mainworks/lead/follow-up /opt/mainworks/lead/follow-up.previous`, then replace its content with the wrapper above. Each follow-up call runs the file afresh, so no restart is needed. To configure a different path, pause and drain as described in [Lead setup](#lead-setup).

Safe opt-in: write the wrapper to a new file first and run it by hand, for example `printf '{"id":1,"plannable":false}' | /opt/mainworks/lead/follow-up.new`. Expect one JSON object, an escalation for that input. Then move it into place and follow decisions with `mw attention` and the `retry-authorized` and `escalated` events in `mw state`.

Rollback: restore the saved executable with `mv /opt/mainworks/lead/follow-up.previous /opt/mainworks/lead/follow-up`. Plain `retry` and `escalate` keep working. Items already sent back keep their recorded plan for that one attempt, and escalated items stay parked for the operator. No data migration is involved.

Upgrades with an existing escalation: an item the previous executable already escalated has `LeadReviewed` set and stays parked. The upgrade grants no implicit retry and never resets that flag, and the new adapter is not asked about it. To send such an item back, review its failure evidence in `mw state` and `mw attention`, decide as the operator, then run `mw step ID` for that one item; a manual step on a parked item starts a fresh retry budget. Do not edit the ledger or flip `LeadReviewed` by hand.

To test, run `MW_REQUIRE_DATABASE_TESTS=1 go test -count=1 -run 'TestLeadFollowUpPlan|TestDecodeFollowUp|TestLeadPlanRefusals|TestLeadFollowUpAdapter' -v ./internal/runner ./internal/ledger` in `v3`. It uses a real disposable PostgreSQL database, Git repository and fake Builder, Test Runner, Code Reviewer and local Lead with the shipped adapter. A count that reported 0 for a slow asynchronous result passes the tests three times and fails independent review three times. The Lead investigates and sends it back with a regression check that waits beyond the old timeout, and the Code Reviewer passes the repair. It also covers an invalid answer, a bare `retry` through the adapter, a plan for an infrastructure stall, a stale epoch, duplicate concurrent supervision and a second stall that stays parked.

### Reopen after a Lead repair

After an accepted structured plan, the follow-up can be asked once more about the same item when a later submission parks in Builder rework with a materially different failure. All of these must hold:

- The latest Lead decision for the item was the accepted plan. Any escalation, including a refused answer, ends automatic reopening.
- The item is parked by three failed checks, with no account, capacity or budget wait, no QA hold, no `held` stage and no conflict, retry or recovery limit.
- The parked submission is a new revision, not the one the plan named.
- Its stable failure signature differs from the plan's and from every failure the Lead already decided. The signature ignores the run header with actor, host, duration and revisions, and timestamps, durations, temporary paths, hex identifiers and numbers, so the same bug with new metadata is not a new failure. An A/B/A cycle stays parked.
- The item has had fewer than three Lead decisions, the first one included.

The input then carries `"reopened": true` and the earlier `lead_plan`. Only a structured plan that names the new `revision` and changes the correction or the regression check is accepted. A plain `retry`, an unchanged plan, a plan for another revision, malformed output or an escalation records `escalated` and keeps the item parked for `mw attention`; the Lead is never asked again on that evidence. An accepted plan records `retry-authorized`, grants one extra attempt and the next Builder receives it as before. The epoch lock, the event audit, independent review and every QA gate are unchanged. There are no new settings and no new adapter.

Existing rows need no migration and keep their history. An item with an accepted plan from an earlier version counts as one decision, and its decided failure is read from the latest failed event before that decision. Items escalated by an earlier version stay parked, as described above.

To test, run `MW_REQUIRE_DATABASE_TESTS=1 go test -count=1 -run 'TestLeadReopen|TestFailureSignature|TestLeadPlanRefusals|TestLeadFollowUpPlan' -v ./internal/ledger ./internal/runner` in `v3`. It uses a disposable PostgreSQL database and covers a different failure on a new revision, two loops on two stores and a restarted Coordinator deciding once, same-bug metadata churn, an A/B/A cycle, the decision limit, an unchanged plan, a stale revision, a malformed answer, a plain retry, waits, holds, conflicts and legacy rows.

### Feedback from the Factory Doctor

When the configured Factory Doctor answers `feedback`, the Coordinator commissions one ordinary linked Builder feedback brief per source work item, failed submission and failure. Previously every answer created another brief, so three feedback jobs went live for one unchanged conflict without resolving it. The brief's goal names the work, the submission and the stable failure key, never the doctor's diagnosis code or wording. The key is the failure signature, which ignores the run header, revisions, hex identifiers and numbers, plus the reported hold block and attention text. A hold or header-only failure without any signature binds its exact text instead, and work without any failure evidence binds its epoch, so distinct failures never collapse onto one brief. The name survives main moving, Coordinator restarts, competing loops and a relabeled diagnosis. Concurrent calls meet on that goal in the ledger and reuse the brief the first one committed.

- An existing brief is reused, never reissued. While it is still being built or checked the incident waits on it, and a held feedback brief stays with its hold.
- A failed and parked brief, an archived brief, or a live brief whose source still fails or conflicts with the same submission records the specific blocker in the private doctor history and asks nothing new of the Builder. The usual backoff and the attempt limit then escalate to the Lead and the operator.
- When the brief is live, parked work the doctor owns resumes once through the Lead's retry decision, and only when the ledger shows the brief passed its live check after the latest failure or merge conflict, within the incident's resume bound and without an earlier Lead repair plan. Early conflicts record a `conflict` event, not a `failed` one, and both count: a brief that went live before a newer conflict is stale and never remediates it. A model's claim never resumes work, evidence and budgets are unchanged, and work a Lead path owns or holds is untouched. Host provisioning faults such as a missing user namespace stay operator escalations and never become Builder feedback.
- A new submission or a materially different failure is a new question and gets its own brief.

To test, run `MW_REQUIRE_DATABASE_TESTS=1 go test -count=1 -run 'TestDoctorFeedback|TestDoctorConflict|TestDoctorStaleRepair|TestDoctorRepairStale|TestDoctorRemediation' -v ./internal/runner` in `v3`. It uses a disposable PostgreSQL database and a fake doctor and covers an unchanged failure and a real repeated merge conflict across main movement, a restart and a relabeled diagnosis, concurrent calls, a changed submission, distinct failures without a signature, a failed and a held feedback brief, a host fault that still escalates and a successful recovery of failure-parked and conflict-parked work once the brief goes live.

### Candidate-only failures stay with their Builder

Before any Factory Doctor repair item opens, the Coordinator decides from recorded facts whether each failing check also fails on the base revision — one decision per failing check, never one for the whole run. It reads the recorded Test Runner results only: the failed run's own base and candidate revisions, the failing checks its recorded output names (Go `--- FAIL:` and Node `not ok` markers alike), the per-case BASELINE verdicts the gate recorded beside the failure (`verdict=new` is base-passes evidence for that exact case, `verdict=pre-existing` a same-check base failure, both without any second run), a pass recorded on that exact base revision that is explicitly marked as a full run with no test selection and no skipped check (a selection-scoped or path-gated pass — the gate prints `SKIP <check> (no matching path)` for a check whose paths the diff did not touch — proves nothing about a check it never ran) and the recorded base failures tied to the same failing check, plus the paths the candidate changes between the two (a read-only Git diff). A nested Go subtest marker (`    --- FAIL: Parent/sub`) folds into its parent check instead of opening a second, evidence-free check, so the parent carries the subtest's assertion and is routed as one check. It never reruns a check to find out, adds no gate and no setting.

- If the check passed on the base, failed on the candidate, and the candidate changes files the recorded failure output names, the doctor does not file a repair on main for that check. It returns the failed item to its own Builder as a normal rework: the item keeps its rework stage, epoch and every gate, and one recorded note lands beside the failure it already carries, naming only the verified candidate-only checks, their base-passes evidence and the candidate paths involved. A repair on main cannot fix such a failure; filing one only occupied a Builder and held the original item behind an incident. A repeat of the same candidate-only failure finds the note already recorded at that epoch and never buys a second item, incident or note.
- In one failed run with several failing checks, every check is routed on its own recorded verdict: a candidate-only check is returned to the Builder and is never listed in any repair note, while a check whose base result is unknown or whose failure also occurs on the base keeps its repair on main with its own evidence.
- A failure of the same check recorded on the base revision still opens a repair, and the repair criteria state that recorded base evidence. An unrelated failure on main neither blocks the attribution nor claims the same-check evidence.
- A base pass that the failure output does not connect to the candidate's changed files is not attribution: the repair opens and states the base evidence honestly.
- An unknown base result, a missing recorded candidate revision or a diff that cannot be read keeps the previous behavior unchanged. A held or otherwise unreturnable candidate-only failure escalates to the operator instead of opening a repair that cannot fix it. A parked candidate-only failure records the same rework note and then also escalates through the authorized Lead decision path: its failure counters keep it out of automatic dispatch, so without that resume request the return would leave it parked forever. The authorized Lead decision records itself on the item and the note travels with it, so whoever resumes it reads the base-passes evidence.

To test, run `MW_REQUIRE_DATABASE_TESTS=1 go test -count=1 -run 'TestDoctorCandidateOnly|TestDoctorRecordedBaseline|TestDoctorUnrelatedBaseFailure|TestDoctorBaseFailure|TestDoctorUnknownBase|TestDoctorUnattributable|TestDoctorMixed|TestDoctorSelectionPass|TestDoctorPathSkippedPass|TestDoctorFullRunMark|TestDoctorBaselineForAnotherCase|TestDoctorCheckSections|TestDoctorNestedGoSubtest' -v ./internal/runner` in `v3`. It uses a disposable PostgreSQL database, a real disposable Git repository and a fake doctor, and covers a candidate-only failure returned to its own Builder in rework with no repair item, the same decision made from a recorded `BASELINE verdict=new` line when the base never ran as an item of its own, a recurrence of the same candidate-only failure at a later epoch that buys nothing, an unrelated base failure and another case's BASELINE verdict that do not block or fake attribution, mixed runs whose failing checks each keep their own recorded verdict, a selection-scoped base pass and a base pass whose gate run skipped the failing check for path gating — either is never mistaken for a full pass, and a same-check base failure — recorded output and recorded BASELINE `verdict=pre-existing` alike — that keeps its repair with evidence, an unknown base result and an unattributable base pass. The section-parsing tests cover the nested-subtest folding and the per-file Node sections: with two consecutive failing Node files in one check, in the real gate order, each file keeps its own spec block and runner lines and only B's failure text reaches B's section, so A is never routed on B's evidence.

## Approved goals for an idle factory

Without approved goals an empty queue leaves a running factory idle even when the owner already approved more work. `MW_APPROVED_GOALS` names an operator-owned JSON file outside the repository, like `MW_PLANNER`. It holds one ordered array of goal strings:

```json
["Publish the quarterly invoice export", "Add a CSV import for older statements"]
```

Setup: write the file outside the checkout, export `MW_APPROVED_GOALS=/opt/mainworks/approved-goals.json`, and start `mw loop` as usual. A configured relative path or a path inside the repository is refused before any loop starts. The order in the file is the only order: the loop never infers priorities. While `mw drain` stays finite and exits on an empty queue, an idle `mw loop` worker checks the list once its queue is empty, takes the first goal without work, and hands it to the configured project Lead through the same path as `mw goal`, so planning, review gates, project boundaries and account and spending controls apply unchanged. Only the first worker of a loop process consults the list, racing loops and restarts serialize on a ledger lock that also covers the queue and goal reads, so each goal is planned once and a goal already in progress is never commissioned again. When the list is empty or missing, the planner is never called. Pause blocks commissioning. Parked or blocked work anywhere in the project stays unresolved: the loop prints the idle reason with its status and work ID and waits instead of planning past it, whether or not its goal is on the list. An unavailable planner backs off from one minute up to thirty minutes; the backoff is shared by all workers of the loop process and starts fresh when the operator replaces the list with another unplanned goal. A pause during planning still finishes the current plan, like `mw goal`; later goals wait for the pause.

`mw lead status` shows the list and the idle reason alongside the dispatch status, and the loop prints commissioning and idle reasons on its error stream. Ordinary in-progress approved work is reported as in progress, not as parked or blocked. Work created outside the list, through `mw goal` or the Lead hand-over, is read before the queue snapshot, so it is reported as in progress and holds the list instead of being counted as delivered. Rollback: clear `MW_APPROVED_GOALS` (or empty the file) and restart the loops. Nothing else changes: no project policy, no schema and no new command.

If a loop stops during a commissioning lock request, it finishes that request and releases any lock it acquired before returning. The request and release each have a five-second timeout. A database connection with an uncertain lock state is discarded.

To test, run `MW_REQUIRE_DATABASE_TESTS=1 go test -count=1 -run 'TestApprovedGoal|TestCommissionBackoff' -v ./cmd/mw` in `v3`. It uses a real disposable PostgreSQL database and Git repository, a fake planner as the model provider and fast local shell commands; no model, account or network is used. It covers an empty list, pause, two loops racing, a restart, an unavailable planner with backoff, parked work inside and outside the list, concurrent commissioning excluded by the ledger lock, a concurrent `mw goal` creator, and delivery of the next approved goal.

## Talk to the project Lead

Every V3 installation has an interactive project Lead. It answers through the configured model access: the `Planner` from [Lead setup](#lead-setup), or the MW_PLANNER fallback, run by its own wrapper with its own account. Mainworks never creates an account, buys access or raises a limit for it. Builder and Code Reviewer pools, spending limits, evidence and delivery gates are unchanged.

Run it on the Coordinator with the same environment as `mw goal`:

```sh
mw lead            # open or resume the private conversation
mw lead status     # readiness, current work and blockers, nonzero exit when no planner is usable
mw lead ask 'What is blocking invoices?'
mw lead decide 'Ship invoice downloads before order history'
mw lead goal 'Customers can download just their own invoices'
mw lead history
```

In the conversation plain text asks a question. A question never creates, changes or approves work. `/status`, `/work` and `/blockers` show current work and anything waiting, parked or needing attention. `/decide TEXT` records a decision and `/decisions` lists decisions and handed goals. `/goal TEXT` hands one explicit goal to the existing Coordinator through the same path as `mw goal`, so the work passes every usual gate. A goal that already exists returns its work IDs without calling the planner, so nothing is duplicated. `/quit` closes and keeps the conversation.

- **Model contract.** For a question the planner runs on a fresh checkout of main with `MW_PLANNER_MODE=conversation`. Stdin is one JSON object with `mode`, `question`, `history` (the last 20 turns), `decisions`, `goals`, `work` (open items, blockers, the live count and whether dispatch is paused), `instruction` and `output`. Stdout must be exactly one JSON object `{"answer":"..."}` of at most 16 KiB. Anything else, including a brief array from a wrapper that ignores the mode, is refused and nothing is recorded or created. Teach the wrapper the mode before relying on the conversation, and keep the model read-only.
- **Shared context.** Decisions and handed goals are kept in `decisions.json`. The planner for `mw goal`, `/goal` and `mw flow-audit`, and `LeadFollowUp`, receive its path in `MW_LEAD_DECISIONS` once something is recorded. It never contains the conversation.
- **Private conversation.** The conversation lives in `PROJECT.json.lead/` beside the project file, or in `MW_LEAD_DIR`, a directory with mode 0700 and files with mode 0600. Opening `mw lead` again resumes it and shows the latest turns. One Lead session per project runs at a time and a second is refused, so one conversation hands goals to the one Coordinator. `mw lead` never starts a loop or another Coordinator.
- **Lead page.** Open a goal to see its tasks and delivery records. Start a plan with `/goal` in Lead chat or `mw goal` on the Coordinator. Tasks created with `mw add` or the standalone task form appear in Factory → Work and count separately from planned goals. The shared page keeps conversations private.
- **Talk to your Lead.** The Lead page always shows how to reach the Lead, on `mw serve` and `mw operator` alike. In Herdr, select the project workspace and return to its existing Lead tab, which older installs may have named Mainworks master. That tab is an agent session. With no tab open and the Mainworks plugin configured, use its action **Open the Mainworks project Lead**. As a fallback, run `mw lead` on a configured Coordinator terminal. The page offers a Copy button and selects the command for manual copying when the clipboard is unavailable. `mw lead` is the private Lead conversation, not the agent tab, and only answers questions with a configured planner. The operator console additionally shows **Open private chat** linking to `/lead/conversation`. The shared dashboard never shows that link. The panel only gives instructions: it embeds no terminal, adds no endpoint, launches no session and names no workspace, host or credential. Its text uses the theme ink and accent colors, so it stays readable in the light and dark themes.
- **Operator console.** `mw operator` serves the same conversation at `/lead/conversation`, with `GET /api/lead` for status and `POST /api/lead` with `ask`, `decide` or `goal`, behind the temporary operator password. `mw serve` never registers these routes, so the shared dashboard shows no conversation, prompt, decision or Lead control. Factory → Settings still only says whether the planner and follow-up are configured.
- **Herdr.** The Mainworks Herdr plugin adds **Open the Mainworks project Lead**, which opens a Lead tab running `mw lead` in the bound workspace. Add `mwPath`, the `mw` executable, and `mwEnvFile`, a private file with `MW_PROJECT`, `MW_DATABASE_URL` and other `MW_` lines, to the install's entry in the plugin `config.json`. Only `MW_` lines are read, and the database password stays out of `config.json`. Without Herdr, run `mw lead` in any terminal on the Coordinator.
- **Missing configuration.** Without a usable planner the conversation still opens and shows status, work, blockers and decisions, and each question names the setup step instead of an answer. `mw lead status` lists every missing piece and exits nonzero.

To test, run `MW_REQUIRE_DATABASE_TESTS=1 go test -count=1 -run TestLeadConversation -v ./cmd/mw` in `v3`. It uses a disposable Git repository and PostgreSQL database with a fake planner as the provider and a fake follow-up. It asks a question without creating work, refuses a second session, records a decision, hands over an explicit goal, repeats it without a duplicate, resumes the conversation with a follow-up question that receives the earlier turns, decision and work, checks that the files stay private, that the operator API refuses malformed and concurrent requests, and that the follow-up receives the decisions but not the conversation.

The Lead page instructions are covered by `MW_URL=http://127.0.0.1:18749 node tests/owner.cjs` with Playwright's Chromium in `CHROMIUM`. It checks the Herdr steps in the shared and operator views, that only the operator view links to `/lead/conversation`, that the keyboard-operated Copy button selects `mw lead` when the clipboard is refused, and that the instructions, command, Copy button, its status and the private chat link keep at least 4.5:1 contrast in the light and dark themes at 320, 390 and 1440 px without overflowing the panel.

## Lead setup

The two Lead roles belong together: `Planner` turns a goal into work and `LeadFollowUp` reviews stalled work. Both are absolute paths to operator-controlled executables outside the repository, and both are project policy. A manual project without either keeps working.

Fresh installation. Install the two executables, then wire them together in one step. Both paths must be passed together and are validated (absolute, canonical, executable regular files outside the repository) before anything is written:

```sh
mw lead-setup -planner /opt/mainworks/lead/plan -follow-up /opt/mainworks/lead/follow-up
```

The command preserves every unrelated project setting, including unknown JSON fields, the file mode and the rollback configuration. Before the project file is replaced it writes a rollback backup of the previous file beside it with the same private mode, named `<project>.lead-setup.bak`. An existing backup is kept unchanged. It never creates accounts, never starts a planner, the follow-up or a model, and never silently overwrites a configured value. Repeating the same paths succeeds without rewriting the file or the backup. Different paths are refused so the operator edits the project file explicitly. The write form requires `MW_DATABASE_URL`: without it the command cannot verify whether the repository is bound, so it refuses and writes nothing.

Upgrade. MW_PLANNER keeps working after an upgrade. Run `mw lead-setup` without flags for a read-only report. It shows which source is effective, reports a set but non-canonical MW_PLANNER as an invalid path with a fix, exits nonzero with actionable steps while any part of the Lead setup is missing, partial or unusable, and never invokes either executable. Pin the setting with the `-planner -follow-up` form when ready.

Policy binding. Both settings change the policy key. On a bound project the write form verifies the binding first, then refuses outright unless the project is paused with nothing assigned; only then does it replace the file and swap the binding in one transactional extension (the same mechanism as `mw extend-reviewers`): unfinished work, its histories and every proof and reviewer requirement keep their binding, and `mw state`, `mw resume` and the work continue under the new policy. Run `mw pause` and wait until `mw state` shows nothing assigned first; unrelated drift (a file that no longer matches the bound policy) is refused before anything is written. If the transactional extension fails after the file was replaced, the command restores the exact pre-change project file itself, so the binding and the file agree again; the error names the cause and, only when it created one this run, the rollback backup. Restart every `mw` process for the project afterwards so they load the new file, then run `mw resume`.

Rollback. `mw lead-setup` only adds Lead roles; it never removes them. On a project with no unfinished work, stop every `mw` process, copy `<project>.lead-setup.bak` over the project file and run `mw lead-setup` without flags to confirm. On a bound project with unfinished work a plain copy does not take effect: the ledger keeps the work bound to the current policy and refuses the previous one, so every `mw` command fails until the file matches again. Wait until `mw state` shows the work finished (nothing unfinished), stop every `mw` process, copy the backup over the project file and restart them; the ledger then re-binds to the previous policy. If a wiring fails mid-run, trust the command's own restore: it writes back the exact pre-change file, while a backup left by an earlier run may not match this one.

Verification. Run `mw lead-setup` and expect `Lead: ready` with exit 0. Then confirm a real plan with one small `mw goal` whose outcome you can check, and confirm follow-up decisions with `mw attention` after an interrupted attempt. Factory → Settings shows whether the planner and follow-up are configured, without publishing paths.

Lead page. Every project's Lead page shows one compact read-only setup line, served from `/api/settings`: whether a planner is configured for on-demand goals (the project `Planner` setting, or an absolute MW_PLANNER in the dashboard process environment as the fallback) and whether `LeadFollowUp` is configured for stalled work. It reports configuration only. Configured does not mean the planner or follow-up is running or healthy, and builder and reviewer pools never attach a planner. When something is missing, setup hints appear under a closed details element. The line shows no paths, commands, tokens, goal content or secrets, and the dashboard never invokes either adapter. The dashboard reads its own environment, so a MW_PLANNER set only in an operator shell does not reach the page; set it in the environment of `mw serve` and `mw operator` and restart them. To check the line, run `go test ./internal/dashboard -run LeadSetup` and, against a running dashboard, `MW_URL=http://127.0.0.1:18749 node tests/lead-setup.cjs` with a Chromium in `CHROMIUM`. It covers configured, missing and mixed states in both themes at 390 and 1440 px.

The rollback adapter must switch only if the active release still matches `MW_FAILED_REVISION`. Restore `MW_REVISION`, verify service health and write the observed live commit to the path in `MW_OBSERVED_REVISION`. The Coordinator rejects a mismatched observation and records the failure in Activity. Handle partial deploys and deployment timeouts in the deploy adapter. Rehearse each service's adapter before enabling production writes.

### Pi relay for provider rate limits

When the provider answers an explicit HTTP 429, mount [`scripts/pi-relay`](pi-relay.md) on the trusted control host instead of failing the session: it honours a valid `Retry-After` in full (never shortened), waits bounded jittered backoff when the header is missing, coordinates concurrent sessions of one account alias across processes through a shared state directory, and answers a typed `infrastructure_retry` 503 only when the bounded allowance is exhausted. It never replays an ambiguous request, never duplicates a paid request and never logs a prompt, body or key. Install and point sessions at it as described in [the Pi relay](pi-relay.md).

### Local Claude probe

Drain legacy workers first. On a single host with local Claude subscriptions, set `AccountProbe` to a trusted executable like this. Install it outside candidate worktrees with the combined Mainworks checkout and its Node dependencies. Use the same host account directory as the former installation.

```sh
#!/bin/sh
cd /opt/mainworks || exit 75
exec node --import tsx scripts/v3-account-probe.ts /srv/mainworks/policy.json
```

Keep the operator's private policy separate from the generated `Registry`. Copy only approved local aliases and their actual limits, roles and holds. Set `host` to the machine's hostname. Update this file whenever the policy changes. The probe runs independently of the V2 server.

```json
{
  "roles": [
    {"role":"worker","accounts":["build"],"concurrency":2},
    {"role":"reviewer","accounts":["check"],"concurrency":1}
  ],
  "accounts": [
    {"name":"build","host":"factory","runtime":"claude","home":"/srv/logins/build","enabled":true,"eligible":true,"roles":[{"role":"worker"}],"held":[],"maxSessions":2},
    {"name":"check","host":"factory","runtime":"claude","home":"/srv/logins/check","enabled":true,"eligible":true,"roles":[{"role":"reviewer"}],"held":[],"maxSessions":1}
  ]
}
```

- Set `held` to e.g. `[{"role":"worker"}]` to pause a role. Include any `daily_cents`, `max_cents` and `remaining_credits` limits on each account as described above.
- A worker uses its session cap or the worker concurrency when the cap is null. Reviewers share their role limit in policy order. Only reviewers with credit, healthy usage and free sessions consume that limit. A dual-role alias uses the smaller cap. Locked local sessions reduce capacity.
- Entries expire after two minutes. The probe reuses a provider usage observation for less than three minutes and reads Claude's usage endpoint at most once in that time per login on the host. Reusing an observation keeps its original read time, so it never becomes fresher, and a registry row's `valid_until` ends no later than the observation's own three-minute window and the login's stored token expiry. An observation is reused only for the login that made it: the probe records a fingerprint of the access token it sent and its expiry, so a replaced or refreshed login asks the provider again, and a saved observation with no recorded login is never trusted. A login replaced or refreshed while its request is in flight is reported Unavailable in that refresh instead of receiving the answer made for the previous login. A macOS login kept in Claude Code's Keychain entry is read for the same identity check and recorded the same way as a file login, so a rotated Keychain entry also asks the provider again. It never runs a model or refreshes a login. Missing usage, an expired token, an unreadable answer, an active hold or a quota window at 95% or more prevents assignment for the affected role.
- A refused or failed usage request starts a cooldown shared by every probe on the host through the login's private `check.json`. The probe waits for the provider's `Retry-After`, kept between one minute and one hour. Without one it waits two minutes, doubling per consecutive failure up to 30 minutes. A successful read clears it. During a cooldown the account is unavailable and no request is sent. Probes for different projects take the login's `usage.lock`, so concurrent refreshes send one request. Records are kept per home path, so name each login by the same canonical path in every policy and in the former installation.
- Disabled, ineligible and foreign accounts, accounts held out of every role, and accounts without a free session or budget are never read: no usage call and no identity read of their credentials file or Keychain entry. An expired stored token is never sent and never inherits an earlier allowance. An observation stamped in the future by more than a few seconds is arbitrary data, not a fresh read, and is refreshed like a stale one. A shared record that exists but cannot be read or rewritten, or a record directory that cannot be written, fails closed: the account answers unavailable with no request instead of flapping until the operator restores it. Reviewer order, independent reviewer identity and session limits are unchanged.
- Every caller that reads a login's usage status must share one freshness and cooldown decision per real login. A launcher that rechecks status before its first model turn must read the same shared decision, never make a second uncached endpoint read. Python callers use the [shared usage gate](#share-one-usage-decision-with-python-callers) for both the probe and the launcher. Eligibility, the disabled-account skip and the session limits above hold for every call site.
Each infrastructure retry waits another minute. Three conflicts, failures, consecutive retries or recovered assignments stop automatic dispatch for that work.

#### Share one usage decision with Python callers

Some installations read Claude usage from a trusted Python adapter in two places: the `AccountProbe` wrapper and the launcher's check before its first model turn. `v3/scripts/claude-usage-gate` replaces both reads with one bounded decision per real login. It needs only the Python standard library and the operator's private policy file in the format above. Install it with the rest of the trusted Mainworks checkout, outside every candidate worktree.

```sh
# AccountProbe: one token per alias, available, exhausted or unavailable
MW_ACCOUNT_POLICY=/srv/mainworks/policy.json /usr/bin/python3 -I /opt/mainworks/v3/scripts/claude-usage-gate ALIAS
# The same with the decision's own expiry, for a probe that publishes valid_until
MW_ACCOUNT_POLICY=/srv/mainworks/policy.json /usr/bin/python3 -I /opt/mainworks/v3/scripts/claude-usage-gate --json ALIAS
```

```python
# Launcher, before the first model turn
import runpy
status = runpy.run_path('/opt/mainworks/v3/scripts/claude-usage-gate')['status']
if status(alias) != 'available':
    raise SystemExit(75)
```

- Only an enabled, eligible `claude` account on this host whose home is not the same real login as another enabled alias is read. Anything else answers `unavailable` without opening its credentials or sending a request. A missing or unreadable policy prints `unavailable` and exits 75.
- The login must have a `max` subscription and an access token whose `expiresAt` (milliseconds) is still ahead. `available` needs `extra_usage.is_enabled` to be exactly false and every `limits[].percent` below 90; 90 or more is `exhausted`. Anything else, including a missing or unreadable answer, is `unavailable`.
- The decision lives in `.mainworks-usage/` (mode 0700) inside the real path of the login home, so every project directory and both call sites share it. One `flock` covers the credential recheck, the request, the cooldown and an atomic replace of `state.json`. It keeps only the token's SHA-256 fingerprint, its expiry, the times and the resulting state, never the token or the provider's answer. A missing `state.json` is a first read. One that exists but is not the gate's own record (a directory, unreadable or malformed) answers `unavailable` to every caller without a request until the operator removes it, and a decision the gate cannot save is never offered. It is separate from the Node probe's record, so point every caller of one login at the same implementation.
- A cached decision is used for less than three minutes from the time its request was sent, only for the same token and expiry, and never renews its observation time. A login replaced while its request runs gets `unavailable` and asks again. `--json` reports `valid_until` as the earlier of that window and the token's expiry for an `available` decision; any other decision, including a cooldown, is published only for the next two minutes, so a registry consumer that rejects rows valid more than fifteen minutes ahead accepts it unchanged.
- A refused or failed request starts a per-login cooldown counted from when the answer arrived: `Retry-After` kept between one minute and one hour, otherwise two minutes doubling per consecutive failure up to 30 minutes. No caller sends a request until it ends, and a cooldown for one login never delays another.
- Run `python3 tests/claude-usage-gate.py` in `v3` to check it with fake credentials and a fake provider. It makes no provider request.

#### Roll out the bounded probe

This replaces any installation-local adapter that calls Claude's usage endpoint on every refresh without a backoff. Each installation's operator rolls it out on its own: a Mainworks change never edits another installation's adapter, policy or logins.

1. Update the trusted Mainworks checkout the wrapper uses, outside candidate worktrees.
2. Run `node --import tsx --test tests/v3-account-probe.test.ts` there and `python3 tests/claude-usage-gate.py` in its `v3` directory. Their fake providers make no provider request.
3. Replace the wrapper's contents in place so every call site that reads usage status uses one implementation: this probe, or for a Python adapter the shared usage gate in both the probe and the launcher check. A Python probe checks eligibility before it submits any usage read and publishes the gate's `valid_until` for `available` decisions (any other decision is already bounded to two minutes). Keeping the `AccountProbe` path keeps the policy key. A new path changes the policy, so pause and drain first as in section 4, Upgrade this pilot. Keep the policy file, homes, roles, holds and limits unchanged. Restart `mw loop`.
4. Watch `mw agents` over several refreshes. Accounts stay available between provider reads. After a 429 an account stays Unavailable until its cooldown ends instead of flapping every minute. `usageBackoff` in the login's `check.json`, or `cooldown` in its `.mainworks-usage/state.json`, shows the current wait. Keep that output private.
5. To roll back, restore the previous wrapper and launcher contents and restart the loop. Older probes ignore both records.

Migrating a shared cooldown wrapper. A wrapper that keeps one backoff file for every alias on the host blocks every login after any one login's 429. This probe's cooldown is per login, keyed by that login's home, so a 429 for one login never delays another. When replacing such a wrapper, drop the shared file with the wrapper contents and let the probe own the cooldown; keep every subscription-only guard (such as an `extra_usage` check) exactly as it is, which the shared gate also enforces. Migrate all call sites that read usage status, including any launcher recheck before the first model turn, in the same rollout so they share one freshness and cooldown decision per real login.

### Find merge conflicts while work waits

The same scan checks the first candidate in the ordered queue. A repair with a previous failed gate can hold every ready submission at `unstable` before any follower can bind to it. If Git confirms that neither main nor the prepared candidate is an ancestor of the other and a second read confirms the same main, the Coordinator can release that verification on the next scan. It rechecks the assignment and waiting work under the dispatch lock. A standalone verification without a blocked submission continues normally. Pause, rehearsals, uncertain Git results and a merge in progress prevent this release.

Look for one `requeued` event naming the new main and a `lost assignment` message when the lease watcher stops the old Test Runner process group. The saved submission, Builder history and failure count remain intact. The repair verifies again on the new base and needs fresh independent review, validation and delivery checks. Queued work cannot speculate on the repair until it passes its previously failed gate.

Run `MW_REQUIRE_DATABASE_TESTS=1 go test -count=1 -run 'TestScanReleasesDiverged|TestDivergedVerificationRequiresCurrentBlocker|TestDivergenceCheckRespectsNewLeaseAndWriter' ./internal/ledger ./internal/runner` from `v3` to exercise recovery and lease fencing with disposable PostgreSQL and Git.

While queued work waits behind another candidate, `mw loop` and `mw drain` run an early conflict check beside the workers, like the account refresher. The scanner goroutine starts before the workers are joined and is stopped and joined after they finish, so it runs now and then at most every 30 seconds, independent of any assignment: a long build or a blocking candidate never delays it. It observes only and never dispatches, so no second scheduler runs. It uses the same `git merge-tree` merge as the Test Runner candidate, writes no candidate ref and runs nothing from the submission. Each result is kept on the item as the exact main and submission it describes, so a submission is inspected once per main revision, and at most eight per pass.

- A genuine conflict returns the item to its Builder at once. `MW_REASON` names main, the submission and every conflicting path, bounded at fifty with a summary of the rest. The ledger records a `conflict` event by the Coordinator with its own conflict count: no test ran, so it never consumes the failure budget that parks work, and the park threshold stays reserved for genuine failed checks. Three conflict returns park an item like three failures, so a repeated conflict cannot be re-selected forever, and a parked conflict is neither selected nor inspected again. The candidate ahead keeps validating.
- A clean result changes nothing else. It never approves, publishes, skips or replaces a test, and the item still passes the Test Runner, independent review, validation and every delivery gate.
- Before recording any result, clean or conflicting, the Coordinator rereads main once per pass. Under the dispatch lock the ledger then rechecks the epoch, submission, lease, policy and pause. If main moved during the inspection, the whole pass is dropped and the next pass checks the new main; one reread per pass also bounds how often the branch is polled. If the item was claimed, grouped, held or parked, that result is dropped the same way.
- Git and other infrastructure errors are only logged to the Coordinator's stderr and are never sent to a Builder as defects. They cannot consume the bounded scan: unreadable entries are set aside for that pass only, so healthy work behind them is still inspected, and they are retried by later passes, so recovery stays possible. Grouped, held, parked and leased items, items with an audited rehearsal base, every item of a rehearsal project and a paused project are skipped.

To test, run `MW_REQUIRE_DATABASE_TESTS=1 go test -count=1 -run 'TestConflictsNamePaths|TestEarlyConflictCheck|TestConflictBudget|TestConflictScanSkipsUnreadable|TestLoopScansConflictsWhileTesting' -v ./internal/gitops ./internal/runner ./cmd/mw` in `v3`. It uses a disposable Git repository and PostgreSQL database: a genuine conflict and an unrelated clean branch, main moving during the inspection so neither a conflict nor a clean observation is recorded, work waiting behind a candidate in validation, two previous failures that stay at two after a conflict return, three conflict returns alone parking an item, a paused project, eight temporarily unreadable submissions that cannot consume the scan, and the real `mw loop` returning a conflict while a slow Test Runner assignment is still running, held open by a bounded rendezvous instead of a fixed sleep.

### Retesting a parked submission after a separate fix

When an unrelated test broke, check the failing report, current owner and any
linked repair first. Reproduce the affected check with the saved submission
and the fix together. If the fix is on main and the submission itself needs
no edit, an operator can run
`mw retest ID EPOCH HEAD MAIN_FIX "why the fix resolves the observed failure"`
with both full commit IDs. Use this only for a confirmed remedy. An offline
rehearsal gives no gate credit.

This grants one more attempt to an unowned submission parked by Test Runner.
The fix must be new to both the failed base and the submitted head.
The original Builder identities, requirements and failed attempt history stay
in place. The submission waits for a tested base, runs individually and
must pass testing, independent review, validation and normal delivery again.
A stale decision, rejected review or outstanding repair plan cannot use this
path; the refusal message names the condition that failed. A further test
failure parks the submission again.

### Revalidating an unchanged candidate after an unrelated intermittent failure

When an item is parked or escalated after a validation or post-review check
failure caused by an unrelated intermittent test — and there is no automatic
rerun anywhere — an operator can run:

`mw revalidate ID EPOCH NOTE`

This works at any failure count and with or without a Lead plan or Doctor
incident. It reruns every held check on the unchanged candidate, never approves
by itself, and records the operator note and actor. It is refused when the
candidate or base no longer matches the recorded failure or current main.

When a validation or post-review failure is attributed to a test that the
candidate does not touch, the Coordinator files or updates one intermittent-test
item naming the test with the failing output, without rerunning any check.

### Replacing queued work after a direct repair

Compare the submission and its acceptance criteria with the replacement on main.
Pause assignments and allow active jobs to finish. On the Coordinator run
`mw supersede ID EPOCH HEAD MAIN_REVISION "how the replacement covers the request"`
with both full commit IDs. Resume once the cutover checks pass. This archives
a queued or returned submission, keeps its history and records the replacement.
It awards no test, review or release credit. A stale submission, outstanding
dependent, shared candidate or pending repair must be resolved separately.

Parked rework without any current submission (empty head, base and
candidate) cannot be superseded. When recorded live work on main already
covers it, `mw retire-covered` archives exactly that item with the
replacement and a typed scope confirmation, see
[Retire parked rework that live work covers](recovery.md#retire-parked-rework-that-live-work-covers).

### Measuring build reuse

Automated checks can run in a clean Bubblewrap sandbox. Docker trials still
exercise image builds and container behavior. Candidate validation and an
optional browser preview each start with fresh data. Share only the verified
binary on the same host. A remote worker can build locally without transferring
its cache or credentials. Never reuse a passing result for another revision.

Before replacing either runtime, compare cold and warm runs on the same host
and commit with identical checks. Measure checkout, compilation, database
startup, test time, disk writes and time to verified live delivery. Record
discarded runs and time from failed live check to recovery. Compare BuildKit
layer reuse with the existing isolated build, including cleanup and peak disk
use. Keep the current split until a replacement preserves isolation and
reduces total time or operational complexity.

### Enable automatic follow-up with work outstanding

Set only the missing LeadFollowUp field in a copy of the project file.
Use an absolute path to a trusted executable outside the repository.
Pause dispatch and let existing assignments finish. Run
`mw extend-follow-up NEW_PROJECT.json` with the original MW_PROJECT.
Switch all processes to the new file and restart before resuming.
The command records the policy change and refuses replacement of an
existing follow-up or changes to other bound settings.

The loop checks parked work on startup and a minute after each pass, even
when all workers are busy. A repair plan grants one Builder attempt on
the named revision. It cannot approve a change. Blocked QA has its own
LeadQA investigation and stays blocked until its evidence is resolved.

## The Presidential UX design principle

The Presidential UX principle is the core design philosophy of Mainworks and of every app a Mainworks factory builds (owner decision 2027-01-01): design every screen as if the user were the President with a large staff of assistants. The product is the staff; the user only decides. The text and the eight rules live in one place, `v3/internal/design`, and Mainworks's own [DESIGN.md](../../docs/DESIGN.md) quotes them verbatim; a shipped test fails when a copy drifts.

Model-backed briefings carry the principle through the existing guidance path. A Builder, Code Reviewer, visual QA or browser QA briefing for a change that touches a user interface carries the principle whether or not the project has written its own design document yet; a project's own `docs/DESIGN.md` may add to it and make it concrete and is not silently dropped. A non-UI change carries nothing extra, so no provider spend goes to the check. Reviewers and visual QA judge interface changes against the eight rules and name the rule a finding breaks; this is review guidance inside the existing review, not a new gate, and it adds no required check and never blocks delivery.

The `mw docs plan` core-documents item writes the principle into each project's `docs/DESIGN.md` with one concrete example per rule taken from that project's own screens (work 6393). On upgrade, or on a new project's first start, a project whose design document does not yet carry the principle gets exactly one work item in its own ledger: add the principle to `docs/DESIGN.md`, then audit the project's main screens against the eight rules, listing for each screen the decision it serves, what breaks a rule and the smallest change that fixes it, ordered by how often the screen is used, filing each fix as a separate small item. The item is idempotent by ledger goal. Every project gets it in its own ledger, including a manual project without a planner: the item records the required work there and a manual project plans its own execution of it. An operator can record an opt-out with a reason; it is kept once and every later start respects it, so an opted-out project never receives the item. Mainworks's own dashboard holds itself to the same standard with its own audit item, starting with the screens an owner sees first.

To test, run `cd v3 && go test -run 'TestDesign|TestDocsPlan' ./internal/design ./internal/runner ./cmd/mw`, and with PostgreSQL `/pgtest -v -run 'TestDesignPrincipleItems' ./cmd/mw`: it covers a fresh project, an upgraded project with and without a design document, a project that already carries the principle (no principle item), a carrying Mainworks that still gets the dashboard audit item, a manual project without a planner (its item still lands in its own ledger), and the recorded opt-out before and after any item would exist.
