# Launcher context bound (shared helper)

## Problem

Local launcher copies (for example the OpenSDR launcher) abort on
`require(len(json.dumps(context)) <= 550000)` once individually permitted file
reads accumulate past that bound. Three permitted 190000-character reads
already serialize to 570094 characters with a revision attached, so the
launch dies although no single read was oversized. The Mainworks adapter on
one installation carries a partial mitigation, but it is
installation-specific and untested as shared code.

## Shared implementation

[`scripts/mw-launcher-context`](../scripts/mw-launcher-context) is a reusable
trusted-launcher helper. It keeps the 550000-character serialized limit and
adds:

- **Oldest-first eviction, committed once.** Whole file reads are kept in
  order. When the serialized context, including notices, would exceed the
  bound, the oldest read is removed from the session state permanently and an
  explicit notice records the eviction exactly once. Rebuilding the payload
  never re-evicts the same read, duplicates notices or reconsumes trim
  cycles. Recent whole reads survive; nothing is silently truncated.
- **Deliberate rereads.** Reading the same path again supersedes the older
  copy instead of doubling the context.
- **Bounded trimming.** At most `MAX_TRIM_CYCLES` evictions per payload
  build; a context that still cannot fit fails with a clear
  `ContextTooLarge` message instead of looping. Evictions already made stay
  committed with their notices.
- **Untrimmable mandatory context fails clearly.** Task, criteria, candidate
  revision, prior feedback, diff and test evidence must fit the bound alone;
  otherwise the launch stops before any model call.
- **The limit is checked on every model call** with an explicit check (not an
  `assert`, so `python3 -O` cannot disable it), including the notices, even
  when nothing was trimmed.
- **Reserved keys are protected.** A mandatory key named `notices` or
  `file_reads` would be silently clobbered by the helper's own payload
  fields, so `LauncherContext` rejects such collisions at construction.
- **All original gates are retained.** `LaunchSession` requires every
  retained gate (path, isolation, review, cost and proof checks) to be
  present with the strict boolean `True` before any model call; missing gate
  names, empty gate sets, partial gate dicts or truthy non-boolean values
  block the launch and never approve. Installation-specific extra gates
  supplied by the caller are enforced exactly the same way: any key in the
  gates dict that is not exactly `True` fails the launch before any model
  call, so an installation cannot widen its way past a failed check.
- **No approval is fabricated or coerced, and builders cannot self-approve.**
  An answer approves only in a reviewer session, when it carries the exact
  boolean `True` for `approved` after the gates passed **and** its `revision`
  exactly matches the mandatory candidate revision (a required non-empty
  string). A missing, null, empty, non-string or wrong revision is never an
  approval. A builder session returns `approved: False` no matter what its
  model answers, so a builder model cannot approve its own work. Truthy
  strings or numbers (`"false"`, `1`) are not approvals. Model-call counts
  are bounded by `MAX_MODEL_CALLS` (validated to be at least 1); a session
  that exhausts its budget ends without approval and the item returns to the
  queue.

## Comparison with the OHuck six-trim approach

The OHuck launcher reference (base launcher `60a4c576…`, current
`d4a787b1…`, last changed 2026-12-20 04:43:44 PST per its operator) solves
the same bound with `fit_context` at 550000 characters and at most 6 trims.
This helper keeps the same observable contract — whole reads, a hard 550000
serialized limit checked on every model call, and bounded trimming — but
differs deliberately:

- **Bound is per payload build, session state is permanent.** OHuck's six
  trims are a per-fit budget; this helper commits each eviction to the
  session state with a one-time notice, so repeated payload builds are
  idempotent. The trim-cycle bound here guards a single build against
  looping, not the session's lifetime.
- **Explicit notices instead of silent drops.** Every eviction carries a
  launcher notice the model and the operator can see in the transcript.
- **Fail clearly instead of trimming past the bound.** An untrimmable
  mandatory context, or a context that exceeds the cycle bound, raises
  `ContextTooLarge` before any model call rather than proceeding.
- **Cycle bound is configurable** (`max_trim_cycles`), not fixed at six.

OHuck's diff also bundles changes this helper does **not** include, and none
of them are requirements or independently proven here:

- `with_headers` plus `drop_stray_blanks` for inter-file blank lines —
  a formatting concern, separate from the bound; adopt it independently if an
  installation wants it.
- Failed-patch feedback returning failing files with mismatched lines named —
  a diagnostics feature unrelated to context bounding.
- Malformed reviewer decision requesting resend — this helper instead applies
  a strict verdict (exact boolean `approved` plus exact revision) and the
  final verdict check is unchanged per the operator; a non-approving answer
  simply fails without approval.

Keep each installation's original scope and gates. Do not copy OHuck's
bundled diagnostics changes along with the bound fix.

## Optional builder read-reply metadata

Builder read replies can carry optional, strictly bounded metadata that
keeps findings visible when older source leaves the context:

- **Replacement notes.** `context.add_read(path, content, note=...)` accepts
  an optional note recording the builder's latest findings about the path.
  A note is recorded on any read that supplies a non-blank one: a first
  read, a deliberate reread, or a reread after the path was evicted. It is
  collapsed to one line, truncated to `MAX_NOTE_CHARACTERS` characters, and
  only the newest `MAX_REPLACEMENT_NOTES` notes are kept. They are delivered
  in the payload as `replacement_notes`, so a finding is never lost to
  silence — but it also cannot grow the context without bound.
- **Recent path history.** The payload carries `recent_paths`: a short,
  deduplicated history (newest last, at most `MAX_RECENT_PATHS` entries) of
  the paths the builder read, kept across evictions so older source that
  left the context still leaves an auditable trail. It contains paths only,
  never file contents.

The payload order is fixed: mandatory assignment fields first, then the
file reads with the newest source, then the optional metadata (`notices`,
`replacement_notes`, `recent_paths`). Empty optional keys are never
serialized, so they never cost bound characters. When the bound would
force an eviction, the optional metadata is shed from the payload first,
then the notices — the mandatory assignment and the newest source read
never yield to them, so a near-limit newest read always survives while
older, smaller reads are the ones evicted. Shed entries stay in the session
state and are delivered again on a later call that fits, and the shed
counters count each omitted entry exactly once no matter how many times
`payload()` is called. The untrimmable pre-check excludes the optional
`notices` key, so a payload that must shed notices to fit is built by the
trimming loop instead of rejected before it can, keeping repeated
`payload()` calls idempotent.

- **Count-only auditing.** `context.audit()` and `session.audit()` return
  plain counts (reads, retained characters, distinct paths read, evictions,
  notices, notes, trail entries, shed counts, limits) with no file
  contents, note text or paths, so transcripts can be audited without
  exposing private contents.

`replacement_notes` and `recent_paths` are reserved payload keys like
`notices` and `file_reads`; a mandatory field with such a name is rejected
at construction. Reviewer verdicts, approvals, gates and model-call bounds
are unchanged by this metadata.

## Converting launchers that accumulate reads under `files`

Some launchers (the OpenSDR non-native loop among them) keep their
accumulated file reads in a `files` mapping rather than a first-class read
list. The conversion is mechanical:

1. Build the helper context from the launcher's mandatory fields and
   `add_read(path, content)` for each entry of `files`, in the launcher's own
   order (oldest first), before the first model call.
2. On each loop iteration where the launcher previously added to `files`,
   call `context.add_read(path, content)` instead, and replace the launcher's
   `require(len(json.dumps(context)) <= 550000)` with
   `payload = context.payload()` passed to the model. Keep the launcher's own
   require as a second gate on the payload if desired.
3. Serve `payload["file_reads"]` to the model where it previously served
   `files`, and surface `payload["notices"]` so eviction is visible.
4. Note that the Native Pi launcher uses a separate path and needs no
   conversion.

A tested integration example:

```python
helper = runpy.run_path("/srv/mainworks/bin/mw-launcher-context")

context = helper["LauncherContext"]({
    "task": criteria, "revision": revision, "prior_feedback": feedback,
    "diff": diff, "test_evidence": evidence,
})
for path, content in sorted(files.items()):  # oldest first
    context.add_read(path, content)

session = helper["LaunchSession"](context, model, "builder", gates)
outcome = session.run()   # Bounded calls, trimmed payloads, no fabricated approval
```

The reviewer path is identical with `role="reviewer"`; approval still requires
the model's own exact-boolean answer with the exact candidate revision plus
every gate, including any installation-specific extras present in `gates`. The
model callable receives the bounded payload (mandatory context, notices,
`file_reads`) and must not be given credentials.

## Adopt Builder preflight evidence for review

The Coordinator supplies the additional evidence through the existing private
`MW_TEST_REPORT` file. The shared `review-launcher` already embeds that file
in full. For an installation-specific launcher, retain the complete file as
mandatory test evidence on every request, including retries and read turns.
Keep the existing serialized context limit and refuse an oversized mandatory
briefing before a model call. Never extract pass claims from the quoted log.

Verify the [preflight contract and offline fixture](testing.md#builder-preflight-evidence-in-mw_test_report)
before scheduling a Coordinator upgrade. Existing commands need no change for
command-level evidence. Detailed local suite reporting requires a separately
reviewed adapter and policy change under the project's normal binding rules.
Keep old events unchanged. Rollback to the previous Coordinator restores the
previous report for new assignments without a database migration.

## Reread-loop supervision

Mainworks #6012 recorded one installation whose builder logged 280+
consecutive read responses in 53 minutes, repeatedly rereading the same
sources and evicting them while the assignment's lease stayed valid. The
optional `LoopWatch` (Python, in the shared launcher helper) and the shared
V3 package `internal/loopwatch` (Go) detect that loop from counts and
progress signals, never age alone:

- A **reread** is a read of a path the session already read; an **eviction**
  is one trim the bound forces. Both are counted **since the last progress
  signal**: a newly distinct read, an answer carrying findings (`findings` or
  `summary` content) or completion clears the counts. Age and elapsed time
  are never used, so a slow but healthy session is never flagged. Detection
  also needs rereading: evictions past their bound fire only beside at least
  one reread, so one large fresh read that forces many trims never fires.
- Defaults are `REREAD_LIMIT = 20` and `EVICTION_LIMIT = 12`, both far below
  the recorded 280. Each launcher can pass lower or higher bounds through
  `LoopWatch(task, epoch, reread_limit=..., eviction_limit=...)` or
  `loopwatch.NewWatchLimits`. The bounds are counts of read responses and
  evictions, never a cap on turns - the model-call budget of `LaunchSession`
  is unchanged and independent.
- At most **one private incident per task and epoch** is surfaced, even while
  the assignment still holds its lease and even after repeated threshold
  crossings. The incident is the fixed #6082 Doctor object (identifiers,
  stage and counts); it never quotes content and never names private paths.
- The session records the incident privately (`session.incidents`), adds the
  fixed cooperative notice asking the model to **summarize its findings or
  narrow its reads**, and notifies the Factory Doctor when one is configured:
  pass a callable as `LaunchSession(..., doctor=...)` (Go:
  `loopwatch.EnvDoctor`), or set `MW_DOCTOR` to one absolute executable path
  that receives the incident as one JSON object on stdin and answers with one
  JSON object carrying exactly the keys `code` (lowercase-hyphenated),
  `diagnosis`, `suggested_fix`, `regression_check` and `action` (one of
  `none`, `feedback`, `resume`, `repair`, `escalate`). Relative or
  PATH-resolved commands are refused. The runner forwards an
  operator-configured `MW_DOCTOR` to every launcher it starts, so the
  configuration reaches the deployed launchers without per-launcher setup.
  For an active assignment the doctor is **advice only**: it never cancels
  work, never supersedes the lease and there is no implicit verified flag.
- **Fallback when Doctor is absent:** with no `MW_DOCTOR` and no callable,
  the incident stays recorded privately and the session continues; a failing
  doctor (missing binary, nonzero exit, timeout, invalid response) is
  recorded in `session.doctor_errors` (Go: returned as an error for the
  launcher to record) and never fails the launch.
- Detection **never interrupts live work**, never requeues or duplicates the
  assignment, never imposes a turn cap, never publishes private paths and
  never bypasses the launch gates. In `LaunchSession` the cooperative notice
  rides in `notices`, which the bound may shed near the limit like any notice
  (counted in `shed.notices`); `review-launcher` appends it to the served
  file text instead, so it is never shed there.
- Counts **clear on progress, completion or an epoch change**
  (`watch.set_epoch` / `Watch.SetEpoch`); stale (older) epochs are refused
  across every numeric shape, the dedup record survives a restart and
  recovery via `watch.snapshot()` / `LoopWatch.restore(state)` (Go:
  `Watch.Snapshot()` / `loopwatch.Restore`, which rejects corrupt state with
  an error instead of panicking), so a restarted launcher cannot re-notify
  for the same task and epoch.
- **Runner supervision (#6103).** For every launcher it starts the runner
  sets `MW_LOOP_PROGRESS` to a private per-job file and `MW_EPOCH` to the
  assignment's epoch. A `LoopWatch(..., progress=helper["progress_writer"]())`
  appends one JSON line per read (`{"read": "<hash>"}`, a short hash, never
  the path), eviction, findings or completion. The runner tails the file
  while the command runs (`loopwatch.Tail`, bounded, symlinks refused),
  feeds `loopwatch.Watch` and on the first sustained loop of a task and epoch
  records one private incident in the assignment's log and asks the Factory
  Doctor through `internal/doctor.Call` with the shared `doctor.Request`
  (clean environment, bounded output, 60 second timeout). Only the verdict's
  code and action are logged; it is advice only. The doctor is the project's
  `Doctor` setting, else an absolute `MW_DOCTOR` on the runner; without one
  the runner logs "No Factory Doctor is configured" and the work continues.
  The dedup record lives in `DoctorDir/loopwatch/<task>.json` (else beside
  the recovery checkpoint), so a restarted runner never notifies the same
  epoch twice and a stale epoch is never supervised. Under the runner
  `env_doctor()` returns None, so the doctor is asked exactly once; a newer
  epoch lets the launcher serve the cooperative notice once more.
- **Review launcher.** `scripts/review-launcher` loads
  `scripts/mw-launcher-context` optionally: installations that ship only
  `review-launcher` and `review_reply.py` keep reviewing exactly as before,
  unsupervised. Copy `mw-launcher-context` beside them to enable it.

```python
watch = helper["LoopWatch"](task_id, epoch)
context = helper["LauncherContext"](mandatory, watch=watch)
session = helper["LaunchSession"](context, model, "builder", gates,
                                  doctor=helper["env_doctor"]())
# After the run: watch.snapshot() persisted by the launcher keeps the dedup
# across restarts; session.incidents is the private record.
```

## Patch-repair context

Operators reported (#6053, #6103 follow-up) that after a rejected patch the
repair source was loaded and then trimmed away before the next model request,
that the request did not pinpoint the failing hunk, and that builders resent
byte-identical patches. `LauncherContext.set_repair(diagnostics, sources,
patch=...)` fixes this in the shared helper:

- **Locations come from the actual failure.** `parse_apply_failures` reads
  the apply step's own output (`error: patch failed: PATH:LINE`,
  `error: PATH: patch does not apply` and similar). A file reported without
  a line is marked `"location": "unknown"` with `failure_line: null`; output
  that names no file yields an empty file list with a top-level unknown
  location. Line numbers are never invented.
- **Bounded current source.** Each failing file carries an excerpt of its
  current content, `MAX_REPAIR_WINDOW_LINES` lines either side of the
  reported line (the file head when the line is unknown), at most
  `MAX_REPAIR_SOURCE_CHARACTERS` characters, with its real start and end line
  numbers. When long lines push the window past that bound it is cut by
  whole lines around the reported line (after and before it in turn), so the
  failing hunk and its nearest context are always sent; an anchor line longer
  than the bound on its own is cut and marked `excerpt-truncated`.
  Diagnostics are bounded to `MAX_REPAIR_DIAGNOSTIC_CHARACTERS`.
- **Priority in the serialized request.** The `repair` key follows the
  mandatory assignment (task, requirements, revision, prior findings and the
  full final submission diff, all kept across repairs) and precedes every
  ordinary file read. Over the bound the helper sheds optional metadata,
  then evicts older reads, then narrows the repair scope one failing file at
  a time (`narrowed`, `sent_files` of `failed_files`, and an instruction to
  repair those files first). The remaining failures stay in session state;
  no limit is raised and nothing is lost. If one failing file still cannot
  fit, the launch stops with `ContextTooLarge` before any model call.
  The scope never narrows while an older read remains: if the per-build
  trim cycle bound is reached first, the build stops with `ContextTooLarge`
  (`trim cycle bound reached`), keeps the evictions it made, and the next
  build evicts the remaining reads before it narrows.
- **Repeated identical failures.** Only hashes of rejected patches and of
  the diagnostics are kept; a byte-identical resend sets
  `repeated_identical_patch` and tells the model to change the hunks.
- **Coverage without content.** `context.repair_coverage` records counts and
  sizes only: failed and sent files, unknown locations, missing sources,
  source and diagnostic characters before trimming and as sent, and the
  serialized size before trimming and as sent. It never holds paths, source,
  diagnostics or prompts; log it, never the payload.
- `clear_repair()` after a successful apply removes the section.

The helper never applies patches. The launcher keeps its #6052 atomic apply
(a mismatched second file leaves the first unchanged; no partial apply) and
its patch parser, and passes the apply output to `set_repair`. Retry and
stall bounds, exit 75 no-verdict accounting, reviewer independence and every
gate are unchanged. #6155 submitted-source recovery and native tool
alternatives are separate work.

### Adoption

```python
result = apply_atomically(patch)            # the launcher's existing #6052 apply
if result.failed:
    failures = helper["parse_apply_failures"](result.stderr)
    sources = {f["path"]: read_current(f["path"]) for f in failures}
    context.set_repair(result.stderr, sources, patch=patch)
else:
    context.clear_repair()
```

For independent review, check that the outbound request (not the session
state) carries the repair section, that unknown locations stay unknown, and
that `repair_coverage` is the only repair data logged. Roll out one
installation at a time as below: compare `serialized_before_trim` with
`serialized_sent` and `failed_files` with `sent_files` in the launch log, and
confirm a repeated rejection is flagged instead of resent. The offline tests
cover 10 to 3 to 1 failing files through a fake transport, repeated identical
failures, oversize narrowing, unknown locations, a genuine mismatch under
`git apply` that leaves the first file unchanged, and a valid headerless patch.

## Replies that carry reasoning before the answer

Some accounts, such as a DeepSeek reasoning model served through an
OpenAI-compatible endpoint, return a separate reasoning part before the
answer. The shared helper accepts such replies. `openai_model(send)` builds
a model callable for one OpenAI-compatible `chat/completions` endpoint: the
installation's `send(request)` owns the endpoint URL, the model id and the
key, so no credential reaches the session, and the bounded payload travels
as one user message. `openai_reply(reply)` reads the final answer from the
content part of `choices[0].message` - a JSON object is used verbatim, any
other nonempty content is wrapped as `{"answer": text}` - and ignores the
reasoning part entirely: reasoning text is never returned, logged, stored
or counted, not even in the audit. A reply whose content part is missing or
blank is an empty answer that gets exactly one bounded reminder turn asking
for the answer JSON in the content part; the reminder reaches the model
through the payload notices, is not charged against the model-call budget,
and is removed again once a nonempty answer arrives. The one-reminder
allowance is per empty episode: it is restored after a successful answer,
while consecutive empty replies stay capped, so a later reasoning-only
reply in a long session gets its own reminder instead of ending the
launch. A second consecutive empty reply ends the launch without approval
and still records a pending self-check as incomplete. Replies
without a `choices` list - a plain answer dict from another runtime - pass
through unchanged, so ordinary models keep their exact previous behavior.

## Test

Run `python3 tests/mw-launcher-context.py` from `v3/`. It covers the exact
570094-character three-read fixture, a fake-model sequence that accumulates
reads beyond the limit, notices on every trimmed call, permanent single
evictions across repeated payload builds, deliberate rereads, bounded trim
cycles, a single oversized mandatory payload, builder and reviewer fake-model
paths, strict gate enforcement (empty, partial and non-boolean gate sets),
installation-specific extra gates (failing, truthy and passing), approval
coercion refusal, the exact candidate-revision guard (missing, null, empty,
non-string, wrong and matching revisions), reserved-key collision rejection,
builder self-approval refusal, and termination without an approval or
unbounded model calls. Bounded replacement notes on read replies (one
line, truncated, newest few kept, including first-read and post-eviction
notes), the deduplicated bounded recent path history (paths only,
surviving eviction), shedding of optional metadata and notices before any
eviction of a near-limit newest source, and count-only auditing without
private contents are exercised, including a long read sequence against a
near-limit source with forced evictions, and an idempotent second
`payload()` call after notices were shed. The reread-loop supervision is
covered offline too:
the recorded #6012 loop (280+ rereads, one incident, one doctor call, the
cooperative notice served without interruption or a turn cap), a healthy
large exploration with real evictions, evictions without rereads, a normal
long test, a stale epoch, deduplication across repeated threshold crossings,
restart and recovery through the snapshot, and the Doctor protocol end to
end including the fallback when the Doctor is absent, failing or slow. An
offline fake OpenAI-compatible server covers a reasoning part followed by a
valid JSON answer, a reasoning-only reply that gets exactly one reminder
and a retry not charged against the model-call budget, a second empty
reply ending the launch, a choices reply without reasoning, and the
unchanged ordinary model whose answer dict never enters the OpenAI path,
with assertions that no reasoning text is ever stored.
The Go supervision runs `go test ./internal/loopwatch/ ./internal/runner/`:
the watch and the bounded progress tail, and in `internal/runner` the
recorded loop reaching a fake Doctor once through `doctor.Call`, a healthy
large exploration, a normal long test, a stale epoch, restart and recovery,
the fallback without a Doctor and the end-to-end launcher path.
The tests use disposable in-memory
fixtures and fake models only; nothing touches a live installation or a
downstream application.

## Repair checkout protocol (shared adapter contract)

When the ledger returns an accepted submission for repair, the Coordinator prepares the Builder checkout from that submission reconciled onto current trusted main with a Git three-way merge (see [recovery.md](recovery.md)). Every launcher, native or patch-based, follows the same contract so existing changes remain in the submitted result:

- **The checkout already holds the prior work.** `MW_PRIOR_SUBMISSION` is the rejected head. HEAD and `MW_REPAIR_START` equal `MW_BASE`, and the prior submission is staged on top as a three-way reconciliation, so the final submission is one complete change whose only parent is current main. `$HOME/previous` is a reference copy, never a source to overlay files from. It is writable, so read-only use is a convention.
- **Full submissions commit on top of HEAD.** A launcher that stages the whole working tree commits the staged reconciliation together with its repair. It must not reset or unstage, restore files from `MW_BASE` or copy files from `$HOME/previous`, which would drop the implementation or overwrite newer main. `git merge --abort` does not work after the squash merge. Because the reconciliation is staged in the index, removing a file added by the prior submission requires `git rm -f <path>` (or removing it from the working tree and staging with `git add -A`).
- **Incremental patches apply to the checkout as it is.** Generate and apply patches against the reconciled working tree, not against `MW_BASE` or the previous submission, then commit including what is already staged, for example with `git commit -a` or `git add -A`. The prior implementation is already staged, so a patch that only adjusts a test still submits the implementation. Conflicted paths are still checked at submission as described below.
- **Resumed repairs keep the contract.** With `MW_RESUMED=1` the Coordinator repeats the same reconciliation on the same base and restores the saved edits on top. The saved edits are measured against a snapshot of the reconciled checkout exactly as the Builder received it, so the prior implementation is staged again, a patch launcher that commits with `git commit -a` still submits it, edits that restore base content or a prior deletion survive, and untouched conflict files are never saved. Saved deletions are applied before any saved file is written, so a directory/file conflict resolved by keeping the file side resumes too. Conflicted paths the Builder edited and cleared of conflict markers are staged; untouched conflicted paths (including marker-less modify/delete, rename/rename and directory/file conflicts) and paths that still carry conflict markers keep their unmerged entries. A restored prior deletion returns untracked, so stage it with `git add -A`.
- **Conflicts are explicit and checked at submission.** When `MW_REPAIR_CONFLICTS` is set, the file lists paths with unmerged index entries; content conflicts also carry conflict markers labelled `HEAD` and the full `MW_PRIOR_SUBMISSION`, while modify/delete, rename/rename and directory/file conflicts have no markers. Show them to the model with the original criteria and the rejection findings in `MW_REASON`. A plain `git commit` refuses while unmerged entries remain, but `git commit -a` and `git add -A` collapse unmerged entries into whatever the working tree holds, including Git's renamed conflict copies such as `x~HEAD` or `x~<prior>`, so Git alone does not stop an unresolved conflict from being committed. The Coordinator therefore compares the submitted commit with a snapshot of the checkout as received. A submission fails when a listed path still contains the closing marker line naming `MW_PRIOR_SUBMISSION`, when a listed path is committed exactly as received (for example a modify/delete file left with main's content, which would silently drop the prior's intentional deletion, both rename/rename targets, or a directory/file conflict left as is), when one of Git's renamed conflict copies is still committed, when it has no commit, or when its tree equals the clean reconciliation or, with conflicts, the checkout as received. To keep a conflicted path exactly as received on purpose, write the path on its own line to the file named by `MW_REPAIR_KEEP`; the attempt log records each kept path for the independent review. Other marker-like lines, such as documented examples, are legitimate content.
- **Gates are unchanged.** The final head is tested, reviewed and validated independently. A launcher never approves its own repair.

Rollout is operator-coordinated. The reconciliation ships with the Coordinator binary and needs no adapter change for launchers that already commit on top of HEAD. Launchers that commit with `git commit -a` or `git add -A` now see conflicts committed as received refused instead of accepted, so they must resolve them or declare deliberately kept paths in `MW_REPAIR_KEEP`. Each operator checks their launcher against this contract and schedules any change through their own installation process, one installation at a time after a builder repair item ran end to end. This change edits no deployed adapter, and any OHuck launcher change happens only through p24. Upgrade while dispatch is drained or between builds: checkpoints written before the upgrade resume unchanged, and only repairs that start after the upgrade reconcile. Rollback restores the previous binary; checkpoints written with the new fields stay readable.

## Rollout

1. Confirm the current remote launcher hash with its operator first. The hash
   is unverified and rollout must not start before the operator records the
   expected digest for the launcher copy each installation runs. The live
   OpenSDR subscriptions launcher was observed read-only as
   `fa31f80a8215ebdcabe2cbb7685cebc7e2762d61b91f17eca19bfdc2839ab5ba`
   (aborting above 550000 serialized characters); that observation does not
   replace the operator's own confirmation.
2. Install the helper once per host in a trusted location outside every
   candidate checkout (for example `/srv/mainworks/bin/mw-launcher-context`),
   owned by the service user, mode 0755, next to the existing trusted
   scripts.
3. Stop dispatch, or drain the affected items, so no launch runs mid-change.
4. Switch one installation's launcher to build its context through the
   helper, keep the launcher's own
   `require(len(json.dumps(context)) <= 550000)` in place as a second gate,
   and run one builder item and one reviewer item end to end.
5. Compare the launch transcripts: evictions must appear as launcher notices,
   the serialized context on every model call must be at most 550000
   characters, each distinct eviction notice must appear exactly once, and
   verdicts must still come from the existing exit codes, receipts and review
   gates.
6. Roll the remaining installations out the same way, one at a time.

## Rollback

The helper is additive and stateless. To roll back, stop dispatch, point the
installation's launcher back to its previous copy (or re-set the unbound
environment), and restart. No state, ledger row or receipt references the
helper, so a rollback needs no data migration. Keep the previous launcher
copy in place until step 5 of the rollout has passed on that installation.

## Scope

No changes to downstream applications or live installations are part of this
change. Keep all existing path, isolation, review, cost and proof checks.
