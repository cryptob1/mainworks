# Early review

Early review starts the independent Code Reviewer on the exact prepared
candidate at the same time as the Test Runner, instead of after the test
verdict. It exists for projects whose tests run much longer than the review:
the reviewer's minutes overlap the test run instead of appending to it, so a
rejection found by reading the source no longer discards a finished test run
and every queued item behind it keeps moving.

The option is **off by default** and reversible. Nothing changes for
projects that do not set it.

## What changes

With `EarlyReview` set in the project file:

- Once the Test Runner has prepared the exact candidate (the same published
  candidate the ordered queue already records), a worker that finds nothing
  else to dispatch starts one early review on that candidate while its test
  runs. The review is a full independent Code Reviewer assignment: same
  executable, same isolation, same reviewer contract, no test report
  attached, because no test result exists yet.
- **A rejection that names a source defect** returns the item to its Builder
  at once with the finding, on the same terms as a review stage rejection:
  one charged failure, the review gate hold, the rejection record for the
  Builder's next attempt. The item's test run is cancelled immediately (the
  ledger releases the test lease, which the runner's lease watcher already
  polls) and the candidate's lane frees for the next item.
- **An approval is bound to that exact candidate and base.** It counts only
  once the required Test Runner result for the same candidate has passed;
  the ledger then advances the item straight to candidate validation without
  a second review run. The verdict stays in the event history keyed by the
  candidate. Nothing is reused across candidates: a re-prepared candidate
  (base moved, rebuilt commit) invalidates any pending approval.
- **If the reviewer asks for the test evidence** — it exits 85 instead of
  approving — the candidate keeps today's order: no approval is recorded,
  and the review runs again after the test with the test report attached,
  exactly as before. The early review runs with `MW_EARLY_REVIEW=1` and no
  `MW_TEST_REPORT`, and the shipped `scripts/review-launcher` ends an early
  approval with exit 85 for exactly this purpose. Projects with their own
  launcher opt in to the same contract; see the exit 85 section in
  [operations](operations.md). Without it, a launcher must not forward an
  empty report: an early review receives no report at all, and a launcher
  that treats its absence as a fault only burns the ordinary retry limit.
- Reviewer faults, launch failures and lease expiry record no verdict.
  Another reviewer attempt can start; after three attempts on one candidate
  the early review gives up and that candidate keeps today's order.

## What does not change

Reviewer independence, account separation (a reviewer is never one of the
item's Builders), isolation, test slot and lane rules, evidence rules,
failure counting and manual recovery are unchanged. The early review grants
no new approval authority: without a passed test of the same candidate the
item cannot advance past verification. No evidence is reused across
candidates. The feature adds no blocking I/O inside a ledger transaction
beyond the existing claim and finish paths.

With the option off, or for items that never get an early review, the
factory behaves exactly as before: the review starts after the Test Runner
passed, with the test report attached.

## Opt in

Set `EarlyReview` to `true` in the operator-owned project file:

```json
{ "EarlyReview": true, "...": "existing settings unchanged" }
```

`EarlyReview` is part of the project policy, like `TestLanes` and the other
gate settings. On a fresh installation, set it in the project file before
binding. On a live project, ordinary policy changes are refused while work
is unfinished, so use the transactional extension command instead - it
changes nothing else and records the change in the policy history:

```sh
MW_PROJECT=project.json MW_DATABASE_URL=... mw extend-early-review project-early.json
```

`project-early.json` is the bound project with only `EarlyReview` changed.
The project must be paused with nothing assigned (`mw pause`, then `mw state`
shows nothing active); queued and unfinished items keep their state and the
swap is atomic. It is reversible: run the same command with `EarlyReview`
set to `false` (or removed) in the new file and the factory returns to
today's order. A running `mw loop` picks the setting up when the coordinator
processes restart.

### Approved legacy isolated projects

On a project that runs under the approved legacy isolated Test Runner policy
([migration-checks](migration-checks.md#existing-binding-with-unfinished-work)),
`EarlyReview` is part of the pinned policy digest, so opting in changes the
digest and the proposed policy is not yet approved. Like `extend-suites`,
`extend-early-review` accepts an explicit, operator-supplied approval of the
proposed policy, named by its full digest. Nothing broader is accepted: the
project must still be paused with nothing assigned, the current bound digest
must match `MW_LEGACY_ISOLATED_POLICY`, the proposed file may differ only in
`EarlyReview`, and any changed Test Runner, MigrationSandbox, check, gate or
account setting is refused.

Environment values, in order (the same shape rolls the option back with
`EarlyReview: false`, where the "proposed" digest is the previous one):

1. While paused, keep the trusted environment of the Coordinator, dashboard
   and operator CLI unchanged: `MW_LEGACY_ISOLATED_POLICY` stays at the
   current bound digest (and `MW_LEGACY_TEST_PROGRESS_POLICY`, if used, stays
   equal to it).
2. Run the command once with both approvals, command-scoped, plus the usual
   `MW_PROJECT` and `MW_DATABASE_URL`:

   ```sh
   MW_PROJECT=project.json MW_DATABASE_URL=... \
   MW_LEGACY_ISOLATED_POLICY=<current digest> \
   MW_LEGACY_ISOLATED_NEXT_POLICY=<proposed digest> \
   mw extend-early-review project-early.json
   ```

3. Before restarting, update the same trusted environment to the new
   runtime pin: set `MW_LEGACY_ISOLATED_POLICY` to the proposed digest,
   remove `MW_LEGACY_ISOLATED_NEXT_POLICY` (it exists only for the command),
   and set `MW_LEGACY_TEST_PROGRESS_POLICY`, if used, to the new digest.
4. Point `MW_PROJECT` at `project-early.json` for every `mw` process and
   restart the Coordinator, dashboard and operator CLI. A missing, stale or
   wrong pin stops the swap or the startup; never reuse the previous digest
   for the extended policy.

Early reviews are dispatched by workers that find nothing else to do, so a
busy factory keeps tests first; idle capacity reviews prepared candidates.

## Pause and policy swaps

An operator pause (`mw pause`) stops early review dispatch like every other
assignment: a paused project never claims an early reviewer, so no review
verdict (and no rejection) can land while the project is paused. Conversely,
a live early review lease counts as an active assignment: `mw state`-style
idle checks (`PausedIdle`) and the transactional policy swaps
(`extend-early-review` and every other `extend-*` command) refuse while an
early Code Reviewer process is still running, exactly as for a running Test
Runner. Let the review finish (or wait for its lease to expire) before
swapping the policy.

## Measure

The ledger records per item, visible in `mw state` output and the work
record:

- `early_saved_seconds` — Test Runner minutes saved: for a candidate
  whose early rejection cancelled the run, the estimated remaining Test
  Runner runtime the rejection avoided, recorded per item. The runtime
  estimate comes from the item's own recorded last test duration
  (`last_test_seconds`, the observed runtime of its most recent completed
  Test Runner attempt) when it has one; on a candidate's first test run
  it comes from the recent recorded Test Runner durations of the project
  (the average of the ten most recently recorded items). The saved value
  is that estimate minus the seconds the cancelled run had already
  spent, floored at zero and bounded above by the unexpired test lease.
  Each rejection event records which source produced the estimate. When
  the project has no recorded test duration at all, the value is the
  unexpired lease remainder — a command timeout ceiling (roughly
  `Seconds` plus watchdog padding) and therefore only an explicit upper
  bound: the event says so, and those items should be read as bounds,
  not measurements. A consumed approval records no saved test minutes:
  its test ran to the end, so nothing was avoided.
- `early_wasted_seconds` — review minutes spent on candidates whose test
  then failed: an early approval (or evidence request) followed by a real
  test failure moves the reviewer's spent minutes here. A candidate whose
  early rejection cancelled the test is not waste; its review minutes are
  not counted, and the saved test minutes above carry the gain instead.

The event history records every early review attempt (`early-review-N`,
`early-approved`, `early-deferred`, `early-skipped`, `early-review-wait`,
fault events) with the
reviewer's finding, so the rejection quality can be compared against review
stage rejections for the same project. Compare the sum of saved minutes
against wasted minutes and the review stage's rejection rate before keeping
the option on. A brief reviewer-pool shortage never spends the attempt
bound: an inconclusive dispatch (no eligible reviewer account, role lookup
failure) releases the claim, records one `early-review-wait` event per
distinct reason, and defers the next dispatch by a backoff instead of
retrying on every idle poll.

## Roll back

Run `mw extend-early-review` with `EarlyReview` set to `false` in the new
project file (the project stays paused through the swap, like opting in)
and restart the coordinator processes. Items keep their recorded state; a
pending approval for a candidate whose test has not finished is dropped by
the normal candidate invalidation rules and those items complete through
the ordinary review stage. The per-item saved and wasted minutes stay in
the history.
