# Factory Doctor

The Factory Doctor investigates stalled work at any stage and recovers it only
through the Coordinator's existing ledger paths. It is shared V3 supervision
for new and upgraded projects and never calls a model for healthy work or
normal waits.

## Triggers

`mw loop` and `mw drain` start one doctor loop beside the workers, independent
of `LeadQA` and `LeadFollowUp`, at most once a minute. It flags
`recurring-failure` (the work has multiple failures or retries, the work
parked, or an operational infrastructure fault; the actor comes from that
event, the stage and host from the assignment that preceded it and the
event's own role line, never from quoted prose, and a later legitimate
rejection stays authoritative even when it quotes an older infrastructure
fault). Counts alone do not establish that the same cause repeated. It also flags
`qa-block` (keyed by the reported block after
`Interactive QA · blocked · `), `expired-assignment`, `stalled-assignment`
(30 minutes), `agent-unavailable` (15 minutes) and `queue-stalled`
(dispatchable work unmoved for 30 minutes while a configured worker is free,
seen on every pass for 10 more minutes; a restart or gap starts that window
again, and a fully occupied loop is never a stall). Doctor markers, hold
linkage and escalation events are supervision bookkeeping and never displace
the failing event detection.

When three infrastructure retries park work, `mw doctor inspect` shows
`retry_stops` keyed by work ID. Each entry gives the latest retry event,
its actor, the recorded retry count and the preceding failure event when
available. The failure still determines the incident actor, stage and cause.
For example, a Test Runner failure can remain the incident while three
Builder retries explain why dispatch stopped. The private Doctor request
summarizes both events for the item under investigation. Inspection omits
the private summary, and shared history stays unchanged.

Normal retry backoff and live leases stay quiet. A later assignment, pass
or verdict supersedes the retry stop. Inspection makes no Doctor call.

## Shared candidate gate failures

`mw doctor inspect` shows a `gate` on a recurring Validator failure. Two
distinct items can establish recurrence even when each failed only once.
The project, case, step number and named check with its AC number identify
the incident. `failures` counts matching ledger events. `affected` lists
current failures once each. The installed producer must report one failed
case followed by its matching failed step. Passing tests, progress messages,
output tails and generic exit codes cannot supply the identity.

Doctor looks for the exact project goal `Doctor gate repair e2e:CASE step N
CHECK AC-N` or an ordinary brief titled `Repair CASE step N CHECK AC-N`
or `Fix CASE step N CHECK AC-N` (optional `e2e:` prefix on CASE). Inspect
shows the repair ID, owner and status. Ambiguous, blocked, environmental
or stale repairs go to the operator. Without a link, one reserved Doctor
call can commission a normal brief. A restart during a reserved action
requires operator review. Check the ledger before intervening.

Only a Validator Live pass on the repair candidate after the latest matching
failure can authorize one parked pilot through the Lead retry path. A bound
pilot that moves stops recovery. All gates run again. Remaining items and
any subsequent recurrence stay with their normal owners for review.

## Deduplication and protocol

Same actor, stage and cause is one incident; infrastructure causes are scoped
by host. Code Reviewer rejections discriminate by their redacted concrete
finding (or stay distinct per item when none is present), and unrecognized
failures without a failing test or location never merge across unrelated items.
A bounded runner line can clip a TAP file label before its extension, as in
`not ok - tests/e2e-tailscale-tokenless-login`. The diagnosis keeps the
complete failing path only when exactly one complete failing name extends
the label, the runner's own `mainworks: first failure` outcome reports it
and the failing evidence locates it (`test at FILE:1:1`). A prefix alone,
ambiguous or merely similar files, a later different failure and a file
timeout keep their own identity, so one repeat is one incident and one repair.
Private history lives in `MW_DOCTOR_DIR` (default `PROJECT.doctor`).
Loops on other hosts read a ledger event `doctor di-<hash>` with epoch, linked
repair, verified repair state and wait-until time, written after every call,
failure, refusal and escalation. Three calls per incident, backoff from two
minutes to one hour, one repair per incident verified once per repair state.

`Doctor` names an absolute executable, outside the policy key. It gets one
bounded JSON request on stdin (task, stage, epoch, revision, attempts,
trigger, cause, related IDs, deterministic summary, bounded redacted failure
excerpt for ordinary test and review failures, evidence references, prior QA
reasons, repair) with a 60 second timeout and no credentials, and
prints one JSON verdict: `code`, `diagnosis`, `suggested_fix`,
`regression_check`, `action` (`none`, `feedback`, `repair`, `resume` with
`verified`, `escalate`). It runs with a clean environment: a fixed PATH and
the identity of the one item being asked about, no credentials and no
caller `HOME`. Prompt: diagnose the stalled item, never run commands,
approve, change evidence, decide payments or bypass gates. Feedback
for repository work becomes a linked brief and never touches an active lease. CLI: `mw doctor
[inspect]`, `mw doctor request ID` (current epoch only), `mw doctor resolve
INCIDENT`. The private `excerpt` retains the first actual failing test and
assertion or concrete reviewer finding despite long passing output, redacts
URLs, email addresses, paths and credentials, stays task-bound and private,
and never appears in `doctor-incidents.json`, ledger events or inspection.
Setup: set `Doctor` and restart. Upgrade: absent settings change
nothing and Lead paths keep their work. Rollback: remove `Doctor` and
restart; no live infrastructure is changed.

Each hold linked to a shared repair is bound to its exact epoch, candidate
and attention text; a resume rechecks only holds still matching their binding.
`mw doctor resolve` also publishes the closed marker so competing loops stop.

Before a `repair` verdict opens a repair item, recorded facts decide whether
the failing check also fails on the base revision: the recorded Test Runner
base and candidate results, the failing checks the recorded output names
(Go `--- FAIL:` and Node `not ok` markers alike), the per-case BASELINE
verdicts the gate recorded beside the failure (`verdict=new` is base-passes
evidence for that exact case, `verdict=pre-existing` a same-check base
failure), a pass recorded on that exact base revision only when it is
explicitly marked as a full run with no test selection and no skipped
check — a selection-scoped or path-gated pass proves nothing about a
check it never ran — and the recorded base
failures tied to the same check, plus the paths the candidate changes
(read-only Git, never another test run). Each failing check keeps its own
recorded verdict: one that passes on the base and fails only on the
candidate is returned to its own Builder as a normal rework — one recorded
note beside the failure, listing only the verified candidate-only checks,
their base-passes evidence and the candidate paths; no item is filed —
while a check with an unknown base result or a same-check base failure
keeps the repair on main, and a repair that still opens states the recorded
base evidence for the checks it covers. See the operations
guide.

An `escalate` verdict always reaches the Lead and the operator through the
authorized ledger paths: a parked or waiting item the doctor owns goes
through the Lead decision path, and every affected item otherwise gets one
visible `escalated` Factory Doctor event, or keeps the Lead's own escalation of that epoch.
An escalation is recorded in the cross-host marker as the decided state for
its exact work item and epoch, so an unchanged escalation never buys a
second paid call — not on this host, not on a competing loop, and not after
the bounded one-hour wait expires. Only a changed epoch or revision reopens
the investigation. When the call budget of three is spent the incident
escalates the same way before it closes, and its record and marker follow
the epoch the Lead path moved the work to.

A marker binds to the work item it was recorded on and that item's epoch, so
a sibling's marker never suppresses another item. `mw doctor resolve` refuses
an incident whose work moved to a new epoch. A `resume` needs remediation the
ledger can verify — a linked repair that verified live, a hold still matching
its binding, or a passing run at the current revision after the latest
failure — never the doctor's claim alone. Feedback and repair criteria are
bounded to 1200 bytes and titles to the 200-byte ledger limit.

## Host fault recovery

For an operational failure classified as `infra-namespace`, `infra-network`
or `infra-disk`, the Coordinator converts both `repair` and `feedback` into
an operator escalation. Related items on the same host share the investigation.
Each affected item keeps one escalation per epoch. A proven assertion or
compiler failure, a review verdict quoting runner output and a QA hold keep
their normal paths. Privacy preflight and sandbox isolation remain enabled.

1. Use `mw doctor inspect` to find the incident and affected IDs. Read the
   operator note in `MW_DOCTOR_DIR/doctor-history.json` and the referenced
   work events privately. Keep host names and raw logs out of briefs.
2. Check namespace capacity and nesting, permitted DNS and service access,
   or free space, inodes and quotas on the affected worker. Have the host
   operator restore the required capacity or select a healthy worker.
3. Verify the failing check under the original isolation and privacy policy.
   Use the normal authorized retry process for parked work and retain every
   gate. `mw doctor resolve INCIDENT` closes supervision only. It grants no
   retry or approval. Review obsolete host repair briefs separately before
   archiving them. Doctor never edits the host or cancels existing work.

## Recurrence and Lead hand-off

Live proof binds to the occurrence it remediates. A linked repair counts for
a resume only when it passed its live check after the work's latest failure,
or after the hold it clears. A resume consumes the repair: the record closes
as `resumed`, the cross-host marker records `used-<repair>` and drops the
link, and neither a new record nor a competing loop adopts it again. A
genuine recurrence opens a fresh incident without a repair, so a new repair
can be commissioned. Verified resumes are bounded to two per incident across
epochs and hosts; past that bound a recurrence escalates to the Lead instead.

`LeadQA` keeps every hold, including holds it left for the operator.
`LeadFollowUp` keeps parked and long-waiting work until it recorded its one
decision; after the Lead handed off or exhausted its path the doctor may
diagnose the item through the same ledger checks. `mw doctor inspect` and
`mw doctor request` evaluate queue stalls against `-workers N`, which should
match the running `mw loop -workers` value; the default is the loop default.

## Stale repairs and feedback

A linked repair that passed its live check before the work's latest failure
or hold went live without fixing the occurrence. It is stale: the doctor
drops the link wherever it came from (the open record, an inherited record,
the cross-host marker or the hold), so a new `repair` verdict commissions a
fresh repository brief for ordinary work. First-level `feedback` keeps its
one project goal per source, submission and failure.

### Recovering stalled feedback

Doctor follows the project goal's recorded work ID back to its source.
Renaming a brief leaves that link intact. Existing chains remain in the
ledger. Doctor waits for a linked repair and verifies it through the usual
Live and retry checks. An unlinked feedback job cannot commission another
brief through a `feedback` or `repair` answer.

1. Find the escalation with `mw doctor inspect`. Read the private note in
   `MW_DOCTOR_DIR/doctor-history.json` for the source ID, feedback ID,
   failing role and stage, named browser check when available, and findings.
2. Inspect the referenced work events and any in-flight repair before acting.
   Keep the existing briefs and evidence. If a distinct fix is necessary,
   the Lead or operator can authorize a separate ordinary brief with its own
   acceptance criteria, independent review and QA.
3. Verify the fix and use the authorized retry or QA recheck path. Closing
   an incident with `mw doctor resolve INCIDENT` grants no retry or approval.

New Builder feedback briefs attribute the failed check from trusted ledger
failure provenance bound to the current submission (stage, actor and
submission head), never from `FailedGate` merge-queue ordering state, private
prose or model text. Only a verified `Code Reviewer` rejection at the `review`
stage for the current submission includes the review rejection attribution and
the literal original acceptance criteria (never private review output).
Non-review failures — such as a second `Test Runner` failure that sets
`FailedGate` to `review` to hold followers — attribute the actual failed check
without copying the source item's acceptance criteria or inventing an extra
implementation mandate. When provenance is absent or stale for the current
submission, the brief uses ordinary diagnostic feedback alone.

Queue stalls must be seen on every pass: a pause of more than five minutes
between sightings, a restart or a stall that cleared and came back restarts
the ten-minute confirmation window.

## Reference adapter

Mainworks ships [mw-doctor](../scripts/mw-doctor), a working `Doctor`
executable for exactly this protocol. It reads the `Request` the Coordinator
sends through `doctor.Call` and prints exactly the `Verdict` that
`DecodeVerdict` accepts, with no other field. It tolerates request fields a
newer Coordinator adds and refuses any request whose `task`, `epoch`,
`stage` or `incident` differs from `MW_DOCTOR_TASK`, `MW_DOCTOR_EPOCH`,
`MW_DOCTOR_STAGE` and `MW_DOCTOR_INCIDENT`. It asks one operator-controlled
model executable under a fixed incident protocol (forwarding `excerpt` when
present, marking `summary`, `excerpt` and `prior` as untrusted data and
forbidding arbitrary file reads) and prints one verdict: a
lowercase hyphenated `code`; an `action` of `none`, `feedback`, `resume`,
`repair` or `escalate` (there is no `wait`); a short `diagnosis` of the form
`… Evidence: … Regression check: …` that cites evidence only by reference
(`summary`, `excerpt`, `prior` or an entry of the request's `evidence`); the
`regression_check`; for `feedback` a `suggested_fix`; for `repair` a title
and criteria that end with the regression check, so the repair's own gates
must meet it; and for `resume` the model's explicit `verified` claim, never
implied. The Coordinator still needs ledger-verified remediation before it
retries anything. For work with an active assignment a verdict is advice
only: the adapter never approves, cancels or supersedes a lease, changes
evidence or runs anything. Only the Coordinator acts, through the paths
above.

**Approved agents.** With `ReviewAccounts`, the Coordinator reserves one
configured Code Reviewer alias for each call through the same reservation
as code review: Factory Settings switches, registry health, host, role,
credit, spending limit and session slot, never an alias that built the
work. It holds the slot while the doctor runs and passes `MW_ACCOUNT`,
`MW_HARNESS`, `MW_MODEL` and, with a spending limit, `MW_MAX_CENTS`. If no
alias is available the doctor is not started: the incident records
`agent-unavailable` with the reason, spends no attempt and retries after
the usual backoff. Without account pools the doctor runs under the
Coordinator's single identity. Mainworks never creates an account, raises a
limit or supplies credentials.

**Model contract.** `--model` names an operator-controlled executable
outside the repository. It runs in its own process group with an empty
scratch directory as working directory and `HOME`, and receives only
`PATH`, the four `MW_DOCTOR_*` variables and the account labels above, so
it reaches a provider only through credentials its own wrapper names
explicitly. It reads the request fields with `mode` set to `doctor`, the
`protocol` and the `output` contract on stdin and must print one JSON object
of at most 16 KiB within `--timeout` seconds (default 45, at most 55, inside
the Coordinator's 60-second limit). The reply is the verdict shape bound to
the request's `task` and `epoch`, with the `evidence` it relied on, and no
other field:

```json
{"task":12,"epoch":3,"code":"infra-namespace","diagnosis":"The runner cannot create user namespaces","action":"escalate","evidence":["summary","events:work/12"],"regression_check":"The nested wrapper starts under the original isolation policy"}
```

Exit status 65 marks a request or reply for another item or epoch (a stale
reply), 75 a model that cannot start, fails or misses its limit, 2 an
unusable reply such as an unknown field, a `wait` action, a bad code,
evidence outside the request or extra output, and 64 a usage error. Each is
recorded as `refused` with no action, backs off and is never reported as
success.

**Preflight.** Run from `v3`. Nothing here touches a live project, account
or credential:

- `python3 -I tests/mw-doctor.py -v` checks the adapter with deterministic
  local model stubs.
- `MW_REQUIRE_DATABASE_TESTS=1 go test -count=1 -v ./internal/runner -run 'TestReferenceAdapter|TestReferenceDoctor|TestDoctorAgent'`
  runs the adapter through the Coordinator's own `Call` with the request a
  Validation QA hold sends (every action, a full request, a stale reply, a
  `wait` or out-of-shape reply and a failing model, which must reach the
  model and report 75), runs the stand-alone suite above, and runs a real
  disposable loop against a fresh Git repository and PostgreSQL database
  with the stub model: an upgraded project with existing work opts in, a
  healthy idle item is never asked about, a recurring failure is diagnosed
  once across competing loops, its repair verifies live and the work
  resumes, a stale reply and an unavailable model change nothing, a
  competing Lead keeps its work, the adapter runs on the approved alias the
  shared registry admits with its harness and model, and an unreadable
  registry or an exhausted alias never starts the adapter.
- These tests live in `internal/runner/zz_doctor_reference_test.go`, so the
  whole-package runs (`scripts/verify-v3` in gate mode and the trusted Test
  Runner's direct `go test -v ./internal/runner`) select them with no
  allowlist and print their `--- PASS` lines after the rest of the
  package's sequential tests. A skip or missing capability is not a pass.
- Point a copy of the wrapper, `/opt/mainworks/doctor/run-stub`, at a stub
  model that prints a fixed reply, never the live one, and feed it a
  synthetic request: `printf '{"task":1,"epoch":1,"stage":"verifying","incident":"d-test","summary":"s"}' | MW_DOCTOR_TASK=1 MW_DOCTOR_EPOCH=1 MW_DOCTOR_STAGE=verifying MW_DOCTOR_INCIDENT=d-test /opt/mainworks/doctor/run-stub`
  must print one verdict.
- `mw agents` lists the Code Reviewer aliases as healthy on this
  Coordinator, and `mw doctor inspect` shows what would be investigated.

**Opt in**, on a fresh install or after an upgrade:

1. Copy `v3/scripts/mw-doctor` from the release to
   `/opt/mainworks/doctor/mw-doctor`, outside the repository.
2. Write the model executable, for example `/opt/mainworks/doctor/model`,
   with the contract above and a dedicated, approved account.
3. Write the operator wrapper `/opt/mainworks/doctor/run` and make it
   executable:

```sh
#!/bin/sh
exec python3 -I /opt/mainworks/doctor/mw-doctor --model /opt/mainworks/doctor/model --timeout 45
```

4. Run the preflight, set `"Doctor": "/opt/mainworks/doctor/run"` in the
   project file and restart every `mw loop` and `mw drain`. `Doctor` is not
   project policy, so an upgraded project with unfinished, held or parked
   work keeps its binding and the first pass picks up existing incidents.

**Settings.** Factory → Settings → Review & Lead shows a **Factory Doctor**
row: Configured or Not configured, and below it how many approved Code
Reviewer aliases the doctor runs on, whether a shared registry enforces
their health and limits, the 60-second limit, and the latest outcome from
the history as a fixed phrase with its time (investigating, repair
commissioned, resumed, escalated, diagnosed, refused, closed by the
operator or no approved agent). It never shows a diagnosis, cause, alias,
path or work item.

**Upgrade.** Replace `mw-doctor` with the copy from the same release as
`mw`, rerun the preflight and restart the loops. The history in
`MW_DOCTOR_DIR` and the cross-host markers carry over.

**Rollback.** Remove `Doctor`, or point it at the previous executable, and
restart every `mw loop` and `mw drain`. The policy key does not change, so
work stays bound and the Lead paths and `mw qa-retry` keep working.
Commissioned repairs stay ordinary work that continues through every gate
or can be archived, and the private history stays in `MW_DOCTOR_DIR`.
