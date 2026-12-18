# Combined releases

By default each work item gets its own Test Runner job, publication and deployment. A project can opt in to sharing those steps across compatible items. Each item still gets its own review, validation, required proofs and live check, all bound to the exact combined revision.

## Settings

| Field | Meaning |
| --- | --- |
| `ReleaseStrategy` | Omit it or set `individual` for the original behavior and policy key. Set `adaptive` to share the Test Runner job, publication and deployment. |
| `MaxBatchSize` | The most items in one combined candidate with `adaptive`. The default is 4 and the maximum is 16. Use 1 to keep every item solo. |

Other values are rejected when the project loads. Both settings change the policy, so configure them while no work is outstanding. Projects with `RehearsalChecks` always run items individually. In a migrated installation with `MigrationChecks`, native work can share a candidate. Resumed migration work, items with source checks, live repairs and solo work always run alone, and never lead a group.

## How a group forms

When the automatic loop starts a Test Runner assignment, it adds other queued items that are already ready, in priority order, up to the limit. It never waits for more work. Each member's prerequisites have already passed their live checks. Only items with the same Builder history join, so no member's review can use the identity of any Builder that contributed to the combination. Membership and leases commit in one transaction and appear in each item's history.

The Coordinator merges each submission onto current main in order. A submission that conflicts with the combination is requeued for an individual run. One Test Runner job checks the combined revision with `MW_GROUP` set to the member IDs. Review and Validate also receive the item's own commit in `MW_SUBMISSION`.

Main does not move until every remaining member is approved. One member publishes and runs Deploy once. While it deploys, every other member is leased with it, so no other worker can claim a second deployment. Every member gets its `mw-<work ID>` tag and runs its own live check.

To keep a risky change alone, add `"solo":true` to its brief or use `mw add -solo`. Manual `mw step` and `mw run` never form groups.

## Failures and recovery

- A failed combined Test Runner job, review or validation requeues every unmerged member for an individual run on a fresh candidate. Shared approvals are discarded and no member is charged a failure. An isolated item stays solo until its Builder submits a new commit, so the failed group does not form again.
- Members of a shared candidate can be reviewed in parallel. While its Review command runs, each such review checks every few seconds, with a plain read and no transaction, that the ledger still holds its own assignment. When a sibling's failure has isolated and requeued it, the review's job is cancelled: its process group is killed and its account slot released, using the normal job cleanup. The stale result is rejected as before, so no verdict or counter changes. The check stops before the review records its own verdict. Only the revoked assignment is affected, never a newer one, and other roles are unchanged.
- An infrastructure fault (any exit other than 1, or a timeout) returns members to the queue with the normal retry delay and no isolation. Members that already passed on the shared candidate return to the queue too.
- If main moves before publication, every approved member returns to the queue and can form a new group on the new main.
- If the Coordinator dies during a combined test, the member recovered from an expired lease returns to the queue. Every other unmerged member returns at once, and its shared candidate and approvals are discarded. A fresh group can form from these and other ready items, so the recovered member does not necessarily run alone, as the crash rehearsal showed. Nobody is isolated or charged a failure. Pause, leases, account exclusions and work locks still apply to each member, and a stale worker cannot record a verdict.
- An interrupted or failed deployment releases the other members for the next attempt. Their leases also expire with the deployer's.
- A member waiting for an account or past its retry limit holds the group's merge. Find it with `mw attention`, then use `mw step ID`.
- With `RepairLive` and `Rollback`, a failed live check restores the last fully verified release once. A revision where any item has not passed its live check is never chosen. Every other item on the rolled-back revision leaves `live`, whether it passed or had not checked yet, so it no longer satisfies dependencies. Its earlier evidence stays in its history. It waits in `released` for the failed item's repair without holding other releases, which stay serialized. The failed item is repaired alone on current main. When the repair is live, each waiting item rechecks live on the repaired revision, which contains its change. If the repair is abandoned, the waiting items stay held. Find them with `mw state`.

## Tests

`go test ./internal/gitops ./internal/ledger ./internal/runner` exercises combined success with one shared test and one deployment, failure isolation, stopping an overlapping review whose sibling failed (TestSiblingFailureStopsParallelReview), the individual default, stale-base safety, crash recovery, deploy fencing, concurrent group verdicts, group rollback with repair and recheck, separate Builder histories, and batching in migrated installations. Without MW_TEST_DATABASE_URL the ledger and runner batching tests start a private PostgreSQL cluster from a local installation (initdb and pg_ctl on PATH, under /usr/lib/postgresql/*/bin, or in MW_TEST_POSTGRES_BIN). Set MW_REQUIRE_DATABASE_TESTS=1 so a missing database fails the run instead of skipping.
