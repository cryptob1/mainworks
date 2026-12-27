# Project delivery targets

Shared V3 functionality for every installation. Delivery targets guide the Lead toward one measurable improvement at a time. They never authorize spending: the guidance makes no paid call, changes no capacity, relaxes no gate and skips no review, and the Lead is told not to invent work to hit a number.

## Starting targets

The first six fields are the project's `performance.targets`, with the names and units of the Performance goals ([performance.md](performance.md#configure-goals)). Every value is configurable.

| Field | Default | Meaning |
|---|---|---|
| `mergedPerHour` | 10 | Distinct items merged into main per hour, averaged over the window |
| `livePerHour` | 8 | Distinct verified items whose live check passed per hour, counted apart from merges |
| `firstPassRate` | 0.90 | Share of items live in the window with no failure, retry, recovery, base movement or hold by the window end |
| `retriesPerItem` | 0.20 | Explicit `retry` or `recovered` events without a blocked QA verdict per item first assigned in the window |
| `claimToLiveMinutes` | 15 | Median minutes from first assignment to a passing live check |
| `attentionRate` | 0.05 | Share of the cohort with an `attention-resolved` record (actual human interventions); met below it |
| `maxCriticalEscapes` | 0 | Confirmed critical defects found after release |
| `minSeededDefectsPct` | 100 | Share of seeded defects the checks detected |
| `maxReferenceCents` | 100 | Cents per authorized reference run |

Missing data and low demand never read as success. A ledger figure needs at least five real samples, a window without ledger events is `idle`, and an unrecorded escape count, seeding exercise or reference-run cost is `unavailable`, as is a partial record. A recorded zero is real, but an idle window decides nothing. Negative counts, more detected than seeded defects and unknown fields are rejected.

## Activation

1. Wire the Lead with `mw lead-setup` so `LeadFollowUp` is configured. Targets ride that loop.
2. Set `"DeliveryTargets": "default"` in the project file. The loop reads the starting targets overlaid with `performance.targets` from the file `MW_FEATURE_MAP` selects for `mw loop` and `mw drain`, so the Lead is judged against the goals the dashboard shows. Alternatively give an absolute path to a project file (only `performance.targets` is read) or to a plain targets JSON file with any subset of the fields above; keep the last three in a plain file. `DeliveryTargets` is guidance, not gate policy, and is outside the policy key, so it can change while work is outstanding. Restart `mw loop` and `mw drain` to load it.
3. Every parked-work follow-up pass first judges the last 24 hours against the previous 24 hours: once a minute in `mw loop` and on the supervision pass of `mw drain`. New notes are appended to the shared decisions file the follow-up already receives as `MW_LEAD_DECISIONS`, as decisions starting `Delivery targets,`. Credentials stay in the Coordinator and no extra model call is made: the next Lead turn reads the note like any other decision. Each note names its window and is delivered once.
4. A fresh headless project needs no prior `mw lead` session. The loop creates the private Lead directory (`PROJECT.json.lead/` or `MW_LEAD_DIR`) with mode 0700 and refuses one others can read.
5. `mw targets [-window HOURS] [-config FILE] [-observations FILE] [-prev-observations FILE]` prints an on-demand reading and records notes in the same register under the same lock. The next loop pass delivers them when delivery is on. Escapes, seeded defects and reference-run costs live outside the ledger: supply them here as JSON with `criticalEscapes`, `seededDefects`, `detectedDefects`, `referenceRuns` and `referenceCents` (total cents), one file per window. The loop reports them `unavailable`.

Verify with `mw targets -window 24`, then after a loop pass check that `targets-improvements.json` in the Lead directory lists the delivery and `decisions.json` holds the note.

## What is written

The ledger is only read, in a read-only transaction, with every event of each item active in either window so earlier claims and failures count. Two private files in the Lead directory are written: `targets-improvements.json`, the register of open and settled improvements and pending and delivered notes, replaced atomically under `targets.lock` (a busy lock makes a loop pass skip and `mw targets` wait); and `decisions.json`, updated by the loop and the Lead conversation under `decisions.lock`, so neither loses the other's decisions or goals.

## One improvement at a time

When a target misses with real demand in two equivalent windows, one improvement opens for the largest actionable bottleneck, ranked by total stage wait, whose cause can move that target:

| Cause | Read from | Targets it can move |
|---|---|---|
| hold | `attention` or a blocked QA verdict | `attentionRate`, `firstPassRate`, `claimToLiveMinutes` |
| base movement | `base-moved` or `conflict` | `firstPassRate`, `claimToLiveMinutes` |
| code failure | `failed` | `firstPassRate`, `claimToLiveMinutes` |
| infrastructure retry | `retry` or `recovered` | `retriesPerItem`, `firstPassRate`, `claimToLiveMinutes` |

Throughput, escape, seeding and cost targets depend on demand or outside records, so no cause opens an improvement for them. The note names the cause, sample count, item count, total stage wait, the longest wait and its stage, and up to ten item IDs. The stage is where the item waited, taken from its previous event through `ledger.ActiveStage`. While one improvement is open no other opens, so a cause never holds two. A settled cause may open again on a fresh sustained miss.

A fresh window of the same length that starts after the improvement opened is compared once with the baseline stored at opening. Meeting the target with real demand is a verified improvement; a decline from the baseline is a regression; betterment that still misses stays open. Missing data, low demand or another window length records no verdict. A vanished cause without betterment, or a missing baseline, closes as `cleared`, never as success. The next comparison waits for a window that starts after the previous one.

## Rollback

- Without `DeliveryTargets` nothing is judged automatically, even with `LeadFollowUp` set. That is the default after an upgrade. To roll back, remove the field and restart `mw loop` and `mw drain`; no pause or drain is needed.
- `mw targets` keeps working on demand; its notes stay pending and undelivered while delivery is off.
- Delete `targets-improvements.json` to forget open improvements. Nothing in dispatch, gates, review or budgets reads it.
- Delivered notes stay in `decisions.json` like any past decision and never forced an action. To remove them, close any `mw lead` session and delete the entries starting `Delivery targets,`.
- No schema, gate, dispatch, review or budget behavior depends on targets, so rollback needs no migration.

## Coordination with #6022 through #6025

The targets reuse `performance.targets` and the definitions of the **Goals and comparisons** rows in [performance.md](performance.md#goals-and-comparisons). The dashboard computes those rows in the browser from `/api/state`; the Lead needs them in the Coordinator, so `internal/targets` reads the same ledger events through `Store.TargetSamples`. That is a second reading of one set of definitions, not a second metrics implementation, and `TestPerformanceTargetsMatchLeadTargets` pins the configuration to the dashboard's names, units and validation. Differences: per-hour figures average over the judged window instead of a rolling 60 minutes, and inside the Coordinator every QA verdict is visible. #6022 owns the dashboard rows, #6023 the event vocabulary, #6024 the defect-seeding exercise and #6025 the reference-run cost record. When they change a definition, change `internal/targets` and its tests in the same change.
