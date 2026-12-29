# Gap review

`mw gaps` keeps the queue supplied from the explicitly approved product scope. It asks the configured Lead (`MW_PLANNER`, the same planner as `mw goal`) to compare the operator-selected spec with the delivered behavior on a disposable checkout of approved main, reading guidance files such as `AGENTS.md`, `CLAUDE.md`, `README.md`, `CONTRIBUTING.md` and `docs/`, the project feature map with its linked tests and cases, and the live and unfinished work. It reports concrete missing behavior with spec references and test evidence, and classifies every requirement as `missing`, `unverified`, `blocked`, `underway` or `complete`. Feature discovery (`mw discover`) proposes feature-map metadata only; gap review reports requirements and may commission work.

## Set up

1. Set `MW_PRODUCT_SPEC` to an absolute path of the approved product scope, for example `/srv/mainworks/PROJECT/scope.json`. Keep it outside the repository. The file lists the approved requirements and the settings:

```json
{
  "requirements": [
    {"id": "download", "title": "Download my invoice", "detail": "Alice gets invoice 123. Bob gets HTTP 403.", "references": ["README.md#download"]}
  ],
  "gapReview": {"enabled": false, "build": false, "maxBuild": 1}
}
```

2. Optionally set `MW_GAP_STATE` to an absolute private path. The default is the spec path followed by `.gaps.json`. Mainworks creates it with mode 0600 beside a `.lock` file. The dashboard does not read it; only `mw lead status` and `/api/lead` on the private operator console read it, to show the last result and the reason for inactivity.
3. Set `MW_PLANNER` to the trusted Lead executable used by `mw goal`. In this mode it receives `MW_PLANNER_MODE=gap-review` and one JSON request on stdin with `revision`, `previous_revision`, `changed_paths`, `guidance`, `requirements`, `feature_map`, `open_work`, `live_work`, `instruction` and `output`. It prints one object: `{"findings":[{"id","status","evidence","note"}]}` covering every requirement.
4. Run `mw gaps` (or `mw gaps run`) and review the JSON report. `mw gaps show` prints the last report without changes.

## Behavior

- **Optional and off by default.** Without `gapReview.enabled` the review runs only when an operator runs `mw gaps`. With `enabled`, `mw loop` reviews once a minute: on every new approved main revision, whatever the queue looks like, and at startup when nothing has been reviewed yet but only while the Builder backlog (ready, rework or building, unparked) is low (at most 2 items); with more ready work that first review waits and retries each pass. A restart on an already reviewed revision does not block later reviews of new revisions.
- **No automatic work outside the scope.** Reporting never creates work. Only when the operator sets `gapReview.build` does a review commission at most `maxBuild` (default 1) `missing` requirements, through the same planning and delivery path as `mw goal`. The planner still writes the briefs with acceptance criteria, and every usual approval, provider, budget and deployment gate applies. No goal is invented: the goal text is the requirement verbatim, `Requirement <id>: <title>. <detail>` plus its spec references. Priorities never change.
- **Every requirement is reported.** The Lead must report every requirement in the scope exactly once; a reply that omits one is rejected. No bound ever drops findings, so a gap can never be hidden by truncation.
- **No repeats.** Requirement dedup is pinned to the requirement content hash, the private state file survives restarts, a lock serializes runs, and the ledger deduplicates the identical goal, so a requirement is commissioned once across restarts, races, main changes and open or parked work. Work already open for the same requirement turns a `missing` report into `underway`. Live work normally reconciles a requirement to `complete`, but a fresh Lead finding of `missing` stays `missing` (see the regression bullet), and fresh `unverified` and `blocked` findings are always reported as the Lead finds them, never rewritten to `complete` or `underway` by ledger work.
- **Archived work is terminal.** An operator-superseded (archived) commission is excluded from open and underway: it cannot hold its requirement underway, cannot hide a gap behind a "scope exhausted" report, and does not block recommissioning when the operator enables building. A goal whose work ids are all archived no longer covers the requirement: gap review derives a stable replacement identity from those prior ids and plans fresh work, so the requirement is recommissioned once, reruns deduplicate, and a replacement archived in turn chains the next one. Manual `mw goal` planning is untouched.
- **A regression stays reportable.** Live work normally reconciles a requirement to complete, but a fresh Lead finding of `missing` is never forced back to complete: the regression is reported while the live item exists. A reported regression is not recommissioned automatically while the live item remains: gap review treats the live item as still covering the requirement, so an operator resolves or archives the stale live item (or plans the repair work manually) before gap review can commission it again.
- **A parked unrelated item is not a global stop.** Only work whose goal names the same requirement counts against that requirement.
- **Pause and backoff.** A paused project asks no Lead and writes nothing. A failed Lead call, a rejected reply or a failed commission records the revision and any commission already made in that pass, and `mw loop` backs off until an operator runs `mw gaps run`. The explicit run retries. Commissions go through `PlanWhileRunning`, the same pause-fenced path as automatic publishers: a pause issued while the Lead is still planning still stops the write, keeps the state without marking the revision failed and reports the pause.
- **Exhausted scope.** When every requirement is complete, underway or blocked (with no missing or unverified requirement), the report says so and the loop stops asking on that revision. A new approved revision restarts the review.
- **Validation.** The Lead cannot invent requirements, statuses or evidence: ids must come from the approved scope, statuses must be known, `complete` needs test evidence (an existing case id or a test file on the reviewed revision), other evidence must exist on the revision, and missing, unverified and blocked findings need a note naming the concrete gap.
- **Lead status.** `mw lead status` and the operator console show the last result and the current reason for inactivity, including while the project is paused. The reason is always the latest cause, never a stale one.

## Upgrade

Gap review adds no database table and no stored ledger field beyond goals planned through the normal `mw goal` path, so rollback needs no restore. To enable it, set `MW_PRODUCT_SPEC` and `MW_PLANNER` in the Coordinator environment, review a report, then add `gapReview.enabled` and restart `mw loop`. Building from the scope stays off without `gapReview.build`. Deleting the state file forgets reports; the ledger still deduplicates commissioned goals by their text.

## Test

```sh
cd v3
MW_REQUIRE_DATABASE_TESTS=1 go test -count=1 -run 'TestGap' -v ./cmd/mw
```

`TestGapReviewLifecycle` uses a disposable repository, temporary real PostgreSQL and a fixture Lead. It covers a missing requirement commissioned exactly once after the operator enables building, an unrelated parked item that does not stop the review, evidence gaps and an incomplete reply that reject the Lead, no work without consent, the backoff after a failed commission, live work that reconciles a requirement to complete, the startup wait on high ready work, exhausted scope and no busy loop. No live calls.
