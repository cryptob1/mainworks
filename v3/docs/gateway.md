# Trusted gateway review adapter

This document installs the trusted gateway-side review adapter
`scripts/review-gateway.py`. It is the recovery path for the P0 integration
regression demonstrated against the fixture shim shipped with Mainworks
#6089, revision `4c993cfdd8`.

## Supersession of the fixture shim

The #6089 fixture shim (`4c993cfdd8`,
`tests/fixtures/reviewer-truncation/gateway_adapter_compat.py`) and the
usage-log scraper it contained are **superseded, removed from this
checkout, and must not be installed anywhere**. Their demonstrated faults:

- The shim exited 1 and printed no verdict for both `stop` and `length`
  finish reasons, so valid approvals and valid rejections were both dropped
  and every review paid for a reply it never returned.
- Two attempts of one review reserved two dollars: the reservation had no
  per-job deduplication, so a retry spent against a fresh dollar.
- The scraper inferred its own usage record from a shared log position
  (`records[before]`), so a concurrent job's usage row could be attributed
  — and charged — to this job.

The superseding install guidance in `docs/reviewer-truncation.md` has been
corrected accordingly. Synthetic keys and a mock provider are used only in
tests; never point a checkout script at the live provider, and never log
private credentials.

## What the trusted adapter guarantees

One invocation reads one JSON **array** `[task, ctx, number]` on stdin (the
installed gateway protocol; a JSON object is rejected) and the project as
`argv[1]`, one of `mainworks`, `opensdr`, `ohuck` (default `opensdr`). It
validates the task requests an independent review, that `ctx.diff` and
`ctx.test_report` are nonempty strings, that `ctx.revision` is 40 lowercase
hex digits, that the number is ASCII digits, and that `json.dumps(ctx)` is
within 550000 characters, before anything is reserved or paid.

- The job name is `project-review-number-revision`; the project identity and
  the exact review inputs are preserved verbatim (system message is the
  task, user message is `json.dumps(ctx)`).
- Trusted configuration is **inherited from the local trusted review
  module** `review.py`, installed beside the adapter under one
  operator-controlled path. The adapter imports `BUDGET_USD`, `model`,
  `host` and `reserve` from it; there are no local defaults for the model
  id, gateway host or lifetime limit, so an installation can never quietly
  run against the wrong model or budget.
- `review.BUDGET_USD` is the installation's **shared lifetime ceiling**
  (default 5000 dollars across all jobs, ever) — never a per-job cost. The
  per-job maximum is the adapter's explicit `PER_JOB_BUDGET_USD = 1`, which
  covers the original call and the shorter retry together, and every call
  is bounded against that dollar **before** it is made.
- `reserve(path, job)` is the existing trusted reservation: it flocks the
  `reserved.jsonl` **inode itself** (no sidecar lock), checks the shared
  lifetime limit under the lock, and appends one durable
  `{"utc", "job", "usd": 1}` row with fsync. On success it returns None;
  it returns False when the job is already in the ledger and raises
  SystemExit when the lifetime budget is exhausted. The adapter handles all
  three outcomes.
- **Atomic duplicate check and reserve.** Because `reserve()` does not
  itself refuse a repeated job, the adapter performs its duplicate check
  and the `reserve()` call inside ONE critical section: an exclusive flock
  on the ledger directory serializes concurrent adapter invocations sharing
  that ledger. Two simultaneous invocations of the same job can never both
  pass the check and reserve two dollars; exactly one reserves and pays,
  the other exits 1 without calling the provider. The check addresses the
  same absolute `REVIEW_GATEWAY_LEDGER/reserved.jsonl` path that is handed
  to `reserve()`, so the dedup can never go vacuous against a differently
  resolved ledger. `reserve()` is called exactly once per invocation.
  A repeated invocation never spends against a used reservation, while a
  distinct authorized job reserves fresh. The `length` retry happens
  inside the same invocation and shares the original dollar.
- Cost is bounded **before** each call from the model's verified catalog
  metadata — nested under `metadata` in the gateway catalog — using the
  verified `context_length` (at most 1048576) plus the 4096-token output
  cap, with `input_tokens` at most 0.2, `output_tokens` at most 0.6 and
  `cache_read_tokens` at most 0.2 per million tokens. Catalog verification
  happens before the reservation, so a fail-closed verification never
  strands a dollar. Unknown costs and malformed usage fail closed, and a
  paid response whose token counts exceed the verified context length or
  the 4096 output cap is malformed.
- Every paid provider request appends `{"job": job, "usage": usage}` to
  `usage.jsonl`. The row carries the job name so accounting never depends
  on shared log positions — the scraper's fatal shortcut. Spending is
  tracked privately in the process. No cents or finish reason is written
  to that log.
- Content is returned only on `finish_reason` `stop`. A `length` finish
  gets exactly one retry inside the same reservation, carrying the partial
  answer and asking for a shorter complete answer. A repeated `length`, any
  other finish reason, a refusal, or a verdict that fails the independent
  revision-bound shape check (exact keys, this exact revision,
  approve/reject, nonempty reason within 4 KiB) ends the launch with exit 1,
  no output, and zero partial verdicts.

## Installation

Deploy the adapter and the trusted review module together under a versioned,
operator-controlled path outside every checkout, for example
`/usr/local/lib/mw-review/`, keeping `reserved.jsonl` and `usage.jsonl` in
that same private directory:

```sh
install -m 750 v3/scripts/review-gateway.py /usr/local/lib/mw-review/review-gateway.py
install -m 640 v3/scripts/review_reply.py /usr/local/lib/mw-review/review_reply.py
# review.py is the existing trusted gateway module; it stays where it is.
```

### Reply protocol adoption

Installed next to it (above), `review_reply.py` is the ONE shared reply
contract: the adapter delegates final verdict validation to
`review_reply.check_reply` instead of keeping its own copy of the shape
check. Its default keeps this adapter's installed legacy three-key reply
contract exactly as before, so existing callers are never silently
changed. Setting `REVIEW_GATEWAY_REPLY=structured` opts the adapter into
the complete structured protocol (findings, blocking subset, verdict after
the reasoning, decision follows the findings); a verdict that contradicts
its own blocking findings then fails closed with no printed verdict, the
same inconsistency the shared launcher blocks end to end. The final gate
is always the launcher: `scripts/review-launcher` requests the structured
protocol by default (`REVIEW_REPLY_LEGACY=1` for the explicit compatible
legacy mode) and never lets a contradictory approval decide the exit.

The adapter resolves the ledger against `REVIEW_GATEWAY_LEDGER` and hands
`reserve()` that same absolute path; the installed `review.py` must resolve
the ledger names it is given against that same directory (`REVIEW_GATEWAY_LEDGER`)
so the duplicate check and the reservation always address one ledger file.

The operator key is provided only through the private runtime environment of
that account — never in a checkout, project file or log:

- `REVIEW_GATEWAY_KEY`      the operator key (required; missing key fails closed)
- `REVIEW_GATEWAY_LEDGER`   directory for `reserved.jsonl` / `usage.jsonl`
- `REVIEW_GATEWAY_TIMEOUT`  provider request timeout in seconds (default 300)

The model id, gateway host and lifetime limit come from `review.py` and are
deliberately not overridable here.

## Serving bounded file reads from machine A: the one caller contract

The SSH caller holds the candidate checkout on machine A and sends
`[task, ctx, number]` to machine B, where the trusted adapter
(`scripts/entry.py`) runs. There is no shared filesystem, `ctx.files` may
start empty, and only the fixed A-to-B channel exists: no reverse route,
no second host, no credential forwarding and no repository preload are
authorized. When the reviewer replies with a bounded read request - one
JSON object `{"revision": <rev>, "read": [...]}` (the revision must equal
the assigned one) or `{"read": [...]}` - that is not a verdict. Each
entry is a relative path (a whole-file request) or a byte range
`{"path", "offset", "length"}`. When no source bound to the job on B (the
caller's `files` snapshot, the per-invocation candidate-root binding)
can serve the request AND the trusted caller-side transport is present,
the adapter emits ONE machine-readable frame on stdout
`{"mw-read": {"revision", "job", "requests": [{"path", "offset",
"length"}, ...]}}` and waits on stdin - inside the SAME authorized job,
the same reservation and the same one-dollar per-job maximum. It never
holds a checkout and never opens a connection of its own. A byte-range
request is only ever framed over the in-band transport: without the
`mw-bind` header (a legacy or plain caller) it fails the job closed
instead - the caller's stdout never receives an `mw-read` frame and the
adapter never blocks waiting for a reply that cannot come.

A read request that violates a SERVING bound - a bad range, too many
entries, duplicates, a batch over the per-turn byte bound - is refused
by the adapter BEFORE any read frame is written and BEFORE anything is
served, and becomes a bounded repair-feedback turn INSIDE the same
reservation: the model is told the fixed reason (at most
`MAX_READ_REPAIRS` = 2 repairs per job) and may retry with a corrected
request or give the verdict. One malformed turn therefore never strands
a job after the reply that carried it was paid for; only when the
repairs are exhausted does the job fail closed with no verdict. An
UNSAFE path is a security refusal, not a bound: it fails the job closed
immediately - never framed, never repaired, exactly like the installed
contract.

The only supported caller of the read continuation is the trusted
invocation wrapper `scripts/review-source`, running on machine A,
replacing the plain adapter command in the entry (one caller, one
contract - never a dual caller, never a host change):

- argv     `review-source '<adapter command over the fixed A-to-B ssh>'`
           - the operator's deployed adapter command, unchanged, as one
           argument. Everything the adapter needs on machine B travels in
           that command string (over ssh it is interpreted by B's shell,
           where B-side configuration - the operator gateway key, the
           ledger, the model - belongs). The wrapper forwards only a
           MINIMAL environment (PATH, HOME, TMPDIR, LANG, LC_ALL, TERM);
           the caller's full environment, and in particular any gateway
           key present on machine A, never reaches the adapter command or
           its children. The job binding (project, number, revision) and
           the remaining-seconds budget travel IN BAND as framed lines on
           the same stdin channel - environment variables do not survive
           an ssh hop, so NOTHING the wrapper needs B to know travels as
           an environment variable.
- stdin    ONE `{"mw-hello": true}` launch-handshake line, then the
           launch payload `[task, ctx, number]` as ONE JSON document on
           ONE line (forwarded verbatim to the adapter), then ONE
           `{"mw-bind": {"revision", "job", "project",
           "request_seconds"}}` header line (forwarded verbatim to the
           adapter, which validates both against the payload before
           anything is reserved).
- handshake the adapter answers the hello line with ONE
           `{"mw-ready": true}` line on stdout - immediately, before
           reading further - so the wrapper MEASURES the whole launch
           latency (ssh connect, remote shell, Python startup) before it
           sends the bind budget. The ready line is consumed by the
           wrapper and never forwarded; a command that prints something
           else first (or prints nothing within the bounded ready grace)
           is launched anyway, exactly like the legacy behaviour.
- framing  the adapter writes one `mw-read` frame per read turn; the
           wrapper answers one line `{"mw-source": {"revision", "job",
           "files": [{"path", "offset", "data", "total"}, ...]}}`
           with one entry per requested range, in order (repeated ranges
           of ONE path are distinct entries, so a single turn can cover
           a file longer than one chunk; `offset` is the byte offset the
           content actually starts at - it equals the requested offset
           except when the wrapper backed up to a UTF-8 character
           boundary). Any adapter stdout line that is not a read frame
           is the start of the verdict; the wrapper buffers it and prints
           the complete verdict only after the adapter exits 0 inside
           the deadline with a nonempty verdict, and propagates the
           adapter's own exit status otherwise (a failed run prints no
           verdict; a signal death propagates the conventional
           128+signal status).
- binding  the wrapper is configured with `MW_REVIEW_REVISION` (the
           exact assigned 40-hex revision) and `MW_REVIEW_JOB` (the job
           name `project-review-number-revision`, project one of
           mainworks/opensdr/ohuck) - computed PER LAUNCH in the entry,
           never a static environment export. BEFORE the adapter is
           launched - before anything is reserved or spent - the wrapper
           checks the payload's `ctx.revision` and its number against
           `MW_REVIEW_JOB` (project, number and revision must all
           match), derives the bound project from the job name, and
           BINDS the adapter to that project through the in-band header
           line, which the adapter validates against the payload's
           revision and number BEFORE its first reservation: the
           reservation always lands under the bound project BY
           CONSTRUCTION, whatever the command string's other arguments
           look like, and because the header travels the same pipe as
           the payload, an ssh hop cannot drop it. It also verifies a
           retained ref for the assigned revision exists; anything else
           refuses with no adapter run at all. Every read frame's
           revision and job, and every source reply's revision and job,
           must equal the binding on BOTH sides. Deployed commands MUST
           pass the project explicitly in the adapter command (the
           operator's `entry.py adapter <project>` form): a command with
           no project argument only completes when the in-band header
           binds one, and then the project - and with it the ledger
           account the job lands under - is chosen by that binding
           alone, so the caller's command on B must be trusted to name
           the intended project rather than leaving the choice to the
           channel.

Source is served ONLY from the retained refs of the assigned revision in
`MW_REVIEW_CHECKOUT` - `refs/mw/candidates/<rev>` or
`refs/mw/submissions/<rev>`, each verified by `git rev-parse --verify` to
resolve to EXACTLY the assigned revision BEFORE the adapter is launched.
The verified commit is immutable, so the later per-file `git show
<rev>:<path>` cannot race the pre-launch check into serving another
builder head; the checkout's mutable HEAD is never consulted. Only
regular BLOBS are served (`git cat-file -t` must answer "blob"), so a
directory tree listing can never pass as byte-exact source, and content
must be valid UTF-8 as a whole. Served chunks never split a UTF-8
sequence: when a multibyte character straddles the byte bound, the
served chunk is SHORTENED at the end (never split), so every served end
offset is a real character boundary; and a requested start offset that
lands inside a multibyte sequence is served from the START of that
sequence - the served END stays exactly where the requested end was
(never past offset+length; the adapter's coverage ledger treats the
actually served bytes as authoritative when a backed-up start makes a
full interior chunk fall a few bytes short) and up to three already-seen
bytes are re-sent at the front (reported as the entry's "offset" and
merged into the coverage ledger, never double-counted) - instead of
being refused, so the continuation guidance never names an offset the
wrapper cannot serve and no job can ever be stranded by following its
own guidance.

Bounds, enforced identically on BOTH sides and BEFORE anything further
is served or paid: at most 65536 bytes of REQUESTED range per served
chunk (a backed-up chunk re-sends at most 3 already-seen bytes and never
ends past the requested end; byte ranges via `offset`/`length`), at most
8 entries per turn (bare paths included - every entry of a framed turn
is answered), and at most 262144 REQUESTED bytes of explicit ranges per
turn, checked up front by the adapter BEFORE any read frame is emitted:
the EXPLICIT byte ranges of one turn count with their requested bytes,
and EVERY canonical whole-file entry (a bare path, or a
`{"path", "offset": 0, "length": 65536}` dict entry - exactly the shape
the wrapper budgets as canonical) counts ONE reserved byte, so up to 8
bare paths always fit one turn and every canonical entry keeps a
servable share. The wrapper serves canonical entries out of the turn's
remaining served-byte budget with an equal share each: small files
complete in full in one turn; a file longer than its share is answered
with the first bounded chunk plus exact per-entry continuation guidance
(never a refusal), and its remaining ranges are requested explicitly in
later turns. A turn whose explicit requested bytes plus the canonical
count would exceed the bound is refused by the adapter right there -
before the frame is written, before the wrapper serves anything, and
before any additional spend - as a repair-feedback turn (see above), so
the acceptance decision matches EXACTLY what the wrapper will serve, and
no accepted request can ever be refused or re-costed after the reply
that carried it was paid. At most 4 read turns per job - all inside the
one reservation, and every call still cost-bounded against the same
per-job dollar before it is made. Unsafe paths (absolute, `..`, `.git`,
trailing slash, out-of-set characters - ordinary tracked names such as
`.github/workflows/ci.yml` or `_foo.py` are admitted) are refused by the
adapter and never framed, so the checkout holder is never asked for
them.

A verdict that arrives while a requested path still has unserved bytes
fails closed: a whole-file request for a file longer than one chunk is
answered with the first bounded chunk plus PER-ENTRY range guidance
stating the exact next byte offset actually served (always on a UTF-8
character boundary, never a static chunk size) and the exact remaining
ranges of that file that fit one turn, and the reviewer must request the
remaining ranges before ANY verdict is accepted - a prefix read can
never be mistaken for a whole-file read, and no partial-source verdict
is ever printed or settled.

Fail-closed is absolute for reads: a closed stdin (a plain single-shot
caller with no continuation), a missing or untracked path, a retained
ref that does not resolve to the assigned revision, non-UTF-8 content,
an oversized, malformed, wrong-revision, wrong-job or non-encodable
source reply, a deadline expiry, a fifth read turn, a third refused
repair - every one of them FAILS the job with no verdict, no approval.
An unavailable required read can never be answered by a later verdict.
The continuation requires the EXPLICIT in-band `mw-bind` header from the
wrapper: a caller that closes stdin after the payload line has no
transport (the old fail-closed behaviour), and a caller that holds
stdin open WITHOUT a header fails closed at the bounded header read
inside its own request budget - never held open indefinitely; the
header read LOOPS until a newline arrives or its grace expires, so a
header split across ssh channel packets is buffered and parsed whole,
never parsed partially. Accounting stays exact: one durable reservation
per job, one usage row per paid call, at most the original call, one
length retry, two repair-feedback turns and four served read turns,
settled replays still refused, concurrent replays settled by the
per-job lease. Every stdin read on B - the launch payload line, the
bind header and every awaited source reply - is bounded by the SAME
remaining-invocation budget that arrives IN BAND in the header
(`request_seconds`, the wrapper's remaining whole-invocation time
MEASURED AFTER the launch handshake, reduced by a small transport
allowance, also mirrored to the adapter's provider requests), so a
stalled or half-written frame can never hold the job open past the
caller's window; because B anchors that budget at its OWN process
start - always earlier than the wrapper's post-handshake measurement -
B's window ends strictly BEFORE the wrapper's absolute deadline,
whatever the launch latency was: the handshake bounds both ends to the
actual remaining window INCLUDING startup. The wrapper's
whole-invocation deadline (`MW_REVIEW_SECONDS`, default 220 s -
strictly inside the 225 s caller command timeout) is armed BEFORE the
launch handshake is started and is ABSOLUTE - the pre-launch probes
never restart the clock, and the watchdog is never disarmed between the
probes and the launch (the child slot is filled in atomically, so no
expiry window can miss the adapter's process group) - and on expiry the
wrapper kills the local ssh client's whole process group; the in-band
`request_seconds` is what stops the remote side, because B's own
bounded reads and provider requests all sit inside the same forwarded
window and no environment variable is involved.

### Deployment prerequisites

- Machine A: install `scripts/review-source` at a versioned,
  operator-controlled path outside every checkout (for example
  `/usr/local/lib/mw-review/review-source`, mode 0755), replace the
  entry's plain adapter command with the wrapper call, and export
  `MW_REVIEW_REVISION`, `MW_REVIEW_JOB` and `MW_REVIEW_CHECKOUT` in the
  caller's private environment (plus the optional whole-invocation
  `MW_REVIEW_SECONDS`; leave it unset to get the built-in 220 s default
  that stays inside the caller's 225 s command timeout). Verify the
  retained ref `refs/mw/candidates/<rev>` (or
  `refs/mw/submissions/<rev>`) is published for every assigned revision
  before launching - the wrapper refuses pre-spend when it is missing.
  The per-launch values are computed by the entry for every launch and
  must be passed per launch, never installed as static exports.
- Machine B: the adapter is `scripts/entry.py` deployed with the
  existing trusted `review.py` (and `review_reply.py` where the
  structured protocol is used) at the operator-controlled path, and its
  adapter commands name the project explicitly (`entry.py adapter
  <project>`). Its changes for the continuation are the stdin framing
  (the launch handshake line, then one payload line followed by the
  in-band `mw-bind` header line instead of `json.load`), the bounded
  transport, the in-band project binding, the bounded stdin reads and
  the repair-feedback turns; it opens no connection of its own and needs
  no host authorization, and NO environment variable crosses the ssh
  hop for the binding or the deadline. A command that omits the project
  argument is accepted ONLY for a launch that carries a valid in-band
  header, and then runs entirely under the project that header binds.
  Legacy behaviour is preserved for every caller that does not use the
  handshake: a caller that never sends `{"mw-hello": true}` never
  receives `{"mw-ready": true}`, and its stdout remains exactly the
  validated verdict.
- The wrapper's local Git probes never see `REVIEW_GATEWAY_KEY`; the
  adapter command receives only the minimal environment listed above,
  and carries its B-side configuration (key, ledger, model) in the
  command string or machine B's own environment.
- Offline verification before enabling: drive the real pair with
  `python3 tests/review-gateway.py` (see Test below).

### Migration and rollback

Migrate per installation in one step: stop accepting launches, swap the
entry's adapter command for the wrapper call AND deploy the upgraded
`entry.py` on B in the same step (one caller contract, one matching
adapter), resume. Run only ONE caller contract per installation: do not
run the old single-shot entry and the wrapper side by side for the same
job - a job is reserved once, and the loser of a replay is refused, but
dual callers complicate attribution and are not supported. Jobs whose
reviewer never asks to read behave exactly as before. The adapter is
backward compatible: a single-shot caller that closes stdin after the
payload line still works, and a read request that no bound source can
serve then fails closed (exit 1, no verdict) - that is the
missing-source guarantee, not a defect. A legacy caller that holds
stdin open but sends no `mw-bind` header fails closed at the bounded
header read (its stdout never receives an `mw-read` frame - for bare
paths and for byte ranges alike - so no legacy caller can mistake
framing for verdict text or be held open by its own request); unlike
env-forwarding, the in-band header is an explicit opt-in that an ssh hop
cannot drop silently.

Roll back by restoring the previous entry command (plain adapter) and
the previous adapter with the same ledger: formats, inode lock and
reservations are identical in both directions, and no ledger or usage
migration is needed. A rollback never reintroduces approvals without
source: without the wrapper, a reviewer's read request fails the job
closed, and the reservation keeps its dollar.

## Coordinated upgrade

Upgrade every installation that still runs the #6089 shim or the usage-log
scraper in one coordinated step:

1. Stop accepting new review launches and let in-flight launches finish or
   drain.
2. Replace the entry point with this adapter next to the existing trusted
   `review.py`; remove the shim and scraper files.
3. Resume accepting launches.

Ledger compatibility, stated precisely: the adapter reads and writes the
same `reserved.jsonl` inode-lock protocol and the same
`{"utc", "job", "usd": 1}` row shape as the trusted `reserve()`, so
reservations made by any gateway version remain durable and are honored by
the lifetime limit. It is **not** behavior-compatible with the shim's
re-spend: where the shim would run a second paid attempt of an already
reserved job against a second dollar, the adapter exits 1 without calling
the provider. That is the fix, not a migration concern — step 1 exists so no
legitimate retry is cut off mid-upgrade. No ledger migration is required in
either direction, and `usage.jsonl` rows are unchanged in shape (the adapter
adds the job name to every row; the shim's position-inferred rows need no
rewrite, only no new ones). The directory-flock critical section is taken
only by this adapter version; during the upgrade window, mixed
adapter/shim processes for the same job are excluded by step 1, not by the
lock.

## Rollback

Restore the previous adapter (or shim, if rollback is forced) at the entry
point, keep the ledger directory as it was — both directions use the same
`reserved.jsonl` and `usage.jsonl` formats and the same inode lock — and
restart the review entry. Reservations made by the adapter remain valid for
the lifetime limit under either version. Understand before rolling back that
the shim re-spends on repeated attempts; rollback should follow the same
stop → replace → resume sequence.

## Test

Offline, no live provider, no real credentials:

```sh
python3 tests/review-gateway.py
```

It drives the real production entry point for all three projects against a
local mock gateway and a FAITHFUL mock of the installed trusted review
module (lifetime-ceiling `BUDGET_USD`, `reserve()` returning None on
success, False on a duplicate job and raising SystemExit on lifetime
rejection; the installed array protocol, nested metadata catalog,
inode-locked reservation). It covers a valid stop, length then stop,
repeated length, duplicate invocations rejected without spending,
simultaneous distinct jobs, simultaneous same-job invocations (exactly one
reserves and pays), the inode-lock counterexample, the explicit per-job
dollar bound, reserve returning False, SystemExit lifetime rejection,
missing and malformed usage, refusal, wrong revision, insufficient budget,
structurally bad provider answers, non-object catalogs, input validation,
defaults, and the ledger invariants: one dollar total reserved per job, one
usage record per paid call, zero partial verdicts, and no live calls.
