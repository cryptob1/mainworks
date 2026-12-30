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
order and then the existing host order by free cores. Each host runs one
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
