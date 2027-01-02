# Local pre-merge checks for a Mainworks trial

`mw-gate` is an opt-in Test Runner command for a trusted, isolated copy of Mainworks. It runs the two kinds of local checks declared in the V2 `mainworks.json` at `dbfcab80840`. It has no authority to merge or deploy.

To see where these checks fit among unit, integration and end-to-end responsibilities, see [Planning tests and proof](testing.md#who-covers-what).

1. Build with `go build -o bin/mw-gate ./cmd/mw-gate`. Run `go test ./cmd/mw-gate` for local temporary Git fixture tests.
2. Use a **new** disposable pilot project. Set `TestRunner` to the absolute path of the binary. The working directory must be the root of the exact candidate checkout. Prepare Node, npm, project dependencies, browser binaries and test services in the trusted trial environment. A local wrapper may prepare the checkout before invoking the binary. Changing the configured command changes the project’s ledger identity.
3. The Coordinator supplies `MW_BASE` and `MW_REVISION`. The adapter checks ancestry, HEAD and tracked contents. It reads the command list from the base commit. A proposal cannot remove checks from its own trial by editing the list.
4. Review the named RUN, PASS and SKIP lines in the assignment report. The Code Reviewer receives this report through `MW_TEST_REPORT`. Reported file counts indicate selected inputs. The first twelve paths are shown. The report does not count individual test assertions.

## How selection works

- `browser-tests/` runs `npm run test:browser` when a changed path matches a declared exact file or directory prefix. A move counts both its old and new path. A `check:browser-tests/` entry in `MW_PROOFS` forces this check even outside those paths. Unknown named checks stop the trial.
- `test` runs the declared selector with changed paths as arguments and `MAINWORKS_SELECTION_BASE` set to the base commit. Its first line must start with `affected: ` or `full: `. Every listed test must match the configured pattern and exist in the committed candidate. Repeated or invalid paths stop the run. A full or empty selection runs every matching committed file. This is deliberately more expensive for documentation-only changes where V2 may select zero files.
- The adapter runs applicable commands in order. A check exiting 1 returns a defect. Unsupported configuration, absence of applicable checks, selector errors and other command failures return 75 for retry. The enclosing Coordinator limits runtime. The local commands share one disposable checkout.
- The private report of a failed check stays within 8192 bytes. A recognized failure line starts an excerpt: Go's `--- FAIL: `, the Node spec reporter's `✖ ` case or failing-tests heading, or a TAP `not ok ` line, including the `not ok - <file>` that the bounded Node runner appends. Markers are examined in output order, so the first failure's case line starts the excerpt even when its assertion, a long stack and the runner's `not ok - <file>` arrive in the same write. The excerpt holds at most 2048 bytes and begins with up to 512 bytes of complete preceding lines, for diagnostics that Go prints before its marker. When it fills, the next recognized line after it starts a second excerpt of the same size, which keeps an assertion printed only in a later failing-tests block. Later failures never displace these. The report shows each excerpt followed by `…`, then the final output after the last excerpt as context. The failed case and its assertion therefore survive any amount of later passing output. Output without a recognized line keeps the previous report, the final 8192 bytes. Writes are processed in 4096-byte pieces. Markers may be split across writes without duplication. Every cut lands on a UTF-8 rune boundary, and no retained buffer grows with long lines or long writes. Exit status, checks, suite receipts and the privacy of the report are unchanged.
- Regression: `go test ./cmd/mw-gate -run 'TestTail|TestFailedCaseSurvivesLatePassingOutput'`. The unit tests deliver each case whole and in 1, 13, 1024, 4096 and 32768-byte writes, including a case line, its assertion, a stack longer than 2048 bytes and `not ok - <file>` in a single write. The end-to-end fixture copies the repository's bounded Node runner and its two preload helpers into a temporary Git checkout and lists every test file in `COMPILED_LAUNCH_TESTS`, so no child loads `tsx` or any other package and no `node_modules` is needed. Through the gate it runs a failing file whose assertion carries a stack longer than 2048 bytes, followed by more than 8192 bytes of passing files. Without the helpers it runs each file with plain `node --test` and the TAP reporter. It is skipped only when Node is absent.

## Overlap two independent suites on one revision

By default `mw-gate` runs its applicable checks serially in the one disposable checkout. That default stays available and unchanged. An operator may instead overlap two **independent** suites, such as the core checks and the browser suite, on the SAME candidate revision. This is different from scheduling several candidates: one candidate, one trial, two lanes.

Set `MW_GATE_OVERLAP` in the Test Runner wrapper to a comma-separated list of declared `preMerge` **check names** to move them into a second lane. The name must be exactly the `check` value declared on the base (for example `ui-tests`); a name that is not declared on the base is refused, and a name declared on the base but not applicable to this candidate (a path-gated check a docs-only change skips) is dropped with a log line and the run falls back to serial — the wrapper sets the variable once per installation, so the fallback must be per candidate, not a refusal. The same fallback applies when the overlap happens to cover every check applicable to a candidate while naming only a proper subset of the declared policy. The gate then clones the candidate revision into its own disposable second workspace, re-verifies that the clone holds exactly `MW_REVISION`, and runs both lanes together. Every wrapper rule is preserved: the single host admission slot, the I/O pressure check, network isolation, the sandbox, the Coordinator budget and deadline, the nested-worker routing and the revision binding. The gate never runs a command from the proposal; both lanes still execute only the checks declared on `MW_BASE`. Selections are still resolved up front, before any lane starts, so the whole gate routes together exactly as in the serial run.

Overlap only when all of these hold:

1. The suites are truly independent: separate, isolated workspaces, no shared mutable fixtures, no fixed ports or paths that collide, and sufficient host capacity for both at once.
2. Each lane's checks pass with the candidate checkout read-only beside them, because the second lane runs in the clone.
3. The second workspace is Git-only plus a read-only `node_modules` link: the gate clones the revision and, when the candidate checkout has an installed `node_modules`, links it read-only into the clone exactly as the baseline checkout does. No wrapper-managed scratch overlays (`/work/.mainworks`, `/work/dist`, `@embedded-postgres` caches) and no network installs are provisioned there. A suite that needs such state is not overlap scope; forcing it into the second lane turns missing setup into a spurious product failure, so keep such checks in the primary lane.
4. Every check moved to the second lane is declared on the base and applicable to the candidate; a name that is never declared on the base is refused outright, and only an overlap that names every DECLARED check — leaving the primary lane empty by policy — is refused.

The gate awaits both lanes before any verdict. Its report labels each lane's private diagnostics and prints elapsed times per check and lane, including the failing lane's exit status. The suite receipt keeps the declared policy order. A defect in either lane (exit 1) still exits 1 for rework; a lane that refuses to run (any other exit) keeps the whole trial incomplete and exits 75 for retry — a passing UI lane cannot rescue a refused core lane, and a trial whose workspace lacks Git metadata is refused outright. Cancelling the gate kills every process tree it started — check commands and a blocked selector alike — and removes the second workspace; an already cancelled context never starts a new command. All of this runs through the shared bounded process-group primitive (`internal/job`), so a child that inherits a pipe cannot hold the gate open and a killed gate takes its children down by parent-death signal.

### Shared TestRunner helper

`scripts/testrunner-overlap` is a small trusted wrapper an installation can copy and adapt. It forwards only the fixed Coordinator variables plus `MW_GATE_OVERLAP`, refuses an overlap name that is not declared in the base `mainworks.json` before starting anything (by literal string match against the extracted `check` values, never a pattern), and then execs the existing isolated wrapper, so the single host admission slot, pressure check, network isolation, sandbox and exit mapping are all inherited, never reimplemented.

Example wrapper fragment (the check name must be a declared `preMerge` check, not a path):

```sh
/opt/mainworks/bin/testrunner-overlap ui-tests \
    /opt/mainworks/bin/mw-gate-isolated /opt/mainworks/bin/mw-gate
```

For large selections, set `MAINWORKS_GATE_FAIL_FAST=1` in the isolated test environment. When a file fails or times out, the bounded Node runner lets active files finish and reports how many files never started. The run fails. The next attempt must pass the entire selection. By default the runner continues through all files.

### Changed tests first under fail-fast

When `MAINWORKS_GATE_FAIL_FAST=1` also reaches the `mw-gate` process, and only for a selection check whose command is exactly `node --import tsx tests/helpers/run-tests.ts`, the gate stably moves already-selected tests that the trusted `MW_BASE`..`MW_REVISION` diff added or modified ahead of the other selected tests. Relative order within both groups is kept, and the report shows `ORDER test · fail-fast: N changed selected tests first`. A late failing changed test is then reached first instead of after the whole selection. The gate never adds, drops or repeats a path, so the argv multiset, the selector and its full-suite fallback, the trusted full selection, nested-worker routing, the receipt `cases`, the baseline comparison, bounds and cleanup are unchanged. Deleted files and changed non-test files are never selected, so they move nothing. Without the variable or with any other value, for the browser check, any other command or a command that carries its own ordering or sharding arguments, the order is the selector's. There are no new retries, skips, environment or timeout changes, and the next attempt after a failure still runs the entire selection. Regression: `go test ./cmd/mw-gate -run 'TestFailFast'`. To deploy, rebuild from `v3/` with `go build -o bin/mw-gate ./cmd/mw-gate` and, once current work finishes, replace the binary at the operator-controlled path the `TestRunner` command names. Until the operator rebuilds the gate the order is unchanged. Rollback is restoring the previous binary.

In the gate's own split mode (`MW_GATE_SPLIT`, set by `mw-gate split` for each worker), the order changes only after the trusted partition is chosen, and only inside each shard's own assigned slice. The plan receipt and every shard receipt are computed from the unreordered slices, so the parent still verifies the exact partition with each file run once. The plan worker never runs the deferred check. Regression: `go test ./cmd/mw-gate -run 'TestFailFastSplit'`.

### When the change touches selection logic

The selection command comes from `mainworks.json` on `MW_BASE`, but the script it names lives in the candidate. A candidate that edits it could choose its own coverage. So `mw-gate` never runs the candidate selector, and runs every committed file matching the base pattern, when a changed path is:

- a file the base selection command names, such as `scripts/ci-tests.mjs`,
- any other file in the directory of such a file, such as anything under `scripts/`,
- a dependency manifest: `package.json`, `package-lock.json`, `npm-shrinkwrap.json`, `.npmrc` or `tsconfig.json`.

The report then shows `SELECT test · trusted full selection: …` with the path. Other changes keep normal affected selection. A newly added test that matches the pattern always runs beside the selector's answer, and a removed test can never be listed. The answer must still be one `affected: ` or `full: ` line followed by distinct committed test paths, at most 1 MiB. Missing, empty, malformed, repeated, removed, untracked, non-test or oversized output returns 75 and runs no check.

Limits: imports from outside the named directory, and installed modules not described by the manifests, are not detected, so keep the selector's own code in its directory. This changes only `mw-gate`. It does not change `mainworks.json`, the live V2 adapter, the wrappers, nested-worker routing or any other policy.

To deploy, rebuild from `v3/` with `go build -o bin/mw-gate ./cmd/mw-gate`, run `go test ./cmd/mw-gate -run 'TestSelectorTrust|TestSelectorOutputRefused|TestRequiredCoverage|TestNoFalsePass|TestGateNeedsNestedHost'`, and once current work finishes replace the binary at the operator-controlled path the `TestRunner` command names, directly or through `scripts/mw-gate-isolated` or `scripts/mw-gate-nested`. The configured command is unchanged, so the ledger identity is too. Rollback is restoring the previous binary.

## Compare failed files with the recorded base

Set `MW_CANDIDATE_BASELINE=1` on the V3 worker to enable comparison in the isolated and nested `mw-gate` Test Runner wrappers. Leave it unset to disable it. The check still fails with exit 1. No result grants coverage, changes review or affects a gate. Plain checks and scenario proofs receive no comparison.

A failed selection check adds one local disposable Git checkout of `MW_BASE` inside the same sandbox. It uses the same installed `node_modules`, the same environment with `MW_REVISION` set to the base, and the same trusted command. Only selected files with comparable failures and a counterpart on the base run, together in one batch. The extra work costs up to 15 minutes within the enclosing job limit. An output stream over 8 MiB is too large to compare. The usual private diagnostic excerpts remain bounded independently.

The private Builder and Lead feedback includes a count and a label per identified failing file.

- **Pre-existing** means the base failed with the same diagnostic. Track the repair on main.
- **New** means this file explicitly passed at the base. Investigate the candidate.
- **Unknown** means the evidence was missing, changed, skipped, ambiguous or timed out. Investigate the failure before assigning a cause. A successful command without a per-file pass gives no answer.

The bounded Node runner supplies a failure block with a test location and error. The comparison removes test durations and checkout prefixes in stack frames and compares a digest of the remaining block. A simple line-based runner can report `not ok FILE REASON` and `ok FILE`. Generic failure markers alone do not identify the same failure. The comparison reports file outcomes, not individual assertions. Raw base logs stay inside the gate.

With a pinned `MW_RUNNER_IDENTITY`, a gate process remembers its last complete base result for the same checkout, base, check, command, environment and failed files. Change the pin whenever the runner or installed dependencies change. The one-shot wrappers share no cache between jobs. A separate job repeats the comparison so candidate code never receives a writable shared cache.

## Required suites for a journey

A test planner can select only the suite a patch edits. It can then leave out sibling suites that the same user journey needs. The operator closes that gap with `TestFlows` in the project file. Each flow names the suite IDs its journey requires. `Paths` lists optional repository file or directory prefixes. A flow without `Paths` applies to every candidate.

```json
{
  "TestFlows": {
    "checkout": {"Suites": ["unit", "checkout", "journey"], "Paths": ["web/checkout/", "src/server/routes.ts"]}
  }
}
```

`TestFlows` is part of the project policy, so change it only after current work finishes. Some runs receive none of the variables below and keep their existing behavior: projects without `TestFlows`, and candidates that touch no flow path.

### Adapter contract

When a flow applies, the Coordinator starts the Test Runner command with three extra variables:

- `MW_REQUIRED_SUITES` is a sorted JSON array of the distinct suite IDs of every applicable flow.
- `MW_REQUIRED_FLOWS` is a JSON object from each applicable flow name to its sorted suite IDs.
- `MW_SUITE_RESULTS` is the path of a file that does not exist yet, outside the checkout.

These values are data. Parse them as JSON and never pass them to a shell or `eval`. Suite IDs contain only letters, digits and `_./:@+-`, up to 128 characters. After the run, write one regular JSON file of at most 64 KiB to `MW_SUITE_RESULTS`:

```json
{"revision": "<MW_REVISION>", "suites": [{"id": "unit", "status": "passed", "cases": 12}, {"id": "journey", "status": "skipped", "cases": 0}]}
```

`status` is `passed` or `skipped`. `cases` is the number of test cases the suite executed, or the unit your adapter documents. A passed suite needs at least 1. Mainworks never reads test output prose to decide coverage.

### Verdicts

- Exit 1 is still the only Builder defect. The item returns to rework as before.
- If the command exits 0 and every required suite of a flow passed with at least one case, the private log records `Flow checkout tested · candidate <revision> · expected [...] · executed [...]`.
- Some results after exit 0 are a Test Runner configuration fault, not a Builder defect: a missing or malformed results file, results for another revision, a repeated or invalid ID, a status other than `passed` or `skipped`, or a required suite that was omitted, skipped or ran zero cases. The item is retried and never reaches review. The private log reports each such flow as `Flow checkout NOT tested`. It gives the candidate revision and the expected, executed, omitted, skipped and zero-case suite IDs. Fix the planner or wrapper, not the candidate.
- Other exits retry as before.

Flows cover only the Test Runner stage. These checks are unchanged: the Code Reviewer, `Validate`, required proofs, the scenario producer, visual and interactive QA, and the live check. A tested flow never stands in for a candidate or live proof. Rehearsal and migration source checks run without these variables.

`mw-gate` implements the contract. Each required suite ID must name a `preMerge` check declared on the base. The adapter runs those checks whatever paths changed, and returns 75 for an undeclared ID. Its results list every check it ran. For a check with `selection`, `cases` is the number of selected test files. For a plain command it is 1. Neither is a count of assertions. `scripts/mw-gate-isolated` and `mw-test` forward only their fixed variables. `MW_GATE_OVERLAP` is not project policy and stays unset by default: set it only in the wrapper that launches the gate, never in data the candidate controls. A flow configured behind either one stops as a configuration fault until the wrapper forwards the variables and the results file.

To run the regressions:

```sh
go test ./internal/runner -run 'TestRequiredSuites|TestTestFlowPolicy'
go test ./cmd/mw-gate -run TestRequiredSuites
go test -race -count=1 ./cmd/mw-gate -run 'TestOverlap|TestPreCancelled'
```

The runner test commits three suites of one journey and edits one. A planner that runs only the edited suite is reported as a configuration fault that names the omitted and skipped siblings. A planner that runs every required suite passes.

### Discovered test files

A journey link cannot catch a test nobody linked. On Mainworks #6053 a Builder added `v3/tests/mw-launcher-context.py` and verification passed without that file running, because the declared selector only ran tests an existing journey or static filter already named. `TestDiscovery` in the project file closes that gap by claiming test files per framework. When a candidate adds or edits a committed file under a claimed prefix that matches the framework's anchored pattern, the Test Runner must receipt that file as its own suite ID `<Suite>:<path>` through the same `MW_SUITE_RESULTS` mechanism as a journey, even with no user journey link:

```json
{
  "TestDiscovery": [
    {"Suite": "python", "Prefixes": ["v3/tests/"], "Pattern": "^v3/tests/[^/]+\\.py$", "Exclude": ["^v3/tests/run-suites\\.py$"]}
  ]
}
```

- `Suite` is a plain ID (letters, digits, `_.-`) used as the flow name in the report and the prefix of every per-file suite ID. `Prefixes` are repository-relative file or directory prefixes; `Pattern` is a regular expression matched against the whole repository path and must anchor it (`^...$`). `Exclude` is an optional list of equally anchored patterns naming known non-suite files, such as the runner script itself. Everything matching the pattern is claimed by default, so a newly added unprefixed test file can never be silently omitted; excluding one is a deliberate, reviewed configuration edit. The setting is project policy like `TestFlows` and binds the same policy key.
- Deleted files are never required. A rename claims only its new path. Everything else about the verdicts is unchanged: exit 1 is a real failed test and stays a Builder defect; a required per-file suite that is omitted, skipped or ran zero cases after exit 0 is a Test Runner configuration fault, not a Builder defect. The item is retried, the report names the omitted file, the candidate and the correct repair owner (whoever owns the Test Runner wrapper or the selector configuration), and the item is never sent back to a Builder as rework. Fix the planner or wrapper, not the candidate.
- The Coordinator itself never executes a proposed path or command on the host. It only derives per-file suite IDs from changed paths and checks the receipt as data.
- Executed evidence is per test, not per package: a suite `passed` status counts only `ok <n>` lines without a `# SKIP` directive. A skipped case, a `1..0` plan or ordinary prose is a skip or zero cases, never an executed check, and a package-level PASS alone is not per-test evidence.
- Independent per-file suites run concurrently wherever the runner supports it; they share no state.
- A project without `TestDiscovery` behaves exactly as before: candidates that touch no claimed path and projects without the setting receive none of the variables.

#### Repository runner example

`v3/tests/run-suites.py` is a documented runner example wired to the shared verification above. `v3/tests/suites.json` beside it declares the repository's test frameworks: the Python suites (every `.py` file directly under `v3/tests/`, excluding only the runner script itself) and a second framework example, Node (`node --disable-sigusr1 --test --test-reporter=tap` over every `.mjs` file directly under `v3/tests/`; a Node command without `--disable-sigusr1` stops the run with exit 75, see [Node SIGUSR1 inspector activation](testing.md#node-sigusr1-inspector-activation)). Each suite runs in its own disposable temporary fixture directory with `MW_SUITE_FILE`, `MW_SUITE_ROOT` and `MW_SUITE_TMP` set, prints one `ok <n>` line per executed case, and never receives a shell string: commands are direct argv lists with `{path}` replaced by the suite file. Set the project's `TestRunner` to a wrapper that forwards the variables to it, for example `python3 v3/tests/run-suites.py`. Without the variables it runs every file the frameworks claim and prints a plain summary, so `python3 v3/tests/run-suites.py` works locally too.

Each framework has a static `pattern`, its suite selector, and a broader `discover` pattern (default: the pattern). The runner reconciles the two instead of treating a file absent from the static selection as "not a test": a file that `discover` claims but `pattern` omits is still executed in its own disposable fixture and reported as `MISSED <framework>:<path>` with its repair owner, the owner of `suites.json` and the Test Runner configuration. A missed file that passes ends the run with exit 75, a runner configuration gap that never sends the item back to a Builder; a missed file that fails is an actual failed test with exit 1. `exclude` names deliberate non-suite files. A requested per-file ID whose framework neither selects nor discovers it is still surfaced as `MISSED <framework>:<path>` with its repair owner and exit 75, never a pass.

Its exit statuses distinguish a runner configuration gap from an actual failed test, so a runner fault never triggers Builder retries: 0 passes, 1 is a real failed test (a suite exited nonzero or printed `not ok <n>`), and 75 is a runner configuration or setup fault: an unreadable or invalid `suites.json`, an unsafe or unknown suite path (including the old path of a renamed test), a suite ID matching no declared framework, a discovered file the static pattern omits, an invalid, empty or non-string `MW_REQUIRED_SUITES`, a missing `MW_REVISION`, mismatched variables, an unwritable receipt, or a framework interpreter that cannot start for any reason. A receipt already at `MW_SUITE_RESULTS` is removed first, so a run that stops early never leaves stale evidence behind.

`v3/scripts/verify-v3` exercises the example through that coordinator contract on every shared V3 verification. It derives `MW_REQUIRED_SUITES` from the `suites.json` discovery patterns over the files of `v3/tests` (nothing is hardcoded), so every newly added test file runs there too, a static pattern that omits one stops verification with the `MISSED` report, and every receipted suite must be `passed` with at least one executed case.

An adapter such as `mw-gate` that only receipts declared check names returns 75 for a per-file ID until its wrapper forwards the variables to the repository runner, exactly as with flows behind `scripts/mw-gate-isolated`.

To run the regressions, including the omission, failure, skip, zero-case, stale-receipt, rename, unrelated-edit, missed-file reconciliation, interpreter start fault and never-executed-path scenarios and the example script itself:

```sh
go test ./internal/runner -run 'TestRequiredSuites|TestTestFlowPolicy|TestDiscoveredTestFiles|TestDiscoveryPolicy|TestRunSuitesExample|TestRunSuitesInterpreterStartFaults|TestSuitesJSONCoversMissedFile|TestSuitesJSONExecutesMissedFile|TestSuitesJSONStaleRenamedUnrelated'
```

## Reusing Test Runner suites in validation

### Why

Over the prior 24 hours, 22 exact work and candidate pairs had both the Test Runner and the Validator timed. The QA wrapper suite ran in both stages in 22 of 22 pairs and the Performance suite in 21 of 22. The Validator median was 108.5 s overall against 20 s for its core checks. Most validation time repeated deterministic suites that had already passed on the same candidate and base.

### What Mainworks measures

With `TestFlows`, an applicable Test Runner run records each required suite it executed: the suite ID, the case count, the seconds the adapter reported in the optional `seconds` field of `MW_SUITE_RESULTS`, a suite digest and the runner identity. It also records the wall time of the whole command. The record is the `suites` field of the Test Runner result, and the private log shows `Suite <id> executed by the Test Runner` and `Test Runner command <seconds>s`.

The suite digest is a SHA-256 of the suite ID, the configured `TestRunner` command and the Git tree of the candidate, so any change to the candidate changes it.

Compare the `Validator command` time with the reused and executed suite lines of the same candidate to separate deterministic suite execution from the Validator's unique pre-merge checks.

### Opt in per project

Reuse is off unless the project file lists suite IDs in `ReuseSuites`. Each ID must be declared by a `TestFlows` entry, so the Test Runner always executes it first.

```json
{
  "TestFlows": {"release": {"Suites": ["unit", "qa-wrapper", "performance"]}},
  "ReuseSuites": ["qa-wrapper", "performance"]
}
```

`ReuseSuites` is part of the project policy, so change it only after current work finishes. Projects without the field keep their policy key and their behavior.

### When a suite is reused

When a validation is claimed, the ledger loads the latest Test Runner result of the same work item whose candidate and base equal the assignment's, and keeps it only when that latest run passed. The Coordinator writes that record itself, only after the Test Runner exited 0 and every required flow was tested. Builder results, Validator results and files from other stages are never read as proof. A listed suite is reused only when all of these hold:

- the record names its Test Runner event and describes the same candidate and base,
- it lists the suite exactly once with at least one case,
- the suite digest recomputed from the configured `TestRunner` command and the candidate tree matches,
- both stages have the same nonblank `MW_RUNNER_IDENTITY` and matching `MW_SUITE_LOCAL_ATTESTATION` for fixed local execution,
- `TestRunnerNested` is empty and the recorded suite identity matches this attested repository, command pair and environment.

Anything else runs the suite afresh: no Test Runner result, a failed run, a changed revision or base, another runner or environment, an unpinned or blank identity on either side, a missing, repeated or empty entry, or a changed digest. The hostname is never used as identity. A gate the trusted base policy routes to the nested-worker host (exit 79) executes its suites in another runner and environment; its record carries no runner identity, so it is never reused. The private log names the reason as `Suite <id> runs afresh in validation · candidate <revision> · <reason>`. A reuse appears as `Suite <id> reused from Test Runner event <event>` and in the `reused` list of the Validator result, apart from the suites the Validator executed.

### Validator contract

When `ReuseSuites` is set, the `Validate` command receives two more variables:

- `MW_REUSED_SUITES` is a JSON array of the suite IDs proven for this candidate, `[]` when none qualified. Parse it as data. Skip only those suites and run every other check as before.
- `MW_SUITE_RESULTS` is a path outside the checkout. Optionally write the Test Runner receipt format there for the suites the Validator executed. It is used only for attribution and never decides the verdict.

A Validator that ignores both variables runs every suite, which is always safe. `scripts/mw-gate-isolated`, `scripts/mw-gate-nested` and `mw-test` forward `MW_REUSED_SUITES` as data into their sandboxes, so a stage behind a standard V3 trusted wrapper receives it. A custom wrapper must forward the variable itself; until then its Validator runs every suite.

### What reuse never replaces

Reuse covers only the listed deterministic suites. The Code Reviewer still reviews every candidate. Distinct validation checks, required proofs and the scenario producer, visual and interactive browser QA, the deploy and live checks, and release checks run as before. Leave a suite out of `ReuseSuites` when the project runs it twice on purpose, for example a flake check or a check against a fresh preview.

### Install guidance for every project

1. Make the Test Runner adapter write `MW_SUITE_RESULTS` for every `TestFlows` suite as described above. Add `seconds` per suite to measure it.
2. Leave `MW_SUITE_LOCAL_ATTESTATION` unset by default. Only after independently verifying that both commands always execute the suites locally in the same fixed environment, pin `MW_RUNNER_IDENTITY` to that environment's immutable image, adapters, dependencies and toolchain. In the protected service environment set `MW_SUITE_LOCAL_ATTESTATION` to a JSON array of four strings in order, `["<Repo>","<TestRunner>","<Validate>","<MW_RUNNER_IDENTITY>"]`. Use the exact loaded values. Reassess both commands and rotate the pin whenever the environment changes.
3. Teach the Validator to skip only the IDs in `MW_REUSED_SUITES` and write `MW_SUITE_RESULTS` for what it ran. Forwarding the list supplies no execution identity. Leave the attestation unset for remote, isolated, nested, dynamically placed or opaque adapters. A configured `TestRunnerNested` disables reuse even for an ordinary run.
4. For a first declaration on an existing binding follow [the paused rollout](testing.md#first-trusted-suite-rollout-on-a-bound-project). Otherwise change policy through ordinary binding only when every item is Live.
5. Compare the `Validator command` times in the private log before and after.

To disable reuse, pause, drain and restart all dispatchers with the local attestation unset. Keep the bound project file intact. Confirm that validation executes every suite again before relying on the change.

The operator attestation is a trust decision. Mainworks cannot inspect arbitrary shell commands to establish where they execute. A Coordinator pin alone and receipts recorded before this attestation mechanism never qualify.

### Running independent suites concurrently

Inside one Test Runner or Validator run, an adapter may start suites that share no files, ports, databases or browser profiles at the same time. Keep the checkout read-only, give each suite its own scratch directory and port, and stay within the per-host slots of `MW_TEST_SLOTS`. Suites that share state run in order. Mainworks reads only the receipt, so order and concurrency inside the adapter never change a verdict. Go adapters can reuse `runner.RunIndependentSuites`, which groups suites by their shared-state key, gives every suite without a key its own group, runs distinct groups concurrently up to a slot limit and stops a group at its first failure. The `TestSuiteReuse` fixture adapter runs its suites concurrently the same way in shell.

### Regression tests

```sh
MW_REQUIRE_DATABASE_TESTS=1 go test ./internal/runner -run 'TestSuiteReuse|TestReuseSuitesPolicy|TestReuseRunnerIdentity|TestBrowserSuiteReuse|TestSuiteConcurrency|TestReuseNestedRoutingIdentity|TestSuiteProofLedgerReuse'
MW_REQUIRE_DATABASE_TESTS=1 go test ./internal/ledger -run TestSuiteProof
go test ./cmd/mw-test -run TestReusedSuites
```

The runner test uses a real Git fixture. It records a passing Test Runner run, validates the same candidate without and with proof and logs both times, and fails unless reuse is faster. It also covers a deliberate suite regression, a changed revision, another runner identity, an unpinned identity during validation, during verification, and on both sides of the same host with an external runtime that broke after verification, and tampered, repeated, empty or Builder-attributed proof, all of which run afresh. With Chromium installed, `TestBrowserSuiteReuse` runs the journey suite in a real headless browser, offline, and fails unless reuse shortens the measured validation wall time. `TestSuiteConcurrency` checks that independent suites overlap, that suites without a state key each get their own group, that suites that share state stay serialized and that a failure stops its group. `TestReuseNestedRoutingIdentity` checks that suites a gate routed to the nested-worker host record no runner identity and are never reused. The ledger test uses a disposable PostgreSQL database, from `MW_TEST_DATABASE_URL` or a local installation, and checks that only the work item's own latest Test Runner result counts, that a later failed run invalidates an earlier pass, and that Builder output is never proof. `TestSuiteProofLedgerReuse` drives the same ledger claim query from the runner package against real PostgreSQL and a real Git candidate: a forged Builder record is ignored, the validation claim loads the exact Test Runner event, the Validator reuses it and logs the time before and after, and after a deliberate failed Test Runner run on the same candidate the earlier proof is never reused. `MW_REQUIRE_DATABASE_TESTS=1` makes a missing database fail instead of skipping.

Both stage command times are measured and logged before any opt-in: `Test Runner command <seconds>s` appears whenever `TestFlows` applies and `Validator command <seconds>s` for every successful validation, even when `ReuseSuites` is not configured, so the pre-reuse baseline exists.

## Early conflict check before the Builder preflight

Two Builder submissions already conflicted with main before their preflights started, and those preflights ran for 11m14s and 15m55s before the queued conflict scan could return them. A V3 project with `Preflight` therefore checks the exact submission against current main first.

- After the Builder's submission passes its own checks (a commit exists, a repair is not a repeat, no conflict markers remain), the Coordinator rereads main outside every ledger transaction. If main still equals the submission base, nothing more happens and the configured preflight runs in full.
- If main moved, the same trusted `merge-tree` check the queued scan uses (`gitops.Conflicts`) inspects the submission against it. It writes no commit or ref and runs nothing from the submission. A clean merge runs the configured preflight in full.
- Only a genuine conflict, confirmed against an unchanged main, skips the preflight. The ledger records a `conflict` from the Builder under its normal lease fence: the item returns to rework with the exact submission and its original submission base, the conflicting paths and the main they conflict with. It counts one conflict, never a failure, and three conflicts park the item as before. The Builder's edits stay in the submitted commit, so the next Builder receives the reconciled repair checkout with `MW_PRIOR_SUBMISSION` and `MW_REPAIR_CONFLICTS`.
- A rework item may still carry the Candidate of an earlier failed merge or release. A Builder conflict clears that stale Candidate in the runner and in the ledger, so the conflict is always recorded instead of stranding the assignment until its lease expires.
- A Git fault, an unreadable main or a main that moved during the check is neither a conflict nor a pass: it is noted in the private log and the full preflight runs and decides. No build is accepted and no evidence is issued for a skipped preflight.
- Rehearsal and audited work keeps its pinned base and is not checked. Projects without `Preflight` are unchanged. Every later gate is unchanged, including candidate creation and its conflict detection, the queued conflict scan, the Test Runner, review and validation.

Time tradeoff: every submission whose base fell behind main pays one extra main refresh and one `merge-tree`, usually well under a second and a remote fetch at most. A submission on an unchanged main pays only the refresh. A known conflict saves the whole preflight, minutes in the cases above, and reaches its Builder that much sooner. A clean drift still pays the full preflight, and a conflict that appears after the preflight starts is still caught by the queued scan or at candidate creation.

Regression: `MW_REQUIRE_DATABASE_TESTS=1 go test ./internal/runner -run TestPreflightConflict` and `MW_REQUIRE_DATABASE_TESTS=1 go test ./internal/ledger -run TestBuilderConflictVerdict`. The runner test uses offline divergent Git histories, a disposable PostgreSQL ledger and a preflight that counts its invocations: unchanged main and clean drift run it, a real conflict does not and returns to rework, and the repair resolves the conflict in the preserved checkout, runs the full preflight and then the normal Test Runner gate. A Git fault falls back to the full preflight.

## Split one full core selection across isolated workers

On Mainworks #6057, event 32624, the Test Runner selected 2057 Node files. The single offline nested guest reached its 2400 s budget and exited 124, and the runner reported 75. There was no test verdict and every follower waited behind it. `mw-gate split` is an opt-in trusted parent that runs that one full selection across several independently admitted isolated workers. It is not the remote candidate E2E path of #6338. Without it nothing changes: the gate ignores an empty `MW_GATE_SPLIT`, and the default `TestRunner` commands, wrappers, selection and receipts are unchanged.

### How it works

- The parent runs in the candidate checkout outside any sandbox and executes no candidate code. It starts the configured worker, `scripts/mw-gate-isolated` or `scripts/mw-gate-nested` with the gate binary, once for a plan and then once per shard. Every worker is an ordinary wrapper run with its own `MW_TEST_SLOTS` admission, I/O check, sandbox, clean-checkout checks and scratch cleanup. The only addition is `MW_GATE_SPLIT`, a JSON assignment both wrappers forward as data.
- **Plan.** The gate resolves the whole plan from `mainworks.json` on `MW_BASE`, including nested-worker routing, so exit 79 still arrives before any check runs. The named check is split only when it is selected, its exact base command matches the operator's `-command-sha256` and its resolved selection is the full committed inventory. The plan then runs every other check and reports `SPLIT plan` with the count and digest of the sorted inventory. Otherwise it runs the ordinary unsplit gate, reports `SPLIT none`, and its exit is the verdict.
- **Inventory.** The parent computes the inventory itself with Git from the base pattern and the candidate tree, never from worker output, and requires the plan's count and digest to equal it. It cuts the sorted inventory into deterministic strided slices and proves they cover every file exactly once before any shard starts.
- **Shards.** Each shard re-resolves the same plan and refuses unless the inventory still equals its assignment. It runs only the split check, with the same command and its slice as named arguments, so the bounded runner, its per-file deadlines and `MAINWORKS_GATE_FAIL_FAST` behave as before. `--files-from` is never used.
- **Proof.** Each shard must print exactly one receipt naming the run's fresh nonce, the check, base, revision, index, shard count, slice size and slice digest. The parent compares it byte for byte with the slice it assigned and proves the union again. Only then does it print `SPLIT verified check=<check> files=<n> shards=<k> revision=<candidate>` and exit 0.

### Outcomes

- 0: the plan passed and every shard receipt matched, or the selection was not splittable and the unsplit plan run passed.
- 1: the plan or any shard exited 1. That is a verdict. The remaining shards are stopped.
- 79 and 76 from the plan pass through unchanged, because no check has been accepted yet.
- 75 for everything else: a missing, repeated or stale receipt, another nonce, base or revision, a wrong count or digest, a lost or killed worker, a shard refused a slot after the plan succeeded (never 76 after accepted work), scratch cleanup failure, any other exit, the `-timeout` deadline or a signal to the parent. On Linux each worker runs in its own process group, is killed with it and dies with the parent; the parent owns each worker's enclosing `MW_GATE_SCRATCH_ROOT` directory and removes it after the worker exits.
- No worker is ever retried and accepted shards are never repeated. After a 75 or 76 the Coordinator's normal retry starts again from the plan.
- When `MW_REQUIRED_SUITES` or `MW_SUITE_RESULTS` is present the parent runs one unsplit worker with the unchanged environment under the same `-timeout` deadline; interruption still returns 75. `MW_TEST_SUMMARY` is withheld from split workers; the parent writes one aggregate `split-gate` entry.

### Setup

1. Rebuild from `v3/` with `go build -o bin/mw-gate ./cmd/mw-gate` and run `go test -count=1 ./cmd/mw-gate -run 'TestSplit'`. The tests use a temporary Git fixture and helper processes, with no wrapper, provider or network. They cover success, a failing file, an interrupted run, malformed and partial coverage, and default compatibility.
2. Install the reviewed `scripts/mw-gate-isolated` or `scripts/mw-gate-nested` that forwards `MW_GATE_SPLIT`. An older wrapper drops the assignment; the plan then prints no receipt and the run ends with 75. It never passes.
3. Hash the exact command of the check on the base, for example `printf %s '<command from mainworks.json>' | sha256sum`. A different command on a later base makes the gate run unsplit.
4. After current work finishes, set the command, for example `/abs/bin/mw-gate split -check test -command-sha256 <hex> -shards 2 -timeout 35m -- /abs/v3/scripts/mw-gate-nested /abs/bin/mw-gate`. Keep `-timeout` below the Coordinator's job limit so the whole run has one deadline. Set `MW_TEST_SLOTS` to at least the shard count; a refused shard after the plan has run fails closed with 75. Changing the command changes the ledger identity. The same form works for `TestRunnerNested`.

To size shards by file count instead, pass `-shard-files 600` in place of `-shards`. The parent counts the inventory with Git first: at most 600 files runs one ordinary unsplit worker and prints `not split`; more plans one shard per 600 files, rounded up, between 2 and 64. `-parallel P` runs at most P shards at once. After the shards the parent prints each shard's verdict and time, `split: merged …` on success, and `split: shard I/N failed: FILE` for a failure. The gate prints `START <check> · <file>` as each test file starts. See [Run a full test selection as shards](operations.md#run-a-full-test-selection-as-shards).

### Exact-candidate proof before use

Do not configure the split until an operator has proved it on the intended host with an exact candidate. Use a clean standalone checkout of a base and candidate whose ordinary run selects the full suite, such as the #6057 pair. Run the configured command by hand with `MW_BASE` and `MW_REVISION` set. Require exit 0, `SPLIT verified` naming that candidate, and a file count equal to the unsplit `selected=` count. On a disposable copy with one deliberately failing test, require exit 1. Retain both logs privately. The Builder makes no live host edits.

### Rollback

Restore the previous `TestRunner` command after current work finishes and restart the mw loop if it caches the project. The rebuilt gate and wrappers stay compatible because an empty `MW_GATE_SPLIT` is ignored.

### Limits

Receipts come from the trusted gate process inside each sandbox, the same trust the wrappers already place in its exit status. Candidate tests run with the Test Runner's privileges there. Slices are strided deterministically across the sorted paths rather than duration-weighted. The split does not change selection, nested routing, baseline comparison or any other check.

## Evidence and limits

An isolated trial copied the real V2 policy and `scripts/ci-tests.mjs` from the pinned commit. Changing a fixture under `web/` invoked the browser command and selected the importing test out of two files. A second change caused the fixture browser command to fail and the adapter returned 1. The fixture used small replacement test commands. The full Mainworks browser suite and release process remain unproven.

Use this with trusted code only. The selector, npm scripts, tests and dependencies run from the candidate with the Test Runner’s privileges. The adapter checks process results. It cannot prove that a modified script exercised the intended behavior. Production still needs independently protected runners, checks for policy changes, evidence for each required scenario, and the separate 15 core E2E cases. This adapter does not implement remote execution, service provisioning, duration-based sharding, workflow-only checks or release gates. Keep the existing production writer and checks in place.

## Optional Linux isolation

Use this profile on an unprivileged Linux test host with Bubblewrap at `/usr/bin/bwrap`, user namespaces enabled, and the tools installed under `/usr`. It was exercised with Bubblewrap 0.13.1. Keep the wrapper and gate binary in an operator-controlled directory outside the candidate checkout.

1. Run `MW_TEST_BWRAP=1 go test -count=1 ./cmd/mw-gate`. The opt-in test requires Python 3 and Git. Without the environment flag, the namespace test is skipped.
2. Build the binary as above. Set the new pilot project's `TestRunner` command to `/absolute/path/scripts/mw-gate-isolated /absolute/path/bin/mw-gate`. Use absolute paths to trusted files. The listener and Coordinator need no filesystem grants inside the sandbox.
3. Prepare a clean, standalone disposable checkout with dependencies already present. Check every file under it, including Git metadata and ignored files, for private data, shared mounts and sockets. Use a trusted dependency preparation process. A dependency installer started before this wrapper runs outside its protection.
4. Run the pilot. The wrapper has no fallback to running on the host. It preserves a check failure as exit 1 and reports a setup failure as exit 75 for retry. Examine the assignment log before retrying.

The wrapper takes the same `MW_TEST_SLOTS` as `mw-test`: empty or unset means two slots shared with `mw-test`, an explicit 1 keeps the single shared `mw-test.lock`, and an integer from 2 to 16 admits the wrapper on the first free numbered slot. A value outside 1 to 16 returns 75 for retry, and every slot busy returns the host-busy wire code 76, both before Bubblewrap starts.

The wrapper exposes the checkout at `/work` and the gate binary read-only. It mounts system executables, libraries and shared data read-only, creates a private process tree, minimal devices, and a fresh home under a 512 MiB temporary filesystem. It passes only the two revision IDs and proof names from the Coordinator, along with a fixed runtime environment. The network namespace has its own loopback interface. Tests can start and contact a service inside the same sandbox.

The test opened a listener on the host and confirmed that only a separate listener inside the namespace was reachable from the check. It checked that a synthetic private file was absent both directly and through a checkout symlink, host variables were absent, and writes to the checkout were denied. The isolated V2 selector trial also passed and the fixture defect still returned 1.

This profile covers the local Test Runner only. It does not isolate Builders or Validators, establish the trustworthiness of project scripts, protect data placed in the checkout, or cap total memory, CPU or process count. It uses the host kernel and system packages. Tools that require writable sources, host services, external networking or nested user namespaces need a different reviewed environment. The full Mainworks browser and release suites have not been qualified inside this profile.

## Dedicated nested-worker host profile

Some worker fixtures start their own Bubblewrap sandbox (the shard and trial hosts). The default profile above uses `--disable-userns`, so a nested worker inside it fails and the trial returns a fixture timeout to the Builder. That detection is unchanged. When a project genuinely needs nested workers, use this second profile on a separate, operator-owned offline test host that is reserved for it. Nothing in the candidate or a proposal can choose it: only an operator sets the wrapper as the project's `TestRunner` command.

Deployment for any project:

1. Reserve a dedicated isolated test host: an unprivileged Linux account, Bubblewrap at `/usr/bin/bwrap` with nested user namespaces enabled, Git, Node at `/usr/bin/node`, and `flock` under `/usr`, and a writable `/run/user/<uid>` (create it with `mkdir -p /run/user/<uid>` if the host has no login session). Keep the wrapper and the gate binary in an operator-controlled directory outside any candidate checkout.
2. Build the gate as above. Set the project's `TestRunner` to `/absolute/path/v3/scripts/mw-gate-nested /absolute/path/bin/mw-gate`, run from the root of the standalone candidate checkout. The wrapper reads no candidate-controlled variable (only `MW_BASE`, `MW_REVISION` and `MW_PROOFS` reach the sandbox).
3. The wrapper keeps every protection of the default profile: the shared heavy-test slot pool at the same hard-coded `/run/user/<uid>/mw-test.lock` (slot one) used by `mw-gate-isolated` and `mw-test` — it takes the same `MW_TEST_SLOTS`, so a busy first slot moves it to the next free numbered lock, every configured slot busy is the host-busy code 76, and an invalid count is a 75 configuration fault — plus the I/O admission check, read-only system mounts and checkout, private process, mount, home, network and loopback namespaces, minimal devices, and no credentials, host sockets, external networking or host fallback. Only `--disable-userns` is dropped, and the scratch tmpfs is larger for nested fixtures. The outer root pre-creates the empty `/mnt` and `/run` directories before `--remount-ro /` (never a host `/run` mount) and gives `/var/tmp` its own tmpfs with `TMPDIR=/var/tmp` inside, so fixtures needing a temporary directory outside `/tmp` survive a worker's inner bind onto `/tmp`. `/etc/passwd` and `/etc/group` are bound read-only so tools such as `ssh-keygen` resolve the unprivileged account.
4. Everything the project's declared test command needs to write is bound from one operator-owned scratch directory under `/run/user/<uid>`, created fresh per run and deleted afterwards; the checkout is never written. The project's own test runner (`node --import tsx tests/helpers/run-tests.ts`) creates `.mainworks/test-data` and builds the dashboard into `dist/`, so the wrapper binds writable scratch over `/work/.mainworks` and `/work/dist`. The checkout itself is composed onto a fresh tmpfs at `/work`: each top-level checkout entry is bound read-only — and a top-level symlink is never followed as a bind source (that would expose the host target); the link itself is recreated inside the boundary with `--symlink`, so its target resolves only inside the boundary where host private files do not exist. A git-fresh checkout therefore needs no host-side preparation and no mountpoint is ever created inside it. When the dependency tree ships the embedded Postgres manifests (`node_modules/@embedded-postgres/*/native/pg-symlinks.json`), the wrapper binds a scratch overlay over that package path and hydrates the relative library symlinks inside the boundary with the boundary's own Node, copying from a read-only bind of the tree — never host Python, never a checkout write. These are prerequisites of this profile for any project whose declared test command needs them; a project whose runner needs other writable locations needs them bound the same way, in the same scratch, before this profile is used.
5. Before any check runs, the wrapper probes inside the exact boundary it will run the gate in: the boundary must provide the `/mnt` and `/run` mount points, a writable `/var/tmp` tmpfs, the account database entry for the uid, writable `.mainworks` and `dist`, node, the offline interface set (loopback only, no external interface or default route), and — when the dependency tree ships the manifests — hydration of the embedded Postgres overlay in the scratch; then a real nested Bubblewrap layer performs actual mount operations onto `/mnt` and `/run` (`--tmpfs` on each), writes a private tmpfs, and reports its user-namespace id, which the boundary compares against its own — not two outer ids. The inner layer binds `/usr/lib`, `/lib` and `/lib64` exactly like the outer boundary, so `/bin/sh` finds its dynamic loader and a genuine refusal is distinguishable from a loader failure. The probe's exit code is captured directly from the command substitution (`if/then` would lose the status), and exit codes pass through unmapped: 2 or 3 from the real inner layer means its namespace creation was refused, 4 unwritable private tmpfs, 5 failed mount point or account database requirement, 6 hydration or tool failure, 7 offline network requirement not met, anything else a Bubblewrap setup failure. A missing requirement — no Bubblewrap, `flock` or node, a refused inner user namespace (a real inner layer that exits 2 or 3, or one that reports the boundary's own namespace), an unwritable private tmpfs, a failed mount point, account database or offline network requirement, a failed hydration, a busy slot, high I/O pressure or a missing host prerequisite — exits 75 with a named reason for retry. A genuine Bubblewrap setup failure (the real layer exiting 1 or any other code) surfaces as `Bubblewrap setup failed`; the named `inner user namespace refused` reason is reachable from a real inner bwrap that exits 2 or 3, not only from a stub. A real check defect still exits 1. Nothing falls back to running on the host.

Run the boundary regression on that host:

```sh
mkdir -p /run/user/<uid>
MW_TEST_BWRAP_NESTED=1 go test -mod=readonly -count=1 ./cmd/mw-gate -run TestNestedWorkerGate
```

The trial uses disposable sources and dependencies and covers: the end-to-end nested probe inside the real boundary (second user namespace compared against the boundary's own, real mount operations on `/mnt` and `/run`, writable private tmpfs and account databases, the suite's writable `.mainworks` and `dist`, hydration into the scratch overlay, the offline interface set, and a top-level checkout symlink that leaks nothing), preflight refusals proving the gate never launches (each refusal runs a patched wrapper and asserts exit 75 with the named reason and the gate's pass output absent; the outer-stub case covers a real exit-1 setup failure, and the rc2–rc7 cases patch only the inner probe's bwrap inside the real boundary), both failure mappings (a real defect to 1, a retryable fault such as a HEAD mismatch or a busy slot to 75), the protected environment including the shared slot, cleanup of the disposable checkout (`git status --porcelain` clean in the trial's own Git repository), and cancellation verified by scanning `/proc` for a marker unique to the running child (a marker embedded in the worker's own `sh -c` command line, absent from every wrapper, bwrap and sleeper argv — matched directly against `/proc/*/cmdline`; the test waits for that marker before cancelling, so it cannot pass before the worker is actually running, and asserts it is gone afterwards).

Real project fixtures that need nested workers are qualified on the dedicated host with the same profile by an explicit second opt-in:

```sh
MW_TEST_BWRAP_NESTED_REAL=1 MW_BASE=<base> MW_REVISION=<revision> \
  go test -mod=readonly -count=1 ./cmd/mw-gate -run TestNestedWorkerRealFixtures
```

The outcome handling of that qualification has focused coverage that needs no Bubblewrap, fixtures or special host permissions. Plain `/bin/sh` commands stand in for the wrapper: a successful run returns a nil error with no exit code to read, so only a non-nil error fails it; a nonzero exit fails with the wrapper output; and every report check (`preMerge passed=1`, the `RUN` line, each present fixture, the checkout runner) still applies:

```sh
go test -count=1 ./cmd/mw-gate -run TestRealFixtureRunOutcome
```

The test runs from `v3/cmd/mw-gate`, resolves the checkout root three levels up, and invokes `<root>/v3/scripts/mw-gate-nested` with the checkout root as its working directory, as the wrapper requires. It checks the prerequisites by name — git metadata in the checkout, `tests/helpers/run-tests.ts`, the fixture files, nested Bubblewrap — and skips honestly, listing what is missing and what is present, instead of stubbing anything. Selection is not left to changed-path matching: the disposable base commit must declare exactly one plain preMerge check whose command is the checkout's own runner invoked with exactly the fixture files present in the checkout (for example `tests/borrowed-session-yield-keeps-attempt.test.ts`, `tests/breakage-catch-rate.test.ts`, `tests/merge-trials-run-whole-on-build-machines.test.ts`, `tests/remote-session-login.test.ts`, `tests/warm-image-ancestry.test.ts`), and the test forces that check through `MW_PROOFS` (`check:<name>`). A policy that names a different set is reported as a host preparation gap. After the trial the report must show `RUN` for that check listing every present fixture and `preMerge passed=1`, so full selected-suite execution of exactly those files is proven. Suites on shared infrastructure they require (database, browser) run under the same profile on that host and need their own documented prerequisites there. This diagnostic is not release proof. `tests/login-home-temporary-copies.test.ts` belongs to a different change and is qualified with the other files when present in the checkout. Suites that need infrastructure the dedicated host does not provide (a pinned Python with sympy for the hard-math benchmarks, Docker, an offline package mirror, database history fixtures) are reported as unavailable for that host, never stubbed.

Rollback: set the project's `TestRunner` back to `scripts/mw-gate-isolated` (or the plain gate command) and move the work back. No ledger identity changes unless the configured command changes, and no other project, wrapper, default profile or production policy is touched. This profile covers the local Test Runner only and gives no authority to Builders, Validators or release.

### Automatic dispatch to the nested-worker host

Provisioning the wrapper by hand for every change does not scale across projects, and a suite that starts nested workers in the default profile fails only after the sandbox refused the namespace (a fixture timeout the Builder cannot act on). The Coordinator therefore routes automatically, and every project — fresh or upgraded — gets the same behavior with no policy-key change:

1. Provisioning: set `TestRunnerNested` in the project file to the operator's wrapper command, for example `/absolute/path/v3/scripts/mw-gate-nested /absolute/path/bin/mw-gate`. It must be a canonical absolute path outside the candidate repository; anything else is refused at load. Like `LeadQA`, it is not part of the policy key: fresh and upgraded projects can provision it while items are in flight. The mw loop loads the project once, so restart the mw processes for the setting to take effect — until then a requesting gate keeps waiting, it never falls back to the incapable host. Rollback is clearing the setting (plus a restart).
2. The trusted request: the base policy on `MW_BASE` declares, in `mainworks.json`, which checks and suites need the capable host, beside `preMerge`:

   ```json
   {"delivery":{"mergeGate":{
     "preMerge":[…],
     "nestedWorker":{"suites":["^tests/remote-session-login\\.test\\.ts$"],"checks":[]}
   }}}
   ```

   At the start of a run, after reading that policy and resolving the selector's whole answer — including the full-suite fallback — `mw-gate` compares the actual resolved plan against it. If any named check runs, or any actually selected suite matches a named pattern, the gate exits 79 with a message naming the suite, before any check ran. Exit 79 is never a defect and never a retry. Candidate content can never trigger the request (a comment naming Bubblewrap, a string literal importing a helper, a new suite, or an oversized file changes nothing: only the base policy decides) and can never suppress it; naming a check that the base does not declare is a setup fault, not a routing request. Nothing a proposal or a marker writes can grant any other capability.
3. The route: on 79, the Coordinator reruns the whole selected gate — same candidate revision, same environment, never split, including mixed adaptive batches, which route as one combined candidate — through `TestRunnerNested` on the explicitly provisioned capable host, once. The wrapper answers the request itself with `MW_GATE_NESTED`, which only it sets; a routed host asking again is an infrastructure fault, not a wait. Both wrappers pass 79 through unmapped, so a defect stays exit 1 and a retry stays 75.
4. The wait: with no capable host provisioned, the check holds on the slot path — requeued every minute, `Retries` unchanged, no candidate loss and no Builder retry consumed — with a detail that names the suite and the setup (`Set TestRunnerNested to the operator's scripts/mw-gate-nested command and restart the mw loop`). The same routing applies to the migration/rehearsal source-check loop's Test Runner entry, and there the loop maps the capable host's own exits itself: a real assertion failure (exit 1) still fails the check exactly as it would anywhere else, and a slot request (exit 76) still holds. Candidate content selects the suites; only operator configuration answers them.
5. Ordinary checks — and every other stage — keep the default `TestRunner` and its default `--disable-userns` isolation unchanged, and a real assertion failure on the capable host still fails the check exactly as it would anywhere else.
6. Placement: the nested run happens on the machine whose loop claimed the assignment. That machine must be nested-capable (Bubblewrap without `--disable-userns` and the wrapper's preflight capabilities), or the test stage must be pinned to a host that is — for example with the project's `Machines` setting. A loop on an incapable machine leaves the wrapper probe at exit 75 and the item retries; routing never widens any other stage's profile.

### Borrowed session regression on the dedicated runner

The borrowed session fixture needs a second user namespace for its mapped container mounts. The repository declares `tests/borrowed-session-yield-keeps-attempt.test.ts` in `nestedWorker.suites`. The declaration takes effect once it is on `MW_BASE`. A candidate carrying the change alone cannot activate it.

The dedicated wrapper keeps the outer sandbox alive between the capability probe and the gate. It retains the probe diagnostics, removes its temporary directories and limits the checkout runner to two concurrent test files per job. Fresh and historical nested assignments honor the operator's existing `MW_TEST_SLOTS` setting. The default isolated profile and the full selection remain unchanged.

Run `go test -count=1 ./cmd/mw-gate -run '^TestBorrowed(SessionNestedPolicy|RunnerHost)$'` from `v3/` for the policy and hostname checks. On the dedicated runner, execute `MW_TEST_BWRAP_NESTED=1 go test -v -count=1 ./cmd/mw-gate -run '^TestNestedWorkerGate$'` and require an executed pass. A skip leaves the host unqualified.

For the focused qualification, use a clean standalone checkout with prepared dependencies. Set `MW_TEST_BWRAP_EXPECTED_HOST` independently from the assigned machine's inventory record. Run the following from `v3/` as the runner account.

```sh
export MW_TEST_BWRAP_EXPECTED_HOST="${MW_TEST_BWRAP_EXPECTED_HOST:?assigned runner hostname required}"
MW_TEST_BWRAP_BORROWED=1 go test -v -count=1 -timeout 7m ./cmd/mw-gate -run '^TestBorrowedSessionNestedRunner$'
```

The focused qualification requires the real remote start, mirror, reclaim and local continuation, both yield-line cases, zero skips and cancellations, and no namespace errors or timeouts. A disabled parent namespace or exhausted kernel quota still requires operator investigation. The wrapper cannot override those limits.

Install the reviewed wrapper at the operator-controlled `TestRunnerNested` path before repeating the routed Test Runner check. Retain the host, base, candidate, namespace IDs and test report privately. Successful execution on the assigned host remains unverified until that evidence is collected.

For shared verification on the assigned offline worker, supply the inventory hostname independently and run the repository entry point from the checkout root.

```sh
MW_TEST_BWRAP_EXPECTED_HOST="${MW_TEST_BWRAP_EXPECTED_HOST:?assigned runner hostname required}" v3/scripts/verify-v3
```

This runs the boundary and focused qualification serially before the existing discovery and full runner checks. A missing executed qualification, hostname mismatch, different assigned revision, namespace refusal or fixture timeout prevents a successful qualification. The nested wrapper records its actual hostname before entering Bubblewrap. Its private summary describes the aggregate gate exit only. The focused TAP report supplies the individual case evidence. Neither substitutes for the independent runner checks. The Coordinator must collect a fresh successful run on the assigned machine before the incident can be closed.
