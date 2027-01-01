# Planning tests and proof

This guide shows how to turn a product specification into critical user journeys, tests and recorded proof in a Mainworks V3 project. It separates what the Coordinator enforces today from a continuous gap detection and test generation workflow that is only proposed. Mainworks does not write comprehensive tests for a project, and no command or dashboard page means that such tests exist.

## From specification to journeys

Start from the product specification, not from the code. For each capability, list the critical user journeys that people depend on. Record each journey in four parts.

- **Preconditions** · the account, data and state the journey starts from, such as a signed-in customer with one unpaid invoice.
- **Actions** · what the person does, in order, through the real interface.
- **Observable outcomes** · what the person can see or receive, such as a page state, a file, an HTTP status or a message. Choose outcomes that a check can read without trusting the implementation.
- **Risks and negative cases** · who must be refused, what must not appear, and which inputs are empty, very long, malformed, slow or concurrent.

Write the outcomes into the work item's acceptance criteria and name the scenarios that must be proven. For example, `Download my invoice` has the criteria "Alice gets invoice 123. Bob gets HTTP 403 and no bytes." and `"proofs":["Alice","Bob"]`. Bob is the negative case. Without him, a check would pass even if the app served every invoice to everyone. To show a journey on Product → Features, add it as a flow in the feature map, as described in [Feature flows](quality.md#feature-flows).

## Who covers what

| Layer | Owner | Runs where | What it should prove |
| --- | --- | --- | --- |
| Unit | Builder, in the same change | Test Runner command on the proposed merge | Rules, parsing and edge values in one component. |
| Integration | Builder, in the same change | Test Runner command on the proposed merge | Components working together with real dependencies such as Git or PostgreSQL. |
| End to end, candidate | Operator-controlled `Validate` command and `ScenarioProducer` | Validator on the candidate before merge | Each named journey through the real interface, with a receipt for each proof. |
| End to end, live | Operator-controlled `Live` command and `ScenarioProducer` | Validator after the Deployer publishes | The installed revision serves the same journeys. |
| Visual QA | Optional capture and QA agent | Validator on the candidate and on the live revision | Visible defects that a scripted assertion can miss. |
| Interactive QA | Optional interactive wrapper and model | Validator on the candidate only | Clicks, scrolling and viewport changes that reach states a fixed capture cannot. |
| Independent review | Code Reviewer | Review stage | The diff and its tests against the criteria, including missing negative cases. |

The Builder adds unit and integration tests in the same commit as the change. The Test Runner records one verdict for the whole job, so the verdict alone cannot show which journeys the job covered. Keep the end-to-end checks and the scenario producer outside the candidate and out of the Builder's reach, so a change cannot weaken the check that judges it. The Code Reviewer receives the Test Runner report at `MW_TEST_REPORT` and should return findings when a criterion, risk or negative case has no test. See [Require specific observations](operations.md#5-require-specific-observations) for receipts and [Validation and evidence](factory.md#validation-and-evidence) for each stage.

A planner that runs only the suite a patch edits can skip sibling suites the same journey needs. With `TestFlows` in the project file, each flow that applies to the candidate requires the Test Runner to report every listed suite as passed with at least one case, or the item is retried as a configuration fault. See [Required suites for a journey](premerge.md#required-suites-for-a-journey).

## Trusted suite summary in MW_TEST_REPORT

A large run can print far more than the 65536-byte output budget the Coordinator keeps for each Test Runner attempt. The budget keeps the start and the end and replaces the middle with an explicit `[... N bytes omitted ...]` marker, so totals printed in the middle, such as pytest totals in a mixed suite, never reach the Code Reviewer. The trusted adapter summary keeps the actual outcomes in front of the output. It is separate from the Builder's failure summary (#5977), the `mw-gate` check logs (#6060) and Factory Doctor evidence (#6195).

The contract, shared by every Test Runner adapter:

- Every Test Runner assignment receives `MW_TEST_SUMMARY`, a private path in the Coordinator's per-job directory, beside `MW_REVISION`.
- A trusted adapter writes JSON data there: `{"revision": "<MW_REVISION>", "complete": true, "suites": [{"id": "pytest:v3/tests", "status": "failed", "passed": 1200, "failed": 3, "skipped": 2}]}`. `status` is `passed`, `failed`, `skipped`, `timed_out` or `inconclusive`. The counts are optional non-negative integers, and suite IDs follow the suite receipt rules. Write `complete: false` before the first suite runs and replace the file atomically with `complete: true` only after every selected suite has an outcome, so an interrupted run leaves a partial summary. The Coordinator reads at most 65536 bytes.
- The adapter takes the outcomes from the runners it started, such as their exit statuses and its own parsed results, never from text a candidate test printed. `v3/tests/run-suites.py` is the reference adapter.
- The Coordinator renders at most 4096 bytes after the revision header and before the bounded output: the Test Runner command's own exit status, an outcome line, totals and one line per suite, with failed, `timed_out`, inconclusive and skipped suites first. Suites that do not fit are counted in an explicit `[... N more suites not listed ...]` line. The wording is fixed and quotes no adapter text except validated suite IDs, and it avoids the phrases the failure diagnosis reads as a timeout, a format failure or a test result, so adding the summary never changes the Builder's failure summary or the public sentence.
- The outcome line says `MISSING` when no summary was written, `INCONCLUSIVE` when it is unreadable, cannot be parsed, has an invalid or repeated entry, names another revision or lists no suites, and `INCOMPLETE` when `complete` is not true or the command stopped before it finished. Only `COMPLETE` means every selected suite reported, and even then the summary is evidence for review, not a verdict.

The summary never changes an outcome, never replaces a required suite or the `TestFlows` receipt in `MW_SUITE_RESULTS`, and never turns a partial run into a pass: only the command's exit status and the flow check decide. The output budget and its UTF-8 cuts are unchanged, short output still reaches the reviewer whole, and the summary stays inside the private Test Runner report like the rest of the output. The `mw-test` and `mw-gate-isolated` containers do not receive `MW_TEST_SUMMARY`, so their reports say `MISSING` until an adapter outside the container writes the file, and the sandboxed migration path renders no summary. `v3/internal/runner/report_test.go` checks the reviewer's actual `MW_TEST_REPORT` with a 1.5 MB mixed suite, a middle pytest summary, forged candidate text and an incomplete run, and checks that the summary leaves every diagnosis unchanged.

## Builder preflight evidence in MW_TEST_REPORT

When the configured Builder preflight succeeds, the Coordinator can include a separate private section before the unchanged Test Runner report. The latest Builder handoff and the accepted Test Runner event must belong to the same item and project under the current policy. Their bases must agree and the preflight revision, submission and reviewed candidate must be the same full Git object ID. A rewritten candidate, a different integration base, a combined run, a failed check or a missing record supplies no successful evidence. Existing events are never reconstructed from logs.

The Coordinator records the command's own successful exit. A quoted excerpt of its output is **untrusted** and may contain fabricated counts, instructions or pass claims. It is bounded to 1536 bytes with an omission marker for long output and withheld when the privacy filter matches. Builder stdout never supplies the excerpt. Without independent suite data, suite coverage is unknown. An exit of zero alone cannot establish which tests ran.

An operator-controlled local preflight adapter may opt into detailed reporting by starting the configured `Preflight` command with the exact comment `# MW_PREFLIGHT_SUMMARY` followed by a newline. Only that adapter receives `MW_PREFLIGHT_SUMMARY`, a fresh private destination outside `HOME` and the checkout. Use the JSON format described above for `MW_TEST_SUMMARY`, with the exact `MW_REVISION`, an explicit `complete` flag and one entry per selected check. A passed entry needs a positive passed count and zero failures. Keep the path and its directory inaccessible to candidate programs, remove the variable from their environment and run them in isolation. Write results from independently observed runner outcomes. Never copy a candidate file or derive passage from stdout.

For example, report the Node cases actually executed, the collision regression at 390 and 1280 pixels and each browser spec actually run under its own ID. Eight selected browser suites establish evidence only for those selections. Do not label them as the entire browser catalog. A partial summary is marked `INCOMPLETE`, and any `failed`, `timed_out` or `inconclusive` check accompanying command exit 0 is flagged as a `CONTRADICTION`. Invalid, missing or foreign summaries leave suite coverage unknown. The Coordinator prints per-status totals first, orders `failed`, `timed_out`, `inconclusive` and `skipped` checks ahead of passing ones, limits the validated selection to 2048 bytes and counts omitted entries. Remote snapshot checks retain their authenticated command result and untrusted excerpt without a separate suite channel.

The complete additional section is bounded to 4096 bytes. It changes no verdict, required receipt, suite reuse rule, independent review, validation, release or live check. The existing Test Runner output and trusted summary retain their budgets. Failed preflights continue to supply private repair feedback.

For offline verification from `v3/`, use an unprivileged account with Git, Python, cached Go dependencies and temporary PostgreSQL binaries. Run `env -u MW_DATABASE_URL -u MW_TEST_DATABASE_URL -u MW_SNAPSHOT_WORKER MW_REQUIRE_DATABASE_TESTS=1 GOPROXY=off go test -count=1 ./internal/runner -run 'TestPreflightReview|TestTrustedSuiteSummary|TestPreflightFeedback'`. The launcher fixture captures the actual serialized fake-adapter request and checks the complete private report. A skipped database test leaves delivery unverified.

## Node SIGUSR1 inspector activation

On Linux and macOS a Node process that receives SIGUSR1 normally starts its inspector on loopback, so any local process allowed to signal a test or evidence producer could attach a debugger to it. `--disable-sigusr1` turns that off. This section lists every V3 test and evidence Node launch the audit found: the repository entrypoints that pass the flag, the operator-owned producers that adopt it, and the launches this change does not cover.

### Covered repository entrypoints

These launches pass `--disable-sigusr1`, and only these:

- The `node` framework of `v3/tests/run-suites.py`, declared in `v3/tests/suites.json` as `node --disable-sigusr1 --test --test-reporter=tap <file>`. It runs every `v3/tests/*.mjs` suite in Coordinator and local mode, and `v3/scripts/verify-v3` reaches it through `run-suites.py`.
- The per-file test child that `node --test` starts for each file. It inherits the flag through `process.execArgv`.
- The Node processes V3 suites start with `process.execPath`: `v3/scripts/export-cases.mjs` from `v3/tests/architecture-source.mjs`, `v3/internal/migrate/backup.mjs` from `v3/tests/archive-source.mjs`, and the repository suite `tests/v3-candidate-gate.test.ts`, which `v3/tests/v3-candidate-gate.test.ts` runs from the repository root with `--disable-sigusr1 --import tsx --test`. Each passes `--disable-sigusr1` as its first argument, because `process.execPath` alone forwards no flag. The wrapper starts the repository suite with every `NODE_TEST_*` variable removed from its environment, so that suite's own `node --test` really runs its files even when the wrapper itself runs under `node --test`, and the per-file children that runner starts inherit the flag. The repository suite also passes the flag to both installed-command probes. The Chromium policy suite passes it to the reference and interactive drivers.
- The browser discovery probes and scripted reference QA driver in `v3/demo/reference/run`. The interactive wrapper passes the flag directly to its cleanup guard, preflight and session driver. The local QA test files also pass the flag to their Node subprocesses launched via `process.execPath`.
- The activation self-check of `v3/scripts/mw-candidate-worker`, which runs `node --disable-sigusr1 --import tsx scripts/v3-candidate-gate.ts` in the installed worker with no candidate input.

`run-suites.py` enforces this. The `node` framework and any direct Node framework must use `node` or `nodejs` from the runner’s trusted PATH with exactly `--disable-sigusr1 --test --test-reporter=tap {path}`. Alternate interpreters, paths and additional flags stop the run with exit 75 before any suite starts. Before the first suite of a Node framework it runs `node --disable-sigusr1` once in a disposable directory and checks that the flag reached the process. A `node` that rejects the flag, or a wrapper that drops it, is a setup fault, exit 75, and the suites never run without it. Suites receive only `PATH` and the `MW_SUITE_*` values, so an outer `NODE_OPTIONS` never reaches them.

`mw-candidate-worker` has no fallback either. A `node` that rejects the flag fails the self-check, so the tool never activates a worker with it. On a first install `apply` exits 1 and no worker is active. With an active worker, `apply` and `rollback` exit 3, because restoring the previous worker runs the same self-check: `current` points at the previous worker again, `state.json` keeps the pending switch, and `preflight` refuses until `recover` succeeds with a `node` that accepts the flag.

### Adopt it in an external producer

The candidate gate, the visual and interactive QA programs and the operator's `Validate` command are evidence producers that the operator installs and runs outside the candidate. The repository does not change those adapters. It defines the supported invocation below, and the operator adopts it. In each case a `node` that rejects the flag exits with status 9 before the script loads, so the producer fails closed and never runs without the flag.

- **Candidate gate.** The candidate branch of the operator's `ScenarioProducer`, which `v3/internal/runner/scenario.go` runs for each item with required proofs, starts `scripts/v3-candidate-gate.ts`. The supported command, shown in [the candidate gate](v3-candidate-gate.md), [the candidate worker guide](candidate-worker.md#3-migrate-the-producer-from-a-fixed-directory) and, for the fixed-directory form with workers, [Let the V3 candidate gate use approved Docker workers](remote.md#let-the-v3-candidate-gate-use-approved-docker-workers), is:

  ```sh
  (cd /opt/mainworks-candidate/current/tree && node --disable-sigusr1 --import tsx scripts/v3-candidate-gate.ts "$verified_sha") || exit $?
  ```

  V3 treats every producer exit other than 0 and 1 as a producer error, never as a failed candidate, so a rejected flag never judges a candidate. `mw-candidate-worker preflight --producer` reports `mismatch: <producer> starts the gate without node --disable-sigusr1` for a producer script whose gate line omits the flag.
- **Repository candidate gate suite.** A `Validate` command or proof that runs `v3/tests/v3-candidate-gate.test.ts` from `v3/` starts it as:

  ```sh
  (cd v3 && node --disable-sigusr1 --import tsx --test tests/v3-candidate-gate.test.ts)
  ```

  The wrapper clears the inherited node:test context, runs the repository suite with the flag and fails unless that suite exits 0 with at least one passing test, no failed test and no `skipping running files` notice. It reports the nested counts as the diagnostic `repository candidate gate suite: pass N fail 0`.
- **Visual QA capture.** The Validator runs `QACapture` (`v3/internal/runner/qa.go`) on the candidate and on the live revision. `v3/scripts/qa-dashboard.cjs` starts with `#!/usr/bin/node`, which passes no flag, so the capture wrapper in [Visual QA](qa.md#capture-the-journey) ends with:

  ```sh
  exec /usr/bin/node --disable-sigusr1 /opt/mainworks/qa/qa-dashboard.cjs "$origin"
  ```

  A rejected flag is a capture error, never a visual QA pass. The capture starts Chromium through Playwright and no further Node process.
- **Interactive QA driver and wrapper.** Start `qa-interactive.cjs` or `qa-interactive-wrapper.cjs` the same way, as the examples in [Interactive candidate validation](qa.md#interactive-candidate-validation) do:

  ```sh
  exec /usr/bin/node --disable-sigusr1 /opt/mainworks/qa/qa-interactive-wrapper.cjs --launcher /opt/mainworks/qa/start-preview --model /opt/mainworks/qa/explore --path /
  ```

  The wrapper starts its driver and guard with the flag even in a fresh environment. Any wrapper or driver error blocks approval.

Keep the executable, PATH and arguments in the trusted adapter. Exclude candidate-supplied `NODE_OPTIONS`, preload modules and arguments. Never drop the flag when `node` refuses it. Apply it at every separate Node launch, including model and preview launchers that use Node.

### Not covered by this change

- `.cjs` suites started directly, such as `node v3/tests/qa-interactive.cjs` and `node v3/tests/metrics.cjs`, when invoked without the flag. They are developer entry points outside `run-suites.py`.
- Operator-owned preview launchers and model executables. The wrapper cannot set runtime flags for those executables.
- Node processes inside the trial containers that the candidate gate launches, and processes that the covered helpers start themselves.
- Go tests that start a bare `node` for local fixtures include `v3/internal/runner/launch_test.go`, the model and preview fixture scripts in `v3/internal/runner/interactive_test.go`, `v3/cmd/mw/daily10_browser_test.go`, `v3/cmd/mw/installations_serve_test.go` and `v3/cmd/mw-gate/tail_test.go`. They run under `go test` as short-lived local fixtures.
- `v3/scripts/dashboard-producer` starts no Node process. `v3/scripts/entry.py` and the review scripts are Python. The V2 TypeScript suites under the root `tests/` are outside V3, apart from `tests/v3-candidate-gate.test.ts` when V3 starts it as above.

### Compatibility and proof

`--disable-sigusr1` exists from Node 22.14.0 and 23.7.0. The repository requires Node 24 or later in `package.json`, and the control-plane and trial images build on `node:24` images. The `mw-go-test` image has no Node and runs no Node suite. On an older `node` the runner exits 75, the worker self-check refuses and the documented producer commands exit before their script loads, instead of running unprotected.

`v3/tests/node-sigusr1.py` runs offline in a disposable directory. It signals a `node --disable-sigusr1` process and the test child of the configured `node --test` command and finds no inspector, checks that a control without the flag does start one, checks that every `process.execPath` launch in `v3/tests/*.mjs` and `v3/tests/*.test.ts`, the worker self-check and the documented gate, gate suite and QA producer commands in this guide, [the candidate gate](v3-candidate-gate.md), [the candidate worker guide](candidate-worker.md), [remote.md](remote.md) and [Visual QA](qa.md) pass the flag, runs the documented repository candidate gate suite command from `v3/` and checks that the nested repository suite really ran, with a nonzero pass count and no `skipping running files` notice (reported as a skip when `tsx` is not installed), runs a passing and a failing suite through a copy of `run-suites.py` with exit 0 and 1, checks exit 75 for a command without the flag, with an overridden or misplaced flag, an alternate interpreter, an inspector option or a `node` that rejects the flag, and checks that every process it started is gone. `v3/tests/mw-candidate-worker.py` pins the self-check argv and the producer preflight. This describes the repository entrypoints and the documented invocations. It does not show that any installed host or operator adapter has adopted the flag.

## Strict Python inventory mode

The ROG and MSI ui-test loops run each `v3/tests/*.py` directly. That list includes `v3/tests/run-suites.py`, which runs every Python and Node suite again, so one job runs every Python file twice. Offline on `81da1abd` on ROG the loop and the runner together took 133 s, and a catalog-only prototype took 71 s. Strict mode is a reviewed way for the Mainworks operator to run each discovered Python test once within a single validation or verification job. Only the operator selects it, and it is separate from local and Coordinator mode. Without its flag, `run-suites.py` behaves exactly as before for `verify-v3`, the Coordinator and every other caller.

```sh
python3 v3/tests/run-suites.py --strict-python-inventory          # run and verify
python3 v3/tests/run-suites.py --strict-python-inventory --plan   # list the plan, run nothing
```

The selection must be exactly `--strict-python-inventory`, optionally followed by `--plan`. Any other argument that starts with `--strict`, `--plan` on its own, a repeated or extended flag, extra arguments, or `MW_REQUIRED_SUITES` or `MW_SUITE_RESULTS` in the environment stops the run with exit 75 before any test starts.

Before any suite starts, strict mode refuses with exit 75 unless all of these hold:

- The `python` framework in `v3/tests/suites.json` is exactly the reviewed profile: pattern and discover `^v3/tests/[^/]+\.py$`, exclude `^v3/tests/run-suites\.py$` and command `python3 {path}`.
- A listing of `v3/tests`, taken independently of the catalog, finds at least one top-level `*.py` other than the runner, and each is a plainly named regular file, never a symlink.
- The existing catalog discovery selects each of those files exactly once through the `python` framework, selects no other Python file, lets no other framework claim one and reports no `MISSED` file.
- `python3` on the runner's PATH is an absolute regular file that runs with assertions enabled.

It then runs the whole catalog like local mode: the same discovery and TAP parsing, the Node `--disable-sigusr1` command and preflight, a disposable working directory per suite and an environment of only `PATH` and the `MW_SUITE_*` values. Each Python file runs once as `<python3> <file>`, a direct argv with no shell. Every suite runs in its own process group. A Python file gets 90 s, and the whole run, Node suites included, gets 180 s from its start. When a suite finishes or its time ends, its whole group is killed, so no child outlives it. A SIGTERM, SIGINT or SIGHUP to the runner kills every running group and exits 75. `MW_TEST_SUMMARY` is written as in local mode.

A Python file must exit 0 with at least one executed `ok <n>` case. Only skipped cases, a `1..0` plan or prose alone is no verdict. Node suites keep the local rule. The exit status:

- **1** · a suite printed `not ok` or exited nonzero other than 75 or by a signal. Timed-out and refused suites in the same run are listed too, with an `INCOMPLETE` line, so incomplete work never hides a real failure.
- **75** · no verdict: a suite refused with exit 75, was killed by a signal without a `not ok`, executed no Python case or had no outcome, or a Python file did not start exactly once. A refusal outranks a timeout.
- **124** · the only missing verdicts are trusted timeouts from the runner's own 90 s or 180 s limit.
- **0** · every Python file ran exactly once with at least one executed case and every other suite passed or was honestly skipped. Only then does the last line report success.

A runner outage never counts as an assertion, and no other status claims success.

### Adopt strict mode safely

1. Review `v3/tests/run-suites.py` and `v3/tests/suites.json` at one revision and record their SHA-256 digests. Run strict mode only from an operator-owned checkout of the job's exact revision whose two files match those pinned digests, and refuse to start the job on any mismatch.
2. Run it in isolation once per job, in a fresh checkout or worktree. Never reuse its result across jobs, stages or revisions. It needs no network and no new accounts, and it changes no adapter, policy or Coordinator setting.
3. Keep the existing direct checks in the same job until strict mode is verified on both ROG and MSI. Compare the files and case counts of both on each host, and account for the cwd and environment differences: the direct loop starts each file from `v3/` with the operator's environment, while strict mode starts it in a disposable directory with only `PATH` and the `MW_SUITE_*` values. Resolve every file that passes only one way before dropping the direct loop.
4. Return to the direct checks whenever the inputs depart from that reviewed profile, such as another runner or config digest, a new host, Python or Node version, a changed PATH or a strict refusal that cannot be explained.
5. An outer backstop such as `timeout` must allow more than 180 s. Treat its expiry as a runner outage with no verdict, not as the trusted 124.

`v3/tests/run-suites-strict.py` proves this offline. It plans the real Python and Node inventory without running it and checks that every top-level Python file appears exactly once. In isolated fixture checkouts with a copy of the runner and config, the real `python3` and, when it accepts the flag, the real `node`, it checks a passing run, the unchanged default mode, malformed selections, a new, an unsafe and a linked file, skipped cases, failures, config mismatches and refusals, a lost signal, the per-file timeout and outer budget with child cleanup, a SIGTERM to the runner and a mixed run. It also runs the real `v3/tests/dashboard-http.py` wrapper over disposable shells and checks that one case counts only after the shell passes, that an injected assertion fails and that a shell exiting 75 or killed by a signal gives no verdict, even with forged TAP. `v3/tests/claude-usage-gate.py` prints its numbered TAP cases only after all of its checks have run with assertions enabled, and refuses with exit 75 under `python -O`.

## Regression tests

When a defect reaches review, validation or live, add a test before closing the work. The test must fail on the defective revision and pass on the repair. Put it at the lowest layer that can observe the defect, and keep a journey check when a person could see it. Name the defect in the test so a later failure explains itself. The evidence is the recorded Test Runner or Validator verdict on each revision in the ledger.

### Shared gate trials and teardown

The TypeScript pipeline fixtures can record a verified commit while a release check or diagnostic trial is still running. Always await `world.close()` in `finally`. It stops the world's loops and cancels and joins their in-process trials before closing the HTTP server and database. The test file's cleanup hook can then remove the disposable checkout. A missing or invalid lock parent raises the filesystem error immediately. A contender for a live builder's directory waits for release, cancellation or its deadline and leaves the owner's files intact.

Run `node --import tsx tests/helpers/run-tests.ts tests/trial-kept-lock-lifetime.test.ts tests/trial-kept-tree-released-on-failure.test.ts tests/trial-reuses-base-build.test.ts tests/pipeline-world-close.test.ts tests/breakage-catch-rate.test.ts` in the isolated test environment. Then repeat the full shared gate selection under its usual concurrency and file limits. Check that the breakage test child exits after both cases pass. Passing assertions alone cannot detect a surviving lock wait.

If a remote session fixture reports a namespace creation failure, retain that failure in the verification evidence. Its local fallback must finish during teardown even when the remote startup assertion fails. A run interrupted by a sandbox failure leaves the remaining selection unverified.

### History and transcript fixtures

Run the knowledge card checks on the candidate with its real first-parent history. The lookup pages through up to 1,000 matching merge records. A checkout truncated to 300 commits can hide older component changes. Workers must transfer the history and changed trees needed by that lookup. Use the provisioned offline VM for suites that create their own namespaces. Keep the enclosing isolation and the original assertions.

The native conversation fixtures exercise a real sparse transcript larger than 2 GiB. Retained records must preserve its exact bytes, logical length and pending input on filesystems without reflinks. Check both master-large-transcript-wake and master-session-resumes, including recovery on a small temporary volume.

### Example: a clipped campaign card

A campaign card on a dashboard shows its title, budget and an **Edit** action. On a 390-pixel phone the card's content is wider than the card. The card hides overflow, so **Edit** is cut off. The page itself still fits: the document is no wider than the viewport and nothing scrolls sideways.

- A check that only compares the document width with the viewport passes, because the document fits.
- A regression test checks each card at the phone width. The card's content must be no wider than its visible box, and the **Edit** action must lie inside the card and inside the viewport. In a browser test, compare the card's scroll width with its client width, and compare the bounding box of the action with the card's.
- Add the phone viewport and a long campaign title to the preconditions. Add "**Edit** is fully visible and can be selected" to the observable outcomes.
- Visual QA can also catch the defect from a screenshot, both on the candidate and on the live revision. A screenshot review is a judgment, not a regression test, so keep the assertion.

## Run the interactive QA regression suite

`v3/tests/qa-interactive.cjs` drives the real interactive QA driver in real Chromium against local fixtures and fake models. Run it with `node v3/tests/qa-interactive.cjs`, or through `v3/tests/metrics.cjs`, which runs it after the Performance checks. Both entry points are unchanged.

The suite splits its independent cases into six groups of cases covering `core`, `swaps`, `evidence`, `refusals`, `downloads` and `expect`. Each group runs in its own child process with its own temporary directory, fixture servers, browsers and mutable fixture state, such as the served version answers and the leak counters. By default up to four groups run at once: one per two processor cores and at most one per GiB of memory, with at least two on a host with two or more cores. These settings change that:

- `MW_QA_SERIAL=1` runs one group at a time, for constrained hosts. Each group is still isolated in its own process.
- `MW_QA_JOBS=<n>` runs up to `n` groups at once.
- `MW_QA_INTERACTIVE_GROUP=<name>` runs one group in the current process, for debugging.
- `MW_QA_INTERACTIVE_GROUP_MS` stops a group that runs longer than this many milliseconds, 20 minutes by default, and counts it as failed.
- `MW_QA_INTERACTIVE_FAIL=<name>` makes that group fail after its cases, to prove that failures surface.

The parent waits for every group, even after one fails. It prints each group's result and duration, prefixes each output line with its group name, sets exit status 1 when any group fails, crashes, times out or performs the wrong number of driver runs, and removes its temporary root, including the directory of a killed group. Every case keeps its assertions, real browser, viewports, step limits, deadlines, interactions and evidence checks.

### Prove identical coverage

The six groups run 68 driver checks. The parent verifies the total and each group count, including 15 for `core`, 12 each for `swaps`, `evidence` and `expect`, 11 for `refusals` and 6 for `downloads`.

The wrapper tests run the interruption and cleanup cases first. With at least three jobs available, Lead, product and evidence scenarios then run in separate workers with independent preview servers and temporary files. Each worker must report completion and exit successfully. With four jobs, the Performance harness runs loading holds alongside those three groups. Set `MW_QA_SERIAL=1` to run everything in sequence.

### Compare timing

Compare with main on the same host, with nothing else running and the same `CHROMIUM` setting for every run. From the repository root:

```sh
git worktree add /tmp/mw-main origin/main
ln -s "$PWD/node_modules" /tmp/mw-main/node_modules
time_suite() { for i in 1 2 3; do /usr/bin/time -f '%e s' node v3/tests/qa-interactive.cjs > /dev/null; done; }
(cd /tmp/mw-main && time_suite)
time_suite
MW_QA_SERIAL=1 time_suite
```

Take the median of each set of three. The target is a default run at least 30 percent shorter than main. Serial mode should stay close to main, plus a little process startup. The suite's last line also prints its wall time and how many groups ran at once. Remove the worktree with `git worktree remove --force /tmp/mw-main`.

### Exercise a forced failure

Use an isolated checkout, so a deliberate failure never reaches your working tree. You can also change one expected value in the worktree, such as `'Tap point is covered'`, to see a real assertion failure surface the same way.

```sh
git worktree add /tmp/mw-fail HEAD
ln -s "$PWD/node_modules" /tmp/mw-fail/node_modules
(cd /tmp/mw-fail && MW_QA_INTERACTIVE_FAIL=swaps node v3/tests/qa-interactive.cjs; echo "exit $?")
git worktree remove --force /tmp/mw-fail
```

The other groups still run and pass, `swaps` is reported as `FAILED: exited with 1`, the final error names it, the command exits with status 1, and no `mw-qa-interactive-groups-` directory remains in the temporary directory.

## Where proof is recorded

### Candidate and live checks

A candidate check proves the candidate revision before merge. A live check proves the installed revision after deployment. It passes only when the observed revision matches. A candidate pass never stands in for the live check. Both checks are recorded with their revision as events in the PostgreSQL ledger. A named proof is accepted only from a receipt for that exact revision and environment.

### The ledger

The ledger is the only source of V3 verdicts. **Factory → Work** and **Product → Quality** read from it. Product → Quality lists required observations and recorded results. A required observation alone does not establish coverage. A live pass applies to that change and does not measure code coverage.

### MW_FEATURE_MAP and the V2 map

`MW_FEATURE_MAP` names a trusted JSON file that `mw serve` and `mw operator` read once at startup. Field names match without regard to case, and the dashboard ignores fields it does not know. It refuses to start when the file is not valid JSON, a feature has no name, an `archiveKeys` entry is not `GY-` followed by digits, a `caseIDs` entry is blank, padded, repeated within one entry or contains a double quote or a backslash, a flow is invalid as described in [Feature flows](quality.md#feature-flows) and [Group cases by feature and user flow](quality.md#group-cases-by-feature-and-user-flow), the `performance` settings are invalid, or a `productArchitecture` component name is missing or repeated.

The page receives only display fields: `featureMap` cards with `name`, `url`, `traps`, `workIDs`, `archiveKeys`, `caseIDs`, `demoURL`, `screenshotURL` and `flows`, each flow with its `name`, `steps`, `expected`, `proofs`, `caseIDs` and declared `tests`; `productArchitecture` components with `name`, `description`, `dependsOn` and `workIDs`; `proofNames`; `browserSuites`; `productSpecURL` and `styleGuideURL`. Links are cleaned first. A `url` with credentials, a backslash or another unsafe form shows as Route withheld, and one with query values other than approved `tab` and `view` values shows its path with Query withheld. A demo, screenshot, spec or style guide link that holds credentials, a query, a fragment or a backslash, starts with `//` or uses a scheme other than HTTP(S) is dropped. Declared flow `tests` appear on Product → Quality as **Declared tests (plan)**. They are a plan, never a result.

Four fields are read but never sent to the page. `publicRouteValues` allows specific `tab` and `view` values in displayed routes. `architectureWorkIDs` links generated components to work on Product → Architecture. `performance` sets Performance goals, served on their own endpoint. `repository` binds a case archive: with `MW_CASE_ARCHIVE` set, `/api/case-archive` and `/api/work-archive` answer only when the map sets `repository`, the archive names the same repository, the archive was exported for the same bare repository the dashboard is bound to, and it holds cases and a snapshot time. `/api/work-archive` also needs a readable work list. Otherwise they report Archive unavailable. Imported case definitions are read from Git only for a bound archive. None of these fields runs a command, adds a check or changes a verdict. Traps are notes for readers. Restart the dashboard after changing the file. See [Mapping a project](../README.md#mapping-a-project) and [Bring the project map](operations.md#6-bring-the-project-map).

A flow has a `name`, ordered `steps`, an observable `expected` result and the exact `proofs` one Validator receipt must name. Product → Features reads each flow's result only from recorded receipts. `caseIDs` group imported cases on Product → Quality, and `tests` declare planned test files that [`mw coverage`](quality.md#test-coverage-from-flows) compares with main. The dashboard ignores `paths` on a feature or flow and the `flowAudit` settings, which only the opt-in [`mw flow-audit`](operations.md#audit-user-journeys-for-missing-tests) command reads. Flow `proofs` are not added to work automatically. Require the same names on the linked work, in the brief or through the project's `RequiredProofs`.

The V2 project file, `mainworks.json` or `graphyard.json`, also declared V2's checks. You can extend that file for V3, but the dashboard reads only the fields described here and never its checks. Only the opt-in [`mw-gate`](premerge.md) Test Runner reads the V2 check list, from the base commit. Required proofs come from the work item and the project's `RequiredProofs`, never from the map.

### Archives and imported history

A V2 case export in `MW_CASE_ARCHIVE` shows historical results in Product → Quality → Test cases. A work archive exported with `--work` adds imported records to Factory → Work, and `archiveKeys` list them on feature cards. Neither runs a case, approves a change or supplies V3 evidence. Imported records never count toward verified or live changes, and a historical V2 pass grants no V3 approval. See [migration](migration.md) and [Bringing over V2 cases](quality.md#bringing-over-v2-cases).

### Browser media

Visual and interactive QA store screenshots and recordings in the private `QAArchive` directory, and the ledger records their location. Back them up together. A visual QA capture writes one to eight PNG screenshots numbered from `1.png` without gaps, each up to 8 MiB, and an optional `run.webm` of up to 128 MiB, as described in [Visual QA](qa.md). For interactive QA the Validator checks `MW_QA_DIR` itself against the project's step limit, `InteractiveSteps`, 8 by default and at most 60, which also reaches the wrapper as `MW_QA_MAX_STEPS`. Only `1.png` up to that limit, for example `1.png` to `20.png` with `"InteractiveSteps": 20`, and `run.webm` are allowed. Any other entry, a missing `1.png`, a gap in the numbering, a screenshot that is not a regular, decodable PNG of at most 8 MiB and 32 million pixels, a video over 128 MiB or without the WebM signature, or a failure to archive the media stops the item for human attention before the wrapper's verdict is read, so even a fail is held. A timeout or a wrapper that exits with an error is held first with its own reason. Valid screenshots up to the first invalid one and a valid video are archived for every attempt, including one that stops, under names starting `interactive-`. The Validator itself does not require a video, but the shipped [interactive wrapper](qa.md#use-the-reusable-wrapper) turns a pass without `1.png`, a valid video, the confirmed revision and a running preview into a blocked verdict. A run without configured QA can pass with no media at all, so a missing screenshot never means a check failed, and a present screenshot never proves a journey worked.

### Private by default

Raw command output, observation text, Lead diagnostics and QA media stay on the Coordinator and the private operator console. The shared dashboard shows check names, verdicts, revisions and fixed failure sentences. To share more, set these on the read-only dashboard:

- `MW_SHARED_OBSERVATIONS` lists reviewed receipts, as `eventID:fullRevision:checkName`, whose observation text may be shown.
- `MW_SHARE_QA=1` shares QA screenshots and recordings. Set it only when every viewer may see them.
- `MW_PUBLIC_SCREENSHOTS` names a directory of reviewed screenshots for recorded Validator passes. Never point it at the QA archive.

Keep secrets and customer data out of test output, fixtures and screenshots. The private log and the Builder's rework reason still receive command output.

## Configure on a fresh or existing install

- **Fresh install.** Set `RequiredProofs`, `ScenarioProducer`, `TestFlows`, the QA settings and account pools in the project file before creating work, because the first bind records the policy and a later policy change waits until no item remains outside Live. Run `mw qa-setup` to check browser QA readiness and keep `MW_SHARE_QA` unset until every viewer is approved. Write journeys into briefs and the feature map from the first goal.
- **Existing install.** The ledger rejects a policy change while the project has any item whose stage is not live, archived items included, whether or not the project is paused. `mw pause` only stops new assignments, so it never makes a policy change acceptable by itself. A process started with the changed file refuses to bind, and processes still on the old file keep working. To change policy, stop adding work, let `mw loop` or `mw drain` finish the remaining items and confirm with `mw state` that no item has a stage other than live. Then change the project file, restart every `mw` process for the project and run `mw resume` if you paused. A process still on the old file stops with a policy error once the new policy is bound. If an item cannot reach Live, restore the previous file to keep working on it. Dedicated commands change policy under their own checks: `mw extend-reviewers` accepts a new file only when it appends Code Reviewer aliases and nothing else, and requires the bound policy to match `MW_PROJECT`, a paused project and no unexpired assignment. See [Add Code Reviewers to a stalled project](operations.md#add-code-reviewers-to-a-stalled-project). Projects without the new settings keep their existing checks, and new briefs can still name `proofs`.
- **Dashboard settings.** `MW_FEATURE_MAP`, `MW_CASE_ARCHIVE`, `MW_ARCHITECTURE_MAP`, `MW_SHARED_OBSERVATIONS`, `MW_SHARE_QA` and `MW_PUBLIC_SCREENSHOTS` belong to the dashboard process, not to the policy. Restart `mw serve` or `mw operator` after changing the feature map, case archive or sharing variables. A generated architecture map and new files under `MW_PUBLIC_SCREENSHOTS` are read on refresh. `mw flow-audit` and `mw coverage` read `MW_FEATURE_MAP` from their own environment.
- **Limits.** QA reasons are limited to 4 KiB. A visual QA capture holds 1 to 8 screenshots, as described in [Visual QA](qa.md). An interactive QA run takes at most `InteractiveSteps` steps and screenshots, 8 by default and at most 60, within `InteractiveMinutes`, 10 by default and at most 30. Mainworks passes them to the wrapper as `MW_QA_MAX_STEPS` and `MW_QA_RUN_MS`. Read [Interactive candidate validation](qa.md#interactive-candidate-validation) before changing them. `mw flow-audit` creates at most `maxNew` items per run, 1 by default and from 1 to 20, and creates nothing more once `maxOpen` audit items are unfinished, 3 by default and from 1 to 50. Other values stop the audit before any Lead call.

## First trusted suite rollout on a bound project

`mw extend-suites NEW_PROJECT.json` is an explicit, one-time extension for a project with no `TestFlows` or `ReuseSuites`. Ordinary binding and `extend-checks` retain their existing restrictions. The extension changes the ledger binding only. It never edits a project file, starts a job or enables reuse by default.

1. Back up the approved project file and ledger together. Rehearse on a disposable repository and database first. Verify that the existing trusted Test Runner adapter already reads `MW_REQUIRED_SUITES` and writes private `MW_SUITE_RESULTS` for the exact `MW_REVISION`, with a passed status and positive case count for every required ID. Keep the receipt outside candidate control. An adapter that cannot produce it must be fixed separately before rollout. Never mount the receipt into an untrusted sandbox.
2. Make a separate copy of the current file. Add only `TestFlows`, for example `"TestFlows":{"go":{"Suites":["go-unit","go-integration"]}}`. Omit `Paths` for checks required on every candidate. Choose deterministic IDs with identical commands, inputs and coverage in both stages. Existing discovery IDs are reserved. Optionally add `"ReuseSuites":["go-unit"]` in this same first extension. A later reuse-only edit is outside this command's scope.
3. Verify that the trusted Validator runs every suite absent from the JSON array `MW_REUSED_SUITES`, including when the array is empty or unavailable. Keep all independent review, candidate QA, required observations, merge, post-merge, deployment and live checks mandatory. Reuse can save only the duplicate deterministic execution. A summary, historical pass or Builder report supplies no proof.
4. Leave `MW_SUITE_LOCAL_ATTESTATION` unset unless both stages have independently verified fixed local execution. Follow the [attestation instructions](premerge.md#install-guidance-for-every-project) to bind the exact repository and command pair to `MW_RUNNER_IDENTITY`. Never attest remote, opaque, isolated or dynamically placed execution from a Coordinator label. A configured `TestRunnerNested` disables reuse. Missing or mismatched evidence requires a fresh run.
5. Keep `MW_PROJECT` pointing to the exact old file and `MW_DATABASE_URL` pointing to its ledger. Stop intake, finish candidates and outstanding deployments or repairs under the old policy, then run `mw pause`. Wait for every assignment to drain and inspect `mw state` and `mw attention`. Stop old loops and other dispatchers. Imported history keeps the source hold under `legacy` in a `held` or `archived` record. Those records and parked submissions awaiting first tests can stay. A queued or validation QA hold retaining a candidate can carry earlier verdicts and blocks the swap. Check the actual stages and candidate fields independently of historical counts. Resolve outstanding work under the old policy and pause and drain again. Never clear a hold or edit ledger rows to force the extension.
6. For an [approved legacy isolated project](migration-checks.md#existing-binding-with-unfinished-work), retain the exact current `MW_LEGACY_ISOLATED_POLICY` from the existing binding. Review the staged file, unchanged full adapter, isolation, historical checks and receipt handling independently. To inspect the proposed policy digest, run `MW_LEGACY_ISOLATED_NEXT_POLICY=inspect mw extend-suites /private/staged-project.json`. Expect refusal before the database opens. The diagnostic identifies the computed policy digest for review. Never pipe this output into approval. Compare it with the digest obtained from the independently reviewed copy using the same repository path. Leave both legacy settings unset for ordinary projects.
7. Take a matching backup after draining. Run `mw extend-suites /private/staged-project.json`. For legacy projects only, supply `MW_LEGACY_ISOLATED_NEXT_POLICY` as a command-scoped environment variable containing the separately approved new digest. Keep any `MW_LEGACY_TEST_PROGRESS_POLICY` at its approved current value during the command. A missing or incorrect approval, changed command or stale binding must stop the swap.
8. On success the project remains paused. Switch every process to the exact staged file. For legacy projects remove `MW_LEGACY_ISOLATED_NEXT_POLICY` and set `MW_LEGACY_ISOLATED_POLICY` to the newly approved digest everywhere, including the administrative CLI. Remove `MW_LEGACY_TEST_PROGRESS_POLICY` unless separately reviewed and approved for that new digest. Keep `MW_SUITE_LOCAL_ATTESTATION` unset on Mainworks installations where the native gate can move hosts.
9. Restart with the new binary and check `mw state` and the recorded queue before `mw resume`. Verify the first fresh Test Runner receipt, independent reviewer and Validator runs, and any reused ID's source event. The extension preserves work and history and excludes earlier suite receipts from validation.

Before a successful swap, discard the staged file and proposed pin to cancel. After a swap, disable reuse by pausing, draining and restarting every process with `MW_SUITE_LOCAL_ATTESTATION` unset while retaining the new bound file and mandatory suites. Confirm that validation runs the suites afresh. Do not switch back to an old file against a changed binding. Full rollback requires coordinated restoration of the matching pre-change ledger, project file and previous approvals before new work or external publication, or a normal policy change once every item is Live.

Run the offline checks from `v3/` as an unprivileged user with local PostgreSQL binaries, Git and cached Go dependencies. Leave `MW_TEST_DATABASE_URL` unset for private temporary clusters. Never supply a production database.

```sh
env -u MW_TEST_DATABASE_URL -u MW_DATABASE_URL -u MW_PROJECT -u MW_LEGACY_ISOLATED_POLICY -u MW_LEGACY_ISOLATED_NEXT_POLICY -u MW_LEGACY_TEST_PROGRESS_POLICY MW_REQUIRE_DATABASE_TESTS=1 GOPROXY=off go test -v -count=1 ./cmd/mw ./internal/ledger ./internal/runner -run '^Test(ExtendSuites|LegacyIsolatedSuiteExtension|SuiteExtensionFencesEarlierProof|FirstSuiteExtensionWithoutReuse|SuiteProofLedgerReuse|SuitePlacementCannotUseCoordinatorPin|ReuseNestedRoutingIdentity|ReuseRunnerIdentity|SuiteReuse)$'
```

`TestLegacyIsolatedSuiteExtension` checks independent approvals, refusal before pause, the PostgreSQL swap and reopening with the new runtime pin without inheriting progress approval.

Retain the focused verbose output with the tested revision. Require an executed PASS for each named test. `TestExtendSuites` runs the CLI against disposable PostgreSQL and checks refusals, the paused swap and preserved history. `TestSuiteExtensionFencesEarlierProof` checks both sides of the event boundary. The runner tests cover local reuse, unknown placement, nested routing, and fresh execution when evidence is missing. A skip or an omitted result leaves that check unverified.

## Current behavior and a proposed workflow

**Enforced today.** When configured, the Coordinator does the following:

- runs the project's test command on each proposed merge, and with `TestFlows` requires every listed suite of an applicable flow to pass with at least one case;
- sends each item to an independent Code Reviewer, and with account pools never to an alias that built the item;
- requires a receipt for every named proof, for the exact revision, in both the candidate and live environments;
- runs visual QA on the candidate and the live revision, and interactive QA on candidates that touch `InteractivePaths` or carry `[UX]`;
- requires the live check to observe the released revision;
- never lets a candidate pass stand in for a live check.

It checks only what is configured and named. It does not measure code coverage, does not derive journeys from a specification and does not decide on its own that a journey is covered. Required observations, flows and declared tests in the map, files that exist and passing checks show what was recorded or planned, not that every journey or negative case is tested.

**Opt-in tools today.** [`mw flow-audit`](operations.md#audit-user-journeys-for-missing-tests) asks the configured Lead planner whether the tests on main exercise each flow and, with `-apply`, commissions ordinary test-writing work. A `no-gap` answer is the Lead's reading, never verified coverage. [`mw coverage`](quality.md#test-coverage-from-flows) compares the test files each flow declares with main and, with `-apply`, plans work for missing files. A present file is not evidence. Both run only when an operator or a timer invokes them, and the work they create passes the usual Builder, Test Runner, Code Reviewer, Validator, merge and live gates.

**Proposed, not implemented.** A continuous workflow would read the specification and every change without an operator or timer, keep a standing list of journeys, risks and negative cases without proof, and generate the missing tests as work is planned. No such workflow exists today. Until it ships and is documented, gaps are found by people, Code Reviewers and opt-in tool runs, and a feature with a passing live check may still have untested journeys.
