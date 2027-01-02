"""Disposable checks for scripts/mw-launcher-context with fake models.

Run from v3/ with python3 tests/mw-launcher-context.py. Everything is a fake
model and in-memory fixtures: no service, credential, network, real worker,
live installation or downstream application is touched.
"""
import json
from pathlib import Path
import runpy

helper = runpy.run_path(str(Path(__file__).resolve().parents[1] / "scripts" / "mw-launcher-context"))
LauncherContext = helper["LauncherContext"]
LaunchSession = helper["LaunchSession"]
ContextTooLarge = helper["ContextTooLarge"]
BudgetExhausted = helper["BudgetExhausted"]
RESERVED_KEYS = helper["RESERVED_KEYS"]
serialized_length = helper["serialized_length"]
LIMIT = helper["LIMIT"]
GATES = {"path": True, "isolation": True, "review": True, "cost": True, "proof": True}


def reviewer_flow(narrow):
    revision = "a1" * 20
    mandatory = {"revision": revision, "task": "independent reviewer",
                 "criteria": "check readers and writers", "prior_rejection": "prior",
                 "findings": ["retain this finding"], "test_report": "accepted evidence",
                 "diff": "diff --git a/one b/one\n" + "+change\n" * 69}
    context = LauncherContext(mandatory)
    sources = {name: name + "x" * 189980 + "TAIL" for name in ("reader", "writer", "flow")}
    outbound = []

    def model(payload):
        sent = json.dumps(payload)
        assert len(sent) <= LIMIT
        actual = json.loads(sent)
        outbound.append(actual)
        assert all(actual[k] == v for k, v in mandatory.items())
        if narrow and len(actual.get("excerpts", [])) == 4:
            assert not actual["file_reads"]
            assert [r["content"] for r in actual["excerpts"]] == ["reader", "writer", "flow", "TAIL"]
            return {"done": True, "approved": True, "revision": revision}
        if len(outbound) == 11:
            return {"done": True, "approved": False, "revision": revision}
        path = list(sources)[(len(outbound) - 1) % 3]
        source = sources[path]
        if narrow:
            start = len(source) - 4 if len(outbound) == 4 else 0
            end = len(source) if start else len(path)
            context.add_excerpt({"revision": revision, "path": path, "excerpt": True,
                                 "units": "UTF-8 bytes", "start": start, "end_exclusive": end,
                                 "total": len(source), "omitted_before": start,
                                 "omitted_after": len(source) - end, "content": source[start:end]})
        else:
            context.add_read(path, source)
        return {}

    result = LaunchSession(context, model, "reviewer", GATES).run()
    if narrow:
        assert result["approved"] and result["calls"] == 5 and context.evictions == 0
    else:
        assert not result["approved"] and context.evictions == 8
        assert all(len(p["file_reads"]) <= 2 for p in outbound)


reviewer_flow(False)
reviewer_flow(True)


def context_with_three_reads(extra_task_characters=0):
    """Three individually permitted 190000-character reads plus a revision."""
    mandatory = {"task": "x" * (1 + extra_task_characters), "revision": "r"}
    context = LauncherContext(mandatory)
    for name in ("old", "mid", "new"):
        context.add_read(name, "r" * 190000)
    return context


# Three permitted reads already exceed the bound before any trim.
plain = context_with_three_reads()
before = serialized_length({"task": plain.mandatory["task"], "revision": plain.mandatory["revision"],
                            "notices": [], "file_reads": {read["path"]: read["content"] for read in plain.reads}})
assert before == 570094, before

# The same fixture trims under the bound while keeping the most recent whole read.
payload = plain.payload()
assert serialized_length(payload) <= LIMIT, serialized_length(payload)
assert payload["file_reads"] == {"mid": "r" * 190000, "new": "r" * 190000}
assert len(plain.notices) == 1 and "oldest" in plain.notices[0]

# Eviction is permanent: a second payload() without new input neither re-evicts
# the same read nor duplicates notices or reconsumes trim cycles.
again = plain.payload()
assert again == payload, "payload() is stable once trimmed"
assert len(plain.notices) == 1, "no duplicate eviction notice"
assert [read["path"] for read in plain.reads] == ["mid", "new"], "evicted reads leave the state"

# A fake-model sequence accumulates reads beyond the limit and continues with
# bounded trimmed context and notices on every call. Mandatory review fields
# (criteria, prior feedback, diff, test evidence) survive every trim.
observed = []

context = LauncherContext({"task": "recover", "revision": "9f2a" * 10,
                           "criteria": "c" * 500, "prior_feedback": "keep feedback",
                           "diff": "d" * 500, "test_evidence": "e" * 500})
counter = [0]


def accumulating_model(payload):
    observed.append(payload)
    assert serialized_length(payload) <= LIMIT, serialized_length(payload)
    for field in ("task", "revision", "criteria", "prior_feedback", "diff", "test_evidence"):
        assert payload.get(field), f"{field} survives every trim"
    if payload.get("notices"):
        assert any("dropped the oldest file read" in notice for notice in payload["notices"])
        assert len(payload["notices"]) == len(set(payload["notices"])), "notices are never duplicated"
        assert "seed" not in payload["file_reads"], "the oldest read is the one evicted"
    elif len(observed) > 1:
        assert len(payload["file_reads"]) <= 2, "no notice means no eviction happened on this call"
    assert payload["file_reads"].get("read1") == "r" * 190000 or len(payload["file_reads"]) < 3, "whole reads are kept, never truncated"
    assert all(value in ("s" * 200000, "r" * 190000) for value in payload["file_reads"].values())
    if len(observed) < 3:
        counter[0] += 1
        context.add_read(f"read{counter[0]}", "r" * 190000)  # Individually permitted reads accumulate.
        return {}
    return {"done": True}


context.add_read("seed", "s" * 200000)
session = LaunchSession(context, accumulating_model, "builder", GATES)
outcome = session.run()
assert outcome["approved"] is False, "a builder session never approves"
assert outcome["calls"] == 3
assert all(serialized_length(payload) <= LIMIT for payload in observed)
assert len(context.notices) >= 1, "the accumulated sequence needed trimming"
assert observed[-1]["notices"], "the final call carries the eviction notice"
assert context.notices == observed[-1]["notices"], "state notices match the delivered payload"

# Calling payload() again after the run does not duplicate notices or evictions.
count = len(context.notices)
reads = list(context.reads)
context.payload()
assert len(context.notices) == count and context.reads == reads

# The context really exceeded the bound during the run: the seed read was
# evicted and the notice records it, so the trims were needed.
assert len(context.reads) == 2, "the oldest read was evicted from the state"
assert any("seed" in notice and "dropped" in notice for notice in context.notices)
assert "seed" not in observed[-1]["file_reads"], "the final call ran on the trimmed context"

# A deliberate reread supersedes the earlier copy instead of doubling it.
context = LauncherContext({"task": "t", "revision": "rev"})
context.add_read("a.log", "first")
context.add_read("b.log", "second")
context.add_read("a.log", "reread-and-replace")
assert [read["path"] for read in context.reads] == ["b.log", "a.log"]
assert context.reads[-1]["content"] == "reread-and-replace"
assert context.payload()["file_reads"]["a.log"] == "reread-and-replace"

# Bounded cycles of trimming: a pathological context fails clearly instead of looping.
context = LauncherContext({"task": "t" * (LIMIT - 1000), "revision": "rev"}, max_trim_cycles=2)
for index in range(3):
    context.add_read(f"read{index}", "r" * 100000)
try:
    context.payload()
    raise AssertionError("the trim cycle bound must fail clearly")
except ContextTooLarge as error:
    assert "trim cycle bound reached" in str(error)
# The two evictions that happened before the bound are committed with notices.
assert len(context.notices) == 2 and [read["path"] for read in context.reads] == ["read2"]

# One oversized mandatory payload cannot fit even alone; it fails before any model call.
context = LauncherContext({"task": "t", "criteria": "c" * (LIMIT + 1)})
try:
    context.payload()
    raise AssertionError("an oversized mandatory context must fail clearly")
except ContextTooLarge as error:
    assert "untrimmable" in str(error)


def refusing_model(payload):
    raise AssertionError("no model call may happen for an untrimmable context")


try:
    LaunchSession(context, refusing_model, "reviewer", GATES).run()
    raise AssertionError("the session must stop before a model call")
except ContextTooLarge:
    pass

# Reserved mandatory keys collide with the helper's own payload fields and are
# rejected at construction, so mandatory data is never silently clobbered.
for key in RESERVED_KEYS:
    try:
        LauncherContext({"task": "t", key: ["required"]})
        raise AssertionError(f"a mandatory {key!r} key must be refused")
    except ValueError as error:
        assert key in str(error), str(error)

# Builder path: a model that keeps working without finishing terminates without approval.
context = context_with_three_reads()
calls = []


def never_done(payload):
    calls.append(serialized_length(payload))
    return {}


session = LaunchSession(context, never_done, "builder", GATES, max_model_calls=4)
try:
    session.run()
    raise AssertionError("the session must end without approval")
except BudgetExhausted as error:
    assert "without approval" in str(error) and "builder" in str(error)
assert len(calls) == 4, "model calls stay bounded"
assert all(length <= LIMIT for length in calls)

# Reviewer path: the model may approve only when every retained gate passed,
# and gates are strict booleans over the full required set.
def approving_model(payload):
    return {"done": True, "approved": True, "revision": payload["revision"]}


session = LaunchSession(context_with_three_reads(), approving_model, "reviewer",
                        {**GATES, "proof": False}, max_model_calls=3)
outcome = session.run()
assert outcome["approved"] is False, "a failed gate blocks approval even with an approving model"
assert outcome["status"].startswith("gates failed:") and "proof" in outcome["status"]
assert session.calls == 0, "a failed gate launches no model call"

# A partial gate dict (missing path/isolation/cost/proof) is not a pass.
session = LaunchSession(context_with_three_reads(), approving_model, "reviewer", {"review": True})
outcome = session.run()
assert outcome["approved"] is False and "path" in outcome["status"]
assert session.calls == 0, "an empty gate set launches no model call"
session = LaunchSession(context_with_three_reads(), approving_model, "reviewer", {})
assert session.run()["approved"] is False and session.calls == 0

# Installation-specific extra gates are enforced too: a failing extra gate
# blocks the launch and approval, exactly like a required gate.
session = LaunchSession(context_with_three_reads(), approving_model, "reviewer",
                        {**GATES, "custom_gate": False})
outcome = session.run()
assert outcome["approved"] is False, "a failed installation-specific gate blocks approval"
assert "custom_gate" in outcome["status"] and session.calls == 0

# A truthy non-boolean extra gate value is not a pass.
session = LaunchSession(context_with_three_reads(), approving_model, "reviewer",
                        {**GATES, "custom_gate": "yes"})
outcome = session.run()
assert outcome["approved"] is False and "custom_gate" in outcome["status"] and session.calls == 0

# A passing extra gate still permits approval.
session = LaunchSession(context_with_three_reads(), approving_model, "reviewer",
                        {**GATES, "custom_gate": True})
outcome = session.run()
assert outcome["approved"] is True and outcome["calls"] == 1

# Truthy non-boolean approval values are never coerced into an approval.
session = LaunchSession(context_with_three_reads(),
                        lambda payload: {"done": True, "approved": "false",
                                         "revision": payload["revision"]}, "reviewer", GATES)
outcome = session.run()
assert outcome["approved"] is False, 'approved: "false" is not an approval'

session = LaunchSession(context_with_three_reads(),
                        lambda payload: {"done": True, "approved": 1,
                                         "revision": payload["revision"]}, "reviewer", GATES)
assert session.run()["approved"] is False, "truthy numbers are not approvals"

# Strict boolean gates: 1 is not True.
session = LaunchSession(context_with_three_reads(), approving_model, "reviewer",
                        {**GATES, "cost": 1})
assert session.run()["approved"] is False, "non-boolean gate values do not pass"

# The exact candidate revision guard: a reviewer answer approves only when its
# revision exactly matches the mandatory candidate revision (a required
# non-empty string). Missing, null, empty, non-string, wrong and matching
# revisions are all exercised with the full gate set.
def make_session(answer_factory):
    model = lambda payload: answer_factory(payload)
    return LaunchSession(context_with_three_reads(), model, "reviewer", GATES)

session = make_session(lambda payload: {"done": True, "approved": True})
assert session.run()["approved"] is False, "a missing revision is not an approval"

session = make_session(lambda payload: {"done": True, "approved": True, "revision": None})
assert session.run()["approved"] is False, "a null revision is not an approval"

session = make_session(lambda payload: {"done": True, "approved": True, "revision": ""})
assert session.run()["approved"] is False, "an empty revision is not an approval"

session = make_session(lambda payload: {"done": True, "approved": True, "revision": 7})
assert session.run()["approved"] is False, "a non-string revision is not an approval"

session = make_session(lambda payload: {"done": True, "approved": True, "revision": "r0"})
assert session.run()["approved"] is False, "a wrong revision is not an approval"

session = make_session(lambda payload: {"done": True, "approved": True, "revision": payload["revision"]})
outcome = session.run()
assert outcome["approved"] is True and outcome["calls"] == 1, "the exact matching revision approves"

# A mandatory context without any revision can never approve, even with an
# exact-boolean approved flag and all gates passed.
no_revision = LauncherContext({"task": "t"})
no_revision.add_read("a", "x")
session = LaunchSession(no_revision,
                        lambda payload: {"done": True, "approved": True, "revision": "anything"},
                        "reviewer", GATES)
assert session.run()["approved"] is False, "no mandatory revision means no approval"

session = LaunchSession(context_with_three_reads(), approving_model, "reviewer", GATES)
outcome = session.run()
assert outcome["approved"] is True and outcome["calls"] == 1

# Reviewer independence: a builder session returning an approving answer is
# never an approval; only reviewer sessions can carry approved: True.
session = LaunchSession(context_with_three_reads(),
                        lambda payload: {"done": True, "approved": True, "revision": payload["revision"]},
                        "builder", GATES)
outcome = session.run()
assert outcome["approved"] is False, "a builder session must never approve"
assert outcome["role"] == "builder" and outcome["status"] == "model finished"

# The helper itself never fabricates approval: an empty answer yields no approval.
session = LaunchSession(context_with_three_reads(), lambda payload: {}, "builder", GATES, max_model_calls=1)
try:
    session.run()
    raise AssertionError("a silent model must not end in approval")
except BudgetExhausted:
    pass
assert all(not isinstance(answer, dict) or not answer.get("approved") for answer in session.answers)
assert session.notices == session.context.notices, "notices stay visible to the caller"

# Invalid roles and settings are refused.
try:
    LaunchSession(context_with_three_reads(), lambda payload: {}, "lead", GATES)
    raise AssertionError("unknown roles are refused")
except ValueError:
    pass
try:
    LaunchSession(context_with_three_reads(), lambda payload: {}, "builder", GATES, max_model_calls=0)
    raise AssertionError("a model-call bound below 1 is refused")
except ValueError:
    pass
try:
    LaunchSession(context_with_three_reads(), lambda payload: {}, "builder", ["path"])
    raise AssertionError("a non-dict gates value is refused")
except ValueError:
    pass
try:
    LauncherContext({"task": "t"}, limit=0)
    raise AssertionError("a nonpositive bound is refused")
except ValueError:
    pass
try:
    LauncherContext({"task": "t"}, max_trim_cycles=0)
    raise AssertionError("a nonpositive trim bound is refused")
except ValueError:
    pass

# --- Optional bounded replacement notes on builder read replies ---

# A note records the builder's latest findings on a deliberate reread.
context = LauncherContext({"task": "t", "revision": "rev"})
context.add_read("src/a.go", "old contents")
context.add_read("src/a.go", "new contents", note="the patch moved the handler; rereading the shifted lines")
assert context.replacement_notes == ["src/a.go read: the patch moved the handler; rereading the shifted lines"]
payload = context.payload()
assert payload["replacement_notes"] == context.replacement_notes, "the note reaches the model"
assert payload["file_reads"]["src/a.go"] == "new contents", "newest source stays authoritative"

# A note on a FIRST read is also kept: it is a latest finding, not a reread marker.
context = LauncherContext({"task": "t", "revision": "rev"})
context.add_read("first.txt", "c", note="the fix belongs to the retry loop")
assert context.replacement_notes == ["first.txt read: the fix belongs to the retry loop"], context.replacement_notes
assert context.payload()["replacement_notes"] == context.replacement_notes

# A note on a reread AFTER the path was evicted is kept too.
context = LauncherContext({"task": "t", "revision": "rev"})
context.add_read("gone.log", "r" * 400000)
context.add_read("kept.log", "r" * 400000)
context.payload()  # Forces the eviction of gone.log.
assert all(read["path"] != "gone.log" for read in context.reads)
context.add_read("gone.log", "fresh contents", note="the eviction notice named this path; reread it")
assert context.replacement_notes[-1] == "gone.log read: the eviction notice named this path; reread it"
assert context.payload()["file_reads"]["gone.log"] == "fresh contents"

# A whitespace-only note is ignored: no empty "read:" entry is appended.
context = LauncherContext({"task": "t", "revision": "rev"})
context.add_read("a.txt", "x")
context.add_read("a.txt", "y", note="   \n\t  ")
assert context.replacement_notes == [], context.replacement_notes

# Empty optional keys are never serialized: a fitting context stays fitting.
context = LauncherContext({"task": "t", "revision": "rev"})
assert context.replacement_notes == [] and context.path_history == [] and context.notices == []
empty_payload = context.payload()
assert "replacement_notes" not in empty_payload and "recent_paths" not in empty_payload, \
    "empty optional keys must not cost bound characters"

# A note is bounded: one line, at most MAX_NOTE_CHARACTERS characters.
context = LauncherContext({"task": "t", "revision": "rev"})
context.add_read("big.txt", "x")
context.add_read("big.txt", "y", note="  noisy\n note\twith   gaps  " + "z" * 500)
(note,) = context.replacement_notes
assert "\n" not in note and "\t" not in note and "  " not in note, "a note is one line"
assert len(note) <= helper["MAX_NOTE_CHARACTERS"] + len("big.txt read: "), "notes are bounded"
assert note.endswith("z" * 10), "the note is truncated, never dropped silently"

# Only the newest MAX_REPLACEMENT_NOTES notes survive repeated reads.
context = LauncherContext({"task": "t", "revision": "rev"})
for index in range(helper["MAX_REPLACEMENT_NOTES"] + 4):
    context.add_read("loop.txt", f"v{index}", note=f"cycle {index}")
assert len(context.replacement_notes) == helper["MAX_REPLACEMENT_NOTES"]
assert context.replacement_notes[-1].endswith("cycle %d" % (helper["MAX_REPLACEMENT_NOTES"] + 3))
assert context.replacement_notes[0].endswith("cycle 4"), "oldest notes fall off first"

# --- Short deduplicated recent path history ---

context = LauncherContext({"task": "t", "revision": "rev"})
for name in ("a", "b", "c", "a", "d"):
    context.add_read(name, "content of " + name)
assert context.path_history == ["b", "c", "a", "d"], context.path_history
assert len(context.path_history) <= helper["MAX_RECENT_PATHS"]
for index in range(helper["MAX_RECENT_PATHS"] + 6):
    context.add_read(f"p{index}", "x")
assert len(context.path_history) == helper["MAX_RECENT_PATHS"], "the path trail stays short"
assert context.path_history[-1] == "p%d" % (helper["MAX_RECENT_PATHS"] + 5)
assert all(len(path) < 40 for path in context.path_history), "paths only, never file contents"

# The trail survives eviction.
context = LauncherContext({"task": "t", "revision": "rev"})
context.add_read("doomed.log", "r" * 400000)
context.add_read("kept.log", "r" * 400000)
payload = context.payload()
assert "doomed.log" not in payload["file_reads"], "the oldest read was evicted"
assert "doomed.log" in payload["recent_paths"], "the evicted path stays in the trail"
assert "kept.log" in payload["recent_paths"]
assert not any("r" * 100 in path for path in payload["recent_paths"]), "no private contents in the trail"

# --- Mandatory assignment and newest source ahead of optional metadata ---

context = LauncherContext({"task": "fix the ledger", "revision": "rev"})
context.add_read("old.src", "r" * 400000)
context.add_read("new.src", "r" * 400000)
context.add_read("new.src", "r" * 400001, note="reread after the rebase")
context.add_read("newer.src", "r" * 400000)
serialized = json.dumps(context.payload())
assert serialized.index("fix the ledger") < serialized.index("newer.src"), "mandatory assignment comes first"
assert serialized.index("\"newer.src\"") < serialized.index("[launcher notice]"), "newest source ahead of notices"
assert serialized.index("\"newer.src\"") < serialized.index("read: reread after the rebase"), "newest source ahead of notes"
assert serialized.index("\"newer.src\"") < serialized.index("recent_paths"), "newest source ahead of the path trail"

for key in ("replacement_notes", "recent_paths"):
    try:
        LauncherContext({"task": "t", key: ["required"]})
        raise AssertionError(f"a mandatory {key!r} key must be refused")
    except ValueError as error:
        assert key in str(error), str(error)

# --- Optional metadata and notices are shed before any read is evicted ---

mandatory = {"criteria": "c" * 250000}
context = LauncherContext(mandatory)
context.add_read("0", "x" * 2000)
context.add_read("latest", "y" * 299860, note="remember progress")
payload = context.payload()
assert serialized_length(payload) <= LIMIT, serialized_length(payload)
assert payload["file_reads"] == {"latest": "y" * 299860}, "the newest source survived"
assert "read 0" in context.notices[0], "the older read was evicted with a notice"
assert context.audit()["evictions"] == 1
# Shed counts reflect exactly what the delivered payload omitted, once each:
# 1 note, 2 paths, and the eviction notice (the payload could not afford it).
assert context.audit()["shed_replacement_notes"] == 1, context.audit()
assert context.audit()["shed_recent_paths"] == 2, context.audit()
assert context.audit()["shed_notices"] == 1, context.audit()
assert "latest" in context.path_history and "0" in context.path_history
assert len(context.replacement_notes) == 1 and "latest read: remember progress" in context.replacement_notes
# Repeated idempotent payload() calls never inflate the shed counters.
before_counts = dict(context.shed)
assert context.payload() == payload
assert dict(context.shed) == before_counts, "shed counts stay stable across repeated calls"

# A long read sequence with eviction and a near-limit source.
near_limit = "n" * (LIMIT - 8000)
context = LauncherContext({"task": "long sequence", "revision": "rev"})
context.add_read("early.log", "e" * 30000)
context.add_read("huge.source", near_limit, note="near-limit source, keep it whole")
observed = []


def sequence_model(payload):
    observed.append(payload)
    assert serialized_length(payload) <= LIMIT, serialized_length(payload)
    assert payload["task"] == "long sequence" and payload["revision"] == "rev"
    assert len(payload["recent_paths"]) == len(set(payload["recent_paths"])), "the trail is deduplicated"
    assert len(payload["recent_paths"]) <= helper["MAX_RECENT_PATHS"]
    assert payload["file_reads"].get("huge.source", "").startswith("nnn"), "the near-limit source stays whole"
    if len(observed) == 1:
        assert any("near-limit source" in note for note in payload["replacement_notes"]), \
            "the near-limit note reaches the model on the first call"
    assert len(payload["replacement_notes"]) <= helper["MAX_REPLACEMENT_NOTES"], "notes stay bounded"
    if len(observed) < 12:
        context.add_read(f"step{len(observed)}.log", "s" * 2000, note=f"progress {len(observed)}")
        context.add_read("huge.source", near_limit)  # Keep the near-limit source the newest read.
        return {}
    return {"done": True}


session = LaunchSession(context, sequence_model, "builder", GATES)
outcome = session.run()
assert outcome["approved"] is False and outcome["calls"] == 12
assert all(serialized_length(payload) <= LIMIT for payload in observed)
assert len(context.notices) >= 1, "older reads were evicted while the near-limit source stayed"
assert all(read["path"] != "early.log" for read in context.reads), "the oldest read was evicted"
assert "huge.source" in observed[-1]["file_reads"], "the near-limit newest source survived every eviction"
assert observed[-1]["file_reads"]["huge.source"] == near_limit, "never truncated"
assert any("progress 11" in note for note in observed[-1]["replacement_notes"]), "latest notes reach the model"
assert len(observed[-1]["replacement_notes"]) <= helper["MAX_REPLACEMENT_NOTES"]
assert "early.log" in observed[-1]["recent_paths"], "the evicted path stays auditable"

frozen = (list(context.reads), list(context.notices), list(context.replacement_notes),
          list(context.path_history), dict(context.shed), context.evictions)
assert context.payload() == observed[-1]
assert frozen == (list(context.reads), list(context.notices), list(context.replacement_notes),
                  list(context.path_history), dict(context.shed), context.evictions)

# --- Count-only auditing without private contents ---

counts = context.audit()
assert all(isinstance(value, int) for value in counts.values()), counts
expected_keys = {"reads", "read_characters", "distinct_paths_read", "evictions", "notices",
                 "replacement_notes", "recent_paths", "shed_notices", "shed_replacement_notes",
                 "shed_recent_paths", "serialized_limit"}
assert set(counts) == expected_keys, set(counts) ^ expected_keys
assert counts["evictions"] >= 1 and counts["notices"] >= 1 and counts["distinct_paths_read"] >= 2
audit_text = json.dumps(session.audit())
assert all(isinstance(value, (int, str)) for value in session.audit().values())
for private in ("huge.source", "early.log", "progress", near_limit[:50], "launcher notice"):
    assert private not in audit_text, "audit must stay count-only"
assert session.audit()["calls"] == 12 and session.audit()["role"] == "builder"

# The reported defect stays fixed: with a near-limit mandatory context and
# accumulated eviction notices, payload() sheds notices idempotently instead
# of failing on the call after the shed, and a mandatory context within a few
# serialized characters of the limit sheds the empty "notices" key rather
# than raising before the loop can.
c = LauncherContext({"criteria": "c" * 250000})
c.add_read("0", "x" * 2000)
c.add_read("latest", "y" * 299860, note="remember progress")
first_payload = c.payload()
assert c.payload() == first_payload, "payload() is idempotent after shedding notices"

edge = LauncherContext({"task": "t"}, limit=125)
edge.add_read("old", "X" * 120)
edge.add_read("new", "y")
first = edge.payload()
assert first == {"task": "t", "file_reads": {"new": "y"}}, first
assert edge.payload() == first, "the call right after a shed succeeds with no new reads"

# --- Reread-loop supervision (#6012) -------------------------------------
LoopWatch = helper["LoopWatch"]
env_doctor = helper["env_doctor"]
valid_doctor_response = helper["valid_doctor_response"]
COOPERATIVE_NOTICE = helper["COOPERATIVE_NOTICE"]
DOCTOR_RESPONSE_KEYS = helper["DOCTOR_RESPONSE_KEYS"]

calls_before_incident = []

def recorded_loop_model(payload):
    """The recorded #6012 behavior: reread the same source, produce nothing."""
    calls_before_incident.append(payload)
    context.add_read("src/ledger.go", "same content")
    return {}

# The recorded installation logged 280+ consecutive read responses; the
# reread bound (20) sits far below that, and the model-call budget here is
# deliberately LARGER than the reread bound to prove detection never imposes
# a turn cap and never interrupts live work: the session keeps running
# across the incident.
context = LauncherContext({"task": "t", "revision": "rev"}, watch=LoopWatch("task-7", 3, stage="builder", revision="rev"))
context.add_read("src/ledger.go", "same content")
sent = []
session = LaunchSession(context, recorded_loop_model, "builder", GATES,
                        max_model_calls=40, doctor=lambda incident: sent.append(incident) or None)
try:
    session.run()
    raise AssertionError("the loop model never finishes, so the budget must end it")
except BudgetExhausted:
    pass
assert len(calls_before_incident) == 40, "detection never caps turns"
assert len(session.incidents) == 1, "exactly one incident per task and epoch"
incident = session.incidents[0]
# The #6082 Doctor stdin schema: identifiers, stage and counts only.
assert set(incident) == {
    "task", "stage", "epoch", "revision", "attempts", "failures", "retries",
    "recoveries", "trigger", "incident", "actor", "cause", "related",
    "summary", "evidence", "prior"}, sorted(incident)
assert incident["trigger"] == "reread-loop" and incident["actor"] == "launcher"
assert incident["evidence"] == {"rereads": 20, "evictions": 0,
                                "reread_limit": 20, "eviction_limit": 12}
assert incident["stage"] == "builder" and incident["revision"] == "rev"
assert len(sent) == 1 and sent[0] is incident, "the doctor saw exactly the private incident"
assert COOPERATIVE_NOTICE in context.notices, "the cooperative request is served through the launcher"
assert context.notices.count(COOPERATIVE_NOTICE) == 1, "the notice is never duplicated"
assert COOPERATIVE_NOTICE in calls_before_incident[-1]["notices"], "the model saw the cooperative request"
assert "src/ledger.go" not in json.dumps(incident), "the incident never names private paths"
assert session.gates_passed(), "detection never bypasses or relaxes the gates"

def never_doctor(incident):
    raise AssertionError("the doctor must not be called without an incident")

# Evictions are observed through the context too: rereading one large source
# that cannot fit beside the mandatory context evicts it again and again
# while both counts climb.
watch = LoopWatch("task-8", 1)
context = LauncherContext({"task": "t", "criteria": "c" * 400000, "revision": "rev"}, watch=watch)
context.add_read("src/big.go", "r" * 190000)
context.payload()  # The first read already evicts; later ones are rereads.
for index in range(13):
    context.add_read("src/big.go", "r" * 190000)  # Reread; it cannot fit beside the mandatory context.
    context.payload()
assert watch.evictions >= 13 and watch.rereads >= 13, (watch.evictions, watch.rereads)
assert watch.sustained(), "sustained rereads with evictions are detected"
incident = watch.incident()
assert incident["evidence"]["evictions"] >= 12, "the eviction signal feeds the same incident"

# False-positive guard: fresh distinct reads that force evictions with zero
# rereads never fire, even though each payload evicts the read it just
# brought in - every newly distinct read clears the counts.
watch = LoopWatch("task-fp", 1)
context = LauncherContext({"task": "t", "criteria": "c" * 400000, "revision": "rev"}, watch=watch)
for index in range(14):
    context.add_read(f"src/fresh{index}.go", "r" * 190000)  # Every read is newly distinct.
    context.payload()
assert watch.rereads == 0 and watch.incident() is None, "evictions without rereads never fire"
watch.evictions = 30
assert not watch.sustained(), "evictions past the bound still need at least one reread"
watch.rereads = 1
assert watch.sustained(), "one reread beside sustained evictions confirms a loop"
watch.clear_counts()
assert not watch.sustained() and watch.evictions == 0

# A healthy large exploration: many distinct large reads legitimately evict
# context, but each new read and each interim finding is progress, so no
# incident is ever surfaced.
context = LauncherContext({"task": "t", "revision": "rev"}, watch=LoopWatch("task-9", 2))
explorations = [0]

def healthy_model(payload):
    explorations[0] += 1
    context.add_read(f"src/file{explorations[0]}.go", "r" * 190000)  # Distinct reads evict the oldest.
    return {"findings": [f"checked module {explorations[0]}"]}

try:
    LaunchSession(context, healthy_model, "builder", GATES,
                  max_model_calls=30, doctor=never_doctor).run()
    raise AssertionError("the exploration never finishes, so the budget must end it")
except BudgetExhausted:
    pass
assert explorations[0] == 30
assert len(context.notices) >= 1, "the exploration still needed evictions"
assert ("task-9", 2) not in context.watch.notified, "no incident recorded for healthy work"

# A normal long test: small reads, occasional findings, no evictions - no
# incident across a session longer than the reread bound.
context = LauncherContext({"task": "t", "revision": "rev"}, watch=LoopWatch("task-10", 5))
normal = [0]

def normal_model(payload):
    normal[0] += 1
    context.add_read(f"src/unit{normal[0]}.go", "small")
    if normal[0] % 5 == 0:
        return {"findings": "progress noted"}
    return {}

try:
    LaunchSession(context, normal_model, "builder", GATES,
                  max_model_calls=30, doctor=never_doctor).run()
    raise AssertionError("the normal session never finishes, so the budget must end it")
except BudgetExhausted:
    pass
assert normal[0] == 30
assert context.watch.incident() is None, "a normal long session never surfaces an incident"

# Stale epoch: epochs only move forward. An incident recorded for one epoch
# does not follow the item to the next; the counts clear on the epoch change
# while the dedup record stays, and a stale epoch is refused outright.
watch = LoopWatch("task-11", 7)
for index in range(25):
    watch.observe_read("src/same.go")
assert watch.incident()["epoch"] == 7
try:
    watch.set_epoch(6)
    raise AssertionError("a stale epoch must be refused")
except ValueError:
    pass
assert watch.epoch == 7 and watch.incident() is None, "a refused stale epoch leaves the dedup intact"
watch.set_epoch(8)
assert watch.rereads == 0 and watch.evictions == 0, "an epoch change clears the counts"
assert watch.incident() is None, "cleared counts never fire on age alone"
for index in range(25):
    watch.observe_read("src/other.go")
second = watch.incident()
assert second["epoch"] == 8 and second["evidence"]["rereads"] == 24, second
assert watch.incident() is None, "still exactly one incident per task and epoch"

# Deduplication within one epoch: threshold, progress, threshold again -
# still only the first incident.
watch = LoopWatch("task-12", 2)
for index in range(25):
    watch.observe_read("src/a.go")
first = watch.incident()
watch.clear_counts()  # Progress happened.
for index in range(25):
    watch.observe_read("src/a.go")
assert watch.incident() is None and first["evidence"]["rereads"] == 24, "one incident per task and epoch"

# Restart and recovery: the dedup record survives a restart through the
# snapshot, so a recovered launcher cannot re-notify for the same epoch; a
# later epoch notifies exactly once on the recovered watch.
watch = LoopWatch("task-13", 4)
for index in range(25):
    watch.observe_read("src/same.go")
assert watch.incident() is not None
state = watch.snapshot()
recovered = LoopWatch.restore(state)
for index in range(25):
    recovered.observe_read("src/same.go")
assert recovered.incident() is None, "a restarted launcher never re-notifies the same epoch"
recovered.set_epoch(5)
for index in range(25):
    recovered.observe_read("src/same.go")
assert recovered.incident()["epoch"] == 5

# A snapshot never breaks on mixed epoch types in the dedup record (a
# restored watch may carry a None epoch next to int or str epochs).
watch = LoopWatch("task-mixed", None)
watch.notified.add(("a", None))
watch.notified.add(("b", 2))
watch.notified.add(("c", "three"))
assert watch.snapshot()["notified"] == [("a", None), ("b", 2), ("c", "three")]

# Doctor fallback: with no MW_DOCTOR the launcher records the incident
# privately and keeps working; a failing doctor never fails the launch.
assert env_doctor({}) is None, "no MW_DOCTOR means no doctor notifier"
assert env_doctor({"MW_DOCTOR": "relative-doctor"}) is None, "a PATH-resolved command is refused"
session = LaunchSession(context_with_three_reads(), lambda p: {}, "builder", GATES,
                        doctor=lambda incident: "the doctor reported a failure")
session.watch = LoopWatch("task-14", 1)
session.watch.rereads = 25
session._surface_loop_incident()
assert len(session.incidents) == 1 and len(session.doctor_errors) == 1
assert session.doctor_errors[0] == "the doctor reported a failure"

# env_doctor subprocess coverage: a real doctor probe over stdin/stdout.
import os
import subprocess
import tempfile

temp = tempfile.mkdtemp(prefix="doctor-test-")
GOOD = os.path.join(temp, "good-doctor.sh")
with open(GOOD, "w") as handle:
    handle.write('#!/bin/sh\nread -r payload\ncat <<"EOF"\n'
                 '{"code":"reread-loop-noted","diagnosis":"d","suggested_fix":"s",'
                 '"regression_check":"r","action":"feedback"}\nEOF\n')
os.chmod(GOOD, 0o755)
SPACED = os.path.join(temp, "spaced dir")
os.makedirs(SPACED, exist_ok=True)
SPACED_DOCTOR = os.path.join(SPACED, "doctor.sh")
with open(SPACED_DOCTOR, "w") as handle:
    handle.write('#!/bin/sh\nread -r payload\ncat <<"EOF"\n'
                 '{"code":"ok","diagnosis":"d","suggested_fix":"s",'
                 '"regression_check":"r","action":"none"}\nEOF\n')
os.chmod(SPACED_DOCTOR, 0o755)
FAILING = os.path.join(temp, "failing-doctor.sh")
with open(FAILING, "w") as handle:
    handle.write("#!/bin/sh\nexit 3\n")
os.chmod(FAILING, 0o755)
SLOW = os.path.join(temp, "slow-doctor.sh")
with open(SLOW, "w") as handle:
    handle.write("#!/bin/sh\nsleep 5\n")
os.chmod(SLOW, 0o755)
BAD = os.path.join(temp, "bad-doctor.sh")
with open(BAD, "w") as handle:
    handle.write('#!/bin/sh\nread -r payload\ncat <<"EOF"\n'
                 '{"code":"ok"}\nEOF\n')
os.chmod(BAD, 0o755)
try:
    doctor = env_doctor({"MW_DOCTOR": GOOD})
    assert doctor({"task": "t", "epoch": 1}) is None, "a valid doctor response succeeds"
    assert env_doctor({"MW_DOCTOR": SPACED_DOCTOR})({"task": "t"}) is None, \
        "an absolute path with spaces is accepted"
    error = env_doctor({"MW_DOCTOR": FAILING})({"task": "t"})
    assert error == "the doctor reported a failure", error
    error = env_doctor({"MW_DOCTOR": SLOW}, timeout=1)({"task": "t"})
    assert "could not be run" in error, error
    error = env_doctor({"MW_DOCTOR": BAD})({"task": "t"})
    assert "missing keys" in error, error
    assert "diagnosis" in error and "action" in error, error
    assert isinstance(valid_doctor_response("not json"), str), "non-JSON output is a failure"
    assert isinstance(valid_doctor_response('{"code":"Bad Code","action":"nope",'
                                           '"diagnosis":"d","suggested_fix":"s",'
                                           '"regression_check":"r"}'), str), \
        "a bad code or action is a failure"
finally:
    subprocess.run(["rm", "-rf", temp], check=False)

# --- Runner progress reporting and the per-epoch notice (#6012, #6103) ----
progress_writer = helper["progress_writer"]
assert progress_writer({}) is None, "no runner progress file means no reporting"
assert progress_writer({"MW_LOOP_PROGRESS": "relative.jsonl"}) is None
progress_dir = tempfile.mkdtemp(prefix="loop-progress-")
progress_path = os.path.join(progress_dir, "progress.jsonl")
try:
    watch = LoopWatch("task-15", 1, progress=progress_writer({"MW_LOOP_PROGRESS": progress_path}))
    context = LauncherContext({"task": "t", "revision": "rev"}, watch=watch)
    context.add_read("src/secret.go", "x")
    context.add_read("src/secret.go", "x")
    watch.observe_eviction()
    watch.observe_answer({"findings": "checked"})
    watch.observe_answer({"done": True})
    with open(progress_path) as handle:
        raw = handle.read()
    events = [json.loads(line) for line in raw.splitlines()]
    assert len(events) == 5, events
    assert events[0] == events[1] and set(events[0]) == {"read"}, events
    assert events[2:] == [{"evict": 1}, {"findings": True}, {"done": True}], events
    assert "secret" not in raw, "the progress file never names private paths"
finally:
    subprocess.run(["rm", "-rf", progress_dir], check=False)
# Under runner supervision the launcher never asks the doctor itself, so the
# doctor is asked exactly once per task and epoch.
assert env_doctor({"MW_LOOP_PROGRESS": progress_path, "MW_DOCTOR": "/opt/doctor"}) is None

# The cooperative notice is served once per epoch, without touching private
# state: the same epoch keeps it served, a newer epoch asks again once.
watch = LoopWatch("task-16", 1)
for index in range(25):
    watch.observe_read("src/same.go")
assert watch.serve_notice() and not watch.serve_notice()
watch.set_epoch(1)
assert not watch.serve_notice(), "the same epoch keeps the notice served"
try:
    watch.set_epoch(0.5)
    raise AssertionError("a stale float epoch must be refused")
except ValueError:
    pass
watch.set_epoch(2)
for index in range(25):
    watch.observe_read("src/same.go")
assert watch.serve_notice(), "a new epoch asks cooperatively again, exactly once"
assert not watch.serve_notice()

# --- Patch-repair context survives bounded trimming (#6053, #6103 follow-up) ---
import shutil

parse_apply_failures = helper["parse_apply_failures"]
MAX_REPAIR_WINDOW_LINES = helper["MAX_REPAIR_WINDOW_LINES"]


def numbered(name, count=200):
    """A synthetic source whose every line names its own real line number."""
    return "".join(f"{name} line {number}: value = {number}\n" for number in range(1, count + 1))


def apply_stderr(failures):
    """Synthetic git apply output for (path, line) failures."""
    return "".join(f"error: patch failed: {path}:{line}\nerror: {path}: patch does not apply\n"
                   for path, line in failures)


# Locations come only from the actual apply output; nothing is guessed.
parsed = parse_apply_failures("Checking patch src/a.py...\nerror: patch failed: src/a.py:12\n"
                              "error: src/a.py: patch does not apply\n"
                              "error: src/b.py: patch does not apply\nerror: corrupt patch at line 40\n")
assert parsed == [{"path": "src/a.py", "line": 12}, {"path": "src/b.py", "line": None}], parsed
assert parse_apply_failures("error: corrupt patch at line 7\n") == []
assert parse_apply_failures("") == [] and parse_apply_failures(None) == []

# 10 -> 3 -> 1 failing files converge through an offline fake transport that
# serializes every outbound request exactly as a real transport would.
sources = {f"pkg/f{index}.py": numbered(f"f{index}") for index in range(10)}
stages = [[(f"pkg/f{index}.py", 10 + index * 15) for index in range(10)],
          [(f"pkg/f{index}.py", 12 + index * 15) for index in (2, 5, 7)],
          [("pkg/f7.py", 118)]]
final_diff = "diff --git a/pkg/f0.py b/pkg/f0.py\n" + "+" * 3000 + "\n"
mandatory = {"task": "repair the patch", "requirements": "keep every gate", "revision": "rev-6200",
             "prior_feedback": "the earlier review finding", "diff": final_diff}
context = LauncherContext(dict(mandatory))
context.add_read("notes.md", "n" * 1000)
context.set_repair(apply_stderr(stages[0]), sources, patch="patch-0")
outbound = []


def fake_transport(payload):
    wire = json.dumps(payload)  # The actual serialized next model request.
    assert len(wire) <= LIMIT, len(wire)
    outbound.append(json.loads(wire))
    step = len(outbound)
    if step < len(stages):
        stage = stages[step]
        context.set_repair(apply_stderr(stage), {path: sources[path] for path, _ in stage},
                           patch=f"patch-{step}")
        return {}
    if step == len(stages):
        context.clear_repair()  # The last patch applied atomically.
        return {}
    return {"done": True}


outcome = LaunchSession(context, fake_transport, "builder", GATES).run()
assert outcome["calls"] == 4 and outcome["approved"] is False, outcome
for sent, stage in zip(outbound, stages):
    for key, value in mandatory.items():
        assert sent[key] == value, f"{key} is kept across repairs"
    repair = sent["repair"]
    assert repair["failed_files"] == repair["sent_files"] == len(stage) and not repair["narrowed"]
    assert [(entry["path"], entry["failure_line"]) for entry in repair["files"]] == stage
    assert "patch failed" in repair["diagnostics"]
    for entry, (path, line) in zip(repair["files"], stage):
        name = path.split("/")[1][:-3]
        assert f"{name} line {line}: value = {line}\n" in entry["source"], "the failed hunk source is sent"
        assert entry["source_start_line"] <= line <= entry["source_end_line"]
        assert entry["location"] == "reported" and entry["source_status"] == "excerpt"
    assert list(sent).index("repair") < list(sent).index("file_reads"), "repair ranks ahead of reads"
assert "repair" not in outbound[3] and outbound[3]["diff"] == final_diff
assert context.repair_coverage["failed_files"] == 1 and context.repair_coverage["sent_files"] == 1

# Repeated identical failures are flagged from hashes, never resent silently.
context = LauncherContext({"task": "t", "revision": "rev", "diff": "d"})
context.set_repair(apply_stderr([("a.py", 3)]), {"a.py": numbered("a")}, patch="same patch")
first = context.payload()["repair"]
assert first["repeated_identical_patch"] is False and first["repeated_identical_failure"] is False
context.set_repair(apply_stderr([("a.py", 3)]), {"a.py": numbered("a")}, patch="same patch")
again = context.payload()["repair"]
assert again["repeated_identical_patch"] is True and again["repeated_identical_failure"] is True
assert "byte-identical" in again["instruction"]
assert context.repair_coverage["repeated_identical_patches"] == 1
assert context.repair_coverage["repeated_identical_failures"] == 1
context.set_repair(apply_stderr([("a.py", 3)]), {"a.py": numbered("a")}, patch="changed patch")
assert context.payload()["repair"]["repeated_identical_patch"] is False

# Unknown locations stay explicitly unknown; no line number is invented.
context = LauncherContext({"task": "t", "revision": "rev", "diff": "d"})
context.set_repair("error: src/c.py: patch does not apply\nerror: src/d.py: patch does not apply\n",
                   {"src/c.py": numbered("c", 500)})
files = context.payload()["repair"]["files"]
assert files[0]["failure_line"] is None and files[0]["location"] == "unknown"
assert files[0]["source_start_line"] == 1 and files[0]["source_end_line"] == 2 * MAX_REPAIR_WINDOW_LINES + 1
assert files[1]["source"] is None and files[1]["source_status"] == "not provided"
assert context.repair_coverage["unknown_locations"] == 2 and context.repair_coverage["sources_missing"] == 1
context.set_repair("error: corrupt patch at line 7\n", {"src/c.py": numbered("c")})
repair = context.payload()["repair"]
assert repair["files"] == [] and repair["location"] == "unknown" and "corrupt patch" in repair["diagnostics"]
assert "location is unknown" in repair["instruction"]

# Oversize: older reads are evicted first, then the repair scope narrows
# within the unchanged bound while the mandatory assignment stays whole.
big = {f"big/f{index}.py": "".join(f"{index}:{number}:" + "q" * 90 + "\n" for number in range(1, 400))
       for index in range(10)}
context = LauncherContext({"task": "t", "revision": "rev", "diff": "d" * 15000}, limit=40000)
for index in range(3):
    context.add_read(f"older{index}.log", "o" * 8000)
context.set_repair(apply_stderr([(f"big/f{index}.py", 100 + index) for index in range(10)]), big)
payload = context.payload()
assert serialized_length(payload) <= 40000, serialized_length(payload)
assert payload["diff"] == "d" * 15000 and payload["revision"] == "rev"
assert payload["file_reads"] == {}, "lower-priority reads are evicted before the repair narrows"
assert context.evictions == 3
repair = payload["repair"]
assert repair["narrowed"] and 1 <= repair["sent_files"] < 10 and repair["failed_files"] == 10, repair["sent_files"]
assert repair["files"][0]["path"] == "big/f0.py" and repair["files"][0]["failure_line"] == 100
assert "narrowed to the first" in repair["instruction"]
assert len(context.repair["files"]) == 10, "narrowing never loses the remaining failures"
coverage = context.repair_coverage
assert all(isinstance(value, int) and not isinstance(value, bool) for value in coverage.values()), coverage
assert coverage["serialized_before_trim"] > 40000 >= coverage["serialized_sent"]
assert coverage["source_characters_sent"] < coverage["source_characters_before"]
assert coverage["sent_files"] == repair["sent_files"]
assert "big/" not in json.dumps(coverage) and "qqq" not in json.dumps(coverage)
assert context.payload() == payload, "the narrowed build is stable"

# The cycle bound never narrows the repair while lower-priority reads remain:
# the build stops clearly with its evictions committed, and the next build
# evicts the remaining reads before it narrows, then stays stable.
context = LauncherContext({"task": "t", "revision": "rev", "diff": "d" * 15000}, limit=40000)
for index in range(20):
    context.add_read(f"many{index}.log", "m" * 1000)
context.set_repair(apply_stderr([(f"big/f{index}.py", 100 + index) for index in range(10)]), big)
try:
    context.payload()
    raise AssertionError("the trim cycle bound must stop the build while reads remain")
except ContextTooLarge as error:
    assert "trim cycle bound reached" in str(error), str(error)
assert context.evictions == helper["MAX_TRIM_CYCLES"] and len(context.reads) == 4
assert context.repair_coverage == {}, "nothing was delivered, so nothing was narrowed"
assert len(context.repair["files"]) == 10
second = context.payload()
assert second["file_reads"] == {} and context.evictions == 20, "reads are exhausted before narrowing"
assert second["repair"]["narrowed"] and second["repair"]["failed_files"] == 10
assert serialized_length(second) <= 40000
assert context.payload() == second, "the build after the cycle bound is stable"

# Excerpt truncation is anchored on the reported line: long lines never push
# the failure line or its trailing context out of the bounded excerpt.
repair_excerpt = helper["repair_excerpt"]
MAX_REPAIR_SOURCE_CHARACTERS = helper["MAX_REPAIR_SOURCE_CHARACTERS"]


def wide(width, count=200):
    """A synthetic source of fixed-width lines that name their real line number."""
    return "".join(f"L{number}:".ljust(width - 1, "w") + "\n" for number in range(1, count + 1))


for width in (1000, 400):
    start, end, text, truncated = repair_excerpt(wide(width), 100)
    assert truncated and len(text) <= MAX_REPAIR_SOURCE_CHARACTERS, (width, len(text))
    shown = text.splitlines()
    assert len(shown) == end - start + 1, (width, start, end)
    assert shown[0].startswith(f"L{start}:") and shown[-1].startswith(f"L{end}:"), (width, start, end)
    assert start < 100 < end and shown[100 - start].startswith("L100:"), (width, start, end)
    assert abs((end - 100) - (100 - start)) <= 1, "context is kept on both sides of the failure"
    assert len(shown) == MAX_REPAIR_SOURCE_CHARACTERS // width, (width, len(shown))
start, end, text, truncated = repair_excerpt(wide(1000), None)
assert truncated and start == 1 and text.startswith("L1:"), "an unknown location keeps the file head"
start, end, text, truncated = repair_excerpt("a\n" + "z" * 30000 + "\nb\n", 2)
assert truncated and start == end == 2 and text == "z" * MAX_REPAIR_SOURCE_CHARACTERS
assert repair_excerpt("", 5) == (1, 0, "", False)
context = LauncherContext({"task": "t", "revision": "rev", "diff": "d"})
context.set_repair(apply_stderr([("wide.py", 100)]), {"wide.py": wide(1000)})
entry = json.loads(json.dumps(context.payload()))["repair"]["files"][0]
assert entry["source_status"] == "excerpt-truncated" and "L100:" in entry["source"]
assert entry["source_start_line"] <= 100 <= entry["source_end_line"], entry["source_start_line"]

# One failing file that cannot fit even alone stops before any model call.
context = LauncherContext({"task": "t", "revision": "rev"}, limit=600)
context.set_repair(apply_stderr([("a.py", 50)]), {"a.py": numbered("a")})
try:
    LaunchSession(context, refusing_model, "builder", GATES).run()
    raise AssertionError("an unfittable single repair file must fail clearly")
except ContextTooLarge as error:
    assert "narrowest repair scope" in str(error), str(error)
assert len(context.repair["files"]) == 1

# A genuine mismatch under the real atomic apply leaves the first file
# unchanged, and a valid headerless patch applies; both run offline.
if shutil.which("git"):
    git_env = {key: value for key, value in os.environ.items() if not key.startswith("GIT_")}
    git_env.update({"LC_ALL": "C", "LANGUAGE": "C"})
    work = tempfile.mkdtemp(prefix="atomic-apply-")
    try:
        first_path = os.path.join(work, "a.txt")
        second_path = os.path.join(work, "b.txt")
        with open(first_path, "w") as handle:
            handle.write("alpha\nbeta\n")
        with open(second_path, "w") as handle:
            handle.write("one\ntwo\nthree\n")
        mismatched = ("diff --git a/a.txt b/a.txt\n--- a/a.txt\n+++ b/a.txt\n@@ -1,2 +1,2 @@\n alpha\n-beta\n+BETA\n"
                      "diff --git a/b.txt b/b.txt\n--- a/b.txt\n+++ b/b.txt\n@@ -2,2 +2,2 @@\n-TWO\n+2\n three\n")
        done = subprocess.run(["git", "apply"], cwd=work, input=mismatched, capture_output=True,
                              text=True, env=git_env)
        assert done.returncode != 0, "a genuine mismatch is rejected"
        with open(first_path) as handle:
            assert handle.read() == "alpha\nbeta\n", "a mismatched second file leaves the first unchanged"
        failures = parse_apply_failures(done.stderr)
        assert [failure["path"] for failure in failures] == ["b.txt"], done.stderr
        assert failures[0]["line"] == 2, done.stderr
        with open(second_path) as handle:
            current = handle.read()
        context = LauncherContext({"task": "t", "revision": "rev", "diff": mismatched})
        context.set_repair(done.stderr, {"b.txt": current}, patch=mismatched)
        entry = json.loads(json.dumps(context.payload()))["repair"]["files"][0]
        assert entry["failure_line"] == 2 and entry["source"] == "one\ntwo\nthree\n", entry
        headerless = "--- a/a.txt\n+++ b/a.txt\n@@ -1,2 +1,2 @@\n alpha\n-beta\n+BETA\n"
        done = subprocess.run(["git", "apply"], cwd=work, input=headerless, capture_output=True,
                              text=True, env=git_env)
        assert done.returncode == 0, done.stderr
        with open(first_path) as handle:
            assert handle.read() == "alpha\nBETA\n", "a valid headerless patch applies"
        assert parse_apply_failures(done.stderr) == []
    finally:
        subprocess.run(["rm", "-rf", work], check=False)

# Builder self-check: one bounded turn catches misses before submission.
import json
import os
import subprocess
import tempfile


def _helper(name):
    return helper[name] if isinstance(helper, dict) else getattr(helper, name)


SelfCheck = _helper("SelfCheck")
self_check_gates = {name: True for name in _helper("REQUIRED_GATES")}
check_root = tempfile.mkdtemp()
try:
    with open(os.path.join(check_root, "a.txt"), "w", encoding="utf-8") as handle:
        handle.write("alpha\nbeta\n")

    def check_session(answers, check, calls=_helper("MAX_MODEL_CALLS"), role="builder"):
        seen = []

        def model(payload):
            seen.append(payload.get("self_check"))
            return answers.pop(0)
        context = _helper("LauncherContext")({"task": "build", "revision": "r"})
        session = _helper("LaunchSession")(context, model, role, self_check_gates,
                                           max_model_calls=calls, self_check=check)
        return session.run(), seen

    def passing(command):
        return 0, ""

    def failing(command):
        return 1, ""

    one = {"criteria": [{"location": "a.txt:1"}]}
    both = {"criteria": [{"location": "a.txt:1"}, {"location": "a.txt:2"}]}

    # A missed criterion is caught and fixed before submission.
    notes_path = os.path.join(check_root, "self-check.json")
    os.environ["MW_SELF_CHECK"] = notes_path
    try:
        check = SelfCheck(check_root, ["alpha works", "beta works"],
                          tests=[["fake-test"]], runner=passing)
        outcome, seen = check_session([{"done": True}, {"done": True, "self_check": one},
                                       {"done": True, "self_check": both}], check)
    finally:
        os.environ.pop("MW_SELF_CHECK", None)
    assert outcome["self_check"] == "passed" and outcome["approved"] is False, outcome
    assert outcome["calls"] == 3, outcome
    assert seen[0] is None and seen[1]["instruction"] == _helper("SELF_CHECK_INSTRUCTION"), seen
    assert any("criterion 2" in p for p in seen[2]["problems"]), seen[2]
    with open(notes_path, encoding="utf-8") as handle:
        notes = json.load(handle)
    assert notes["untrusted"] is True and notes["status"] == "passed", notes
    assert notes["criteria"][1]["location"] == "a.txt:2", notes

    # A wrong citation or location is caught.
    check = SelfCheck(check_root, ["alpha works"], runner=passing)
    record = check.evaluate({"self_check": {"criteria": [{"location": "a.txt:1"}], "citations": [
        {"path": "missing.go"}, {"path": "../a.txt"}, {"path": "a.txt", "text": "gamma"},
        {"path": "a.txt", "text": "beta"}]}})
    assert record["status"] == "failed" and len(record["problems"]) == 3, record
    assert "missing.go" in record["problems"][0] and "gamma" in record["problems"][2], record
    record = check.evaluate({"self_check": {"criteria": [{"location": "a.txt:9"}]}})
    assert record["problems"] == ["criterion 1 points to a.txt:9, which does not exist"], record

    # An affected test failure is caught and fixed before submission.
    exits = [1, 0]
    check = SelfCheck(check_root, ["alpha works"], tests=[["fake-test", "-run", "X"]],
                      runner=lambda command: (exits.pop(0), "FAIL: X"))
    outcome, seen = check_session([{"done": True}, {"done": True, "self_check": one},
                                   {"done": True, "self_check": one}], check)
    assert outcome["self_check"] == "passed" and exits == [], outcome
    assert "affected test fake-test -run X failed with exit 1" in seen[2]["problems"], seen[2]
    assert seen[2]["test_output"] == {"fake-test -run X": "FAIL: X"}, seen[2]

    # The limit is respected and the outcome recorded.
    check = SelfCheck(check_root, ["alpha works"], tests=[["fake-test"]], runner=failing)
    outcome, _ = check_session([{"done": True}, {"done": True, "self_check": one}], check, calls=2)
    assert outcome["self_check"] == "failed" and outcome["calls"] == 2, outcome
    assert check.record["reason"].startswith("the self-check still found problems"), check.record
    check = SelfCheck(check_root, ["alpha works"], runner=passing)
    outcome, _ = check_session([{"done": True}], check, calls=1)
    assert outcome["self_check"] == "incomplete" and outcome["calls"] == 1, outcome
    check = SelfCheck(check_root, ["alpha works"], tests=[["fake-test"]], runner=failing)
    outcome, _ = check_session([{"done": True}, {"done": True, "self_check": one},
                                {"read": "a.txt"}], check, calls=3)
    assert outcome["self_check"] == "incomplete" and outcome["calls"] == 3, outcome
    check = SelfCheck(check_root, ["alpha works"], tests=[["fake-test"]], runner=failing)
    outcome, _ = check_session([{"done": True}] + [{"done": True, "self_check": one}] * 5, check)
    assert outcome["self_check"] == "failed", outcome
    assert check.rounds == _helper("MAX_SELF_CHECK_ROUNDS") and outcome["calls"] == 3, outcome

    # Reviewers never run it; docs changes add the inventory tests; findings need a resolution.
    check = SelfCheck(check_root, ["alpha works"], runner=passing)
    outcome, _ = check_session([{"done": True, "approved": True, "revision": "r"}], check,
                               role="reviewer")
    assert "self_check" not in outcome and outcome["calls"] == 1, outcome
    check = SelfCheck(check_root, [], changed=["v3/docs/operations.md"])
    assert ("go", "test", "./internal/docchecks") in check.tests, check.tests
    check = SelfCheck(check_root, [], prior_findings=["key spelled differently"], runner=passing)
    record = check.evaluate({"self_check": {"findings": [{}]}})
    assert record["problems"] == ["prior finding 1 has no stated resolution"], record
finally:
    subprocess.run(["rm", "-rf", check_root], check=False)

# --- Reasoning-before-answer replies through an OpenAI-compatible endpoint ---

openai_reply = helper["openai_reply"]
openai_model = helper["openai_model"]
EMPTY_REPLY_NOTICE = helper["EMPTY_REPLY_NOTICE"]
MAX_EMPTY_REPLIES = helper["MAX_EMPTY_REPLIES"]

# Unit shape: the answer comes from the content part; the reasoning part is
# ignored and never surfaces; a non-choices reply passes through unchanged.
reasoning_reply = {"choices": [{"message": {
    "role": "assistant",
    "reasoning_content": "step one, step two, private chain of thought",
    "content": json.dumps({"done": True, "summary": "built"})},
    "finish_reason": "stop"}]}
answer, empty = openai_reply(reasoning_reply)
assert answer == {"done": True, "summary": "built"} and not empty, (answer, empty)
assert "step one" not in json.dumps(answer), answer
reasoning_named = {"choices": [{"message": {
    "role": "assistant", "reasoning": "other spelling", "content": "plain text"},
    "finish_reason": "stop"}]}
answer, empty = openai_reply(reasoning_named)
assert answer == {"answer": "plain text"} and not empty, (answer, empty)
reasoning_only = {"choices": [{"message": {
    "role": "assistant", "reasoning_content": "only reasoning, no content"},
    "finish_reason": "stop"}]}
answer, empty = openai_reply(reasoning_only)
assert answer is None and empty, (answer, empty)
blank_content = {"choices": [{"message": {"role": "assistant", "content": "  "},
                             "finish_reason": "stop"}]}
assert openai_reply(blank_content) == (None, True)
assert openai_reply({"done": True}) == ({"done": True}, False), "an ordinary answer dict passes through"
assert openai_reply("not an object") == ("not an object", False)
assert openai_reply({"choices": ["not-an-object"]}) == ({"choices": ["not-an-object"]}, False)


def openai_session(replies, role="builder"):
    """One session against a scripted fake model; returns outcome and telemetry."""
    scripted = list(replies)
    requests = []

    def send(request):
        requests.append(request)
        assert request["stream"] is False and request["messages"], request
        return scripted.pop(0)

    context = LauncherContext({"task": "t", "revision": "rev"})
    session = LaunchSession(context, openai_model(send), role, GATES)
    outcome = session.run()
    return outcome, context, session, requests


# A fake OpenAI-compatible server: real HTTP POST /v1/chat/completions,
# canned replies per request index. It always answers JSON and asserts the
# request shape the adapter promises.
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer

class FakeCompletions(BaseHTTPRequestHandler):
    protocol_version = "HTTP/1.1"
    replies = []
    bodies = []

    def do_POST(self):
        assert self.path == "/v1/chat/completions", self.path
        length = int(self.headers.get("Content-Length", "0"))
        body = json.loads(self.rfile.read(length) or b"{}")
        FakeCompletions.bodies.append(body)
        reply = FakeCompletions.replies[len(FakeCompletions.bodies) - 1]
        data = json.dumps(reply).encode()
        self.send_response(200)
        self.send_header("Content-Type", "application/json")
        self.send_header("Content-Length", str(len(data)))
        self.end_headers()
        self.wfile.write(data)

    def log_message(self, fmt, *args):
        pass


import urllib.request
import threading

server = ThreadingHTTPServer(("127.0.0.1", 0), FakeCompletions)
thread = threading.Thread(target=server.serve_forever, daemon=True)
try:
    thread = __import__("threading").Thread(target=server.serve_forever, daemon=True)
    thread.start()
    endpoint = f"http://127.0.0.1:{server.server_port}/v1/chat/completions"

    def http_send(request):
        req = urllib.request.Request(endpoint, data=json.dumps(request).encode(),
                                     headers={"Content-Type": "application/json",
                                              "Authorization": "Bearer fake-key"})
        with urllib.request.urlopen(req, timeout=10) as response:
            return json.load(response)

    good_content = json.dumps({"done": True, "summary": "built"})

    # Reasoning then a valid JSON answer succeeds in one charged call.
    FakeCompletions.bodies = []
    FakeCompletions.replies = [
        {"choices": [{"message": {"role": "assistant",
                                   "reasoning_content": "think hard first",
                                   "content": good_content}, "finish_reason": "stop"}]}]
    context = LauncherContext({"task": "t", "revision": "rev"})
    session = LaunchSession(context, openai_model(http_send), "builder", GATES)
    outcome = session.run()
    assert outcome["status"] == "model finished" and outcome["calls"] == 1, outcome
    assert outcome["empty_replies"] == 0, outcome
    assert FakeCompletions.bodies[0]["messages"][0]["role"] == "user"
    assert "file_reads" in json.loads(FakeCompletions.bodies[0]["messages"][0]["content"])
    stored = json.dumps([session.answers, outcome, context.audit()])
    assert "think hard" not in stored, "reasoning text is never stored"

    # Reasoning only: exactly one reminder turn, then a retry that is not
    # charged against the model-call budget. The reminder reaches the model
    # through the payload notices; no reasoning text is stored anywhere.
    FakeCompletions.bodies = []
    FakeCompletions.replies = [
        reasoning_only,
        {"choices": [{"message": {"role": "assistant",
                                   "reasoning_content": "more reasoning",
                                   "content": good_content}, "finish_reason": "stop"}]}]
    context = LauncherContext({"task": "t", "revision": "rev"})
    session = LaunchSession(context, openai_model(http_send), "builder", GATES)
    outcome = session.run()
    assert outcome["status"] == "model finished" and outcome["calls"] == 1, outcome
    assert outcome["empty_replies"] == 0 and len(FakeCompletions.bodies) == 2, outcome
    reminder = json.loads(FakeCompletions.bodies[1]["messages"][0]["content"])
    assert any("content part" in notice for notice in reminder["notices"]), reminder
    stored = json.dumps([session.answers, session.notices, outcome, session.audit()])
    assert "only reasoning" not in stored and "more reasoning" not in stored, stored

    # A second empty reply ends the launch without approval after the one
    # reminder turn; the bounded budget is never consumed by empty replies.
    FakeCompletions.bodies = []
    FakeCompletions.replies = [reasoning_only, reasoning_only]
    context = LauncherContext({"task": "t", "revision": "rev"})
    session = LaunchSession(context, openai_model(http_send), "builder", GATES)
    outcome = session.run()
    assert outcome["status"].startswith("empty reply") and not outcome["approved"], outcome
    assert outcome["calls"] == 0 and outcome["empty_replies"] == MAX_EMPTY_REPLIES, outcome
    assert len(FakeCompletions.bodies) == 2, FakeCompletions.bodies

    # An ordinary model is unchanged: a plain answer dict never goes through
    # the OpenAI path, and a choices reply without reasoning works as before.
    context = LauncherContext({"task": "t", "revision": "rev"})
    outcome = LaunchSession(context, lambda payload: {"done": True}, "builder", GATES).run()
    assert outcome["status"] == "model finished" and outcome["calls"] == 1 and outcome["empty_replies"] == 0, outcome
    FakeCompletions.bodies = []
    FakeCompletions.replies = [
        {"choices": [{"message": {"role": "assistant", "content": good_content},
                      "finish_reason": "stop"}]}]
    context = LauncherContext({"task": "t", "revision": "rev"})
    outcome = LaunchSession(context, openai_model(http_send), "builder", GATES).run()
    assert outcome["status"] == "model finished" and outcome["calls"] == 1, outcome
finally:
    server.shutdown()
    server.server_close()
    thread.join(timeout=5)

# The reminder lasts exactly one turn and the allowance is per empty episode.
# A scripted send replays the replies in order.
def scripted_session(replies, **kwargs):
    scripted = list(replies)

    def send(request):
        scripted_requests.append(request)
        return scripted.pop(0)
    scripted_requests = []
    context = LauncherContext({"task": "t", "revision": "rev"})
    session = LaunchSession(context, openai_model(send), "builder", GATES, **kwargs)
    return session.run(), context, session, scripted_requests


recover = {"choices": [{"message": {"role": "assistant",
                                    "reasoning_content": "more reasoning",
                                    "content": good_content}, "finish_reason": "stop"}]}
partial_recover = {"choices": [{"message": {"role": "assistant",
                                       "reasoning_content": "more reasoning",
                                       "content": json.dumps({"done": False, "summary": "partial"})},
                               "finish_reason": "stop"}]}
# reasoning-only, non-done answer, reasoning-only again, final answer: the
# second empty reply gets its own reminder instead of ending the launch, and
# the reminder is gone from later payloads once an answer arrives.
outcome, context, session, reqs = scripted_session(
    [reasoning_only, partial_recover, reasoning_only, recover])
assert outcome["status"] == "model finished" and outcome["calls"] == 2, outcome
assert outcome["empty_replies"] == 0, outcome
first_payload = json.loads(reqs[1]["messages"][0]["content"])
assert any("content part" in n for n in first_payload["notices"]), first_payload
second_payload = json.loads(reqs[3]["messages"][0]["content"])
assert any("content part" in n for n in second_payload["notices"]), second_payload
recovered_payload = json.loads(reqs[2]["messages"][0]["content"])
assert not any("content part" in n for n in recovered_payload["notices"]), recovered_payload
assert EMPTY_REPLY_NOTICE not in context.notices, context.notices

# Two consecutive empty replies still end the launch even after an earlier
# recovery: the cap is per empty episode, not once per session.
outcome, context, session, reqs = scripted_session(
    [partial_recover, reasoning_only, reasoning_only])
assert outcome["status"].startswith("empty reply") and not outcome["approved"], outcome
assert outcome["calls"] == 1 and outcome["empty_replies"] == 1, outcome

# An empty-reply exit still records a pending self-check as incomplete and
# writes MW_SELF_CHECK, like any other unfinished launch.
empty_root = tempfile.mkdtemp()
notes_path2 = os.path.join(empty_root, "self-check-empty.json")
os.environ["MW_SELF_CHECK"] = notes_path2
try:
    check = SelfCheck(empty_root, ["alpha works", "beta works"],
                      tests=[["fake-test"]], runner=passing)
    outcome, context, session, reqs = scripted_session(
        [{"done": True}, reasoning_only, reasoning_only], self_check=check)
finally:
    os.environ.pop("MW_SELF_CHECK", None)
assert outcome["status"].startswith("empty reply"), outcome
assert outcome.get("self_check") == "incomplete", outcome
assert session.self_check_record is not None, outcome
with open(notes_path2, encoding="utf-8") as handle:
    notes2 = json.load(handle)
assert notes2["status"] == "incomplete", notes2
import shutil
shutil.rmtree(empty_root, ignore_errors=True)

print("mw-launcher-context checks passed")

# TAP lines the repository runner (tests/run-suites.py) counts as executed
# cases; the prose line alone would be skipped, not executed evidence.
print("ok 1 - launcher context trims, gates and revision guards")
print("ok 2 - sessions stay bounded and never self-approve")
print("ok 3 - patch-repair context survives trimming within the bound")
print("ok 4 - reasoning-before-answer replies answer from the content part")
