# Ordered merge queue

Mainworks can test two candidates at once by default. The second includes the first change, so it can start testing before the first finishes. If the first change fails, Mainworks rebuilds the second on the corrected base and runs its checks again. Only one merge updates main at a time.

If a check fails while the change directly underneath it is still in testing, Mainworks retries the submission on its own once the changes underneath have passed testing or left the queue. Other work can start in the meantime. The retry can start before review or merge.

## Settings

| Field | Meaning |
| --- | --- |
| `TestLanes` | Maximum number of concurrent candidates from testing through approval. The default is 2. Set 1 for serial execution or up to 16 for more parallel work. |

Omitting `TestLanes` keeps the existing policy key on upgrade. Explicit changes are policy changes. For a capacity-only change, pause dispatch, wait for current assignments to finish, then run `mw extend-testlanes NEW_PROJECT.json` and switch to the new file before resuming. The command never unpauses, accepts a file that changes nothing but `TestLanes`, and refuses to lower the count while items still wait for or run speculative tests; once nothing is pending, the same command with the lower count rolls the raise back and both keys land in `mw3_policy_history`. Both `loop` and `drain` start ten workers by default, or one per lane if you configure more than ten lanes. A drain exits once all its workers are idle. An explicit `mw loop -workers 1` still runs one assignment at a time. Test machines and eligible review accounts also limit concurrency.

## Optional limit behind unreviewed candidates

The limit is off by default. To try it, set `MW_LIMIT_UNREVIEWED=1` in the
trusted Coordinator environment for every `mw loop` and `mw drain`. Use the
same environment for `mw state`, `mw serve` and `mw operator` so their queue
diagnostics agree. Restart long-running processes. Unset the variable and
restart them to reverse the change. No schema or policy update is needed.

With four or more lanes, a lead and two followers can verify together.
The fourth waits if its three nearest exact predecessors are still testing
or awaiting review. A shared candidate counts once until every active member
clears review. A retained reviewer wait counts. `mw state` reports
`unreviewed` and identifies a pending member of the oldest of those three.
Review progress or a lost predecessor changes the next admission decision.
Builders, later gates, manual steps and stricter recovery rules keep their
existing behavior. Clean runs can lose overlap and defects can surface later.

### Pilot: count through reviewed candidates

The limit above stops counting at the first candidate that has cleared
review, even when it still depends on an older candidate in review. On
December 29 the rejection of #6290 after 58 minutes invalidated #6318, #6317
and #6319 (approved) and #6275 (in review). To trial a bound that counts
through those reviewed gaps, set `MW_LIMIT_UNREVIEWED=gaps` instead of `1`
for the same processes and restart them. It needs four or more lanes, like
the limit. The default and `MW_LIMIT_UNREVIEWED=1` behave exactly as before.

- From the candidate the next entrant would build on, the walk follows exact
  predecessor and candidate links to strictly lower lanes. A detached,
  mismatched, parked, held or out-of-order link ends the walk.
- New automatic verification waits while any ancestor in the walk that is
  still testing or awaiting review already has two later candidates above
  it, in any stage. Reviewed and approved candidates no longer end the count.
- A shared candidate counts once and stays pending until every active member
  clears review. A retained reviewer wait counts.
- `mw state` reports `unreviewed` and names a pending member of the oldest
  such ancestor, which can be older than the three nearest candidates.
- Builders, reviews, validations, publication, manual steps, repairs and
  stricter waits are unchanged. Checks already running are never stopped and
  every rebuilt candidate is checked again from the Test Runner.

`TestUnreviewedPilotReviewedGap` replays six submissions on ten lanes on
disposable PostgreSQL: the lead stays in review while two followers pass
review and validation, then the lead passes or is rejected. The default and
the limit start four checks and lose three on rejection; the pilot starts
three and loses two, and on a pass starts the fourth one review later.
`TestUnreviewedComparison` runs the shared, split and retained-review trials
in all three modes, and `TestUnreviewedPilotBreaks` checks link breaks,
manual entry and both switches:
`MW_REQUIRE_DATABASE_TESTS=1 go test -count=1 -v ./internal/ledger -run Unreviewed`.

Adoption: run the pilot for at least two weeks on one project with the same
lane count and reviewer capacity as the baseline period. Rollback: set
`MW_LIMIT_UNREVIEWED=1` or unset it and restart the same processes. Nothing
is stored, so no schema, policy or work needs changing. Nothing rolls out
automatically and no gate is weakened. Compare these for project `$1` before
and after; keep the pilot only if fewer rechecks justify the latency and the
later first failures.

```sql
-- Throughput and latency: Live items per day, creation to passed live check.
WITH done AS (
 SELECT e.work_id,
  max(e.at) FILTER (WHERE e.actor='Validator' AND e.action='passed' AND e.stage='live') AS live,
  min(e.at) FILTER (WHERE e.action='created') AS created
 FROM mw3_events e JOIN mw3_work w ON w.id=e.work_id
 WHERE w.project=$1 AND w.body->>'stage'='live' GROUP BY e.work_id)
SELECT date_trunc('day',live) AS day, count(*),
 percentile_cont(0.5) WITHIN GROUP (ORDER BY live-created) AS p50,
 percentile_cont(0.95) WITHIN GROUP (ORDER BY live-created) AS p95
FROM done WHERE live>now()-interval '14 days' GROUP BY 1 ORDER BY 1;
-- Rechecks: started Test Runner checks and lost followers per day.
SELECT date_trunc('day',e.at) AS day,
 count(*) FILTER (WHERE e.actor='Test Runner' AND e.action IN ('assigned','recovered')) AS checks,
 count(*) FILTER (WHERE e.action='requeued' AND e.detail LIKE 'Expected predecessor work % did not land%') AS lost
FROM mw3_events e JOIN mw3_work w ON w.id=e.work_id
WHERE w.project=$1 AND e.at>now()-interval '14 days' GROUP BY 1 ORDER BY 1;
-- Delayed discovery: each review failure, from the item's last test start.
SELECT e.work_id, e.at,
 e.at-(SELECT max(t.at) FROM mw3_events t WHERE t.work_id=e.work_id AND t.actor='Test Runner' AND t.action IN ('assigned','recovered') AND t.at<e.at) AS discovery
FROM mw3_events e JOIN mw3_work w ON w.id=e.work_id
WHERE w.project=$1 AND e.action='failed' AND e.actor='Code Reviewer'
 AND e.at>now()-interval '14 days' ORDER BY e.at;
```

## Optional hold after a shared review rejection

This Mainworks-only trial is off by default. Set `MW_HOLD_SHARED_REVIEW=1`
in the trusted environment of each Mainworks Coordinator that finishes
reviews, including `mw loop` and `mw drain`, and restart long-running
processes. To roll back, unset the variable and restart those processes.
Both changes apply to future verdicts. Existing recorded gates clear normally.
No schema or project policy change is needed.

A shared review rejection still isolates every member without charging a
failure. Only the member whose review failed gets a review gate. Siblings
keep their normal queue eligibility. Once that member starts its individual
verification, automatic tests that would build on it wait through review.
A pass lets them use its candidate. A rejection sends it to rework and they
use the surviving predecessor or main. A stalled reviewer still releases
the lane. Stronger validation holds and all required checks remain in force.

Of 31 flagged submissions, 28 failed review again individually. The second
rejection of #6367 cost #6366 and #6368 downstream attempts. Waiting can
save those attempts, but delays feedback when the isolated submission passes.
The hold applies regardless of changed paths or `MW_COSTLY_TEST_PATH`.

## Optional wait before a costly dependent test

The pilot is off by default. Set `MW_COSTLY_TEST_PATH=expensive/checks`
in the trusted Coordinator environment for one project and restart its
workers and state readers. Choose a literal repository-relative file or
directory. The example is illustrative. No project policy change is needed.
Unset the variable and restart those processes to roll back immediately.
Existing wait markers then have no effect.

With multiple lanes, the Coordinator compares the actual integrated candidate
with its speculative base in Git. Any matching change, including a deletion
or either end of a rename, qualifies. An unreadable diff falls back to normal
verification. The Coordinator follows exact queue links through intervening
cheap changes to a shared candidate still verifying. It releases the costly
assignment before publishing its candidate or starting the command. The
submission keeps its queue age and place. `mw state` reports `costly-shared`
and the verifying work ID. Completion or a changed chain releases the wait.
The next assignment prepares a fresh candidate and runs every required gate.
Waiting consumes no retry, defect, host slot or verification verdict.

This can save discarded test minutes after a split. Clean submissions can
finish later and defects can surface later. Compare delivery latency, time
to first failure and discarded command minutes per Live item before retaining
the setting. From `v3`, run `MW_REQUIRE_DATABASE_TESTS=1 go test -count=1 -v ./internal/runner -run TestCostlySharedComparison`
on disposable PostgreSQL and Git. The ten-item trials expect nine launches
on clean runs and 13 after a split with the pilot off, 11 with the first
follower costly and 12 with the second costly.

### Experiment with costly checks behind pending review

This separate experiment is off by default. In the trusted Coordinator
environment for one project, set `MW_COSTLY_REVIEW_PATHS='["expensive/checks","tools/full-check.ts"]'`.
Use a nonempty JSON array of literal repository-relative files or directories.
Commas inside names are literal. A directory matches its descendants at slash
boundaries. Restart every loop, drain and state or dashboard reader with the
same setting. No installation, policy change or schema migration is needed.
`MW_COSTLY_TEST_PATH` still takes one literal path and waits only for shared
verification. Both settings can coexist.

With multiple lanes, a matching integrated diff waits before publication if
any exact predecessor is verifying or awaiting independent review, including
a singleton or a pending member of a partly reviewed group. The walk crosses
reviewed and approved candidates. `mw state` reports `costly-review` with
the pending work ID and stage. The assignment is released, preserving queue
age. Unchanged polls do not reclaim it. A changed chain, stage, epoch or path
set prompts a fresh decision. Retained reviewer waits follow the existing
stall release. Cheap checks keep ordinary admission and ordering, including
the place of an earlier waiting submission. Manual recovery bypasses this
experiment. Every candidate still needs its own checks and evidence.

From `v3`, run `MW_REQUIRE_DATABASE_TESTS=1 go test -count=1 -v ./internal/ledger ./internal/runner -run Costly`
with disposable PostgreSQL and Git. The three-item comparison expects three
launches on clean runs in all modes. Rejection costs five launches with the
experiment off or shared-only and four with it on. A real follower defect
surfaces one predecessor review later with the experiment on.

Compare equal periods at similar lane, slot and reviewer capacity. Count
actual command launches once per attempt, including interrupted executions.
Join runner timing logs to candidate revisions and predecessor invalidations
to total discarded execution minutes per Live item. Exclude prelaunch cost
waits and slot waits. Track submission-to-first-confirmed-failure time,
queue delay, p95 delivery latency and Live items per hour alongside savings.
To roll back, unset `MW_COSTLY_REVIEW_PATHS` and restart the same processes.
Old review markers immediately become inert. Leave the original shared
setting unchanged to retain its behavior.

## How the queue works

- Entry is ordered. A queued item enters only while the pipeline has spare capacity and no earlier queued item (by priority, then age) is waiting. Solo work, dependencies, holds, attention and retry backoff gate entry exactly as before.
- Each candidate starts from the exact commit proposed by the previous lane. Publishing that proposal to the queue lets the next test start. It grants no approval. If the predecessor merges unchanged, its successor keeps its test and review results.
- If a direct push changes main, the conflict scan checks whether the first candidate and main have diverged. If they have and other work depends on that candidate, it releases obsolete checks and tests the saved submissions again. A merge already in progress finishes its own revision check.
- One ordered merge writer. An approved item never publishes while an earlier lane member is still in the pipeline, and only one approved item holds the publication lease at a time. Publication keeps the exact-base compare-and-swap, so a stale approval can never advance main.
- Invalidation without blame. When an unpublished predecessor fails, is cancelled, conflicts, moves base or an outside push diverges main, every descendant bound to its expected candidate is requeued once for verification on the new base. The requeue releases leases and reservations, never charges a defect, and the rebuilt candidates are rechecked from the Test Runner. The requeue events are recorded after the causal outcome, with fresh transactional timestamps.
- Proofs stay bound to their exact revision. Another revision's evidence is never reused, isolation and live checks always run, and no lane exceeds the configured capacity.
- Bounded speculation behind an unstable change. When an individual change fails review or validation, or its failed test invalidates a follower, Mainworks records the furthest failed gate (validation, then review, then testing). A test failure with no follower adds no wait. Once the Builder resubmits and the change re-enters verification, queued work waits—from candidate preparation through testing, review and validation—instead of building on it or joining a shared batch while it is in flight, until it passes that recorded gate or leaves the queue (parked, held, requeued or merged). Unstable items also stay out of shared batches until they clear their failed gate. A change that keeps failing the same gate therefore drops its later candidates at most once per failure streak instead of on every attempt. Clean work keeps full parallelism, and Builders, other reviews and validations, reserved retests, lane and batch rules and explicit `mw step` are unchanged. Every candidate still gets its own fresh test, review and validation, and every invalidation still happens. `mw state` explains the wait with reason `unstable`, naming the change and the stage it is in (`verifying`, `review` or `validation`). A failed shared candidate follows the batch rules below instead. Tradeoff: after such a failure, later work can start up to one verification, review or validation later. `TestUnstableVerificationWithDiscardedFollowers`, `TestUnstablePredecessorRepeatedReviewFailure`, `TestUnstablePredecessorRepeatedValidationFailure`, `TestUnstablePredecessorValidationThenReviewPreservesGate`, `TestUnstablePredecessorBatchAdmission` and `TestCleanParallelTrainUnbounded` in `internal/ledger` check this on disposable PostgreSQL and log requeues before and after: `go test ./internal/ledger -run 'Unstable|CleanParallel' -v`.

With adaptive batching, a group shares one lane. Two groups can test at the same time. A failed combined test sends its members through individual tests and requeues any later candidates that included the failed group.

If a change conflicts while Mainworks assembles a batch, it goes back to the queue for a separate test. The compatible changes start testing together. The next lane can start as soon as their combined commit is ready.

When an individual test fails while the change directly beneath it is still testing, Mainworks saves the failed result and waits for that earlier change to merge or leave the queue. The same submission must pass a fresh test before review. A failure on main counts against the submission as usual.

### Repeated test failures

When a change fails its own individual test a second time (two charged failures), its next repaired attempt keeps queued work waiting until it passes independent review, even when its test passes. The hold reuses the recorded failed gate described above, raised to review, and a recorded validation hold stays in place. It also covers a retest of the same saved submission, for example after main moved. Shared-candidate isolation, a failure deferred while the change underneath was still testing, retries, infrastructure faults and stale bases never count as failures here. A single test failure keeps the earlier behavior, and clean work keeps full parallelism. `mw state` explains the wait with reason `unstable` and stage `verifying` or `review`. Risk: after a repeated test failure, later work can start up to one review later. In return a rejected review of that repair discards no follower, where previously it requeued every candidate built on it (on December 29 one such rejection requeued five entries, including an approved one). `TestRepeatVerificationFailureThenReviewRejectionLosesNoFollower`, `TestRepeatVerificationFailureReleasesOnReviewPass`, `TestRepeatVerificationFailureHoldSurvivesSavedHeadRetest`, `TestRepeatVerificationFailureKeepsValidationHold` and `TestSingleVerificationFailureKeepsCleanThroughput` in `internal/ledger` check this on disposable PostgreSQL: `go test ./internal/ledger -run 'RepeatVerification|SingleVerification|Unstable|CleanParallel' -v`.

Rollback metric: compare two weeks before and after the upgrade for project `$1`. If requeues behind a predecessor that did not land do not fall while review waits grow, revert this change; it adds no gate, budget or setting to undo.

```sql
-- Followers requeued behind a predecessor that did not land, per day.
SELECT date_trunc('day',e.at) AS day, count(*)
FROM mw3_events e JOIN mw3_work w ON w.id=e.work_id
WHERE w.project=$1 AND e.action='requeued' AND e.detail LIKE 'Expected predecessor work % did not land%'
 AND e.at>now()-interval '14 days' GROUP BY 1 ORDER BY 1;
-- Review wait: each passed test to the next Code Reviewer verdict on the same item.
SELECT e.work_id, e.at,
 (SELECT min(r.at) FROM mw3_events r WHERE r.work_id=e.work_id AND r.actor='Code Reviewer' AND r.action IN ('passed','failed') AND r.at>e.at)-e.at AS review_wait
FROM mw3_events e JOIN mw3_work w ON w.id=e.work_id
WHERE w.project=$1 AND e.actor='Test Runner' AND e.action='passed' AND e.stage='review' AND e.at>now()-interval '14 days';
```

## Merge and deployment order

With two or more test lanes, the merge writer can advance main while an earlier revision deploys or runs live checks. Only one writer updates main at a time. The Deployer installs one revision at a time in merge order. A higher priority or a retry cannot move a later revision ahead of an earlier release.

For example, change A has merged and is deploying. Change B passed its checks on top of A. The writer can merge B now. In [Factory → Delivery](factory.md#reading-the-stages), B moves from **Approved** to **Merged**. It waits there while the live checks for A run. Once A passes, B can deploy. B still needs its own live check before it counts as **Live**.

Setting `TestLanes` to 1 keeps merges, deployments and live checks in sequence.

## Check parallel operation

Run `python3 benchmarks/parallel_upgrade.py OLD_MW NEW_MW` with a disposable test database to check upgrades, fresh projects, serial mode, overlapping batches and recovery after a failed batch. The adaptive trials use batches of two and four. Each trial queues two full batches plus one item and checks that the two batches can test concurrently. When the first batch fails, the next batch must requeue without charging its builders for the failure.

To check arrivals during a running test, use `python3 benchmarks/parallel_upgrade.py OLD_MW NEW_MW --growth`. The old binary queues five changes. The upgraded loop starts testing and accepts three more through `mw add` before the first test can finish. The trial requires two simultaneous tests, eight distinct changes reaching Live in eight attempts, no invalidations, and a served revision matching main.

The last trial makes the first reviewer retry once. During the one-minute wait, the next change can earn approval but cannot publish. All five changes must reach Live after exactly five test runs with no requeues.

## Measured 63-waiting scenario

`TestOrderedQueueSixtyThreeWaiting` in `internal/runner` drains 63 queued items on real disposable PostgreSQL and Git with scripted adapters (0.4s test, 0.3s validation, 0.3s review, 0.1s live). It takes minutes, so it is gated: run it explicitly with `MW_QUEUE_BENCH=1 go test ./internal/runner/ -run TestOrderedQueueSixtyThreeWaiting -v`.

With a shared local PostgreSQL database the runner test took 88.37 seconds with one lane and 15.93 seconds with eight lanes. These scripted durations measure scheduling and overlap. Actual delivery time also depends on model, review and test duration.

A separate test ran the actual `mw loop` command with 63 queued submissions, disposable Git repositories and PostgreSQL. The CLI finished in 84.6 seconds with one lane, 41.3 seconds with two lanes after upgrading, 22.9 seconds with four lanes, and 15.0 seconds with eight lanes. Each run made 63 test attempts and verified all 63 live revisions.

On an idle, disposable Linux host with nested Bubblewrap available, run `python3 benchmarks/host_slots.py` from `v3`. The script starts two independent checkouts with the shipped wrapper and gate, confirms both reached their required check, verifies that a third receives the busy status and runs it again once the slots are free.

These are scripted checks. Real throughput depends on available test hosts, reviewer capacity and how often earlier changes fail.

# Combined releases

By default each work item gets its own Test Runner job, publication and deployment. A project can opt in to sharing those steps across compatible items. Each item still gets its own review, validation, required proofs and live check, all bound to the exact combined revision. The declared staging acceptance suite (RequiredProofs with a ScenarioProducer) executes once per exact deployed staging revision, not once per member: members share the release's deployment identity and reconcile through the private receipt. See [the staging acceptance contract](operations.md#staging-acceptance-on-the-deployed-release).

## Settings

| Field | Meaning |
| --- | --- |
| `ReleaseStrategy` | Omit it or set `individual` for the original behavior and policy key. Set `adaptive` to share the Test Runner job, publication and deployment. |
| `MaxBatchSize` | The most items in one combined candidate with `adaptive`. The default is 4 and the maximum is 16. Use 1 to keep every item solo. |
| `BatchGroups` | Optional map of a test environment group name to the repository path prefixes it covers, for example `{"web":["web"],"api":["api","shared/protocol"]}`. Only with `adaptive`. Omit it for the original behavior. |

Other values are rejected when the project loads, and `BatchGroups` prefixes must be repository-local slash paths without a trailing slash that do not overlap or nest between groups. Both settings change the policy, so configure them while no work is outstanding. Projects with `RehearsalChecks` always run items individually. In a migrated installation with `MigrationChecks`, native work can share a candidate. Resumed migration work, items with source checks, live repairs and solo work always run alone, and never lead a group.

## Test environment groups

One combined candidate runs every member's tests in the same tree with the same setup, so a heavy or specialized environment must not absorb changes that do not belong to it. With `BatchGroups` configured, the Coordinator classifies each item from its actual submitted change paths in Git - read from the trusted repository with plain reads, outside every coordination transaction, using each item's own base and head. Rework of a submission is reclassified from its new head. A rename counts through its new path and a deletion still appears, so every affected path is classified.

Only items whose every changed path stays inside one group are compatible. A submission that spans two groups, touches no listed path, changes nothing, or whose paths cannot be read is unclassified and always runs individually, and it never leads a group. A group forms only from members with the same classification: the Coordinator classifies the priority-ordered ready queue in order until every member slot holds a compatible item, so later compatible work passes an incompatible neighbor instead of waiting behind it, however far back the neighbor sits. Priority order, Builder-history independence, explicit solo work, leases and every existing check are unchanged: the classification only narrows who may share a candidate, and the ledger still re-checks each member's stage, lease and exact head when membership commits, so an item whose head moved since the read simply runs individually.

Setting up `BatchGroups` on a fresh project: add the map to `project.json` together with `"ReleaseStrategy":"adaptive"` before creating work. Upgrading an existing adaptive project: pause and drain until every current item has left the queue and every group has dissolved, verify with `mw state` that nothing is outstanding, then add the map - the new policy key is rejected while any lease or unfinished work remains, exactly like the other batching settings. For example, a project with items still in `verifying` keeps rejecting the edit; wait for them to reach `live` or pause and let them drain first. The prefixes bind into the project's policy key, so a change to them requires the same drain as a change to the commands. Removing the map restores the original behavior under the original policy key after the same drain.

## How a group forms

When the automatic loop starts a Test Runner assignment, it adds other queued items that are already ready, in priority order, up to the limit. It never waits for more work. Each member's prerequisites have already passed their live checks. Only items with the same Builder history join, so no member's review can use the identity of any Builder that contributed to the combination. Membership and leases commit in one transaction and appear in each item's history.

The Coordinator combines the submissions in order on the base selected for their lane. A submission that conflicts with the combination is requeued for an individual run. One Test Runner job checks the combined revision with `MW_GROUP` set to the member IDs. Review and Validate also receive the item's own commit in `MW_SUBMISSION`.

The group can merge only after every remaining member is approved. One member publishes and runs Deploy once. While it deploys, every other member is leased with it, so no other worker can claim a second deployment. Every member gets its `mw-<work ID>` tag and runs its own live check.

To keep a risky change alone, add `"solo":true` to its brief or use `mw add -solo`. Manual `mw step` and `mw run` never form groups.

## Adapting to outcomes

The automatic loop adapts how many items share the next candidate to real outcomes. The feedback is one ledger row per project, so it survives a restart and never crosses projects. Each shared attempt counts once, however many members it requeues.

- A failed combined test, review or validation that sends the members to individual runs counts as one split, even when all four members isolate. A conflict that keeps a submission out of the combination, a stale base, a transport retry, a lost run, a human attention hold or a requeue because an earlier candidate in the queue did not land ends the attempt without counting.
- After two consecutive splits the effective size halves, and each further split halves it again, down to one item per run, which behaves like individual releases.
- Only a passed live check is a delivery. Merging and deploying never count on their own, and a failed deployment counts nothing. A group counts once, when its last member passes its own live check. An item tested alone counts once, unless it was isolated from a failed group or runs solo, audited or as a repair.
- A failed live check removes the credit for good: the item and, for a group, the whole shared attempt never count, even after a retry passes. Items rolled back from a failed release, items deployed with a repair and repairs themselves never count either.
- Two counted deliveries raise the effective size by one, up to `MaxBatchSize`, and a counted shared delivery ends a split streak.
- Dispatch reads the effective size with one bounded query per automatic Test Runner assignment. If the ledger cannot answer, the item runs alone instead of returning to full-size sharing. A lower `MaxBatchSize` caps the size at once. `TestLanes`, free lanes and `BatchGroups` never change how outcomes are counted, and groups still form only from compatible items.
- An attempt that never reaches a verdict, for example after a Coordinator stops for good, is removed after a week by the next feedback write in the same project.

Evidence, failure budgets, independent review and proofs are unchanged. Manual, rehearsal, solo and individual work never form groups, and only compatible items with the same Builder history join. No daemon, dependency, policy rebinding or operator action is involved.

Factory → Settings shows the configured maximum. While the effective size is lower it reads, for example, `Adapting · up to 2 items per combined candidate · configured up to 4 · Repeated shared candidates split; sharing fewer items`, or `Adapting · every item tests alone for now` at size one.

`TestBatchFeedback` in `internal/ledger` checks the counters on disposable PostgreSQL: sibling isolation counted once, conflicts and transport retries that never count and leave no open attempt, restart and per-project scope, and failed deployments and failed live checks that never earn recovery for an item alone or for a group. `TestAdaptiveBatchesShrinkAndRecover` in `internal/runner` drives the real dispatch loop with Git and PostgreSQL through repeated failed groups, individual runs, clean deliveries and restored sharing. `TestBatchAdaptationCost` logs and compares test starts, deployments and elapsed time for the same deterministic workload with individual and adaptive releases.

## Failures and recovery

If no eligible reviewer can take a review in a project with two or more lanes, for example because every session is busy, no account has current credit or health information, or a launch was released before it started, the review keeps its unchanged candidate and its lane for up to ten minutes. The Coordinator keeps looking for a reviewer. Tests, reviews and validations bound to that exact candidate keep running and keep their results, so a wait that ends on the identical revision repeats no check. Those later candidates can be approved but never publish before the waiting change. Once the wait reaches ten minutes, counted from its first start across reasons and released launches, the next poll or release frees the lane and requeues the dependent work once, without a defect. A failure, conflict, base change, isolation, attention hold, lost slot or exhausted retry still requeues every dependent at once, and a parked or held review never keeps its lane.

Tradeoff: a waiting review occupies its lane. With every lane busy, unrelated work can start up to ten minutes later, where it previously waited one minute for busy sessions and not at all for an unavailable account. In return the dependent chain runs each check once when the reviewer frees up. When the waiting change later fails, the dependent runs made during the wait are discarded, the same checks the earlier release would have repeated. `TestReviewWaitKeepsChainOnIdenticalRevision`, `TestReviewWaitRealFailureInvalidatesDescendants` and `TestStalledReviewWaitFreesLane` in `internal/ledger` check this on disposable PostgreSQL and log repeated checks, requeues and elapsed time with and without a failure: `go test ./internal/ledger -run 'ReviewWait' -v`.

To measure it on a live ledger, compare a week before and after an upgrade for project `$1`:

```sql
-- Requeues by cause. "still waiting for a reviewer" is the stall escape,
-- "Predecessor waiting for review" the earlier one-minute release.
SELECT e.detail LIKE '%waiting for a reviewer%' OR e.detail LIKE 'Predecessor waiting for review%' AS reviewer_wait, count(*)
FROM mw3_events e JOIN mw3_work w ON w.id=e.work_id
WHERE w.project=$1 AND e.action='requeued' AND e.at>now()-interval '7 days' GROUP BY 1;
-- Repeated checks per delivered item and delivery time from creation to the passed live check.
SELECT e.work_id,
 count(*) FILTER (WHERE e.actor='Test Runner' AND e.stage='verifying' AND e.action IN ('assigned','recovered'))-1 AS repeated_checks,
 max(e.at) FILTER (WHERE e.actor='Validator' AND e.action='passed' AND e.stage='live')-min(e.at) FILTER (WHERE e.action='created') AS delivery
FROM mw3_events e JOIN mw3_work w ON w.id=e.work_id
WHERE w.project=$1 AND w.body->>'stage'='live' GROUP BY e.work_id;
```

Coordinator `waiting` events mark each wait start or reason change. The time from one to the next Code Reviewer `assigned` event on the same item shows how long reviews wait.

After the merge, a deployment or live check failure keeps the release safeguards in place. Changes tested on the commit that reached main keep their results while that commit remains their base.

- A failed combined Test Runner job, review or validation requeues every unmerged member for an individual run on a fresh candidate. Shared approvals are discarded and no member is charged a failure. An isolated item stays solo until its Builder submits a new commit, so the failed group does not form again.
- With two or more test lanes, members isolated by a failed combined test are suspects until each passes or fails its own test. Suspects retest side by side in their normal priority order, each on the latest candidate in the queue, up to `TestLanes`. While a suspect is testing, other queued work waits instead of building on it, so the culprit's failure cannot requeue fresh work a second time. Work already past testing, holds, backoff, conflict isolates and other isolated items keep their usual rules, and a parked, waiting or held suspect never holds the queue. As soon as the suspects leave testing, the next item enters on top of the members that passed. Only the culprit's own failure counts against it; a suspect whose check fails while the one beneath it is still testing waits for a tested base as usual. Tradeoff: after a failed group, unrelated work can start up to one test duration later, and a culprit can still requeue the suspects stacked on it, bounded by the group size. `TestSuspectsHoldOnlyDependentWork` in `internal/ledger` checks this on disposable PostgreSQL.
- Members of a shared candidate can be reviewed in parallel. While its Review command runs, each such review checks every few seconds, with a plain read and no transaction, that the ledger still holds its own assignment. When a sibling's failure has isolated and requeued it, the review's job is cancelled: its process group is killed and its account slot released, using the normal job cleanup. The stale result is rejected as before, so no verdict or counter changes. The check stops before the review records its own verdict. Only the revoked assignment is affected, never a newer one, and other roles are unchanged.
- An infrastructure fault (any exit other than 1, or a timeout) returns members to the queue with the normal retry delay and no isolation. Members that already passed on the shared candidate return to the queue too.
- If main moves before publication, every approved member returns to the queue and can form a new group on the new main.
- If the Coordinator dies during a combined test, the member recovered from an expired lease returns to the queue. Every other unmerged member returns at once, and its shared candidate and approvals are discarded. A fresh group can form from these and other ready items, so the recovered member does not necessarily run alone, as the crash rehearsal showed. Nobody is isolated or charged a failure. Pause, leases, account exclusions and work locks still apply to each member, and a stale worker cannot record a verdict.
- An interrupted or failed deployment releases the other members for the next attempt. Their leases also expire with the deployer's.
- A member waiting for an account or past its retry limit holds the group's merge. Find it with `mw attention`, then use `mw step ID`.

### If a live check fails

With `RepairLive` enabled, the failed item returns to its Builder for a repair on current main. The repair runs alone through testing, independent review and validation. If `Rollback` is configured, Mainworks restores the last fully verified revision. A release with unfinished live checks cannot serve as the rollback target.

In a parallel project, later changes may already be on main. They wait at **Merged** while the repair is underway. For example, if A fails after B has merged, deploying B would also put the broken A back into service. When the repair merges, Mainworks includes B in the repair deployment, records B's original revision and runs B's own live check on the repaired revision.

Other members of the failed release also need fresh live checks in parallel projects or after a rollback. They wait at **Released** and no longer satisfy dependencies, even if they previously passed. Their earlier evidence remains in history. After the repair passes live checks, each waiting member checks the repaired revision. Inspect outstanding items with `mw state`.

## Conflicts before merge

If another writer updates main, a worker that detects the change records which earlier commit is stale. New tests wait until that commit leaves the active queue. Workers then test against the updated main and reuse the existing builder branches.

If a change conflicts only with an earlier unmerged candidate, Mainworks waits for that candidate to land or leave the queue. Unrelated branches can still test. If the earlier candidate fails review, the waiting branch gets a fresh verification without a builder retry. A conflict with main can be detected while the change waits or when the Test Runner prepares the proposed merge. Either way the Builder gets the change back for repair before the tests run. Each such return increments `conflicts` separately from `failures`. The third conflict parks the item. A clean early check grants no approval and skips no tests.

## Tests

`go test ./internal/gitops ./internal/ledger ./internal/runner` exercises combined success with one shared test and one deployment, failure isolation, stopping an overlapping review whose sibling failed (TestSiblingFailureStopsParallelReview), the individual default, stale-base safety, crash recovery, deploy fencing, concurrent group verdicts, group rollback with repair and recheck, separate Builder histories, batching in migrated installations, and environment groups: classification of renames, deletions, mixed, unlisted and cross-group paths (TestBatchGroupClassification), an interleaved four-item queue split between two environments with exact membership, no starvation and a setup failure confined to its group (TestBatchGroupsSplitTheQueue, TestBatchGroupSetupFailureStaysConfined), interleaved compatible jobs with multiple lanes (TestBatchGroupsMultipleLanes), the settings and policy binding (TestBatchGroupsSettings), and the ledger filter with stale heads, unclassified leads, incompatible neighbors and a long incompatible run past the member window (TestJoinBatchCompatibleKeys, TestJoinBatchCompatibleSkipsPastNeighbor, TestJoinBatchCompatiblePastLongRun). Without MW_TEST_DATABASE_URL the ledger and runner batching tests start a private PostgreSQL cluster from a local installation (initdb and pg_ctl on PATH, under /usr/lib/postgresql/*/bin, or in MW_TEST_POSTGRES_BIN). Set MW_REQUIRE_DATABASE_TESTS=1 so a missing database fails the run instead of skipping.

## Measure queue throughput

From `v3`, run `MW_REQUIRE_DATABASE_TESTS=1 go test -count=1 -v ./internal/ledger -run Unreviewed`
with disposable PostgreSQL. The paired trials use scripted verdicts and log
started candidate checks, invalidated follower checks, finished Live items
and elapsed time. Shared checks count once. These timings measure ledger work.
For a production trial compare equivalent periods with similar workloads and
capacity. Track verified Live items per hour, median and p95 creation-to-Live
latency, queue and review delays, time to first failure, and discarded test
minutes per Live item. Reverse the trial if reduced waste fails to justify
slower delivery or later feedback.

Run the following on the same disposable database with two distinct `mw` builds.

```sh
python3 benchmarks/parallel_upgrade.py OLD_MW NEW_MW --backlog
```

Each run builds 63 independent commits before starting the clock. The first run uses one lane. The second starts with the old binary and upgrades with no lane setting. The last two runs pause a one-lane project, switch to four or eight lanes with `extend-testlanes`, and resume with the new settings.

Compare elapsed time, peak simultaneous tests and total test attempts. Every run must deliver all 63 original submissions with exactly 63 test starts. The final Git tree and the served revision must agree. The benchmark uses real Git, PostgreSQL and Coordinator processes with scripted agents and checks. It measures scheduling overhead and overlap. Use the Performance page for actual delivery rates and retry counts.

## Check changes before queuing and after merging

Two optional project commands let operators catch errors early and run broader
checks on the exact revision awaiting deployment. Existing projects keep their
current checks. Adding either command leaves the Test Runner, independent
review, validation, deployment observation and live checks in place.

* `Preflight` checks each saved Builder submission before it enters the queue.
  Aim for one or two minutes. Run checks that can catch a mistake in that
  submission alone. The Test Runner still checks the combined candidate.
* `PostMerge` checks each merged snapshot before deployment. It requires
  `RepairLive` and at least two test lanes. Later merges can proceed during
  this check. Releases stay in order. A single check covers a shared snapshot.
  The ledger records a `checked` event for each member. A deployment retry
  can reuse that result only for the same revision. Each member still needs
  its own live evidence.

Use a trusted adapter that runs project code in isolation. Each command gets a
fresh checkout, `MW_ID`, `MW_BASE`, `MW_REVISION` and `MW_PHASE` (either
`preflight` or `post-merge`). The Builder and preflight share one assignment
deadline. Post-merge testing gets its own assignment. Exit 0 for a pass, 1 for
a confirmed defect or 75 for an inconclusive check. A timeout or infrastructure
error leaves deployment unverified. Keep diagnostics free of secrets.

A confirmed post-merge failure leaves production untouched. The Builder gets
the failed revision and diagnostics to repair on current main. Newer merged
work waits for the repair. Mainworks checks that the repair contains those
merges before deployment. A failed shared check identifies the snapshot only.
The Builder must diagnose which change caused it. Mainworks never resets main.

To add checks with unfinished work, prepare a copy of the project file with
only the new commands. Pause dispatch and let assignments finish. Run
`mw extend-checks NEW_PROJECT.json` with the old file as `MW_PROJECT`.
Switch all processes to the new file and restart before `mw resume`.
Already queued submissions have passed the Builder stage and will first see
preflight on their next build. Already deployed snapshots keep their live checks.

## Keep combined changes small enough to review

On the Coordinator, set `MW_BATCH_DIFF_BYTES` to the number of bytes available
for patches after allowing space for instructions, test reports and requested
files. For example, `131072` budgets 128 KiB for the sum of submission diffs.
This estimate only guides grouping. A large submission runs individually.
Smaller compatible changes can still share a run. Reviewers still require full
evidence. Leaving the setting unset preserves the existing grouping rules.
