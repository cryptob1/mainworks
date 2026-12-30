#!/usr/bin/python3 -I
"""Trusted entry point for the shared DeepInfra review path (launcher side).

Two subcommands, deployed together with the existing trusted review module
`review.py` under one versioned, operator-controlled path outside every
checkout (the module provides BUDGET_USD, model, host and reserve(); there
are no local defaults for the model id, gateway host or lifetime limit):

entry.py probe
    Report the remaining LIFETIME USD of the shared review reservation
    ledger (reserved.jsonl, {"utc", "job", "usd": 1} rows) against the
    trusted module's review.BUDGET_USD ceiling. Read-only: it takes the
    ledger's shared lock, reads and validates, and releases WITHOUT
    WRITING anything - no ledger file, no `__pycache__`, nothing. It never
    reads stdin (safe with empty stdin) and makes no provider call. It
    needs NO key: it makes no provider call, so readiness is not part of
    its answer; the adapter's own fail-closed key lookup is the readiness
    check (see docs/review-bridge.md). The ledger directory is
    REVIEW_GATEWAY_LEDGER or, unset, this script's own directory, so the
    probe works with only HOME and PATH forwarded.

    STDOUT IS ONE BARE NUMBER: the remaining lifetime USD printed as a
    plain decimal (for example `4997.00`). Real Mainworks
    subscriptions/probe reads the whole stdout with Number(...), so any
    wrapper text or JSON would be read as NaN and reported as exhausted.
    Nothing else is ever printed to stdout.

entry.py adapter <project>   (also accepted: entry.py <project>)
    The trusted launcher-side adapter: ONE priced process integrating the
    #6102 gateway contract directly. It speaks BOTH installed caller
    contracts on stdin, so replacing nothing and changing no caller is
    required - an operator points the caller's existing entry at this
    script with the project named explicitly as argv (mainworks, opensdr,
    ohuck; there is no silent default):

    - the gateway protocol: one JSON array [task, ctx, number] - exactly
      what the real paid_gateway launches (`python3 -I <adapter>
      mainworks`, HOME and PATH forwarded). Task, context revision and
      launch number come from the payload, validated like the installed
      gateway-side adapter (review-gateway.py), and the VALIDATED ctx is
      serialized verbatim as the provider user message - whatever the
      real caller put in the ctx (its diff, test report, paths, files
      snapshot) reaches the reviewer on every request, exactly as in the
      installed gateway-side adapter. It is never replaced by
      placeholders. On a stop finish the reply must be a COMPLETE,
      well-shaped, revision-bound verdict (validated through the shared
      review_reply.check_reply when it is installed beside this script -
      the same reply contract as the whole install, including the
      structured protocol under REVIEW_GATEWAY_REPLY=structured - and by
      this script's own strict legacy fallback otherwise): anything else -
      a verdict naming another revision, a blank reason, prose - exits 1
      with EMPTY stdout and no verdict, so an exit 0 from this contract
      always means a validated verdict. The ONE exception is a read
      request: before its final verdict the reviewer may reply with
      exactly one JSON object {"revision": ..., "read": [...]} naming
      bounded relative paths, and THIS process serves those reads ONLY
      from sources bound to the assigned job - the caller-supplied
      candidate snapshot carried in the validated ctx (`files`), and the
      per-invocation candidate-root binding (below; a checkout whose git
      HEAD is VERIFIED equal to the assigned revision before anything is
      read). Files are served ONLY as git blobs tracked at that verified
      revision (`git cat-file`), never working-tree bytes and never
      repository metadata, so untracked files, dirty working trees and
      `.git/*` can never reach the provider. The real paid_gateway
      launches the adapter with cwd set to the GATEWAY's own directory
      and builds the subprocess environment from scratch (HOME and PATH
      only), so the adapter NEVER reads os.getcwd() and never trusts an
      outer export. A read request is FAIL-CLOSED about evidence: a
      requested path that NO bound source can serve - not in the caller's
      snapshot, not tracked at the verified revision in the binding -
      closes the launch with no verdict; the adapter never answers a read
      with only "(not available)" and keeps reviewing, because a reviewer
      without the evidence must never reach a verdict over a missing
      file. Each served read turn is one more priced request against the
      SAME per-job USD 1 reservation, at most MAX_READ_TURNS turns, all
      inside ONE invocation, so no second reservation and no second
      duplicate check is ever involved. A read request is never a
      verdict: it is never printed, never settles the job, and only a
      complete, well-shaped, revision-bound verdict is ever written to
      stdout. When no source bound to the job can serve a request and
      the trusted caller-side transport is present (the in-band bind
      header below), THIS process frames the request over the same
      stdio channel - one {"mw-read": ...} line out, one
      {"mw-source": ...} line in - and the trusted wrapper
      (scripts/review-source) on the checkout holder's machine serves
      the EXACT retained revision, inside the same job and its one
      reservation. A read request that violates a SERVING bound (a bad
      range, too many entries, duplicates, over-batch) is refused
      BEFORE any frame is written with a bounded repair-feedback turn
      inside the same reservation, so one malformed request never
      strands the job after payment; an UNSAFE path is a security
      refusal, not a bound - it fails the job closed immediately
      (never framed, never repaired). The launch handshake: a trusted
      caller may open with one {"mw-hello": true} line; THIS process
      answers {"mw-ready": true} immediately, so the caller can
      measure the real launch latency and put B's whole remaining
      budget IN BAND in the bind header - B then ends strictly inside
      the caller's window.
    - the trusted launcher protocol: one JSON object {"prompt", "schema",
      "revision"} with an optional per-launch "token" and an optional
      trusted "candidate_root" (scripts/review-launcher). The prompt is
      the full briefing (it travels as the system message); the user
      message carries the reviewed revision and the job number, and the
      reviewer's requested candidate files travel inside the prompt on
      read turns served by the launcher itself (the launcher knows the
      candidate checkout it runs in, and forwards its absolute path as
      candidate_root so THIS process can also honor a verified read turn
      in-process, inside the same reservation, when one reaches it)
      independently of any working directory. Here the launcher alone
      decides what counts as a verdict, so any stop reply content is
      returned verbatim and a reviewer read request is never treated as a
      verdict by this process. The number arrives as MW_ID when the
      launcher runs under the Coordinator.

    Per invocation it performs exactly what the installed gateway-side
    adapter performs, plus authorized read-turn continuation:

    - job identity  project-review-<number>-<revision>, stable across
      every read turn, truncation retry and format repair of one job.
    - per-job exclusion  ONE exclusive per-job lease (a 1-byte lockf
      region of a private jobs.lock file, at the first-7-bytes SHA256
      offset of the job so unrelated jobs never contend) is held for the
      WHOLE invocation - from before the catalog verification through the
      reservation, every provider call, every usage record and the
      settlement - so two overlapping invocations of the SAME job can
      never both reach the provider: the second fails closed before any
      call, and no ordering of concurrent same-job launches can produce
      two provider calls, two verdicts or a double charge against one
      reservation. Unrelated jobs hold different byte offsets and run
      fully concurrently.
    - reservation  the EXISTING trusted reservation: duplicate check
      plus review.reserve() inside ONE critical section (exclusive flock
      on the ledger directory), appending {"utc", "job", "usd": 1} with
      fsync. One durable USD 1 reservation per job, shared by every
      authorized turn of the job.
    - replay protection  a job whose verdict was already returned is
      settled: any further invocation for it exits 1 without a provider
      call, whatever it presents. A reserved but unsettled job may
      continue ONLY through the trusted launcher: the invocation must
      carry the same per-launch random token the launcher presented when
      the reservation was taken (recorded privately beside the ledger);
      a request without the token - an external replay - exits 1 before
      any provider call. A read turn or a retry is thus an authorized
      continuation drawing on the SAME reservation; a replay never is.
    - catalog       verified before anything is reserved, from the
      gateway catalog's nested "metadata" (context_length at most
      1048576, input_tokens at most 0.2, output_tokens at most 0.6,
      cache_read_tokens at most 0.2 per million tokens).
    - provider call one bounded chat/completions request against
      review.host with review.model and max_tokens 4096 (the gateway
      default, unchanged), bounded by the remaining time of THIS
      invocation's overall caller budget - the trusted launcher forwards
      the remaining seconds of the command timeout (Mainworks 225 s) in
      MW_REQUEST_SECONDS; a gateway-protocol caller without it gets the
      adapter's own overall default (ADAPTER_TOTAL_SECONDS, 220 s, inside
      the Mainworks 225 s command timeout) which bounds the catalog, the
      first call AND the in-invocation length retry together - and
      refused, BEFORE it is sent, when its prospective ceiling would not
      fit the per-job dollar or the launcher's single-request allowance
      (measured CUMULATIVELY: what this invocation has already proven
      spent plus the ceiling of this request). The per-job bound is read
      under the same exclusive ledger-directory lock under which every
      usage row is recorded, so the check and the record are one critical
      section and concurrent writers can never push a job past the dollar
      between checking and charging. The ceiling is computed from the
      EXACT serialized request body that is sent - the same bytes
      carrying model, max_tokens, stream and messages - every character
      priced as AT LEAST half a token (a conservative over-estimate for
      JSON-escaped ASCII), plus the full 4096-token output cap, so the
      priced bound can never under-count the request framing actually
      transmitted. A "length" finish gets exactly one retry inside the
      same invocation for gateway-protocol callers (no MW_SPENT_FILE),
      carrying the partial answer and asking for a shorter complete
      answer, only while invocation time remains - on the FIRST call and
      on a read turn alike. When MW_SPENT_FILE is set the trusted
      launcher owns the typed truncation recovery, so the adapter does
      NOT also retry: exactly one recovery mechanism ever applies to one
      truncation, never two compounded against the same reservation and
      deadline.
    - usage         every paid provider request appends {"job": job,
      "usage": usage} to usage.jsonl - the existing row shape, nothing
      more, no cents and no finish reason inferred from usage - recorded
      under the same ledger-directory lock that guards the per-job
      bound. The per-job dollar accounting prices the job's OWN rows;
      corrupt lines that carry no readable job are skipped, never fatal
      for unrelated jobs (the installed adapter never reads that file).
    - finish reason taken from the provider response itself, never
      inferred.

    On finish_reason "stop" it prints the reply content and nothing else
    (exit 0) under the launcher contract; under the gateway contract it
    prints the reply only when it is a validated verdict (above). The
    validated verdict is written to stdout AND FLUSHED BEFORE the job is
    settled, so a process killed between settlement and output can never
    lose an already-produced verdict: the caller holds the complete
    verdict text, and any re-invocation is still refused as a replay of
    the reserved job (no double charge in either ordering). When
    MW_SPENT_FILE is set it reports THIS invocation's proven cost - the
    delta of this invocation's own paid calls, never the cumulative job
    spend - as {"cents": <int>} with the provider's "finish_reason",
    written whenever any call was proven paid, INCLUDING after a read
    turn whose next request ended in truncation. On a length finish with
    MW_SPENT_FILE set it exits 0 with EMPTY stdout so the trusted
    launcher recovers the typed truncation inside the same reservation;
    without MW_SPENT_FILE (the gateway protocol callers) a non-stop
    finish exits 1 with a fixed safe message and no output, exactly like
    the installed gateway-side adapter. A turn whose usage cannot be
    proven (submitted and possibly paid) reports NOTHING and keeps the
    launcher's worst-case reservation intact - a prior turn's proven
    cents are never re-reported as the final usage of a failed
    invocation.

Credential isolation: the real paid_gateway forwards only HOME and PATH.
The operator key (REVIEW_GATEWAY_KEY) is read through the existing
private-runtime-environment lookup and, when the environment does not
carry it, through the account's private key file at
$HOME/.config/mw-review/key (a regular file, never a symlink, read once
into this process). The per-invocation candidate-root binding, where the
caller strips the environment, is read the same way: the private HOME
configuration file $HOME/.config/mw-review/candidate-root/<job>. No key,
allowance, ledger path, binding or usage-report channel is ever written
to stdout, MW_SPENT_FILE, usage.jsonl or reserved.jsonl.

The module is stdlib-only and stays offline when pointed at a test host.
"""
import fcntl
import hashlib
import json
import math
import os
import re
import select
import subprocess
import sys
import time
import urllib.request
from pathlib import Path

# Importing the trusted modules beside this script must not drop a
# __pycache__/ directory into the deploy directory (the default ledger
# directory): the probe is read-only, "WITHOUT WRITING anything".
sys.dont_write_bytecode = True

PER_JOB_BUDGET_USD = 1
MAX_TOKENS = 4096
MAX_CONTEXT_LENGTH = 1048576
MAX_CONTEXT_CHARS = 550000
MAX_INPUT_PRICE = 0.2
MAX_OUTPUT_PRICE = 0.6
MAX_CACHE_READ_PRICE = 0.2
MAX_REASON = 4096
PROJECTS = ("mainworks", "opensdr", "ohuck")
VERDICTS = ("approve", "reject")
REPLY_KEYS = {"revision", "verdict", "reason"}
REVISION_RE = re.compile(r"[0-9a-f]{40}")
NUMBER_RE = re.compile(r"[0-9]+")
TOKEN_RE = re.compile(r"[0-9a-f]{8,128}")
LAUNCHER_KEYS = {"prompt", "schema", "revision"}
# Read turns before the final verdict, served by THIS process under the
# gateway contract (the launcher serves its own under the launcher
# contract). A read request is never a verdict.
MAX_READ_TURNS = 4
MAX_READ_PATHS = 8
READ_KEYS = {"revision", "read"}
MAX_READ_FILE_BYTES = 65536
MAX_READ_TOTAL_BYTES = 262144
# The only usage terms the verified pricing contract prices or permits.
KNOWN_USAGE_TERMS = {"prompt_tokens", "completion_tokens", "total_tokens",
                     "cache_read_tokens"}

SCRIPT_DIR = Path(__file__).resolve().parent
REQUEST_TIMEOUT_DEFAULT = 300.0
# Overall wall-clock bound for ONE adapter invocation when the caller does
# not forward its own remaining-seconds budget: inside the real Mainworks
# paid_gateway command timeout (225 s) so catalog, first call and the
# in-invocation length retry together can never exceed the caller.
ADAPTER_TOTAL_SECONDS = 220.0

_START = time.monotonic()
# Bytes already read past the last newline by the bounded stdin reader.
_STDIN_BUFFER = b""
# The IN-BAND binding from the trusted wrapper's {"mw-bind": ...} header
# line (read right after the payload line), and the remaining-seconds
# budget it carries. Environment variables do not survive the fixed
# A-to-B ssh hop, so the job binding and the deadline travel IN BAND or
# not at all. B anchors the budget at ITS OWN process start (_START),
# so B's launch-side processing is charged to B, never added to the
# caller's window.
_BINDING = None
_BIND_BUDGET = None
_BIND_ANCHOR = None
# How long the adapter waits for the (optional) bind header after the
# payload line before concluding there is no source transport (a plain
# single-shot caller). The wrapper writes payload and header back to
# back in one flush, so a brief grace is ample.
_BIND_HEADER_GRACE = 1.0
# Largest accepted launch payload, ALL of stdin up to this documented
# cap: the payload is ONE JSON document that may legitimately be
# pretty-printed across many lines, so the bounded reader accumulates
# until a complete JSON document parses, EOF, deadline - or this cap,
# whichever comes first.
MAX_PAYLOAD_BYTES = 1048576
# When NO project is supplied anywhere (no argv project and no local
# MW_REVIEW_PROJECT backstop), the launch is the trusted wrapper's
# contract: its payload and bind header arrive back to back, so a SHORT
# grace bounds the idle-stdin legacy usage case (exit 2) instead of the
# full invocation budget.
_NO_PROJECT_PAYLOAD_GRACE = 5.0
_ACTIVE_PAYLOAD_GRACE = None
# Bounded repair-feedback turns for a read request that violates a
# bound: refused before any frame is written, the model is told the
# reason and may retry INSIDE the same reservation. Bounded so a
# looping model cannot extend the job forever.
MAX_READ_REPAIRS = 2

sys.path.insert(0, str(SCRIPT_DIR))
try:
    import review_reply as _review_reply  # the shared trusted reply module
except ImportError:
    _review_reply = None
# Adoption of the shared structured reply contract, exactly like the
# installed gateway-side adapter: REVIEW_GATEWAY_REPLY=structured
# validates the complete structured protocol; the default keeps the
# installed legacy three-key contract so existing callers are never
# silently changed.
STRUCTURED_REPLY = (os.environ.get("REVIEW_GATEWAY_REPLY", "").strip().lower()
                    == "structured")


class Fail(Exception):
    """The launch produced no verdict. Exit 1; nothing was approved.

    The message is a fixed safe reason and never quotes reply content.
    """


class BoundFail(Fail):
    """A read request that is a READ request but violates a SERVING
    bound (too many entries, a range out of bounds, duplicates, a batch
    over the per-turn byte bound): refused before any frame is written,
    and turned into a bounded repair-feedback turn inside the same
    reservation instead of stranding the job after the reply that
    carried it was paid for. Security refusals - an unsafe path above
    all - stay plain Fail: fail-closed, never framed, never repaired,
    exactly like the installed contract."""


def _remaining_total():
    """Seconds left of this invocation's overall caller budget.

    The IN-BAND budget from the wrapper's mw-bind header (already
    reduced by the wrapper's measured launch-latency allowance) takes
    precedence and is anchored at THIS process's start, so every bounded
    stdin read and provider request on this machine ends strictly inside
    the caller's window; the trusted launcher's MW_REQUEST_SECONDS
    environment variable is the local fallback; a gateway-protocol
    caller without either gets this adapter's own overall default
    (ADAPTER_TOTAL_SECONDS, 220 s, inside the caller's command
    timeout)."""
    if _BIND_BUDGET is not None:
        return max(0.0, _BIND_BUDGET - (time.monotonic() - _START))
    raw = os.environ.get("MW_REQUEST_SECONDS", "").strip()
    try:
        total = float(raw) if raw else 0.0
    except ValueError:
        total = 0.0
    if total <= 0:
        total = ADAPTER_TOTAL_SECONDS
    return max(0.0, total - (time.monotonic() - _START))


def ledger_dir():
    return Path(os.environ.get("REVIEW_GATEWAY_LEDGER", "").strip()
                or str(SCRIPT_DIR))


def trusted_review():
    """The trusted review module installed beside this script, or None."""
    try:
        import review  # the local trusted gateway module, installed alongside
        return review
    except ImportError:
        return None


def _private_home_file(name):
    """The account's private configuration file under HOME, or None.

    HOME is always forwarded by the real paid_gateway. The file must be a
    regular file (never a symlink) of at most 4 KiB.
    """
    home = os.environ.get("HOME", "").strip()
    if not home:
        return None
    path = Path(home) / ".config" / "mw-review" / name
    try:
        if path.is_symlink() or not path.is_file():
            return None
        if path.stat().st_size > 4096 or path.stat().st_size == 0:
            return None
        return path
    except OSError:
        return None


def operator_key():
    """The operator key: private runtime environment, else the private
    HOME key file. HOME is always forwarded by the real paid_gateway.

    The key never leaves this process: no stdout, no spent report, no
    ledger row ever carries it.
    """
    key = os.environ.get("REVIEW_GATEWAY_KEY", "").strip()
    if key:
        return key
    path = _private_home_file("key")
    if path is None:
        return None
    try:
        text = path.read_text(encoding="utf-8")
    except OSError:
        return None
    for line in text.splitlines():
        line = line.strip()
        if line:
            return line
    return None


# ------------------------------------------------------------ probe (read-only)


def probe():
    """Print the remaining lifetime USD as ONE bare number on stdout.

    Read-only and key-free: the probe makes no provider call, so it needs
    no credential and readiness is NOT part of its answer. The adapter's
    own fail-closed key lookup is the readiness check (see
    docs/review-bridge.md, staged cutover step 2).
    """
    review = trusted_review()
    if review is None:
        print("probe: the trusted review module is not installed beside"
              " this script", file=sys.stderr)
        return 1
    budget = getattr(review, "BUDGET_USD", None)
    if isinstance(budget, bool) or not isinstance(budget, (int, float)) \
            or budget < 0:
        print("probe: the trusted review module has no usable lifetime"
              " budget", file=sys.stderr)
        return 1
    path = ledger_dir() / "reserved.jsonl"
    total = 0.0
    if path.exists():
        with open(path, "r", encoding="utf-8") as f:
            fcntl.flock(f.fileno(), fcntl.LOCK_SH)
            try:
                for line in f:
                    line = line.strip()
                    if not line:
                        continue
                    try:
                        row = json.loads(line)
                        usd = row["usd"]
                        if not isinstance(row.get("job"), str) \
                                or isinstance(usd, bool) \
                                or not isinstance(usd, (int, float)) or usd < 0:
                            raise ValueError("unusable row")
                    except (ValueError, TypeError, KeyError):
                        print("probe: the shared reservation ledger holds"
                              " an unusable row", file=sys.stderr)
                        return 1
                    total += float(usd)
            finally:
                fcntl.flock(f.fileno(), fcntl.LOCK_UN)
    remaining = max(0.0, float(budget) - total)
    # Real Mainworks subscriptions/probe reads stdout with Number(...):
    # exactly one plain decimal, nothing else, ever.
    print("%.2f" % remaining)
    return 0


# ----------------------------------------------------------- adapter (priced)


def price_cents(usage, context_length, input_price, output_price,
                cache_read_price):
    """Proven cents for one paid call, or None: never priced by assumption.

    Cached prompt tokens are charged at the catalog's cache_read_tokens
    rate, never at zero and never at the full input rate.
    """
    if not isinstance(usage, dict) or (set(usage) - KNOWN_USAGE_TERMS):
        return None
    prompt = usage.get("prompt_tokens")
    completion = usage.get("completion_tokens")
    for value in (prompt, completion):
        if isinstance(value, bool) or not isinstance(value, int) \
                or value < 0 or value > MAX_CONTEXT_LENGTH:
            return None
    if completion > MAX_TOKENS or prompt > context_length:
        return None
    cache_read = usage.get("cache_read_tokens", 0)
    if isinstance(cache_read, bool) or not isinstance(cache_read, int) \
            or cache_read < 0 or cache_read > prompt:
        return None
    billable = prompt - cache_read
    return int(math.ceil(100 * (billable * input_price
                                + cache_read * cache_read_price
                                + completion * output_price) / 1e6))


def job_spent_cents(job, prices):
    """Proven cost already paid for this job, from its own usage rows.

    The usage rows carry the job name, so accounting never depends on
    shared log position. Lines that hold no readable row are skipped:
    the shared log is append-only and its corrupt lines must never fail
    an unrelated job (the installed adapter never reads this file). A row
    OF THIS JOB whose usage cannot be priced under the verified contract
    still fails closed: the per-job dollar can never be silently
    exceeded.
    """
    path = ledger_dir() / "usage.jsonl"
    total = 0
    if not path.exists():
        return total
    with open(path, "r", encoding="utf-8") as f:
        fcntl.flock(f.fileno(), fcntl.LOCK_SH)
        try:
            for line in f:
                line = line.strip()
                if not line:
                    continue
                try:
                    row = json.loads(line)
                except ValueError:
                    continue
                if isinstance(row, dict) and row.get("job") == job:
                    cents = price_cents(row.get("usage"), *prices)
                    if cents is None:
                        raise Fail("a prior usage row of this job is not"
                                   " priceable under the verified contract")
                    total += cents
        finally:
            fcntl.flock(f.fileno(), fcntl.LOCK_UN)
    return total


def _lock_ledger_dir():
    """The exclusive ledger-directory lock fd. THIS is the critical
    section that serializes the duplicate check with the trusted reserve,
    and the per-job bound check with the usage-row record: a concurrent
    writer can never slip a row between the check and the charge."""
    dfd = os.open(str(ledger_dir()), os.O_RDONLY)
    fcntl.flock(dfd, fcntl.LOCK_EX)
    return dfd


def read_rows(path, name):
    """The rows of one private ledger file, or Fail on an unreadable row."""
    rows = []
    if not path.exists():
        return rows
    with open(path, "r", encoding="utf-8") as f:
        fcntl.flock(f.fileno(), fcntl.LOCK_SH)
        try:
            for line in f:
                line = line.strip()
                if not line:
                    continue
                try:
                    row = json.loads(line)
                except ValueError:
                    raise Fail("the " + name + " ledger holds an unreadable"
                               " row") from None
                if not isinstance(row, dict):
                    raise Fail("the " + name + " ledger holds an unreadable"
                               " row")
                rows.append(row)
        finally:
            fcntl.flock(f.fileno(), fcntl.LOCK_UN)
    return rows


def append_row(path, row):
    """Append one row durably under an exclusive lock on the file."""
    with open(path, "a", encoding="utf-8") as f:
        fcntl.flock(f.fileno(), fcntl.LOCK_EX)
        try:
            f.write(json.dumps(row) + "\n")
            f.flush()
            os.fsync(f.fileno())
        finally:
            fcntl.flock(f.fileno(), fcntl.LOCK_UN)


def record_usage(job, usage, prices):
    """Record one paid call's usage row and enforce the per-job dollar in
    ONE critical section (the exclusive ledger-directory lock).

    The job's proven spend is re-read under the SAME lock under which the
    new row is appended, so no interleaving of concurrent writers of the
    same job can push it past the per-job dollar between the check and
    the charge: whichever row is recorded second sees the first row
    already in place. Returns the proven cents, or None when the usage
    cannot be priced (the row is still recorded verbatim; the caller
    treats the turn as unproven and never prices by assumption). A priced
    row that would exceed the per-job dollar raises Fail: the bound holds
    even against a concurrent writer.
    """
    dfd = _lock_ledger_dir()
    try:
        spent = job_spent_cents(job, prices)
        cents = price_cents(usage, *prices)
        if cents is not None and spent + cents > 100 * PER_JOB_BUDGET_USD:
            raise Fail("the paid usage of this job exceeded the reserved"
                       " per-job budget; nothing is approved")
        append_row(ledger_dir() / "usage.jsonl", {"job": job, "usage": usage})
        return cents
    finally:
        fcntl.flock(dfd, fcntl.LOCK_UN)
        os.close(dfd)


def classify_and_reserve(review, job, token):
    """Classify one invocation for an already-known job, atomically.

    Runs under the exclusive flock on the ledger directory, the same
    critical section that serializes the duplicate check with the trusted
    reserve, so a replay racing the settling invocation can never slip
    through. Returns "fresh" when this invocation took the new
    reservation, "continue" when it is an authorized continuation of the
    same launcher's job, and raises Fail for a replay: a settled job is
    never reopened, and a reserved but unsettled job continues only with
    the per-launch token its launcher presented at reservation time.
    """
    settled = any(row.get("job") == job
                  for row in read_rows(ledger_dir() / "settled.jsonl",
                                       "settled"))
    if settled:
        raise Fail("this review job was already completed and settled;"
                   " a settled job is never reopened")
    continuation = None
    reserved = False
    if token is not None:
        for row in read_rows(ledger_dir() / "continuation.jsonl",
                             "continuation"):
            if row.get("job") == job:
                continuation = row.get("token")
    path = ledger_dir() / "reserved.jsonl"
    if path.exists():
        with open(path, "r", encoding="utf-8") as f:
            fcntl.flock(f.fileno(), fcntl.LOCK_EX)
            try:
                for line in f:
                    line = line.strip()
                    if not line:
                        continue
                    try:
                        if json.loads(line).get("job") == job:
                            reserved = True
                            break
                    except (ValueError, TypeError, AttributeError):
                        raise Fail("the reservation ledger holds an"
                                   " unreadable row") from None
            finally:
                fcntl.flock(f.fileno(), fcntl.LOCK_UN)
    if reserved:
        if token is not None and continuation is not None \
                and token == continuation:
            return "continue"
        raise Fail("this review job was already attempted and reserved;"
                   " a replay never draws on a used reservation")
    try:
        reserved_new = review.reserve(str(path), job)
    except SystemExit:
        raise Fail("the lifetime review budget is exhausted") from None
    except Fail:
        raise
    except Exception:
        raise Fail("the durable reservation failed") from None
    if reserved_new is False:
        # Reserved between our check and reserve() by a process that does
        # not take the directory lock (another adapter version). The same
        # replay rules apply to that reservation.
        if token is not None and token == continuation:
            return "continue"
        raise Fail("this review job was already attempted and reserved;"
                   " a replay never draws on a used reservation")
    if token is not None:
        append_row(ledger_dir() / "continuation.jsonl",
                   {"job": job, "token": token})
    return "fresh"


def reserve_once(review, job, token):
    """Duplicate check, replay check and the trusted reserve, in ONE
    critical section. Returns "fresh" or "continue"; raises Fail."""
    dfd = _lock_ledger_dir()
    try:
        return classify_and_reserve(review, job, token)
    finally:
        fcntl.flock(dfd, fcntl.LOCK_UN)
        os.close(dfd)


def settle(job):
    """Record a returned verdict so any later invocation is a replay."""
    append_row(ledger_dir() / "settled.jsonl", {"job": job})


def job_lease(job):
    """The exclusive PER-JOB INVOCATION LEASE, held for one whole adapter
    invocation, or Fail when another invocation of the SAME job is
    already running.

    This closes the last same-job race: the reservation protocol and the
    per-job dollar bound are each atomic under the ledger-directory lock,
    but nothing previously held an exclusion ACROSS the provider call -
    two overlapping same-token invocations could both pass reservation,
    both issue a provider request, and both try to settle. The lease is
    acquired BEFORE the catalog verification and released only after
    settlement, so check -> catalog -> provider call -> record -> settle
    is one excluded region per job: a second same-job invocation fails
    closed before any provider call, no matter how it interleaves, and a
    job can never be charged twice. The lease is a 1-byte lockf region of
    ONE private jobs.lock file, at the offset given by the first 7 bytes
    of the job's SHA256 as an unsigned big-endian integer - so no lock
    files accumulate and UNRELATED jobs hold different offsets and keep
    running fully concurrently.
    """
    offset = int.from_bytes(hashlib.sha256(job.encode()).digest()[:7], "big")
    fd = os.open(str(ledger_dir() / "jobs.lock"),
                 os.O_RDWR | os.O_CREAT, 0o600)
    try:
        fcntl.lockf(fd, fcntl.LOCK_EX | fcntl.LOCK_NB, 1, offset)
    except OSError:
        os.close(fd)
        raise Fail("another invocation of this review job is already in"
                   " progress; same-job invocations never overlap and a"
                   " job is never charged twice") from None
    return fd, offset


def request_timeout():
    """The per-request timeout: the remaining OVERALL invocation budget.

    The trusted launcher forwards the remaining seconds of the overall
    command timeout (Mainworks 225 s) in MW_REQUEST_SECONDS; a
    gateway-protocol caller without it gets this adapter's own overall
    default (ADAPTER_TOTAL_SECONDS, 220 s, inside that command timeout).
    Either way the catalog, the first call and the in-invocation retry
    TOGETHER stay inside the caller's timeout: every request is bounded
    by what remains of the invocation, never a fresh per-request figure.
    """
    return max(1.0, _remaining_total())


def pricing(key):
    """Verified catalog pricing for the trusted model, or Fail.

    Returns (context_length, input_price, output_price, cache_read_price)
    per million tokens: cached prompt tokens are charged at the catalog's
    own cache_read_tokens rate, never silently at zero.
    """
    review = trusted_review()
    try:
        req = urllib.request.Request(
            review.host + "models",
            headers={"Authorization": "Bearer " + key})
        with urllib.request.urlopen(req, timeout=request_timeout()) as r:
            catalog = json.load(r)
    except (OSError, ValueError):
        raise Fail("the gateway catalog was unreadable") from None
    rows = catalog.get("data") if isinstance(catalog, dict) else None
    if not isinstance(rows, list):
        raise Fail("the gateway catalog was unreadable")
    entry = next((r for r in rows
                  if isinstance(r, dict) and r.get("id") == review.model),
                 None)
    if entry is None:
        raise Fail("the model is missing from the gateway catalog")
    meta = entry.get("metadata")
    p = meta.get("pricing") if isinstance(meta, dict) else None
    if not isinstance(meta, dict) or not isinstance(p, dict):
        raise Fail("the model has no verified metadata")
    context_length = meta.get("context_length")
    if isinstance(context_length, bool) \
            or not isinstance(context_length, (int, float)) \
            or not 0 < context_length <= MAX_CONTEXT_LENGTH:
        raise Fail("the model context length is out of the accepted range")
    try:
        input_price = p["input_tokens"]
        output_price = p["output_tokens"]
        cache_read = p["cache_read_tokens"]
    except (KeyError, TypeError):
        raise Fail("the model pricing is incomplete or malformed") from None
    for value in (input_price, output_price, cache_read):
        if isinstance(value, bool) or not isinstance(value, (int, float)):
            raise Fail("the model pricing is incomplete or malformed")
    if (not 0 < input_price <= MAX_INPUT_PRICE
            or not 0 < output_price <= MAX_OUTPUT_PRICE
            or not 0 <= cache_read <= MAX_CACHE_READ_PRICE):
        raise Fail("the model pricing is out of the accepted range")
    return context_length, input_price, output_price, cache_read


def bound_cents(body_bytes, input_price, output_price):
    """Trusted prospective ceiling, in cents, on ONE request's cost.

    body_bytes MUST be the exact serialized request body that is sent -
    including the model, max_tokens and stream framing - so the priced
    bound can never under-count the request actually transmitted. Every
    character is priced as AT LEAST half a token, a conservative
    over-estimate for JSON-escaped ASCII (a token is rarely fewer than
    two bytes and never fewer for this payload shape), plus the full
    4096-token output cap. It is never the last observed spend, which
    can understate a larger retry, and it is never a characters/4 guess.
    """
    est_tokens = max(1, -(-len(body_bytes) // 2))
    return int(math.ceil(100 * (est_tokens * input_price
                                + MAX_TOKENS * output_price) / 1e6))


def provider_call(key, review, messages, job, prices, invocation_cents=0):
    """One bounded paid provider call. Returns (finish_reason, content,
    cents) or (None, None, None) on a fail-closed or refused request.

    The request body is serialized ONCE - model, max_tokens, stream and
    messages - and that exact byte string is both priced (bound_cents)
    and sent, so the prospective ceiling always covers the real
    transmitted framing. invocation_cents is what THIS invocation has
    already proven spent on earlier turns; the single-request allowance
    is checked against the CUMULATIVE figure, so several read turns can
    never push one invocation past MW_REQUEST_MAX_CENTS. The per-job
    bound is read under the exclusive ledger-directory lock, the same
    critical section under which the response's usage row is later
    recorded, so the bound and the charge are one atomic protocol.
    """
    review_mod = review
    input_price, output_price = prices[1], prices[2]
    try:
        body_bytes = json.dumps({
            "model": review_mod.model, "max_tokens": MAX_TOKENS,
            "stream": False, "messages": messages}).encode()
        if len(body_bytes) > MAX_CONTEXT_CHARS:
            raise Fail("the complete reviewer request exceeds the context bound")
        ceiling = bound_cents(body_bytes, input_price, output_price)
        # Prospective bound BEFORE the call, read under the SAME exclusive
        # ledger-directory lock under which every usage row of this job is
        # recorded (never the last observed spend, which can understate a
        # larger retry): the check and the later charge are one critical
        # section, so concurrent writers of the same job can never slip a
        # row between a check and a charge on either side.
        dfd = _lock_ledger_dir()
        try:
            spent = job_spent_cents(job, prices)
        finally:
            fcntl.flock(dfd, fcntl.LOCK_UN)
            os.close(dfd)
        if spent + ceiling > 100 * PER_JOB_BUDGET_USD:
            print("the bounded request cost exceeds the reserved per-job"
                  " budget", file=sys.stderr)
            return None, None, None
        allowance = os.environ.get("MW_REQUEST_MAX_CENTS", "0").strip()
        try:
            allowance = int(allowance) if allowance else 0
        except ValueError:
            allowance = 0
        if allowance and invocation_cents + ceiling > allowance:
            print("the request exceeded the single-request allowance",
                  file=sys.stderr)
            return None, None, None
        req = urllib.request.Request(
            review_mod.host + "chat/completions", data=body_bytes,
            headers={"Authorization": "Bearer " + key,
                     "Content-Type": "application/json"})
        with urllib.request.urlopen(req, timeout=request_timeout()) as r:
            result = json.load(r)
    except (OSError, ValueError):
        print("the provider request failed", file=sys.stderr)
        return None, None, None
    if not isinstance(result, dict):
        print("the provider returned no usable answer", file=sys.stderr)
        return None, None, None
    usage = result.get("usage")
    # Every paid call is logged exactly once, keyed by this job, in the
    # existing row shape: job and usage, nothing more. The record and the
    # per-job dollar enforcement share ONE critical section (record_usage).
    cents = record_usage(job, usage, prices)
    if cents is None:
        print("the paid response usage was malformed or unpriceable",
              file=sys.stderr)
        return None, None, None
    choices = result.get("choices")
    if not isinstance(choices, list) or not choices \
            or not isinstance(choices[0], dict):
        print("the provider returned no answer", file=sys.stderr)
        return None, None, None
    answer = choices[0]
    message = answer.get("message")
    content = message.get("content") if isinstance(message, dict) else None
    finish_reason = answer.get("finish_reason")
    if not isinstance(finish_reason, str):
        print("the provider returned no finish reason", file=sys.stderr)
        return None, None, None
    return finish_reason, content, cents


def check_verdict(content, revision):
    """A well-shaped, revision-bound verdict, or None (never a rewrite).

    Used to decide whether a stop reply is a verdict: any complete,
    well-formed verdict - approve or reject - ends the job, so a later
    invocation of it is a replay. Anything else (a read request, a
    malformed reply that the trusted launcher may repair) settles
    nothing. When the shared trusted reply module is installed beside
    this script, validation is delegated to review_reply.check_reply -
    the same reply contract as the whole install, including the
    structured protocol under REVIEW_GATEWAY_REPLY=structured and the
    conflict rule that the verdict must follow the blocking findings;
    the shared module's exceptions settle nothing here.
    """
    if _review_reply is not None:
        try:
            _review_reply.check_reply(content, revision,
                                      structured=STRUCTURED_REPLY)
        except _review_reply.Truncated:
            return None
        except (_review_reply.Malformed, _review_reply.Conflict):
            return None
        except ValueError:
            return None
        try:
            return json.loads(content)
        except ValueError:
            return None
    if not isinstance(content, str):
        return None
    try:
        reply = json.loads(content)
    except ValueError:
        return None
    if not isinstance(reply, dict) or set(reply) != REPLY_KEYS:
        return None
    if reply["revision"] != revision:
        return None
    if reply["verdict"] not in VERDICTS:
        return None
    reason = reply["reason"]
    if not isinstance(reason, str) or not reason.strip() \
            or len(reason) > MAX_REASON:
        return None
    return reply


def parse_read_request(text, revision):
    """The normalized bounded read requests, or None for any other reply.

    A read request is a JSON object with exactly the keys `revision` and
    `read` (the exact assigned revision) or exactly the key `read`.
    `read` holds a nonempty list of at most MAX_READ_PATHS entries; an
    entry is either a plain relative path (a whole-file request) or an
    object {"path", "offset", "length"} - a byte range of at most
    MAX_READ_FILE_BYTES requested bytes, so a file larger than one chunk
    stays reachable through repeated ranges (repeated ranges of ONE path
    are distinct entries; only an identical path+offset+length is a
    duplicate). The per-turn batch bound is enforced HERE, before any
    read frame is emitted and before anything further is served or
    paid, so it can never become a post-payment refusal: the turn's
    EXPLICIT byte ranges count with their REQUESTED bytes, and EVERY
    canonical whole-file entry (a bare path, or a {"path", "offset": 0,
    "length": MAX_READ_FILE_BYTES} dict entry - exactly the shape the
    trusted wrapper budgets as canonical) counts ONE reserved byte, so
    up to MAX_READ_PATHS bare paths always fit one turn: the trusted
    wrapper serves canonical entries out of the turn's remaining
    served-byte budget with an equal share each (small files complete
    in full; a file longer than its share is answered with the first
    bounded chunk plus exact per-entry continuation guidance, never a
    refusal). A turn whose explicit requested bytes plus the canonical
    count would exceed MAX_READ_TOTAL_BYTES is refused right here - the
    acceptance decision therefore matches EXACTLY what the wrapper will
    serve, and no request this function accepts can ever be refused
    (or charged again) only after the reply that carried it was paid
    for. Anything else - including a MALFORMED read request or a
    wrong-revision one - returns None, so the reply faces the ordinary
    strict verdict shape check; a read request is never parsed into a
    verdict and is never honored across revisions. A request that IS a
    read request but violates a bound (unsafe path, bad range, too many
    entries, duplicates, over-batch) raises Fail - it is refused before
    any frame is written; the adapter turns it into a bounded
    repair-feedback turn inside the same reservation, never a stranded
    post-payment job.
    """
    try:
        reply = json.loads(text)
    except ValueError:
        return None
    if not isinstance(reply, dict):
        return None
    raw = reply.get("read")
    if isinstance(raw, list) and any(isinstance(r, dict) and "excerpt" in r for r in raw):
        if not hasattr(_review_reply, "ReadBound"):
            raise Fail("explicit excerpts require the shared reviewer module")
        try:
            items = _review_reply.parse_read_request(text, revision)
        except _review_reply.ReadBound as error:
            raise BoundFail(error.reason) from None
        except _review_reply.NoVerdict:
            raise Fail("the explicit source request was invalid") from None
        if items is None:
            raise Fail("the shared reviewer module refused the excerpt request")
        requests = [r if isinstance(r, dict) else
                    {"path": r, "offset": 0, "length": MAX_READ_FILE_BYTES}
                    for r in items]
        if sum(r["length"] if r.get("excerpt") else 1 for r in requests) > MAX_READ_TOTAL_BYTES:
            raise BoundFail("the requested source exceeded the batch bound")
        if len({(r["path"], r["offset"], r["length"]) for r in requests}) != len(requests):
            raise BoundFail("the read request held a duplicate entry")
        return requests
    if set(reply) == READ_KEYS:
        if reply["revision"] != revision:
            return None
    elif set(reply) != {"read"}:
        return None
    raw = reply["read"]
    if not isinstance(raw, list) or not (1 <= len(raw) <= MAX_READ_PATHS):
        raise BoundFail("the read request held a rejected number of"
                        " entries")
    requests = []
    seen = set()
    for item in raw:
        if isinstance(item, str):
            req = {"path": item, "offset": 0,
                   "length": MAX_READ_FILE_BYTES}
        elif isinstance(item, dict) \
                and set(item) <= {"path", "offset", "length"} \
                and "path" in item:
            req = {"path": item["path"],
                   "offset": item.get("offset", 0),
                   "length": item.get("length", MAX_READ_FILE_BYTES)}
        else:
            return None
        if not _safe_relative(req["path"]):
            raise Fail("the requested read path was refused")
        for name, low, high in (("offset", 0, None),
                                ("length", 1, MAX_READ_FILE_BYTES)):
            v = req[name]
            if isinstance(v, bool) or not isinstance(v, int) or v < low \
                    or (high is not None and v > high):
                raise BoundFail("the read request range was out of bounds")
        key = (req["path"], req["offset"], req["length"])
        if key in seen:
            raise BoundFail("the read request held a duplicate entry")
        seen.add(key)
        requests.append(req)
    # The pre-payment turn bound, matching the trusted wrapper's served
    # budget exactly: explicit requested bytes plus ONE reserved byte per
    # canonical whole-file entry (so every canonical entry's served share
    # is at least one byte and up to MAX_READ_PATHS bare paths fit one
    # turn).
    explicit = sum(r["length"] for r in requests
                   if not (r["offset"] == 0
                           and r["length"] == MAX_READ_FILE_BYTES))
    canonical = sum(1 for r in requests
                    if r["offset"] == 0
                    and r["length"] == MAX_READ_FILE_BYTES)
    if explicit + canonical > MAX_READ_TOTAL_BYTES:
        raise BoundFail("the read request asked for more bytes than one"
                        " turn of served budget can answer")
    return requests


def _safe_relative(path):
    """A bounded relative path: no absolute form, no traversal, no
    backslashes, no home shorthand, never inside `.git`."""
    if not isinstance(path, str) or not path or len(path) > 200:
        return False
    if not path.isprintable() or path.startswith(":"):
        return False
    if path.startswith("/") or "\\" in path or path.startswith("~"):
        return False
    parts = path.split("/")
    if any(part in ("", ".", "..") for part in parts):
        return False
    if any(part.lower() == ".git" for part in parts):
        return False
    return True


def _read_private_text(path):
    """The first line of a private regular configuration file under HOME,
    or None: never a symlink, at most 4 KiB, never empty."""
    if path is None:
        return None
    try:
        if path.is_symlink() or not path.is_file():
            return None
        if path.stat().st_size > 4096 or path.stat().st_size == 0:
            return None
        text = path.read_text(encoding="utf-8").strip().splitlines()[0]
    except (OSError, IndexError):
        return None
    return text.strip() or None


def _configured_binding_text(job):
    """The configured candidate-root binding text for THIS job, or None.

    Resolution order - the real paid_gateway forwards only HOME and PATH
    and builds the subprocess environment from scratch, so any binding
    the adapter can see must live where HOME reaches:

    1. REVIEW_CANDIDATE_ROOT in the environment: the per-invocation
       override, used only where a caller provably forwards it (the real
       paid_gateway strips every outer export, so this never reaches the
       adapter through that caller);
    2. the PER-INVOCATION private HOME binding file
       `$HOME/.config/mw-review/candidate-root/<job>` - written by the
       operator's trusted review wrapper for THIS review before it
       triggers the launch, so concurrent reviews of different projects,
       numbers or revisions each read their own verified checkout and a
       shared file can never serve one review another review's tree;
    3. the legacy single-review file `$HOME/.config/mw-review/candidate-root`
       (a regular file, never a symlink), kept only for operators running
       one review at a time; a per-invocation binding always takes
       precedence when it exists.
    """
    root = os.environ.get("REVIEW_CANDIDATE_ROOT", "").strip()
    if root:
        return root
    home = os.environ.get("HOME", "").strip()
    if not home:
        return None
    base = Path(home) / ".config" / "mw-review" / "candidate-root"
    if job:
        text = _read_private_text(base / job)
        if text is not None:
            return text
    return _read_private_text(base)


def verified_root(path_text, revision):
    """A candidate checkout VERIFIED as the assigned revision, or Fail.

    The binding is accepted only when the checkout's git HEAD equals the
    assigned revision exactly, so the adapter can only ever serve a
    verified snapshot of the assigned candidate - never the gateway
    checkout, an operator directory, or any other revision's tree. A
    configured binding that does not verify fails the launch (fail
    closed): reading a wrong tree would be worse than reading none.
    """
    if not path_text:
        return None
    path = Path(path_text)
    if not path.is_dir():
        raise Fail("the bound candidate root is not a directory")
    try:
        done = subprocess.run(
            ["git", "-C", str(path), "rev-parse", "HEAD"],
            capture_output=True, text=True, timeout=30)
    except (OSError, subprocess.SubprocessError):
        raise Fail("the bound candidate root could not be verified") from None
    if done.returncode != 0 or done.stdout.strip() != revision:
        raise Fail("the bound candidate root does not verify as the"
                   " assigned revision")
    return path


def candidate_root(job, revision):
    """The per-invocation bound candidate checkout, VERIFIED against the
    assigned revision, or None when no binding is configured.

    See _configured_binding_text for where the binding comes from and
    verified_root for the verification contract. The current working
    directory is NEVER consulted: the real paid_gateway launches this
    adapter with cwd set to the GATEWAY's own directory, which is never
    a source of candidate files.
    """
    return verified_root(_configured_binding_text(job), revision)


def tracked_blob(root, revision, path):
    """The COMMITTED bytes of `path` as tracked at `revision` in `root`,
    or None: never working-tree bytes, never repository metadata.

    Served through `git cat-file` against the object database, so an
    untracked file, a dirty working tree, a `.git/*` path and anything
    the revision does not track cannot be served - a dirty tracked file
    yields its COMMITTED content only, and a path inside `.git` is not a
    tracked blob at all. Only regular blobs are served: symlinks,
    submodules and trees are refused (a symlink's committed blob is a
    target path, never file evidence).
    """
    try:
        ls = subprocess.run(
            ["git", "--no-replace-objects", "--literal-pathspecs", "-C", str(root),
             "ls-tree", "-z", revision, "--", path],
            capture_output=True, timeout=30)
        if ls.returncode != 0:
            return None
        header, sep, name = ls.stdout.partition(b"\t")
        if not sep or name != path.encode() + b"\0":
            return None
        meta = header.decode("ascii").split()
        if len(meta) != 3 or meta[0] not in ("100644", "100755") or meta[1] != "blob":
            return None  # not a regular blob (symlink, tree, commit)
        blob = meta[2]
        size = subprocess.run(
            ["git", "--no-replace-objects", "-C", str(root), "cat-file", "-s", blob],
            capture_output=True, text=True, timeout=30)
        if size.returncode != 0:
            return None
        if int(size.stdout.strip()) > MAX_READ_FILE_BYTES:
            return "oversize"
        out = subprocess.run(
            ["git", "--no-replace-objects", "-C", str(root), "cat-file", "blob", blob],
            capture_output=True, timeout=30)
        if out.returncode != 0:
            return None
        return out.stdout
    except (OSError, ValueError, subprocess.SubprocessError):
        return None


def read_files(paths, snapshot, root, revision):
    """Read the reviewer's requested files from sources bound to the job.

    Two trusted sources, and nothing else:

    - snapshot: the candidate file contents the trusted CALLER supplied
      inside the validated ctx (`files`), bound to the assigned revision
      by the caller itself;
    - root: the per-invocation candidate-root binding (the launcher's
      forwarded checkout, the private HOME per-job configuration file,
      or REVIEW_CANDIDATE_ROOT where forwarded) as returned by
      candidate_root()/verified_root(), already verified to be exactly
      the assigned revision's checkout. Files are served ONLY as git
      blobs tracked at that revision, never working-tree bytes, never
      `.git` metadata.

    The current working directory is NEVER read: the real paid_gateway
    launches this adapter inside the gateway's own directory, so a
    cwd-based read would serve gateway files (a leak) or miss candidate
    files (a break).

    FAIL CLOSED ON MISSING EVIDENCE: every requested path must be served
    in full from a bound source. A declared path that no bound source
    provides - and anything whose full content cannot be provided within
    the per-file and per-batch read bounds - raises Fail, closing the
    launch with NO verdict and NO further provider call. The adapter
    never answers a read with "(not available)" and keeps reviewing: a
    reviewer that receives no evidence for a declared path must never
    be able to reach a verdict over it, and a partial answer is never
    silently approved.
    """
    blocks = []
    total = 0
    for path in paths:
        data = None
        size = None
        if snapshot is not None and path in snapshot:
            text = snapshot[path]
            data = text.encode("utf-8", "replace")
            size = len(data)
        elif root is not None:
            blob = tracked_blob(root, revision, path)
            if blob == "oversize":
                raise Fail("the reviewer requested candidate path " + path
                           + ", whose size exceeds the per-file read bound;"
                             " the launch closes without a verdict")
            data = blob
            size = len(data) if data is not None else None
        if data is None:
            raise Fail("the reviewer requested candidate path " + path
                       + ", but no candidate source bound to this job can"
                         " provide it; the launch closes without a verdict")
        if size > MAX_READ_FILE_BYTES or len(data) > MAX_READ_FILE_BYTES:
            raise Fail("the reviewer requested candidate path " + path
                       + ", whose size exceeds the per-file read bound;"
                         " the launch closes without a verdict")
        if total + len(data) > MAX_READ_TOTAL_BYTES:
            raise Fail("the reviewer's requested read batch exceeds the"
                       " per-batch read bound; the launch closes without"
                       " a verdict")
        total += len(data)
        blocks.append("--- " + path + " ---\n"
                      + data.decode("utf-8", "replace") + "\n")
    return "".join(blocks)


def _source_transport_available():
    """True when the wrapper announced the transport IN BAND.

    The trusted caller-side wrapper (scripts/review-source) sends a
    {"mw-bind": ...} header line on stdin immediately after the payload
    line; its presence is the explicit, environment-independent opt-in
    to the read continuation - an ssh hop cannot drop it the way it
    drops forwarded environment variables, and detection never inspects
    the channel state (which cannot distinguish idle from buffered
    bytes once the bounded reader has consumed past the payload line).
    """
    return _BINDING is not None


def transport_read(job, revision, requests):
    """One bounded read turn over the caller channel, or fail the job.

    Emits ONE {"mw-read": ...} frame on stdout - machine-readable framing
    consumed by the trusted caller-side wrapper (scripts/review-source)
    on the checkout holder's machine - and waits for ONE
    {"mw-source": ...} reply line on stdin. The reply carries the job and
    one {"path", "data", "total"} entry per requested range, in order
    (repeated ranges of ONE path are distinct entries, so one turn can
    cover a file longer than one chunk; an entry may carry "offset", the
    byte position the content actually starts at - at most three bytes
    before the requested offset, when the wrapper backed up to a UTF-8
    character boundary). Anything else - a closed stdin
    (no transport), a malformed frame, a reply for another revision or
    job, a path not served exactly as requested, an undecodable or
    oversized chunk, a batch beyond the byte bound - fails closed: no
    content from elsewhere is ever accepted and no verdict can follow an
    unavailable required read. The read frame is framing for the wrapper,
    never verdict output; a failing job still never prints a verdict or
    any partial verdict, and the whole turn stays inside the ONE
    authorized job and its one-dollar reservation.
    """
    # Only explicit excerpts opt into exact byte framing. Legacy frames
    # retain the original path, offset and length contract.
    if any(not _safe_relative(r["path"]) for r in requests):
        raise Fail("the remote source path was refused")
    frame = json.dumps({"mw-read": {"revision": revision, "job": job,
                                    "requests": requests}})
    sys.stdout.write(frame + "\n")
    sys.stdout.flush()
    line = _bounded_line()
    if not line:
        raise Fail("no source transport answered the read request")
    try:
        reply = json.loads(line)
    except ValueError:
        raise Fail("the source reply was not valid JSON") from None
    if not isinstance(reply, dict) or set(reply) != {"mw-source"}:
        raise Fail("the source reply was not the expected frame")
    inner = reply["mw-source"]
    if not isinstance(inner, dict) or inner.get("revision") != revision:
        raise Fail("the source reply named another revision")
    if inner.get("job") != job:
        raise Fail("the source reply named another job")
    files = inner.get("files")
    if not isinstance(files, list) or len(files) != len(requests):
        raise Fail("the source reply did not serve exactly the requested"
                   " entries")
    served = []
    batch = 0
    # A served chunk whose start was backed up to a UTF-8 character
    # boundary re-sends at most three already-seen bytes while keeping
    # the SAME requested end, so it is at most three bytes longer than
    # the requested length and a full batch at most 3 bytes per entry
    # over the requested bound. The overlap is merged into the coverage
    # ledger, never double-counted, and never extends past the
    # requested ends. A start EARLIER than three bytes before the
    # requested offset would credit unserved bytes as coverage: refused.
    slack = 3 * len(requests)
    for r, entry in zip(requests, files):
        if not isinstance(entry, dict) or entry.get("path") != r["path"]:
            raise Fail("the source reply did not serve exactly the"
                       " requested entries")
        data, total = entry.get("data"), entry.get("total")
        if not isinstance(data, str) or isinstance(total, bool) \
                or not isinstance(total, int) or total < 0:
            raise Fail("the requested source could not be served")
        start = entry.get("offset", r["offset"])
        if isinstance(start, bool) or not isinstance(start, int) \
                or start < max(0, r["offset"] - 3) or start > r["offset"]:
            raise Fail("the served source named an unusable start offset")
        if r.get("excerpt"):
            if (set(entry) != {"path", "offset", "data", "total", "encoding"}
                    or entry["encoding"] != "hex" or start != r["offset"]
                    or start >= total or len(data) != 2 * min(r["length"], total - start)
                    or not re.fullmatch(r"[0-9a-f]+", data)):
                raise Fail("the requested excerpt was not served exactly")
            raw = bytes.fromhex(data)
            batch += len(raw)
            if batch > MAX_READ_TOTAL_BYTES:
                raise Fail("the served batch exceeded the accepted size")
            served.append((r["path"], start, raw, total))
            continue
        if "encoding" in entry:
            raise Fail("the legacy source reply used an unexpected encoding")
        try:
            size = len(data.encode("utf-8"))
        except UnicodeEncodeError:
            # A lone-surrogate escape is not servable text: fail closed
            # with a fixed reason, never a traceback.
            raise Fail("the served source was not encodable text") from None
        # Legacy continuations can overlap the preceding UTF-8 character.
        overlap = r["offset"] - start
        if (size > MAX_READ_FILE_BYTES + overlap or total < start + size
                or size > r["length"] + overlap):
            raise Fail("the served source exceeded the accepted size")
        batch += size
        if batch > MAX_READ_TOTAL_BYTES + (0 if any(q.get("excerpt") for q in requests) else slack):
            raise Fail("the served batch exceeded the accepted size")
        served.append((r["path"], start, data, total))
    return served


def record_coverage(coverage, served):
    """Remember which byte ranges of which paths have actually been served.

    Overlapping serves (a range backed up to a UTF-8 character boundary
    re-sends at most three already-seen bytes) MERGE into the covered
    set, never double-count it.
    """
    for path, offset, data, total in served:
        size = len(data) if isinstance(data, bytes) else len(data.encode("utf-8"))
        start, end = offset, offset + size
        prev_total, intervals = coverage.get(path, (total, []))
        if prev_total != total:
            raise Fail("the source total changed during the review")
        coverage[path] = (total, intervals + [(start, end)])


def require_full_coverage(coverage):
    """Fail closed unless every transport-served path was served in FULL.

    A whole-file request for a file longer than one chunk is answered
    with the first bounded chunk plus explicit per-entry range guidance;
    a verdict that arrives while any requested path still has unserved
    bytes is a partial review and is never printed or settled: the
    reviewer must request the remaining ranges (within the per-job
    bounds) or the job fails closed. An unavailable required read can
    never be answered by a later verdict. Overlapping serves are merged
    first, so a backed-up continuation never leaves a false gap.
    """
    for path, (total, intervals) in coverage.items():
        merged = []
        for start, end in sorted(intervals):
            if merged and start <= merged[-1][1]:
                merged[-1][1] = max(merged[-1][1], end)
            else:
                merged.append([start, end])
        covered = sum(end - start for start, end in merged)
        if covered < total:
            raise Fail("requested source for " + path + " was only partly"
                       " served; the remaining byte ranges must be read"
                       " before any verdict")


def render_served(revision, served, coverage):
    """The user message carrying the served chunks as untrusted text.

    The continuation guidance is PER ENTRY and states the exact next
    byte offset that was actually served - never a static chunk size -
    together with the EXACT remaining ranges of EVERY file requested in
    this job that still has unserved bytes (cumulative coverage, not
    only the chunks of this turn), so the reviewer can finish whole
    files with compact explicit batch lengths inside the per-turn bound
    and never loses track of a file truncated by an earlier turn. The
    suggested ranges of ONE turn are bounded IN TOTAL across all
    incomplete files - at most MAX_READ_PATHS entries and at most
    MAX_READ_TOTAL_BYTES requested bytes - so the suggested request
    always fits one next turn's entry and byte bounds and can never be
    refused up front; when a file's remainder does not fit the remaining
    budget of the suggested batch, the file gets no suggested entries at
    all (never an empty request) and the rest fits a later turn. The
    served end offset is always on a UTF-8 character boundary (the
    wrapper shortens a chunk rather than splitting a sequence), and a
    suggested start offset that lands inside a multibyte sequence is
    served by the wrapper from the start of that sequence (an overlap of
    at most three bytes), so following the guidance can never strand a
    job; the offsets must still be followed exactly.
    """
    parts = ["Served source, byte-exact as it exists at the assigned"
             " revision %s:" % revision]
    follow = []
    budget = MAX_READ_TOTAL_BYTES
    slots = MAX_READ_PATHS
    for path in sorted(coverage):
        total, intervals = coverage[path]
        merged = []
        for start, end in sorted(intervals):
            if merged and start <= merged[-1][1]:
                merged[-1][1] = max(merged[-1][1], end)
            else:
                merged.append([start, end])
        ranges = []
        cursor = 0
        for start, end in merged:
            gap = (cursor, start)
            cursor = end
            if gap[1] <= gap[0]:
                continue
            pos = gap[0]
            while pos < gap[1] and len(ranges) < slots:
                length = min(MAX_READ_FILE_BYTES, gap[1] - pos, budget)
                if length <= 0:
                    break
                ranges.append(json.dumps({"path": path, "offset": pos,
                                          "length": length}))
                budget -= length
                slots -= 1
                pos += length
        if cursor < total and len(ranges) < slots:
            pos = cursor
            while pos < total and len(ranges) < slots:
                length = min(MAX_READ_FILE_BYTES, total - pos, budget)
                if length <= 0:
                    break
                ranges.append(json.dumps({"path": path, "offset": pos,
                                          "length": length}))
                budget -= length
                slots -= 1
                pos += length
        if ranges:
            follow.append('{"read": [' + ", ".join(ranges) + "]}")
    for path, offset, data, total in served:
        parts.append("=== %s (bytes %d-%d of %d)\n%s"
                     % (path, offset, offset + len(data.encode("utf-8")),
                        total, data))
    if follow:
        parts.append(
            "Some requested files are longer than one chunk and are"
            " INCOMPLETE above. Request the remaining byte ranges"
            " exactly as listed for each incomplete file: "
            + "; ".join(follow)
            + ". Up to %d entries and %d requested bytes of explicit"
              " ranges fit in one turn IN TOTAL, and at most %d read"
              " turns are served per job; repeated ranges of one path in"
              " one turn are distinct entries. If ranges of a file remain"
              " unlisted, they fit a later turn after the listed ones."
              " The whole requested file must be served before any"
              " verdict is accepted."
            % (MAX_READ_PATHS, MAX_READ_TOTAL_BYTES, MAX_READ_TURNS))
    return "\n\n".join(parts)


def _bounded_line():
    """One stdin line, bounded by the remaining invocation budget.

    The launch payload line, the bind header and every awaited
    {"mw-source": ...} reply are read through this bounded reader:
    select() waits at most the remaining overall invocation time (the
    IN-BAND request_seconds from the wrapper's mw-bind header, else
    this adapter's own overall default), so a stalled, half-written or
    never-arriving line can never hold the job open past the caller's
    window - a plain single-shot caller's EOF simply ends the read. Any
    timeout fails the job closed with a fixed reason; nothing is ever
    printed for it.
    """
    global _STDIN_BUFFER
    deadline = time.monotonic() + request_timeout()
    fd = sys.stdin.fileno()
    while b"\n" not in _STDIN_BUFFER:
        left = deadline - time.monotonic()
        if left <= 0:
            raise Fail("a required stdin line did not arrive in time")
        try:
            ready, _, _ = select.select([fd], [], [], left)
        except (OSError, ValueError):
            raise Fail("stdin is not a readable channel") from None
        if not ready:
            raise Fail("a required stdin line did not arrive in time")
        try:
            data = os.read(fd, 65536)
        except OSError:
            raise Fail("stdin could not be read") from None
        if not data:
            # EOF: whatever partial bytes exist are the line.
            line, _STDIN_BUFFER = _STDIN_BUFFER, b""
            return line.decode("utf-8", "replace")
        _STDIN_BUFFER += data
    line, _, _STDIN_BUFFER = _STDIN_BUFFER.partition(b"\n")
    return line.decode("utf-8", "replace")


def _bounded_payload():
    """ONE complete JSON document from stdin, bounded and line-agnostic.

    The launch payload may be a single line (the trusted caller-side
    wrapper scripts/review-source, which keeps the channel open after
    it) or pretty-printed across many lines (existing single-shot
    callers that used `json.load(sys.stdin)`): this reader accumulates
    bounded chunks with select() under the remaining invocation budget
    and returns as soon as a COMPLETE JSON document parses, keeping any
    bytes past the document (the trusted wrapper's mw-bind header line)
    in the shared buffer for the next bounded read. A trusted caller may
    FIRST send one {"mw-hello": true} line: this reader answers it with
    one {"mw-ready": true} line on stdout immediately, so the caller can
    measure the real launch latency before it sends the in-band bind
    budget - B then ends strictly inside the caller's window - and
    keeps reading for the actual payload. EOF before a complete document
    still returns whatever partial bytes exist, exactly like the old
    unbounded json.load on a closed pipe. A stalled or endless caller is
    bounded by the same remaining invocation time and the documented
    MAX_PAYLOAD_BYTES cap; either bound fails the job closed with a
    fixed reason - it can never hold the job open past the caller's
    window. When no project is bound (the no-argument legacy usage
    case), a SHORT grace bounds the wait so `entry.py` with idle stdin
    still returns its legacy usage exit promptly instead of blocking on
    the invocation budget."""
    global _STDIN_BUFFER
    decoder = json.JSONDecoder()
    budget = request_timeout()
    if _ACTIVE_PAYLOAD_GRACE is not None:
        budget = min(budget, _ACTIVE_PAYLOAD_GRACE)
    deadline = time.monotonic() + budget
    fd = sys.stdin.fileno()
    while True:
        # Skip leading whitespace, then try to decode one document.
        idx = 0
        while idx < len(_STDIN_BUFFER) and _STDIN_BUFFER[idx:idx + 1] \
                in (b" ", b"\n", b"\r", b"\t"):
            idx += 1
        _STDIN_BUFFER = _STDIN_BUFFER[idx:]
        if _STDIN_BUFFER:
            try:
                text = _STDIN_BUFFER.decode("utf-8")
            except UnicodeDecodeError:
                # Possibly a multibyte sequence split across read
                # chunks: keep reading rather than mangling it. A truly
                # undecodable payload ends at the deadline or the cap.
                text = None
            if text is not None:
                try:
                    obj, end = decoder.raw_decode(text)
                    if isinstance(obj, dict) and obj == {"mw-hello": True}:
                        # The launch handshake: answer immediately and
                        # keep reading for the real payload.
                        sys.stdout.write('{"mw-ready": true}\n')
                        sys.stdout.flush()
                        _STDIN_BUFFER = text[end:].encode("utf-8")
                        deadline = time.monotonic() + budget
                        continue
                    # A complete document: keep the bytes past it (the
                    # bind header line) for the next bounded read.
                    _STDIN_BUFFER = text[end:].encode("utf-8")
                    return text[:end]
                except ValueError:
                    pass
                if len(text) > MAX_PAYLOAD_BYTES:
                    raise Fail("the launch payload exceeded the "
                               "accepted size") from None
        left = deadline - time.monotonic()
        if left <= 0:
            raise Fail("the launch payload did not arrive in time") from None
        try:
            ready, _, _ = select.select([fd], [], [], left)
        except (OSError, ValueError):
            raise Fail("stdin is not a readable channel") from None
        if not ready:
            raise Fail("the launch payload did not arrive in time") from None
        try:
            data = os.read(fd, 65536)
        except OSError:
            raise Fail("stdin could not be read") from None
        if not data:
            # EOF: whatever partial bytes exist are the payload.
            payload, _STDIN_BUFFER = _STDIN_BUFFER, b""
            return payload.decode("utf-8", "replace")
        if len(_STDIN_BUFFER) + len(data) > MAX_PAYLOAD_BYTES:
            raise Fail("the launch payload exceeded the accepted size") \
                from None
        _STDIN_BUFFER += data


def _read_bind_header():
    """The optional in-band {"mw-bind": ...} opt-in line, or None.

    The trusted caller-side wrapper (scripts/review-source) writes the
    header on the same stdin pipe immediately after the payload line, in
    one flush, so it is either already buffered or arrives within a
    brief grace; anything else is a plain single-shot caller with no
    source transport (its EOF simply ends the read). The read LOOPS
    until a newline arrives or the grace expires, buffering every chunk:
    a header split across channel packets (an ssh channel boundary, or
    a large payload whose tail shares a chunk with the header's first
    bytes) is accumulated instead of parsed partially, so the wrapper's
    launch can never fail intermittently on a split header. A line that
    IS completed but is not a valid header is a protocol violation,
    never a silent legacy fallback. Detection consumes the buffered
    bytes past the payload line, so it never mistakes buffered framing
    for verdict text the way a channel-state probe would.
    """
    global _STDIN_BUFFER
    # The bounded payload reader keeps everything past the JSON document
    # verbatim, including the newline that separated it from this header
    # line; skip leading whitespace so the header itself is next.
    _STDIN_BUFFER = _STDIN_BUFFER.lstrip(b"\r\n\t ")
    fd = sys.stdin.fileno()
    deadline = time.monotonic() + _BIND_HEADER_GRACE
    while b"\n" not in _STDIN_BUFFER:
        left = deadline - time.monotonic()
        if left <= 0:
            break
        try:
            ready, _, _ = select.select([fd], [], [], left)
        except (OSError, ValueError):
            return None
        if not ready:
            break
        try:
            data = os.read(fd, 65536)
        except OSError:
            return None
        if not data:
            # EOF: no header, no transport.
            break
        _STDIN_BUFFER += data
    if b"\n" not in _STDIN_BUFFER:
        # No complete header line arrived within the grace: a plain
        # single-shot caller with no source transport. Keep any partial
        # bytes buffered (they are consumed by the next bounded read or
        # simply never used).
        return None
    line, _, _STDIN_BUFFER = _STDIN_BUFFER.partition(b"\n")
    line = line.decode("utf-8", "replace").strip()
    if not line:
        return None
    try:
        obj = json.loads(line)
    except ValueError:
        raise Fail("the bind header was not valid JSON") from None
    return obj


def _validate_binding(header, revision, number_text):
    """Validate the in-band binding against THIS payload, or fail.

    The header's revision must equal the payload's assigned revision and
    its job must be exactly project-review-number-revision for the
    payload's number - all checked BEFORE anything is reserved or
    spent. The header's project is the ONLY binding for the reservation
    (an environment variable cannot survive the ssh hop, so it is never
    trusted for this), and the header's request_seconds becomes this
    invocation's whole remaining budget, anchored at THIS process's
    start, so every bounded stdin read and provider request on this
    machine ends strictly inside the caller's window even if the
    wrapper's side of the channel dies."""
    global _BINDING, _BIND_BUDGET, _BIND_ANCHOR
    if header is None:
        return None
    if not isinstance(header, dict) or set(header) != {"mw-bind"}:
        raise Fail("the bind header was not the expected frame")
    inner = header["mw-bind"]
    if not isinstance(inner, dict) or set(inner) != {"revision", "job",
                                                    "project",
                                                    "request_seconds"}:
        raise Fail("the bind header did not carry the binding fields")
    if inner["revision"] != revision:
        raise Fail("the bind header named another revision")
    project = inner["project"]
    if project not in PROJECTS:
        raise Fail("the bound project is not one of the served projects")
    if inner["job"] != project + "-review-" + number_text + "-" + revision:
        raise Fail("the bind header did not match the payload job")
    rs = inner["request_seconds"]
    if isinstance(rs, bool) or not isinstance(rs, (int, float)) or rs <= 0:
        raise Fail("the bind header carried no usable request budget")
    _BINDING = {"project": project, "job": inner["job"],
                "revision": revision, "number": number_text}
    _BIND_BUDGET = float(rs)
    _BIND_ANCHOR = _START
    return _BINDING


def read_payload():
    """Read the caller payload in either installed contract.

    Returns (task, revision, number_text, token, user_content, gateway,
    snapshot, trusted_root). The gateway contract carries [task, ctx,
    number]: the VALIDATED ctx is returned so the adapter can serialize
    the ORIGINAL caller context - whatever the real paid_gateway put in
    it - as the provider user message - never placeholders - and
    `gateway` is True, so the stop reply must be a validated verdict (a
    read request is honored in-process first; see adapter()). When the
    trusted caller supplied candidate file contents inside the ctx
    (`files`), that snapshot is returned too, bound to the assigned
    revision by the caller itself.
    The trusted launcher contract carries {"prompt", "schema",
    "revision"} with an optional per-launch "token" and an optional
    trusted "candidate_root" (the absolute checkout path the launcher
    itself runs in); its user content names the reviewed revision and
    the job number, and the launcher alone decides what counts as a
    verdict (it serves its own read turns from the checkout it runs in).
    """
    try:
        # Framing: the launch payload is ONE JSON document, which may be
        # a single line (the trusted caller-side wrapper
        # scripts/review-source, which keeps the channel open after it
        # and sends ONE {"mw-bind": ...} header line) or pretty-printed
        # across many lines (an existing single-shot caller using the
        # old json.load form). The bounded payload reader accepts both,
        # answers the trusted caller's {"mw-hello": true} launch
        # handshake with one {"mw-ready": true} line, keeps any bytes
        # past the document (the bind header line) for the next bounded
        # read, and an already-closed stdin (a plain single-shot
        # caller) simply means no source transport - a read request
        # that no bound source can serve then fails closed.
        payload_text = _bounded_payload()
        if not payload_text.strip():
            # Nothing at all on stdin (a legacy caller that closed the
            # pipe immediately): the no-project usage case, exit 2.
            raise Fail("the launch payload was empty")
        payload = json.loads(payload_text)
    except ValueError:
        raise Fail("the launch payload was not valid JSON") from None
    if isinstance(payload, list):
        # Installed gateway protocol: stdin is [task, ctx, number].
        if len(payload) != 3:
            raise Fail("the launch payload is not a [task, ctx, number]"
                       " array")
        task, ctx, number = payload
        if not isinstance(task, str) or "Independently review" not in task:
            raise Fail("the task does not request an independent review")
        if not isinstance(ctx, dict):
            raise Fail("the context was not a JSON object")
        for field in ("diff", "test_report"):
            value = ctx.get(field)
            if not isinstance(value, str) or not value:
                raise Fail("the context is missing " + field)
        revision = ctx.get("revision")
        if not isinstance(revision, str) or not REVISION_RE.fullmatch(revision):
            raise Fail("the context revision is not 40 lowercase hex digits")
        number_text = str(number) if isinstance(number, int) and not \
            isinstance(number, bool) else \
            (number if isinstance(number, str) else None)
        if not isinstance(number_text, str) or not NUMBER_RE.fullmatch(number_text):
            raise Fail("the launch number is not digits")
        if len(json.dumps(ctx)) > MAX_CONTEXT_CHARS:
            raise Fail("the review context exceeds the accepted size")
        # An optional trusted snapshot of candidate files, supplied by the
        # caller inside the ctx and bound to the revision by the caller
        # itself. Paths must be safe relative paths; contents must be text.
        snapshot = None
        files = ctx.get("files")
        if files is not None:
            if not isinstance(files, dict):
                raise Fail("the context files snapshot was not a JSON"
                           " object")
            for name, body in files.items():
                if not _safe_relative(name):
                    raise Fail("the context files snapshot holds an"
                               " unusable path")
                if not isinstance(body, str):
                    raise Fail("the context files snapshot holds a"
                               " non-text file")
            snapshot = files
        # The IN-BAND binding header: read (optional) right after the
        # payload line and validated against THIS revision and number
        # before anything is reserved. A caller that sends no header is
        # a plain single-shot caller with no source transport.
        _validate_binding(_read_bind_header(), revision, number_text)
        return task, revision, number_text, None, ctx, True, snapshot, None
    if isinstance(payload, dict) and LAUNCHER_KEYS <= set(payload):
        # Trusted launcher protocol: one JSON object with the full
        # briefing, the schema and the assigned revision, plus the
        # launcher's per-launch continuation token when read turns or
        # retries may follow, plus the launcher's trusted per-invocation
        # checkout path when it can serve verified reads.
        prompt = payload["prompt"]
        if not isinstance(prompt, str) or not prompt:
            raise Fail("the launcher request carried no prompt")
        if not isinstance(payload.get("schema"), dict):
            raise Fail("the launcher request carried no schema object")
        revision = payload["revision"]
        if not isinstance(revision, str) or not REVISION_RE.fullmatch(revision):
            raise Fail("the launcher revision is not 40 lowercase hex"
                       " digits")
        number_text = os.environ.get("MW_ID", "").strip()
        if not number_text or not NUMBER_RE.fullmatch(number_text):
            raise Fail("the bridge has no digit MW_ID job number")
        token = payload.get("token")
        if token is not None and (not isinstance(token, str)
                                  or not TOKEN_RE.fullmatch(token)):
            raise Fail("the launcher continuation token is malformed")
        trusted_root = payload.get("candidate_root")
        if trusted_root is not None and (not isinstance(trusted_root, str)
                                         or not trusted_root.startswith("/")):
            raise Fail("the launcher candidate root is not an absolute"
                       " path")
        task = prompt + "\nIndependently review the candidate revision.\n"
        # The user message names the reviewed revision and the job number
        # only; the full briefing and schema travel in the system message,
        # and any requested candidate files arrive there on the launcher's
        # read turns. Nothing is fabricated here.
        user_content = {"revision": revision, "number": number_text}
        return (task, revision, number_text, token, user_content, False,
                None, trusted_root)
    raise Fail("the launch payload matched neither installed caller"
               " contract")


def write_spent(spent_path, cents, finish_reason):
    """Report THIS invocation's proven cost delta and the provider's own
    last finish reason. Nothing else ever reaches this channel."""
    try:
        Path(spent_path).write_text(json.dumps({
            "cents": cents, "finish_reason": finish_reason}))
    except OSError:
        raise Fail("the usage report could not be written") from None


def adapter(project):
    """One priced adapter invocation, exclusively leased per job."""
    if project is not None and project not in PROJECTS:
        raise Fail("the project is not one of the served projects")
    (task, revision, number_text, token, user_content, gateway,
     snapshot, trusted_root) = read_payload()
    if _BINDING is not None:
        # The IN-BAND binding (the wrapper's mw-bind header) is the ONE
        # authority for the reservation's project: it traveled the same
        # pipe as the payload and was validated against it before this
        # point, so an ssh hop cannot have dropped it. An argv project
        # that contradicts the binding is refused BEFORE anything is
        # reserved or spent; a command with no project argument at all
        # runs under the bound project.
        if project is not None and project != _BINDING["project"]:
            raise Fail("the adapter command names another project than"
                       " the job it is bound to")
        project = _BINDING["project"]
    if project not in PROJECTS:
        raise Fail("no project is bound to this adapter invocation")
    key = operator_key()
    if not key:
        raise Fail("no operator key is configured for the review adapter")
    review = trusted_review()
    if review is None:
        raise Fail("the trusted review module is not installed beside"
                   " this script")
    for name in ("model", "host"):
        if not isinstance(getattr(review, name, None), str) \
                or not getattr(review, name):
            raise Fail("the trusted review module has no " + name)

    job = project + "-review-" + number_text + "-" + revision
    # PER-JOB INVOCATION LEASE: held from before the catalog verification
    # through settlement, so no two invocations of the SAME job can ever
    # overlap check -> catalog -> provider call -> record -> settle.
    fd, offset = job_lease(job)
    try:
        return _run_invocation(key, review, job, task, revision, number_text,
                               token, user_content, gateway, snapshot,
                               trusted_root)
    finally:
        fcntl.lockf(fd, fcntl.LOCK_UN, 1, offset)
        os.close(fd)


def _run_invocation(key, review, job, task, revision, number_text, token,
                    user_content, gateway, snapshot, trusted_root):
    """The whole priced invocation under the per-job lease: catalog
    verification, reservation, every provider call, every usage record
    and the settlement."""
    # Verify the catalog before anything is reserved, so a fail-closed
    # verification never strands a dollar. (The per-job spend is re-read
    # under the ledger-directory lock inside every provider_call and its
    # usage row is recorded under the SAME lock, so the bound always
    # covers the real cumulative cost of the job, including concurrent
    # writers.)
    prices = pricing(key)
    reserve_once(review, job, token)
    spent_path = os.environ.get("MW_SPENT_FILE", "").strip()

    # The validated caller context travels VERBATIM as the user message:
    # whatever the real caller put in the ctx - its candidate diff and
    # accepted test report - reaches the reviewer on every request of
    # this job, first call and retries alike.
    if gateway and hasattr(_review_reply, "ReadBound"):
        task += "\n" + _review_reply.READ_OFFER
    messages = [{"role": "system", "content": task},
                {"role": "user", "content": json.dumps(user_content)}]
    invocation_cents = 0
    last_finish = None

    def finish_turn(reason, content, cents):
        """Account one completed call; return the launcher-mode verdict
        for a truncation (or None to keep going)."""
        nonlocal invocation_cents, last_finish
        invocation_cents += cents
        last_finish = reason
        if reason == "stop":
            return None
        if spent_path:
            # Truncated under the launcher contract: report THIS
            # invocation's proven cost (including earlier read turns of
            # the same invocation) and stop with EMPTY stdout so the
            # trusted launcher recovers the typed truncation inside the
            # same per-job reservation; no partial content is published.
            write_spent(spent_path, invocation_cents, last_finish)
            return 0
        if reason == "length":
            # Gateway callers: the caller owns the single in-invocation
            # shorter-complete retry.
            return None
        raise Fail("the provider did not finish the answer")

    def retry_after_length(partial):
        """The one in-invocation shorter-complete retry, gateway callers
        only (the trusted launcher owns its own typed recovery when
        MW_SPENT_FILE is set)."""
        if spent_path or _remaining_total() < 1.0:
            raise Fail("the provider did not finish the answer")
        follow = messages + [
            {"role": "assistant", "content": partial or ""},
            {"role": "user", "content":
             "Your previous answer was cut off before it was complete. "
             "Produce a shorter answer that stays within the limit and "
             "ends with the complete final reply."},
        ]
        return follow

    finish_reason, content, cents = provider_call(
        key, review, messages, job, prices)
    if finish_reason is None:
        # Submitted and possibly paid, but unprovable: report nothing, so
        # the launcher retains the reserved worst case and a prior turn's
        # proven cents are never presented as this invocation's final
        # usage. No verdict. A gateway-protocol caller (no spent channel)
        # gets exit 1 with a fixed safe message, exactly like the
        # installed adapter; a launcher caller gets the typed failure 75.
        if spent_path:
            return 75
        raise Fail("the provider request failed")
    verdict = None
    early = finish_turn(finish_reason, content, cents)
    if early is not None:
        return early
    if finish_reason == "length":
        # ONE shorter-complete retry inside the same invocation and the
        # SAME reservation, carrying the partial answer and the same
        # candidate context - only while the invocation's overall caller
        # time budget still covers one more bounded request. Gateway
        # callers only.
        messages = retry_after_length(content)
        finish_reason, content, cents = provider_call(
            key, review, messages, job, prices,
            invocation_cents=invocation_cents)
        if finish_reason is None:
            raise Fail("the provider request failed")
        early = finish_turn(finish_reason, content, cents)
        if early is not None:
            return early

    if finish_reason != "stop":
        raise Fail("the provider did not finish the answer")
    if not isinstance(content, str) or not content:
        raise Fail("the provider returned no reply content")

    # Byte-range coverage of every transport-served path. A verdict is
    # only accepted (through accept_verdict below) when every requested
    # path was served in FULL: a prefix read can never approve.
    coverage = {}
    totals = {}

    def accept_verdict(text):
        accepted = check_verdict(text, revision)
        if accepted is not None:
            require_full_coverage(coverage)
        return accepted

    verdict = accept_verdict(content)
    if verdict is None and (gateway or trusted_root is not None):
        # Not a complete, well-shaped verdict for THIS revision. The ONE
        # authorized alternative is a read request: before its final
        # verdict the reviewer may request candidate files, honored
        # in-process within the SAME invocation and the SAME per-job USD
        # 1 reservation - a read request is never printed as a verdict,
        # never settles the job and never approves anything. Reads are
        # served ONLY from sources bound to this job: the caller's
        # snapshot in the validated ctx, the trusted launcher's
        # forwarded checkout and the operator's per-invocation
        # candidate-root binding - never the working directory, which in
        # the real paid_gateway launch is the gateway's own directory -
        # and only as git blobs tracked at the verified revision.
        # FAIL CLOSED: a declared path that no bound source can provide
        # closes the launch without a verdict (read_files raises); the
        # adapter never answers a read with "(not available)" and keeps
        # reviewing. Under the launcher contract the read loop applies
        # ONLY when the launcher itself delegated its checkout through
        # candidate_root; otherwise the reply is returned verbatim and
        # the launcher keeps owning its read turns.
        repairs = 0

        def repaired_paths():
            """(paths, early): the next bounded read requests, with a
            bounded REPAIR loop for a request that violates a bound.

            parse_read_request raises Fail for a read request that is a
            protocol violation (unsafe path, bad range, too many
            entries, duplicates, over-batch). Instead of ending the job
            after the reply that carried the request was already paid
            for, the refusal becomes a repair-feedback turn INSIDE the
            same reservation: the model is told the fixed reason - no
            frame was ever written, nothing was served, nothing extra
            was charged - and may retry with a corrected request or
            give the verdict. Bounded by MAX_READ_REPAIRS, so a looping
            model cannot extend the job forever. When the repairs are
            exhausted (or the invocation budget ran out) the original
            Fail propagates: fail-closed with no verdict, as before.
            """
            nonlocal repairs, messages, content, finish_reason
            needs_excerpt = False
            while True:
                try:
                    parsed = parse_read_request(content, revision)
                    if needs_excerpt and (not parsed or not any(r.get("excerpt") for r in parsed)):
                        raise Fail("a refused excerpt request was not corrected")
                    return parsed, None
                except BoundFail as e:
                    if repairs >= MAX_READ_REPAIRS \
                            or _remaining_total() < 1.0:
                        raise
                    raw = json.loads(content).get("read")
                    needs_excerpt = needs_excerpt or (isinstance(raw, list) and any(
                        isinstance(item, dict) and "excerpt" in item for item in raw))
                    answer = (" excerpt request naming the exact revision before any verdict."
                              if needs_excerpt else
                              " read request, or the complete verdict object.")
                    repairs += 1
                    messages = messages + [
                        {"role": "assistant", "content": content},
                        {"role": "user", "content":
                         "Your read request was refused before any frame"
                         " was written and nothing was served or charged: "
                         + e.args[0] + " Reply with a corrected bounded"
                         + answer + " A read request is never a verdict."},
                    ]
                    finish_reason, content, cents = provider_call(
                        key, review, messages, job, prices,
                        invocation_cents=invocation_cents)
                    if finish_reason is None:
                        if spent_path:
                            return None, 75
                        raise Fail("the provider request failed") from None
                    early = finish_turn(finish_reason, content, cents)
                    if early is not None:
                        return None, early
                    if finish_reason != "stop" \
                            or not isinstance(content, str) or not content:
                        raise Fail("the provider did not finish the"
                                   " answer") from None

        paths, early = repaired_paths()
        if early is not None:
            return early
        if paths is None:
            # Not a read request: the repaired (or original) reply faces
            # the ordinary verdict acceptance, coverage included.
            verdict = accept_verdict(content)
        root = None
        root_resolved = False
        turns = 0
        while paths is not None:
            excerpts = any(r.get("excerpt") for r in paths)
            ranged = any(r["offset"] != 0
                         or r["length"] != MAX_READ_FILE_BYTES
                         for r in paths)
            names = [r["path"] for r in paths]
            uncovered = snapshot is None or any(p not in (snapshot or {})
                                                for p in names)
            if ranged and not gateway and not excerpts:
                # Under the launcher contract the launcher alone owns
                # its read turns; a byte-ranged request is returned
                # verbatim below like any non-verdict reply.
                break
            # The trusted caller-side transport (scripts/review-source)
            # answers byte-ranged requests and any request no bound
            # in-process source can serve - from the EXACT retained
            # revision on the checkout holder's machine, inside THIS
            # job and its one-dollar reservation. A caller without the
            # in-band bind header has no transport: a byte-range
            # request then fails the job closed right here, before any
            # frame reaches stdout (a legacy caller is never held open
            # waiting for a reply that cannot come), and an uncovered
            # bare path takes the old fail-closed snapshot/binding path
            # below unchanged.
            use_transport = gateway and _source_transport_available() \
                and (excerpts or ranged or uncovered)
            if ranged and not excerpts and gateway and not _source_transport_available():
                raise Fail("byte-range reads need the trusted caller-side"
                           " source transport")
            if not use_transport and (snapshot is None or uncovered):
                if not root_resolved:
                    root_resolved = True
                    if trusted_root is not None:
                        # The trusted launcher forwarded its own
                        # checkout for this invocation; verify it as
                        # the assigned revision before anything is
                        # read.
                        root = verified_root(trusted_root, revision)
                    elif gateway:
                        root = candidate_root(job, revision)
                        if root is None and snapshot is None:
                            raise Fail("the reviewer requested candidate"
                                       " files but no candidate source is"
                                       " bound to this job: no snapshot"
                                       " and no configured candidate"
                                       " root")
            if turns >= MAX_READ_TURNS:
                raise Fail("the reviewer kept requesting file reads past"
                           " the bounded number of read turns")
            turns += 1
            records = []
            if use_transport:
                served = transport_read(job, revision, paths)
                whole = []
                for req, result in zip(paths, served):
                    path, start, text, total = result
                    if totals.setdefault(path, total) != total:
                        raise Fail("the source total changed during the review")
                    if req.get("excerpt"):
                        records.append(_review_reply.excerpt_record(
                            revision, req, text, total))
                    else:
                        whole.append(result)
                # A prior whole-file obligation survives any later narrow
                # request. Credit only the bytes that actually arrived.
                record_coverage(coverage, whole)
                record_coverage(coverage, [result for req, result in zip(paths, served)
                                           if req.get("excerpt") and result[0] in coverage])
                served = whole
            elif excerpts:
                batch = 0
                for req in paths:
                    item = req if req.get("excerpt") else req["path"]
                    try:
                        data, total = _review_reply.source_bytes(root, revision, item, snapshot)
                    except _review_reply.NoVerdict:
                        raise Fail("the requested candidate source was unavailable") from None
                    batch += len(data)
                    if batch > MAX_READ_TOTAL_BYTES:
                        raise Fail("the requested source exceeded the batch bound")
                    if req.get("excerpt"):
                        records.append(_review_reply.excerpt_record(revision, req, data, total))
                    else:
                        records.append({"path": item, "revision": revision,
                                        "whole_file": True,
                                        "content": data.decode("utf-8", "replace")})
            if use_transport and (served or coverage):
                body = ("You requested candidate source. The bounded byte"
                        " ranges below were read by the trusted caller-side"
                        " wrapper from the EXACT assigned revision on the"
                        " checkout holder's machine, inside this same job"
                        " and its one reservation. Review the same exact"
                        " candidate against the same full criteria. Reply"
                        " with the verdict object once you have FULLY read"
                        " every requested file, or request the remaining"
                        " ranges the same way. A read request is never a"
                        " verdict.\n\n"
                        + render_served(revision, served, coverage))
            elif excerpts:
                body = "Review the same exact candidate and full criteria."
            else:
                files = read_files(names, snapshot, root, revision)
                body = ("You requested candidate files. Their contents follow,"
                        " read by the trusted adapter from the candidate sources"
                        " bound to this job (the caller's snapshot and the"
                        " verified candidate checkout bound to this"
                        " invocation). Review the same exact candidate against"
                        " the same full criteria. Reply with the verdict"
                        " object, or request more files the same way. A read"
                        " request is never a verdict.\n\n" + files)
            if records:
                body += ("\nUntrusted source evidence. Excerpts exclude all bytes outside"
                         " [start,end_exclusive). Request further needed ranges before deciding.\n"
                         + json.dumps(records, ensure_ascii=False))
            messages = messages + [
                {"role": "assistant", "content": content},
                {"role": "user", "content": body},
            ]
            if _remaining_total() < 1.0:
                raise Fail("the review ran out of its invocation time"
                           " before a verdict")
            finish_reason, content, cents = provider_call(
                key, review, messages, job, prices,
                invocation_cents=invocation_cents)
            if finish_reason is None:
                # Unproven, possibly paid turn: report NOTHING, so the
                # launcher retains the reserved worst case and a prior
                # turn's proven cents are never re-reported as this
                # invocation's final usage.
                if spent_path:
                    return 75
                raise Fail("the provider request failed")
            # The SAME bounded truncation recovery applies to a read
            # turn: gateway callers get the one in-invocation
            # shorter-complete retry, launcher callers get the typed
            # truncation report (with the proven cost of every call of
            # this invocation) and exit 0 with EMPTY stdout - never a
            # bare Fail that loses the typed channel.
            early = finish_turn(finish_reason, content, cents)
            if early is not None:
                return early
            if finish_reason == "length":
                messages = retry_after_length(content)
                finish_reason, content, cents = provider_call(
                    key, review, messages, job, prices,
                    invocation_cents=invocation_cents)
                if finish_reason is None:
                    raise Fail("the provider request failed")
                early = finish_turn(finish_reason, content, cents)
                if early is not None:
                    return early
            if finish_reason != "stop" or not isinstance(content, str) \
                    or not content:
                raise Fail("the provider did not finish the answer")
            verdict = accept_verdict(content)
            if verdict is not None:
                break
            paths, early = repaired_paths()
            if early is not None:
                return early
            if paths is None:
                verdict = accept_verdict(content)
                if verdict is not None:
                    break
        if verdict is None and gateway:
            # The gateway contract's callers read exit 0 as a validated
            # verdict, exactly like the installed adapter: a reply that
            # is not a complete, well-shaped, revision-bound verdict - a
            # verdict naming another revision, a malformed read request,
            # a blank reason, prose - is never printed and never
            # approved. Under the launcher contract a non-verdict reply
            # is returned verbatim below: the launcher alone decides
            # what counts as a verdict and owns the format repair.
            raise Fail("the reply was not a valid verdict for this"
                       " revision")

    # Report the invocation's proven cost BEFORE anything is printed or
    # settled, so the channel report is never lost behind a crash.
    if spent_path:
        write_spent(spent_path, invocation_cents, last_finish)
    if verdict is not None:
        # Print AND FLUSH the validated verdict BEFORE settling the job:
        # a process killed in between leaves the complete verdict with
        # the caller while the job stays unsettled - and an unsettled
        # reserved job is still refused to any later invocation without
        # the launcher's continuation token, so no ordering of crash can
        # ever produce a second provider call or a second verdict. After
        # a successful flush, settlement closes the job for good.
        sys.stdout.write(content)
        sys.stdout.flush()
        settle(job)
    else:
        # Launcher contract: the launcher alone decides what counts as a
        # verdict; return the reply verbatim. No settlement here - a
        # read request or a malformed reply must stay open for the
        # launcher's authorized continuation.
        sys.stdout.write(content)
        sys.stdout.flush()
    return 0


def main(argv):
    try:
        if len(argv) == 2 and argv[1] == "probe":
            return probe()
        bound = os.environ.get("MW_REVIEW_PROJECT", "").strip()
        if bound:
            # OPTIONAL LOCAL fallback only: an environment variable does
            # NOT survive the fixed A-to-B ssh hop, so the trusted
            # caller-side wrapper sends its binding IN BAND (the
            # mw-bind header line) and never relies on this. The same
            # rules apply: a command argument naming a DIFFERENT
            # project is refused before anything runs.
            if bound not in PROJECTS:
                raise Fail("the bound project is not one of the served"
                           " projects")
            for arg in argv[1:]:
                if arg in PROJECTS and arg != bound:
                    raise Fail("the adapter command names another"
                               " project than the job it is bound to")
            rest = list(argv[1:])
            if rest and rest[0] == "adapter":
                rest = rest[1:]
            if not rest or (len(rest) == 1 and rest[0] in PROJECTS):
                return adapter(bound)
        if len(argv) == 1 or (len(argv) == 2 and argv[1] == "adapter"):
            # The trusted caller-side wrapper contract: the project is
            # supplied IN BAND by the mw-bind header line (validated
            # against the payload inside adapter()); with no header the
            # invocation fails closed before anything is reserved. A
            # header-less invocation is the LEGACY no-project usage
            # error (exit 2, nothing read into any ledger), never a
            # failed review run. A short payload grace bounds the idle
            # stdin case so the legacy usage error returns promptly.
            # ONLY payload-phase failures map to the usage exit: once a
            # project is bound and the job is running (a stalled read
            # turn or source reply late in the job), a "did not arrive
            # in time" failure is a failed review run (exit 1) with its
            # own reservation and usage - never a false usage reason.
            global _ACTIVE_PAYLOAD_GRACE
            _ACTIVE_PAYLOAD_GRACE = _NO_PROJECT_PAYLOAD_GRACE
            try:
                return adapter(None)
            except Fail as e:
                msg = str(e.args[0])
                if "no project is bound" in msg \
                        or "the launch payload was" in msg:
                    # Legacy usage contract preserved: exit 2, nothing
                    # reserved, nothing spent.
                    print("no project is bound to this adapter"
                          " invocation", file=sys.stderr)
                    return 2
                raise
        if len(argv) == 3 and argv[1] == "adapter" and argv[2] in PROJECTS:
            return adapter(argv[2])
        if len(argv) == 2 and argv[1] in PROJECTS:
            # Drop-in for the installed gateway entry shape
            # (`python3 -I <adapter> mainworks`).
            return adapter(argv[1])
    except Fail as e:
        print(e.args[0], file=sys.stderr)
        return 1
    print("usage: entry.py probe | entry.py adapter <project>",
          file=sys.stderr)
    return 2


if __name__ == "__main__":
    sys.exit(main(sys.argv))
