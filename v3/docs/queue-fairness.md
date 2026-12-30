# Queue fairness

The ordered merge queue admits queued submissions in this order:

1. Operator priority (0 first).
2. Reviewed retests (`retest_first`), work that already passed review or
   validation and lost its candidate.
3. Queue age: the longest waiting current submission first.
4. Work item ID, as a deterministic tie-break.

Before this change step 3 was missing. Item IDs survive rework, so a
low-ID repair resubmitted minutes ago ranked ahead of submissions that had
waited for hours. In the Dec 29 11:26 sample #6113 and #6117 resubmitted
59 and 19 minutes earlier and ranked ahead of #6275 to #6277, which had
waited over 200 minutes and lost their candidates three times. Both repairs
carried a failed review gate, so each of their checks also held back later
entrants serially.

## Queue age

`queued_since` is stored on the work row. It is written when a Builder
hands off a new head and is kept through:

- a predecessor loss (requeue behind a candidate that did not land),
- an infrastructure retry, slot refusal or execution timeout,
- a deferred check on an untested base and an isolated retest,
- a base move, shared-run isolation and an operator retest of the same head.

A Builder handoff with a different head joins at the back. A Builder that
returns the identical head keeps its place: it is the same submission.

Dispatch reads the key from the row body. There is no event scan. `Next`,
the ordered gate, manual steps and the recorded queue reasons use the same
key, so `next`, `order` and `retest` name the row dispatch actually picks.
`Next` applies the age only to queued rows. A row in another stage at the
same priority, stage group and lane ranks ahead of queued work, so an
in-flight check is never sorted behind a queued entrant.

Shared Test Runner candidates fill their member slots in the same order:
`JoinBatch`, `JoinBatchCompatible` and the `BatchCandidates` pages the
runner classifies sort by the same key, and a page resumes after the stored
rank of the last scanned item, compatible or not.

Rows written before the key existed rank as oldest and drain in ID order,
the previous behaviour, so an older ledger cannot starve.

## What does not change

Priority, lane capacity, single-lane serial operation, suspect, unstable,
conflict, paused, lease, batch and publication constraints are unchanged.
Isolated retests keep their fair turn. No duration prediction is used, no
work is reset and no gate changes. Builder dispatch is unaffected because
the key applies to queued work only.

## Trade-offs

- A repair resubmitted after a failure now waits behind older work. When
  that repair fixes something blocking others, raise its operator priority.
- Work that keeps losing predecessors keeps its age, so it can overtake
  fresher clean work. Clean capacity is the same: the lane count is the
  only admission limit.

## Reversal signal

Reconsider the change if urgent repairs regularly need a manual priority
bump to land, or if per-submission queue waits do not fall compared with
the Dec 29 sample. Removing the `queued_since` term from `queueRank`, the
`Next` ordering and `queueAge` restores ID order; the stored field is
harmless to keep.
