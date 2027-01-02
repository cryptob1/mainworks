# Preserve the Mainworks release gate in V3

Run the adapter in the candidate branch of the operator-installed
`ScenarioProducer`. Use an approved Mainworks installation with its own
dependencies and the official trial image on a dedicated trial host.
The V3 coordinator supplies a private checkout, the candidate revision,
the environment and the required proofs. Set the verified SHA from the
last trusted release record. Never take it from the proposed change.
Install and update that installation with `mw-candidate-worker` as in
[the candidate worker guide](candidate-worker.md). Set the worker SHA
from the worker's release record.

```sh
if [ "$MW_ENVIRONMENT" = candidate ]; then
    /opt/mainworks-ops/bin/mw-candidate-worker preflight --root /opt/mainworks-candidate --expect "$worker_sha" || exit 75
    (cd /opt/mainworks-candidate/current/tree && node --disable-sigusr1 --import tsx scripts/v3-candidate-gate.ts "$verified_sha") || exit $?
fi
exec /opt/mainworks-ops/observe
```

The fixed `--disable-sigusr1` stops SIGUSR1 from starting the inspector in the gate process. It needs Node 22.14, 23.7 or later. A `node` that rejects it exits with status 9 before the gate loads, which V3 treats as a producer error, never as a failed candidate. Never drop the flag. See [Node SIGUSR1 inspector activation](testing.md#node-sigusr1-inspector-activation).

Keep the existing protected observer in place of the example `observe`.
It still writes the evidence receipt and checks the deployed revision
on live runs. Set required proofs so V3 runs the producer for each item.
Keep the original migration source checks and Test Runner enabled.
Allow time for the 45-minute release trial plus the observer.

The adapter checks that the candidate descends from the verified commit.
It runs the V2 build and the union of both revisions’ core cases, including
the feature map where configured. It includes the web guard on web changes
and the item's `e2e:` proofs. Include any deferred cases among those proofs.
V3 verifies pinned case definitions before calling the producer.

The installed harness launches trial containers. The proposal receives
neither host credentials nor the Docker socket. Cases requiring secrets
or a separate named environment need a dedicated producer. The adapter
stops if it encounters one.

Exit 0 means all selected cases ran and passed. Exit 1 means a failed
build, failed test or incomplete case results. Exit 75 means the adapter
could not start or finish the trial. Only exit 0 continues to the observer.

### Concurrent candidate validation phases

For candidate validation with required proofs (`MW_ENVIRONMENT=candidate`),
the V3 coordinator starts the `Validator` command and the candidate gate
producer (`ScenarioProducer`, including its private checkout and pinned
`e2e:` proof checks) at the same time for the same candidate and joins
their verdicts after both finish, preserving the sequential classification
where the Validator verdict takes precedence:

- Both phases must exit 0 and the producer must write a valid evidence
  receipt for the candidate.
- Any `Validator` error decides the outcome first: exit 1 fails the
  validation (`Outcome=failed`), and exit 75 or any other refusal keeps the
  ordinary infrastructure retry (`Outcome=retry`).
- When the `Validator` passes, exit 1 in the producer or a pinned `e2e:`
  proof or checkout that differs from the approved definition during
  producer preparation fails the validation (`Outcome=failed`), and any
  other producer refusal keeps `Outcome=retry`.
- A producer out-of-memory exit (`82`) never mints a verified Validator OOM
  diagnosis; only a contained `Validator` command exiting `82` records the
  verified OOM line (regardless of the producer's outcome).
- The validation record keeps `Validator command ... · candidate ...`,
  records `Candidate gate producer ... · candidate ...`, and adds one
  `Validation joined ... · candidate ...` line for the combined wall time.

On exit 1 the adapter prints the failed names on stderr, then one line
per case that did not pass. It says `missing evidence` when the trial
returned no result or the case file is absent, `deferred evidence` when
the case was deferred, and `not run` when it never started. An actual
failure says `failed at` with its failing step and the last few output
lines. Each line drops terminal escapes, masks credentials with the
shared redaction rule and is cut to a fixed length. Keep this stderr in
the private producer log. Never publish it.

## Measuring remote E2E placement

The trusted worker counts declared steps from the candidate commit,
including `.d` fragments and folded pins. It assigns larger cases first
to the ready host with the least assigned work. Ties follow declaration
order and then the existing host order by free cores. By default each host runs one
batch in declaration order. Equal costs or an unavailable case estimate
keep round robin. Local-only cases and the trial deadline stay unchanged.

From the repository root, run `node --disable-sigusr1 --import tsx --test tests/v3-candidate-gate.test.ts`
to compare both placements on the same `mainworks.json` core inventory.
The test loads each case with the case loader and totals the steps in
the batches dispatched to two simulated hosts. For the 15 cases in the
#6234 comparison, four `smoke.d` pins append test paths to an existing
command. Counting each pin as a step gave the preliminary 51/83 and
67/67 estimates. The assembled inventory has 130 steps, split 51/79
by round robin and 65/65 by weighted placement. The earlier lanes at
`e73459f13788` took about 150 and 275 seconds. The new wall time remains
unmeasured.

After review and passing gates, an operator must separately package and
activate the [trusted worker](candidate-worker.md), update `worker_sha`
and verify preflight. Merging the change alone leaves the installed worker
unchanged. Compare repeated runs with the same candidate, verified base,
proofs, approved hosts, capacity and image warmth. Record both worker
revisions, the slowest host time, total gate time and any fallback. Check
that every required proof has fresh evidence before comparing timings.

### Optional second lane on one approved host

Keep `MW_CANDIDATE_E2E_LANES` unset or `1` in production. Only the
protected producer may set it to `2` for the installed candidate gate.
Keep exactly one approved alias in `MW_CANDIDATE_HOSTS`. Never repeat
the alias or source either setting from the candidate checkout.

The worker requires its matching helper, a capped compute memory slice,
eight free cores after load and steal, and room for two shards and two
containers within the reported shares. Missing capacity keeps one batch.
The reading reserves nothing. Both requests independently enter the
helper's share and container admission under the same deadline. Each
receives at most half the measured free cores and a private writable copy
of the prepared checkout. Allow disk space for both copies. Host limits
and the shared memory cap stay in force.

Before enabling this in production, preflight the reviewed worker and
matching helper and run isolated comparisons with `1` and `2`. Repeat
on the same worker revision, candidate SHA, verified base, image, host,
proof list and cache warmth. Check every remote and local case, screenshots,
verdicts, fallbacks and removal of both lanes after each run. Record peak
compute-slice memory, memory pressure and OOM events, each lane's preparation
and execution, remote wall time, cleanup and total gate time. Compare elapsed
wall times separately from overlapping lane sums. The 65/65 step estimate
does not establish a speedup. Enable only after reviewing real results.
To reverse, remove the setting or set it to `1` before the next gate.

## Remote Git mirror reuse

The Coordinator passes the configured absolute repository path through
`MW_SCENARIO_REPOSITORY`. Preserve it in the trusted producer. Each approved
worker keeps `v3-<SHA-256 of the path>.git` in the installation's shim home
under `.mainworks/mirrors/`. Shared installations have separate forced
`--home` directories. Keep each installation's SSH key and home separate,
and give unrelated projects distinct canonical paths. Never recycle a path
for another project or take the identity from candidate files or Git remotes.
Without the identity the gate keeps the disposable path-based naming.

The first transfer seeds the mirror. Later transfers exclude the advertised
`refs/mainworks/last` only when the private checkout has that commit.
A missing or unknown prior sends the requested commit's reachable history.
Each run checks out its exact revision in a fresh directory, runs the proofs
and cleans up its directory. Image reuse and case scheduling are independent.

Deploy this change separately to the trusted candidate worker using the
[worker guide](candidate-worker.md). Plan and apply the verified bundle
between runs, update `worker_sha` and run preflight against the producer.
An engine upgrade alone leaves the installed worker unchanged. No additional
host privileges or shim commands are required.

For a read-only inventory, an authorized operator can count bare directories
and record sizes, owners and last refs in each installation's mirror directory.
Compare two successive runs on the same host. Legacy `xxxxxxxx-repo.git`
names alone prove neither ownership nor inactivity. Check active runs and
other callers before any separately approved reclamation. Leave unknown
mirrors and lock files untouched. The builder performs no host cleanup.

## Measuring candidate image reuse

The Coordinator supplies `MW_SCENARIO_REPOSITORY` from its configured
absolute repository path. Keep this variable in the trusted producer.
Run gates sharing a local Linux Docker daemon with the same host image
lock directory and PID namespace. Only the operator should be able to
publish image tags. A candidate that changes `mainworks.trial.Dockerfile`
or lacks the configured identity gets a temporary image.

The key includes that project identity, the inspected donor image ID,
the recipe and a version for the build settings. The audited Go recipe
uses the Git entries for both module files and Docker ignore files.
Other recipes use the full committed tree. Docker builds against a
temporary alias of the donor ID. Only successful builds publish a
`mainworks-trial-repo:v3-…` tag. A hit requires a matching key label.

For a cold run, use a new set of inputs on a disposable trial host.
Validate the same candidate and verified base twice in fresh checkouts.
Compare the producer's private stderr lines `Candidate image built KEY
in Nms` and `Candidate image hit KEY in Nms`. The key should match. The
elapsed time covers waiting for the image lock and local provisioning.
It excludes transfers. Count hits divided by hits plus builds. Record
the host, commits and donor ID alongside both times. Check that changing
a module file or donor ID produces a different key. Keep the same remote
hosts and dependency checks for both runs.

List owned images with
`docker images mainworks-trial-repo --filter label=org.mainworks.cache=v3-candidate-v1`.
A `v3-use-` alias protects each active user through the entire trial.
Cleanup keeps eight idle families plus active users. It removes a stale
alias only after the owner's PID has gone in the same PID namespace.
After an interrupted run, check the next gate cleanup. Investigate
foreign namespaces and failed removals before reclaiming any image.

## Reading the timing diagnostics

After every trial that ran, the adapter prints a few `timings:` lines on
stderr beside the verdict — on success as well as failure. They show
where a long wait went, reusing the trial's own step and wait
measurements:

    timings: total 656.3s = setup 2.1s + wall 651s + cleanup 3.2s, trial 640s
    timings: setup: install 45s, checkout 12s
    timings: image: install: repository image 30s
    timings: selection: selection 2s
    timings: build: build 60s
    timings: shards local 2 shards sum 211s, slowest tests: shard 1 115s; remote 1 shard sum 400s, slowest tests: shard 3 on remote 400s (remote)
    timings: queue/wait local: waiting for a trial container: slots busy 130s (2×)
    timings: queue/wait remote: waiting for a free build machine: merge trials go first 25s
    timings: e2e lane tests: e2e 180s; e2e cases 4 of 5 timed, sum 180s, slowest case #1 60s (remote 1, sum 45s)
    timings: remote e2e selection 1.2s, groups 0.4s; 2 lanes wall 170s over lane sum 330s (lanes overlap; the sum is not elapsed time); preparation sum 95s, slowest lane 2 80s; execution sum 235s, slowest lane 1 150s; missing or failed records 0; remote wait unknown; cleanup 2s
    timings: longest step tests: shard 3 on remote 400s (remote)
    timings: step times sum 1095s over wall 651s (steps may overlap; their sum is not elapsed time)

- `total` measures elapsed time from the start of checkout through the
  end of cleanup, including candidate image releases and verdict handling.
  The breakdown shows pre-trial `setup`, the entire trial call (`wall`)
  and `cleanup`. A comma replaces the equals sign when these parts do
  not account for the entire interval. A pre-dispatch checkout failure
  still has a total, with `wall unknown`. `trial` comes from the returned
  verdict and can exclude retries and teardown.
- `setup` covers checkout and dependency install, `image` the trial
  image preparation including lookup and lock time, `selection` the test selection, `build` the repository
  build, and `shards` the test shards split by where they ran — local
  and remote workers are summed and named apart, a remote step marked
  `(remote)`. The `e2e` count is how many bound cases the trial
  actually timed, with the share that ran on other workers summed
  apart.
- `queue/wait` is time the trial spent waiting instead of executing —
  a trial slot, a trial container, a base build or a free build
  machine — measured by the trial apart from execution steps, split by
  where it waited: `local` waits queue for this machine, `remote`
  waits queue for another worker. A lane with no measured wait says
  `unknown`; the concurrent lanes' waits never close each other — a
  container wait closes only on the launcher's own `starting` line,
  never on a step re-label or shard progress from the lane running
  beside it — and a re-print of a wait with a changed reason keeps the
  one wait's start time, so a wait is reported once with its true
  length. A wait still pending when the attempt times out or throws is
  reported too.
- `longest step` names the one step that took the most time across the
  whole trial. Because the umbrella `tests` (or `tests: e2e`) step
  spans all of its shards and lanes, it is usually the one named here;
  the slow individual shard itself is identified on the `shards` line,
  where the slowest shard per side is named explicitly. Host names,
  paths, endpoints and commands are dropped, wherever in the label
  they appear: a remote step only ever says `on remote`, and a
  `placement` step is counted without its host detail.
- The step sum includes overlapping lanes, enclosing steps and waits
  inside those steps. Shard times include dispatch and preparation.
  Case times are reported separately and are excluded from the step sum.
  Use the local and remote case counts, sums and slowest durations to
  compare workers. Missing, deferred and unexecuted cases remain untimed.
  A missing queue measurement says `unknown`. Subtracting the step sum
  from elapsed time cannot establish how long the gate waited.
- The e2e count names the slowest case only by its one-based position
  in the ordered required E2E proof list, as `slowest case #3`, never
  by a label a worker returned. `(remote case)` marks one that ran on
  another worker.
- `remote e2e` is measured on the coordinator around the real remote
  dispatch. `selection` covers reading hosts, heavy-job slots and the
  hostable split. `groups` covers opening the hosts and placing cases.
  Each lane's `preparation` runs from dispatch to the end of its
  `prepare-run` step, including the bench check and image and commit
  transfer. Its `execution` covers the run and the record fetch.
  `cleanup` closes the remote session. Lanes are numbered by dispatch
  order and never named. `wall` is parallel elapsed time. `lane sum`
  adds overlapping lanes and is not elapsed time. Failed phases are
  counted apart. A lane whose phases were not observed counts under
  `phases unknown`. `missing or failed records` counts cases that came
  back with no record or a host failure and run on this machine. The
  coordinator cannot see a worker's own queue, so `remote wait` always
  says `unknown`. These measurements stay out of the step sum and the
  longest step. `none measured` means no case went to a worker.

Run `node --disable-sigusr1 --import tsx --test tests/v3-candidate-timings.test.ts`
from the repository root for the disposable offline fixture. Its clock
assigns 500 ms to shard 1 and 100 ms to shard 2 on one lane. The report
identifies shard 1 and shows 600 ms for the enclosing tests step.

The same file drives two overlapping lanes through the real remote
session and dispatch with a fixture transport. One lane prepares slowly
and one executes slowly; one record is missing. A second run fails one
lane's preparation and the other's execution, and both runs clean up.

The report never changes a verdict and is written even when the trial
threw. Keep it in the private producer log beside the case diagnostics;
never publish it.

## Verifying the installed producer version

The timing diagnostics describe the code that produced them. Before
trusting them, confirm the installed producer is the release you think
it is: run `mw-candidate-worker preflight --root /opt/mainworks-candidate
--expect "$worker_sha"` as in the candidate worker guide. It exits 0
only when the active worker matches the trusted release record; on a
mismatch it prints one line per problem and the adapter exits 75 before
any trial runs.

Use the worker release SHA from the trusted change record. Include
`--producer /absolute/path/to/producer` to check that the installed
producer actually invokes the active tree. An engine upgrade alone
leaves the worker unchanged.

## When the secret scan blocks the build

The trial runs the pinned `gitleaks --redact` scan over the commits the
candidate adds before it builds and before any scenario starts. A
finding fails the build with the failed name `secret-scan`. The adapter
exits 1 and, after the failed names, prints:

```text
  build: failed at secret-scan, the earliest failing prerequisite
  build: secret-scan finding v3/tests/review-bridge.py:1844:generic-api-key
  build: 16 dependent scenarios did not run because the build stopped first; they are not failures
  e2e:smoke: not run: the build failed at secret-scan first, so the case never started
```

The trial reads the earliest finding's `File`, `StartLine` and `RuleID`
from gitleaks' JSON report in a private temporary file and then deletes
the report. The adapter prints the finding only when the file is a
repository-relative path of at most 160 safe characters without empty,
`.` or `..` segments, the line is a positive number and the rule ID
uses lower-case letters, digits and hyphens. Otherwise it prints
`location not reported`, plus `build: secret-scan rule RULE` when only
the rule is safe. It never prints the matched value, finding text,
fingerprints, commits, authors or the report. On a remote-shard trial the remote scan names no
finding, so the same scan runs once more locally with the private
report to name the earliest finding; a re-scan that reaches no finding
keeps the same verdict with `location not reported`. A case with its
own result keeps its own line, so an independent scenario failure still
says `failed at`. A build that fails another way names its first failed
name in the same way.

When the scanner itself is unavailable, the trial reaches no verdict.
The adapter prints `Candidate gate stopped: build: secret-scan scanner
unavailable` and exits 75 as before, so V3 retries instead of failing
the change.

A Builder returning to rework reads this ahead of the private
diagnostics:

- `Diagnosis: secret scan failure` with category `product failure`, or
  `secret scanner unavailable` with category `infrastructure`. A host
  fault in the same log keeps the infrastructure diagnosis.
- `Blocked at: build secret-scan, the earliest failing prerequisite`.
- `Finding: FILE:LINE:RULE`, validated again by the V3 engine, or
  `location not reported`.
- `Dependent scenarios: did not run`.

The excerpt below it withholds the scanner's `Finding`, `Secret`,
`Match`, `Fingerprint`, `Commit`, `Author`, `Email`, `Message`, `Date`,
`Description` and `Tags` fields with the continuation lines of a
multi-line value, a `Line` that is not a line number, and the JSON
`Line`, `Description` and `Tags` values. The dashboard shows only a
fixed sentence without file, line or rule. None of this changes a
verdict.

Troubleshooting:

- **Finding.** Remove the flagged value. For a test fixture, build the
  value at run time instead of writing a literal. Add no scanner
  exemption or ignore entry, and keep the scan scope.
- **Scanner unavailable.** Restore the pinned scanner or its download on
  the trial host. The change was not scanned.
- **`location not reported`.** The installed trial predates the JSON
  report or the finding named an unsafe path. Reproduce offline on the
  trial host with the pinned `gitleaks git --redact` against a private
  checkout of the candidate, and keep its report private.

Fresh and upgraded installations behave the same. An engine upgraded
before the installed Mainworks release still reads the older gate line
`Candidate gate failed build secret-scan` and reports the blocked
prerequisite with `location not reported`. An upgraded release adds the
finding line. Check both from the repository root with
`node --disable-sigusr1 --import tsx --test tests/v3-candidate-gate.test.ts` and from
`v3/` with `go test ./internal/diagnose ./internal/runner -run 'SecretScan|Scrub'`.

Shared verification (`v3/scripts/verify-v3`) runs the focused secret-scan
cases with TAP output, so each case is named in the receipt, and exits 75
when the repository's `node_modules/tsx` is missing. It then sets
`MW_REQUIRE_NODE_TESTS=1` and `MW_NODE_MODULES` for the runner package, so
`TestSecretScanCandidateGate`, which carries the real gate's output to the
Builder, the Lead and the dashboard sentence, fails instead of skipping
when it cannot run. Outside shared verification it still skips without
node or tsx; point `MW_NODE_MODULES` or `NODE_PATH` at a `node_modules`
directory that holds `tsx` to run it from a checkout copy.
