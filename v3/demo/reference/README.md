# Reference factory benchmark

A reproducible, offline run of the real Mainworks delivery loop on a tiny task board. Every V3 installation can run it. It measures the factory, not a model: every agent is a deterministic script, and the summary says so.

`run` creates a fresh disposable Git repository in a new directory and binds it to a dedicated PostgreSQL database. The real `mw` CLI then takes the goal in [spec.json](spec.json) through:

1. `mw goal` with the project `Planner`, which splits the goal into two independent items.
2. `mw drain -workers 2`, so two Builders work in parallel.
3. The Test Runner: the frozen unit tests on main ([test_board.py](test_board.py)) and an HTTP integration check.
4. An independent Code Reviewer that checks file scope and the accepted test report.
5. Candidate validation with [acceptance.py](acceptance.py), kept outside the repository and the Builder's reach. It starts the app as a separate process and walks a seeded multi-user search and edit journey for desktop and mobile clients, including the negative case: viewer bob must get HTTP 403 and change nothing.
6. Interactive browser QA through the `InteractiveQA` contract on the isolated candidate checkout. [qa.cjs](qa.cjs) starts the candidate board, drives installed Chromium through Playwright at 1280 and 390 px, signs in as alice, carol and bob, searches, edits, checks that bob's edit is visibly refused and unchanged, and saves real screenshots to the QA archive.
7. The merge writer, deployment into a release directory inside the run directory, the `mw-ID` tag and a live check of the installed revision with the same acceptance journey.

The offline Builder deliberately drops the permission check on its first submission. The acceptance check must catch it before merge, the item returns for rework, and the repair must pass every gate again. Nothing is weakened for the benchmark.

## Run locally

Use Linux with Go, Git, Python 3, tar, Node.js 24, the repository's npm dependencies (`npm ci` at the repository root installs Playwright) and Chromium. The run looks for `MW_REFERENCE_CHROMIUM`, then `CHROMIUM`, then Playwright's own Chromium (`npx playwright install chromium`), then `/usr/bin/chromium`. `MW_REFERENCE_PLAYWRIGHT` overrides the Playwright module path. Reserve an empty PostgreSQL database for this benchmark. Never use the Coordinator's `MW_DATABASE_URL`: the script refuses it, see [below](#keep-synthetic-work-out-of-production). The run binds its own disposable repository, so synthetic work stays out of production metrics and dashboards.

```sh
cd v3
go build -o bin/mw ./cmd/mw
export MW_REFERENCE_DATABASE_URL='postgres://mw@/reference?host=/run/postgresql'
python3 demo/reference/run --mw bin/mw --dir .local/reference-$(date +%s) > reference.json
```

`--dir` must name a new directory. Without it the run uses a new temporary directory. Set `MW_BENCH_RUN_ID` to choose the run ID, for example a nightly job number, otherwise a random UUID is used. The run needs no network, model, account or spend. Go reuses its normal build and module caches and the browser comes from the installed Playwright cache. The adapters use only the Python standard library, Git, the shell and the trusted browser setup. The deployment never leaves the run directory and nothing is published externally. Without Node.js, Playwright or Chromium the run is reported as blocked, never as passed.

The JSON summary on stdout has `run_id`, `status` (`passed`, `failed` or `blocked`), `passed`, `synthetic`, `agents` (each role and whether it is scripted, with `model_calls`), `spec_version`, `engine_version` from `mw version --json` (or the checkout's version with `source` when mw cannot run), `engine_revision` of Mainworks (from mw, else the checkout's Git HEAD), `board_revision` (also `revision`) of the task board's main, `duration_ms`, `timing_ms` per phase, `retries`, `holds`, `seeded`, `caught`, `missed`, any `error`, `live_evidence` and `evidence`. The engine fields are resolved before any other check, so blocked runs carry them too. `live_evidence` holds the released revision, the final acceptance output and `observed`: for each item, the revision released for it and the `observed_revision` its last live check recorded in the ledger. They must match for every item, and one must equal main. `evidence` has stages, release tags, event counts by role, the roles that ran, QA files, screenshot widths and the browser used. Diagnostics go to stderr. The exit code is 0 for passed, 1 for failed and 2 for blocked. A summary is printed in every case, including malformed `mw` replies or a broken spec, which report `failed`. Only invalid command-line arguments exit with usage text instead. Keep failed and blocked summaries with successful ones. A pass requires nonblank Chromium screenshots at desktop and phone widths. The run directory keeps the repository, releases, logs and QA archive for inspection.

## Keep synthetic work out of production

The guard against the Coordinator database compares the resolved hosts, port and database name of `MW_REFERENCE_DATABASE_URL` and `MW_DATABASE_URL`, in URL or key=value form, with libpq defaults from PGHOST, PGPORT, PGUSER and PGDATABASE. The user and other parameters are ignored. Localhost, loopback addresses and every Unix socket directory count as one local host, so a different user, parameter order or host spelling of the same database is refused, and so is a second local cluster on the same port with the same database name. The guard cannot recognize the same server behind another DNS name, IP address, proxy or connection pooler, and it does not inspect the target for other projects. Reserve a database that holds nothing else.

## In CI

`TestReferenceBenchmark` in cmd/mw builds mw and runs the same script. It first checks that runs without a dedicated database, or with the Coordinator's under another spelling, are reported as blocked with the run ID, spec version and engine version and revision. It then runs the full benchmark on the private database from the normal test setup, logs the JSON summary, requires every live observation to match its release, decodes the archived screenshots and requires rendered pages at 1280 and 390 px. Without a browser it skips, so a report proves the browser path only when it shows this test passing with `MW_REQUIRE_BROWSER_TESTS=1`:

```sh
cd v3
MW_REQUIRE_DATABASE_TESTS=1 MW_REQUIRE_BROWSER_TESTS=1 go test -count=1 -run '^TestReferenceBenchmark$' -v ./cmd/mw
```

Nightly or other reporting must keep `synthetic: true` and the `agents` field with the result, so a scripted run is never presented as a model's work.

## Chromium launch policy

Reference QA and interactive QA select a single launch mode inside the job before starting Chromium. The restrictive `mw-gate-isolated` and migration or rehearsal profiles use `--unshare-all --unshare-user --disable-userns`. They bind `/dev/null` read-only at `/mw-chromium-outer-sandbox` on their private read-only root. The helper checks the device and both mounts in the current mount namespace. Both current and legacy profiles require a read-only root, a single-user mapping, no effective capabilities, no new privileges and loopback alone. The enclosing job retains its filesystem, network, process and user isolation.

Older approved full-gate adapters can run independently of the repository wrappers. For compatibility the helper also recognizes a private PID 1 running the installed Bubblewrap binary with the three restrictive switches in its leading options. It stops reading flags before command arguments. Verify this profile inside the actual job before starting a browser. An adapter that hides the supervisor or orders its options differently should receive the explicit read-only mount at its next reviewed installation. Keep the mount out of host roots and capable profiles.

Ordinary hosts and the nested-worker profile retain Chromium's native sandbox. A failed namespace probe alone cannot exclude a usable setuid sandbox. Environment flags and executable selection cannot authorize a downgrade. Launch failures block QA after one attempt. Keep the original private diagnostics and structured verdict. Leave core collection, helper permissions and host namespace settings unchanged.

### Launcher audit

- `demo/reference/run` copies the driver and helper outside the board checkout. The benchmark still checks the seeded defect, denied edits, revision observations and rendered screenshots at both widths.
- `scripts/qa-interactive.cjs` runs through the offline driver, holds, reusable wrapper and Go real-browser fixtures. The system-browser shims check and preserve the selected mode. Install the helper beside the driver.
- `scripts/qa-dashboard.cjs` captures an operator-selected candidate or live origin. `scripts/guide-tour.cjs` records a separate walkthrough. `scripts/story/check.cjs`, `render.cjs` and `slides.cjs` serve the standalone presentation build. These launchers retain their native sandbox requests.
- `demo/math/validate.mts` runs the extracted legacy verifier with `@playwright/test`. It selects the system executable per seed and supplies a warm browser. Its launch options are unchanged.

### Offline checks

Run `node --disable-sigusr1 --test v3/tests/chromium-sandbox.mjs` from the repository root. Disposable children exercise both drivers with synthetic kernel views and a failing Playwright stub. They check exact launch counts and options, capable and restricted profiles, misleading inputs, inaccessible evidence, blocked verdicts and original diagnostics.

On a disposable provisioned Linux host run `MW_TEST_BWRAP=1 go test -count=1 -run '^TestIsolatedGate$' -v ./cmd/mw-gate` from `v3` to check the actual mount and isolation. Inside the approved job run `node --disable-sigusr1 -p "require('./scripts/chromium-sandbox.cjs').chromiumSandbox()"` from `v3`. Require `false` in the restricted profile and `true` in the capable profile. Stop before launching browsers if the profile differs. Run the required database and browser benchmark above and the interactive browser fixtures. A skipped prerequisite leaves verification incomplete.

### Post-install acceptance on the isolated test host

The paired SIGABRT cores and their attribution are operator reports. The designated operator owns the separate acceptance run after normal privacy preflight, release gates and approved installation. Keep machine and operator identities in private records.

1. Record the host, boot ID, full installed runner and tested revisions, adapter version, job ID, service or cgroup and exact full-suite command. Verify the selected mode inside the installed job. Confirm journal access and normal core collection.
2. Before starting, save `date -u --iso-8601=ns`, `journalctl -b -n 1 --show-cursor --no-pager` and a baseline `coredumpctl --no-pager list`. Record the start cursor and UTC time with the job identity.
3. Run the normal full Mainworks test job with database and browser tests required. Save the exit status, complete log, reference summary, launch mode, run ID, engine and board revisions, QA verdict and desktop and phone screenshot evidence. Require a passing `TestReferenceBenchmark` with no skip.
4. After all descendants exit and pending core processing completes, capture the UTC end time and end journal cursor the same way. Save `journalctl -b --after-cursor="$start_cursor" --until="$end" --no-pager -o verbose` and `coredumpctl --since="$start" --until="$end" --no-pager list` for the whole host. Check for delayed entries before signing off.
5. Correlate every core by executable, signal, timestamp, PID, command line, unit or cgroup and job logs. Include Chromium subprocesses. Report unrelated host cores separately with attribution evidence. Missing journal coverage or ambiguous ownership leaves acceptance open. Require a passing full job and zero Chromium cores attributable to it. Preserve genuine crashes and diagnostics for investigation.

## Use a real model

Set `MW_REFERENCE_INTERACTIVE_QA` to an operator wrapper around [qa-interactive-wrapper.cjs](../../scripts/qa-interactive-wrapper.cjs) whose launcher starts `board.py` from `MW_SCENARIO_TREE` and prints its loopback origin. See [Use the reusable wrapper](../../docs/qa.md#use-the-reusable-wrapper). The summary then reports the operator wrapper and an unknown model call count. Such a run needs an approved model budget and stays out of normal CI.
