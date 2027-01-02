# Example interactive QA scenarios

[mainworks.json](mainworks.json) is the published scenario map that
[docs/qa.md](../../docs/qa.md) describes under "Scenario files". It maps
dashboard code to selectable scenarios, and each scenario names one fixture
from [fixtures/](fixtures/) and the start path on the isolated preview.
The example carries no list of work items: a scenario is chosen from the
files the candidate changes, with declared title keywords as the fallback,
and the `product-guide` scenario reaches `/product/guide`, whose repository
data the shipped preview always provides.

## Fixtures

| Fixture | Queue | Work items |
| --- | --- | --- |
| `mainworks-mixed` | Mixed Product features, work at several stages | 3 |
| `mainworks-queued` | Busy delivery queue, four busy lanes | 63: 4 validating, 59 waiting |
| `mainworks-queued-single` | Honest single-lane queue | 63: 1 validating, 62 waiting |

The queued fixtures are recorded, never hand-written.
[generate-queued.sh](generate-queued.sh) reproduces the #6085 diagnostic with
the real CLI: it builds `mw`, starts a disposable Git repository and a
disposable PostgreSQL cluster, creates 63 distinct synthetic changes with
`mw add` and advances each with `mw step`, then starts an eight-worker
`mw loop` that fills LANES ordered lanes with a QA stage that waits on a
sentinel file, and starts a `mw serve` Coordinator. The loop walks the first
items through verifying and review into the held QA stage until every lane is
busy, then idles until shutdown. The script records the work snapshot, the
queue reasons and `/api/settings` exactly as the Coordinator reports them.
The project is created with `TestLanes` equal to LANES, because the runner's
default of two ordered lanes cannot carry four concurrent candidates, and
manual `mw step` chains would stall on the ordered gate — the loop is the
only dispatcher, exactly as in the diagnostic. With four busy lanes, four
items validate at once while 59 wait; with one lane, one item validates and
62 wait. At this revision the concurrent validations come from the loop
workers filling the ordered lanes, because `MW_TEST_SLOTS` is the per-host
Test Runner capacity — it does not widen the queue. Do not read the recorded
`settings.test_slots` as the count that produced the queue; the fixtures'
`diagnostic.concurrent_lanes` is. Because the wait is a real lane hold, every
waiting item carries `reason: "lane"` with the validating blocker and its
stage — the explanation the ledger itself computes — so browser QA exercises
the message the product actually shows.

Each committed fixture records in its `revision` field the revision it was
recorded on, at generation time, through `MW_REVISION`. The script refuses to
record without it. A commit cannot contain its own hash, so the committed
examples are historical samples: `node v3/tests/qa-interactive-wrapper.cjs`
checks their provenance (a valid 40-hex recording revision, shared by both
examples) and their recorded content, never an equality with the revision
under test. The exact candidate identity is asserted against fresh output:
`node v3/tests/qa-scenarios-generate.cjs` runs the generator on this checkout
with `MW_REVISION` and rejects a fresh recording that carries any other valid
40-hex revision (a negative test proves the check fires). For browser QA of an
assigned candidate, generate fresh fixtures and render those.

Cleanup does not rest on a claim: each long-running child (the loop, the
Coordinator) is launched in its own session and process group with `setsid`
when the kernel grants one, the launch checks the assignment (with retries,
so a read cannot race the child's exec), and the EXIT trap re-reads the live
process group before killing: the whole group when the child leads one,
otherwise the child and every descendant found under /proc. The trap also
releases the sentinel and stops the cluster, on success, timeout, failure
and signal. A missing group grant never blocks the recording or weakens the
cleanup; it only changes the kill strategy.
`node v3/tests/qa-scenarios-generate.cjs` executes the script on this
checkout for both lane counts and proves, on real children, that all four
exit paths leave no `mw`, adapter or cluster process behind: a complete
run, a SIGTERM during the active slow QA, the script's own lane-wait
deadline (forced short through `MW_TEST_LANE_WAIT_SECS` so the script
exits 1 through its EXIT trap), and the test's own harness timeout, which
delivers TERM to the whole process group and escalates to SIGKILL only
when a delivered TERM provably failed — never unconditionally. The fresh
fixtures reproduce the 4 validating / 59 waiting and 1 / 62 counts. The
script never touches a live repository, a copied
database or operator credentials, and it refuses to record without
`MW_REVISION`, so each fixture evidences the revision it was recorded on.
Network isolation is enforced at the outer sandbox boundary — the script
makes no network calls except to its own loopback Coordinator, and a
reproducibility run in an unsharing sandbox (for example
`bwrap --unshare-all`) proves the offline behavior. Run it
yourself to reproduce the counts; screenshots only ever render the
recorded state.

## Reusable setup

1. **Wrap.** Run the scenario selection through
   [qa-interactive-wrapper.cjs](../qa-interactive-wrapper.cjs) with
   `--scenarios` and `--fixtures`, never with a model that reads the
   candidate. Install copies outside the repository, owned by the runner.
2. **Launcher.** Your preview launcher reads `MW_QA_SCENARIO`,
   `MW_QA_FIXTURE` and `MW_QA_FIXTURE_DIR`, seeds a fresh disposable Git
   repository and PostgreSQL ledger from the fixture and prints the preview
   origin on stdout. It holds no operator credentials. When it does not
   provide the requested fixture it exits with code 78.
3. **Keep the queue busy.** Seed the running validation items with leases
   that outlast the whole run (the browser check uses 15 minutes) at
   launch, and advance no ledger state while the browser inspects, so the
   busy state stays inspectable during every browser action. A lease that
   expires mid-run flips the Validation station from running back to
   waiting.
4. **Isolate.** The launcher must sandbox the candidate checkout: no live
   repository, no copied database, no account or deployment credentials.
   Network isolation belongs at the sandbox boundary around the whole run,
   not inside the browser process.

## Readiness checklist

- `mw qa-setup` passes for the project and reports the wrapper and archive.
- The installed wrapper supports `--scenarios`/`--fixtures`; compare your
  copy with the release, as docs/qa.md under "Upgrade" requires.
- The revision reported by `/api/version` equals `MW_REVISION` before and
  after the run.
- `node v3/tests/qa-interactive-wrapper.cjs` passes — it checks the queued
  fixtures' provenance and recorded content, while the exact `MW_REVISION`
  identity is asserted on the generator's fresh recordings — and with
  `CHROMIUM=/usr/bin/chromium`
  `node v3/tests/qa-scenarios-queued.cjs` renders both queued fixtures at
  desktop and phone widths.
- `node v3/tests/qa-scenarios-generate.cjs` re-runs the generator on this
  checkout and confirms the recorded counts and child cleanup on success,
  on the script's own deadline, on SIGTERM and on the harness timeout.

## Older installations

Scenarios are an addition, not a change of contract. A wrapper started with
`--path` keeps its behavior, and projects without a scenario file keep theirs.
The wrapper checks the scenario file, the selection and the fixture directory
before it starts the cleanup guard, the preview, the browser or a model, so an
unsupported or unknown scenario is a blocked verdict that costs no model call.
A launcher that predates scenarios ignores `MW_QA_FIXTURE*` and keeps its
origin-based behavior, so it still works unchanged. To adopt the queued
fixtures, first update the launcher to honour `MW_QA_FIXTURE_DIR` and exit 78
when it cannot provide the fixture, then install the file and fixtures.
