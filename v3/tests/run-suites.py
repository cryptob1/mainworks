#!/usr/bin/env python3
"""Repository runner example that executes the discovered test suites.

The gap (Mainworks #6053): a Builder added ``v3/tests/mw-launcher-context.py``
and verification passed without that file ever running, because the declared
selector matched only files an existing journey or static filter already
named. This script closes that gap with discovery: every file that a
framework in ``suites.json`` (beside this script) claims runs here, and each
one is receipted per file, so a newly added test is visible before
independent review even with no user journey link.

Each framework declares a static ``pattern`` (its suite selector) and an
optional broader ``discover`` pattern (default: the pattern itself). A file
that ``discover`` claims but the static ``pattern`` omits is never treated as
"not a test": it is still executed in its own disposable fixture directory
and reported as ``MISSED <framework>:<path>`` with its repair owner (the
owner of suites.json and the Test Runner configuration, never a Builder). A
missed file that passes ends the run with exit 75, a runner configuration
gap; a missed file that fails ends it with exit 1, an actual failed test.
``exclude`` names deliberate non-suite files, such as this script.

It reuses the changed-path and suite receipt mechanism (Mainworks #5997):

* Coordinator mode. ``MW_REQUIRED_SUITES`` lists per-file suite IDs
  ``<framework>:<repository path>`` the Coordinator derived from the
  candidate's added or edited files, and ``MW_SUITE_RESULTS`` names the
  receipt file to write. ``MW_REVISION`` names the candidate. The script runs
  exactly those files, concurrently where possible, and writes
  ``{"revision": MW_REVISION, "suites": [...]}``. Every value is data:
  nothing is passed to a shell or eval, and a path is only ever run as the
  test file of its declared framework, inside a disposable fixture directory.
* Local mode. Without those variables it runs every file the frameworks
  claim or discover and prints a plain summary.

Exit statuses, so the Coordinator can distinguish a real failed test from a
runner configuration gap (never retry a Builder for a runner fault):

* 0 - every required suite passed or was honestly skipped.
* 1 - an actual failed test: a suite exited nonzero or printed ``not ok``.
* 75 - runner configuration or setup fault: an unreadable or invalid
  ``suites.json``, an unsafe or unknown suite path, a suite ID matching no
  declared framework, a discovered file the static pattern omits, an
  invalid, empty or non-string ``MW_REQUIRED_SUITES``, a missing
  ``MW_REVISION``, ``MW_REQUIRED_SUITES`` given without ``MW_SUITE_RESULTS``,
  an unwritable receipt, a framework interpreter that cannot start, a Node
  framework command without ``--disable-sigusr1`` before ``{path}`` or with
  an inspector flag, or a ``node`` that rejects ``--disable-sigusr1``.

SIGUSR1 inspector activation (docs/testing.md#node-sigusr1-inspector-activation).
Node frameworks use a fixed test command with ``--disable-sigusr1``. Before its first
suite the runner starts ``node --disable-sigusr1`` once in a disposable
directory; a ``node`` that rejects the flag (older than 22.14 or 23.7) is a
setup fault, never a reason to run without it. ``node --test`` forwards the
flag to each per-file test child, and suites receive only ``PATH`` and the
``MW_SUITE_*`` values, so an outer ``NODE_OPTIONS`` never reaches them.

A suite prints one ``ok <n>`` line per executed case. Exit 0 with at least
one executed case counts as passed; exit 0 with only skipped ``ok`` lines (a
``# SKIP`` directive), a ``1..0`` plan or no ``ok`` lines at all counts as
skipped with zero executed cases. Skipped assertions and ordinary prose are
never counted as executed checks. Each suite runs with its own temporary
working directory as cwd. The Coordinator itself never executes a proposed
path or command; the trusted Test Runner command (this script) does.

Trusted suite summary (docs/testing.md#trusted-suite-summary-in-mw_test_report).
When ``MW_TEST_SUMMARY`` and ``MW_REVISION`` are set, both modes first write
``{"revision", "complete": false, "suites": []}`` and, once every selected
suite has an outcome, ``complete: true`` with one entry per suite: its ID,
``passed``, ``failed``, ``skipped``, ``timed_out`` or ``inconclusive``, and
the case counts this script parsed itself. A run stopped before the end
therefore leaves an incomplete summary, never a complete one. The summary
is report data for the Code Reviewer and never changes an exit status.

Strict local mode (docs/testing.md#strict-python-inventory-mode). Only an
operator selects it, with ``--strict-python-inventory`` (``--plan`` after it
lists the plan and runs nothing); every other argument naming it is refused
with exit 75. It runs the same catalog, and independently requires every
top-level ``v3/tests/*.py`` except this script exactly once through the
real python3, with a per-file timeout, an outer budget and process-group
cleanup. Exit 1 is a real failure, 75 no verdict, 124 a trusted timeout.
"""

import concurrent.futures
import json
import os
import pathlib
import re
import shutil
import signal
import subprocess
import sys
import tempfile
import threading
import time

CONFIG = pathlib.Path(__file__).resolve().parent / "suites.json"
# The checkout root: this script lives in v3/tests/, and the Coordinator's
# changed paths are repository-relative, like v3/tests/mw-launcher-context.py.
ROOT = pathlib.Path(__file__).resolve().parents[2]
ID = re.compile(r"^[a-zA-Z0-9][a-zA-Z0-9_./:@+-]{0,127}$")
# Only a real TAP case line counts: "ok <n> ..." with a case number. Prose
# like "okay, startup" and a Go package line "ok   pkg" are never evidence.
OK_LINE = re.compile(r"^ok\s+\d+\b")
NOT_OK_LINE = re.compile(r"^not ok\s+\d+\b")
PLAN_LINE = re.compile(r"^1\.\.0\b")
SKIP_DIRECTIVE = re.compile(r"#\s*skip\b", re.IGNORECASE)
SUITE_TIMEOUT = 600
# Exit 1 is a real failed test; 75 is a runner configuration fault.
CONFIG_EXIT = 75
OWNER = "repair owner: the suites.json and Test Runner configuration owner, not a Builder"
SKIP_DIRS = {".git", "node_modules"}
# A node interpreter must never let SIGUSR1 start its inspector (see the docstring).
NODE_SAFETY = "--disable-sigusr1"
NODE_ARGS = [NODE_SAFETY, "--test", "--test-reporter=tap", "{path}"]
PREFLIGHT_TIMEOUT = 60
# Strict local mode, selected only by the operator (see the docstring).
STRICT_FLAG = "--strict-python-inventory"
STRICT_PLAN_FLAG = "--plan"
STRICT_PYTHON_TIMEOUT = 90
STRICT_BUDGET = 180
STRICT_KILL_WAIT = 10
TIMEOUT_EXIT = 124
STRICT_DIR = "v3/tests"
STRICT_SELF = "v3/tests/run-suites.py"
STRICT_NAME = re.compile(r"[A-Za-z0-9][A-Za-z0-9_.-]{0,127}\.py")
# The reviewed python framework of suites.json, exactly; any other value is a config mismatch.
STRICT_PROFILE = {"id": "python", "pattern": r"^v3/tests/[^/]+\.py$", "discover": r"^v3/tests/[^/]+\.py$",
                  "exclude": [r"^v3/tests/run-suites\.py$"], "command": ["python3", "{path}"]}
_live, _live_lock, _stopping = set(), threading.Lock(), threading.Event()


def config_error(message):
    """Report a runner configuration fault with the distinct exit status."""
    print(f"run-suites: configuration fault: {message}", file=sys.stderr)
    raise SystemExit(CONFIG_EXIT)


def anchored(pattern):
    return isinstance(pattern, str) and pattern.startswith("^") and pattern.endswith("$")


def is_node(argv):
    """Whether a framework command runs the Node interpreter directly."""
    return pathlib.PurePosixPath(argv[0]).name in ("node", "nodejs")


def load_frameworks():
    """The declared frameworks: plain data, anchored whole-path patterns.

    Every fault here is a runner configuration fault (exit 75), never an
    uncaught traceback, so a malformed suites.json is never a failed test.
    """
    try:
        declared = json.loads(CONFIG.read_text(encoding="utf-8"))["frameworks"]
    except (OSError, ValueError, KeyError, TypeError) as why:
        config_error(f"cannot read {CONFIG}: {why}")
    if not isinstance(declared, list):
        config_error(f"{CONFIG}: 'frameworks' must be a JSON array")
    frameworks = {}
    for fw in declared:
        if not isinstance(fw, dict):
            config_error(f"{CONFIG}: every framework must be a JSON object")
        identifier = fw.get("id")
        if not isinstance(identifier, str) or not ID.match(identifier) or identifier in frameworks:
            config_error(f"{CONFIG}: every framework needs a plain, distinct string 'id', got {identifier!r}")
        pattern, exclude = fw.get("pattern"), fw.get("exclude", [])
        discover = fw.get("discover", pattern)
        if not anchored(pattern) or not anchored(discover):
            config_error(f"framework {identifier}: pattern and discover must anchor the whole repository path")
        if not isinstance(exclude, list) or not all(anchored(one) for one in exclude):
            config_error(f"framework {identifier}: exclude patterns must anchor the whole repository path")
        argv = fw.get("command")
        if not isinstance(argv, list) or not argv or not all(isinstance(a, str) for a in argv) or "{path}" not in argv:
            config_error(f"framework {identifier}: command must be a direct argv list naming {{path}}")
        # An extra option can negate the flag or stop Node parsing it.
        if identifier == "node" or is_node(argv):
            if argv[0] not in ("node", "nodejs") or argv[1:] != NODE_ARGS:
                config_error(f"framework {identifier}: expected node {' '.join(NODE_ARGS)}; {OWNER}")
        try:
            frameworks[identifier] = {"pattern": re.compile(pattern), "discover": re.compile(discover),
                                      "exclude": [re.compile(one) for one in exclude], "command": argv}
        except re.error as why:
            config_error(f"framework {identifier}: invalid pattern: {why}")
    return frameworks


def excluded(framework, path):
    return any(one.match(path) for one in framework["exclude"])


def claimed(framework, path):
    """Whether the framework's static pattern selects this path."""
    return bool(framework["pattern"].match(path)) and not excluded(framework, path)


def discovered(framework, path):
    """Whether discovery claims this path, selected by the static pattern or not."""
    found = framework["discover"].match(path) or framework["pattern"].match(path)
    return bool(found) and not excluded(framework, path)


def select(frameworks, path):
    """The framework that runs a path and whether its static pattern missed it."""
    for name, framework in frameworks.items():
        if claimed(framework, path):
            return name, framework, False
    for name, framework in frameworks.items():
        if discovered(framework, path):
            return name, framework, True
    return None


def suite_path(path):
    """Resolve one repository-relative suite path inside this checkout."""
    if path.startswith("/") or ".." in pathlib.PurePosixPath(path).parts:
        config_error(f"unsafe suite path {path!r}")
    resolved = (ROOT / path).resolve()
    if ROOT.resolve() not in resolved.parents or not resolved.is_file():
        config_error(f"suite path {path!r} is not a committed regular file here")
    return resolved


def count_cases(output):
    """Count executed and skipped cases from TAP-style output, or None on ``not ok``."""
    executed = skipped = 0
    for line in output.splitlines():
        if NOT_OK_LINE.match(line):
            return None
        if OK_LINE.match(line):
            if SKIP_DIRECTIVE.search(line):
                skipped += 1
            else:
                executed += 1
        elif PLAN_LINE.match(line):
            return 0, 0
    return executed, skipped


def tally(output):
    """Count passed, failed and skipped TAP cases for the summary only."""
    passed = failed = skipped = 0
    for line in output.splitlines():
        if NOT_OK_LINE.match(line):
            failed += 1
        elif OK_LINE.match(line):
            if SKIP_DIRECTIVE.search(line):
                skipped += 1
            else:
                passed += 1
    return passed, failed, skipped


def summary_entry(one, result):
    """One suite's actual outcome for the trusted summary, never parsed from prose."""
    if "config" in result:
        return {"id": one, "status": "inconclusive"}
    if result.get("timed_out"):
        return {"id": one, "status": "timed_out"}
    if result.get("failed"):
        return {"id": one, "status": "failed", "passed": result.get("passed", 0),
                "failed": result.get("failed_cases", 0), "skipped": result.get("skipped", 0)}
    return {"id": one, "status": result["status"], "passed": result["cases"], "skipped": result.get("skipped", 0)}


def write_summary(revision, suites, complete):
    """Write the trusted adapter summary atomically. It never sets an exit status."""
    target = os.environ.get("MW_TEST_SUMMARY")
    if not target or not revision:
        return
    path = pathlib.Path(target)
    temporary = path.with_name(path.name + ".tmp")
    try:
        temporary.write_text(json.dumps({"revision": revision, "complete": complete, "suites": suites}),
                             encoding="utf-8")
        os.replace(temporary, path)
    except OSError as why:
        print(f"run-suites: cannot write the suite summary {path}: {why}", file=sys.stderr)


def node_preflight(frameworks, names):
    """Confirm once per selected Node framework that its node honors --disable-sigusr1.

    A refusal or start fault is a runner setup fault (exit 75): the suites never
    run, and never run without the flag.
    """
    for name in sorted(names):
        framework = frameworks.get(name)
        if framework is None or not is_node(framework["command"]):
            continue
        node = framework["command"][0]
        work = tempfile.mkdtemp(prefix="mw-preflight-")
        try:
            done = subprocess.run([node, NODE_SAFETY, "-e", "process.exit(process.execArgv.includes('--disable-sigusr1') ? 0 : 3)"],
                                  cwd=work, env={"PATH": os.environ.get("PATH", "/usr/bin:/bin")}, text=True,
                                  errors="replace", capture_output=True, timeout=PREFLIGHT_TIMEOUT)
        except (OSError, ValueError, subprocess.SubprocessError) as why:
            config_error(f"framework {name}: {node} {NODE_SAFETY} cannot start: {why}")
        finally:
            shutil.rmtree(work, ignore_errors=True)
        if done.returncode != 0:
            tail = " ".join(done.stderr.strip().splitlines()[-2:])
            config_error(f"framework {name}: {node} rejects {NODE_SAFETY} (exit {done.returncode}: {tail}); "
                         f"it needs Node 22.14, 23.7 or later, and suites never run without it; {OWNER}")


def run_suite(framework, path):
    """Run one suite in a disposable fixture directory and report its result.

    Returns {"failed": True} for an actual failed test (exit 1), {"config": why}
    for a setup fault such as a missing interpreter (exit 75), or a receipt
    entry with "status" and "cases".
    """
    work = tempfile.mkdtemp(prefix="mw-suite-")
    try:
        argv = [str(path) if part == "{path}" else part for part in framework["command"]]
        env = {"PATH": os.environ.get("PATH", "/usr/bin:/bin"), "MW_SUITE_FILE": str(path),
               "MW_SUITE_ROOT": str(ROOT), "MW_SUITE_TMP": work}
        try:
            done = subprocess.run(argv, cwd=work, env=env, text=True, errors="replace", capture_output=True,
                                  timeout=SUITE_TIMEOUT)
        except subprocess.TimeoutExpired:
            return {"failed": True, "timed_out": True, "why": f"the suite did not finish within {SUITE_TIMEOUT}s"}
        except (OSError, ValueError, subprocess.SubprocessError) as why:
            # Missing, non-executable or invalid interpreters and any other
            # start fault are runner setup faults (exit 75), never a failed test.
            return {"config": f"the framework interpreter cannot start: {why}"}
        if done.returncode != 0:
            tail = (done.stdout + done.stderr).strip().splitlines()[-5:]
            passed, failed, skipped = tally(done.stdout)
            return {"failed": True, "why": "\n".join(tail), "passed": passed, "failed_cases": failed, "skipped": skipped}
        counted = count_cases(done.stdout)
        if counted is None:
            passed, failed, skipped = tally(done.stdout)
            return {"failed": True, "why": "a case reported 'not ok' although the suite exited 0",
                    "passed": passed, "failed_cases": failed, "skipped": skipped}
        executed, skipped = counted
        if executed == 0:
            return {"status": "skipped", "cases": 0, "skipped": skipped}
        return {"status": "passed", "cases": executed, "skipped": skipped}
    finally:
        shutil.rmtree(work, ignore_errors=True)


def report_missed(missed):
    """Surface every discovered file a static pattern omitted."""
    for one in missed:
        print(f"MISSED {one}: discovered and executed in isolation, but the static pattern "
              f"of its framework in suites.json omits it; {OWNER}", file=sys.stderr)


def run_required(one, frameworks):
    """Validate and run one required per-file suite ID; returns (id, result)."""
    if not isinstance(one, str) or not ID.match(one) or ":" not in one:
        config_error(f"invalid per-file suite ID {one!r}")
    name, _, path = one.partition(":")
    framework = frameworks.get(name)
    if framework is None:
        config_error(f"suite {one!r} matches no declared framework")
    if not discovered(framework, path):
        # Visible, never silently dropped: the declared framework neither
        # selects nor discovers the requested file.
        config_error(f"MISSED {one}: framework {name} in suites.json neither selects nor discovers it, "
                     f"so it matches no declared framework pattern; {OWNER}")
    result = run_suite(framework, suite_path(path))
    result["missed"] = not claimed(framework, path)
    return one, result


def coordinator(receipt_path, frameworks, required):
    """Coordinator mode: run exactly the required per-file suites and receipt."""
    revision = os.environ.get("MW_REVISION")
    if not revision:
        config_error("MW_REVISION is required together with MW_REQUIRED_SUITES")
    # A receipt left from an earlier run is stale evidence. Remove it first, so
    # a run that stops before writing never leaves a receipt behind.
    try:
        os.remove(receipt_path)
    except FileNotFoundError:
        pass
    except OSError as why:
        config_error(f"cannot remove a stale suite receipt {receipt_path}: {why}")
    try:
        parsed = json.loads(required)
    except ValueError as why:
        config_error(f"MW_REQUIRED_SUITES is not valid JSON: {why}")
    if not isinstance(parsed, list) or not all(isinstance(one, str) for one in parsed):
        config_error("MW_REQUIRED_SUITES must be a JSON array of per-file suite ID strings")
    ids = sorted(set(parsed))
    if not ids:
        config_error("MW_REQUIRED_SUITES names no suite")
    write_summary(revision, [], False)
    node_preflight(frameworks, {one.partition(":")[0] for one in ids})
    # Independent per-file suites do not share state, so they overlap.
    with concurrent.futures.ThreadPoolExecutor(max_workers=min(len(ids), 8)) as pool:
        results = dict(pool.map(lambda one: run_required(one, frameworks), ids))
    write_summary(revision, [summary_entry(one, results[one]) for one in ids], True)
    # A runner setup fault outranks a failed test: repair the runner first.
    for one in ids:
        if "config" in results[one]:
            config_error(f"suite {one}: {results[one]['config']}")
    entries, failures = [], []
    missed = [one for one in ids if results[one]["missed"]]
    for one in ids:
        result = results[one]
        if result.get("failed"):
            failures.append((one, result["why"]))
            continue
        entries.append({"id": one, "status": result["status"], "cases": result["cases"]})
        print(f"{result['status'].upper()} {one} cases={result['cases']}")
    report_missed(missed)
    if failures:
        # An actual failed test: exit 1, a Builder defect, never a runner gap.
        for one, why in failures:
            print(f"FAIL {one}\n{why}", file=sys.stderr)
        raise SystemExit(1)
    target = pathlib.Path(receipt_path)
    temporary = target.with_name(target.name + ".tmp")
    try:
        temporary.write_text(json.dumps({"revision": revision, "suites": entries}), encoding="utf-8")
        os.replace(temporary, target)
    except OSError as why:
        config_error(f"cannot write the suite receipt {target}: {why}")
    if missed:
        config_error(f"{len(missed)} discovered test file(s) omitted by the static suite patterns "
                     f"were executed and reported as MISSED; {OWNER}")


def catalog(frameworks):
    """Every (id, framework, path, missed) the frameworks claim or discover, in path order."""
    suites = []
    for path in sorted(ROOT.rglob("*")):
        if not path.is_file() or SKIP_DIRS.intersection(path.relative_to(ROOT).parts):
            continue
        rel = path.relative_to(ROOT).as_posix()
        match = select(frameworks, rel)
        if match:
            name, framework, missed = match
            suites.append((f"{name}:{rel}", framework, path, missed))
    return suites


def local(frameworks):
    """Local mode: run every file the frameworks claim or discover."""
    suites = catalog(frameworks)
    # Independent suites do not share state, so they overlap.
    revision = os.environ.get("MW_REVISION")
    write_summary(revision, [], False)
    node_preflight(frameworks, {one.partition(":")[0] for one, _, _, _ in suites})
    with concurrent.futures.ThreadPoolExecutor(max_workers=min(len(suites) or 1, 8)) as pool:
        ran = list(pool.map(lambda item: (item[0], item[3], run_suite(item[1], item[2])), suites))
    write_summary(revision, [summary_entry(one, result) for one, _, result in ran], True)
    failures, faults, missed = [], [], []
    for one, was_missed, result in ran:
        if was_missed:
            missed.append(one)
        if "config" in result:
            faults.append(one)
            print(f"CONFIG {one}\n{result['config']}", file=sys.stderr)
        elif result.get("failed"):
            failures.append(one)
            print(f"FAIL {one}\n{result['why']}", file=sys.stderr)
        else:
            print(f"{result['status'].upper()} {one} cases={result['cases']}")
    report_missed(missed)
    if faults:
        config_error(f"{len(faults)} suite(s) could not run")
    if failures:
        print(f"{len(failures)} suite(s) failed", file=sys.stderr)
        raise SystemExit(1)
    if missed:
        config_error(f"{len(missed)} discovered test file(s) omitted by the static suite patterns; {OWNER}")


def strict_refuse(message):
    """Strict mode reached no verdict: exit 75, never a pass and never a failed test."""
    print(f"run-suites: strict: REFUSED, no verdict: {message}", file=sys.stderr)
    raise SystemExit(CONFIG_EXIT)


def strict_selection(argv):
    """None for the unchanged modes, "run" or "plan" for strict mode; any other mention is refused."""
    if not any(one.startswith("--strict") or one == STRICT_PLAN_FLAG for one in argv):
        return None
    if argv == [STRICT_FLAG]:
        return "run"
    if argv == [STRICT_FLAG, STRICT_PLAN_FLAG]:
        return "plan"
    strict_refuse(f"malformed strict selection {argv!r}: give exactly {STRICT_FLAG}, "
                  f"optionally followed by {STRICT_PLAN_FLAG}")


def strict_profile():
    """Require the reviewed python framework of suites.json exactly."""
    try:
        declared = json.loads(CONFIG.read_text(encoding="utf-8"))["frameworks"]
    except (OSError, ValueError, KeyError, TypeError) as why:
        strict_refuse(f"cannot read {CONFIG}: {why}")
    python = [fw for fw in declared if isinstance(fw, dict) and fw.get("id") == "python"] if isinstance(declared, list) else []
    if len(python) != 1 or python[0] != STRICT_PROFILE:
        strict_refuse(f"config mismatch: the python framework in {CONFIG} is not the reviewed profile "
                      f"{json.dumps(STRICT_PROFILE)}; {OWNER}")


def strict_inventory():
    """Every top-level Python test, listed independently of the catalog."""
    found = []
    try:
        with os.scandir(ROOT / STRICT_DIR) as entries:
            listed = sorted((one.name, one.is_symlink(), one.is_file(follow_symlinks=False)) for one in entries)
    except OSError as why:
        strict_refuse(f"cannot list {STRICT_DIR}: {why}")
    for name, link, regular in listed:
        rel = f"{STRICT_DIR}/{name}"
        if not name.endswith(".py") or rel == STRICT_SELF:
            continue
        if not STRICT_NAME.fullmatch(name) or link or not regular:
            strict_refuse(f"unsafe test path {rel!r}: every top-level Python test must be a plainly named "
                          f"regular file, never a symlink; {OWNER}")
        found.append(rel)
    if not found:
        strict_refuse(f"no Python test in {STRICT_DIR}")
    return found


def strict_plan(frameworks):
    """The catalog, refused unless it runs exactly the independent inventory once each."""
    strict_profile()
    suites = catalog(frameworks)
    inventory = strict_inventory()
    counts = {}
    for one, _, _, missed in suites:
        name, _, rel = one.partition(":")
        parent, _, base = rel.rpartition("/")
        if missed:
            strict_refuse(f"MISSED {one}: discovered but omitted by its static pattern; {OWNER}")
        if parent == STRICT_DIR and base.endswith(".py") and name != "python":
            strict_refuse(f"wrong command: {rel} is claimed by framework {name}, not the reviewed python framework; {OWNER}")
        if name == "python":
            counts[rel] = counts.get(rel, 0) + 1
    duplicated = sorted(rel for rel, seen in counts.items() if seen != 1)
    omitted, unexpected = sorted(set(inventory) - set(counts)), sorted(set(counts) - set(inventory))
    if duplicated or omitted or unexpected:
        strict_refuse(f"the catalog and the independent inventory differ: duplicated {duplicated}, "
                      f"omitted {omitted}, unexpected {unexpected}; {OWNER}")
    for rel in inventory:
        suite_path(rel)
    return suites


def strict_python():
    """The real python3 on the runner's PATH, confirmed to run with assertions enabled."""
    search = os.environ.get("PATH", "/usr/bin:/bin")
    found = shutil.which("python3", path=search)
    if not found or not os.path.isabs(found) or not os.path.isfile(os.path.realpath(found)):
        strict_refuse(f"no real python3 interpreter on PATH {search!r}")
    work = tempfile.mkdtemp(prefix="mw-preflight-")
    try:
        done = subprocess.run([found, "-c", "import sys; sys.exit(0 if sys.flags.optimize == 0 and __debug__ else 3)"],
                              cwd=work, env={"PATH": search}, capture_output=True, timeout=PREFLIGHT_TIMEOUT)
    except (OSError, ValueError, subprocess.SubprocessError) as why:
        strict_refuse(f"{found} cannot start: {why}")
    finally:
        shutil.rmtree(work, ignore_errors=True)
    if done.returncode != 0:
        strict_refuse(f"{found} does not run with assertions enabled (exit {done.returncode})")
    return found


def kill_group(proc):
    """Kill a suite's whole process group; one already gone is fine."""
    try:
        os.killpg(proc.pid, signal.SIGKILL)
    except OSError:
        pass


def strict_stop(signum, frame):
    """A signal to the runner: kill every running suite and report no verdict."""
    _stopping.set()
    with _live_lock:
        for proc in list(_live):
            kill_group(proc)
    print(f"run-suites: strict: INCOMPLETE, stopped by signal {signum}; no verdict", file=sys.stderr)
    raise SystemExit(CONFIG_EXIT)


def strict_outcome(code, out, err, timed_out, which):
    """One suite's result from its exit status and the TAP lines this script parsed itself."""
    passed, failed, skipped = tally(out)
    tail = "\n".join((out + err).strip().splitlines()[-5:])
    counts = {"passed": passed, "failed_cases": failed, "skipped": skipped}
    if failed:
        stopped = f" before {which} stopped it" if timed_out else ""
        return dict(counts, failed=True, why=f"{failed} case(s) reported 'not ok'{stopped}\n{tail}")
    if timed_out:
        return {"timed_out": True, "why": f"no verdict within {which}; its process group was killed"}
    if code < 0:
        return {"config": f"stopped by signal {-code} with no verdict"}
    if code == CONFIG_EXIT:
        return {"config": "refused with exit 75 and no verdict"}
    if code != 0:
        return dict(counts, failed=True, why=f"exited {code}\n{tail}")
    executed, skipped = count_cases(out)
    if executed == 0:
        return {"status": "skipped", "cases": 0, "skipped": skipped}
    return {"status": "passed", "cases": executed, "skipped": skipped}


def run_bounded(argv, path, deadline, limit):
    """Run one suite in its own process group and disposable directory, within its limit and the budget.

    The whole group is killed when the suite finishes or times out, so no child outlives it.
    """
    if _stopping.is_set():
        return {"config": "the run was stopped before this suite started"}
    remaining = deadline - time.monotonic()
    if remaining <= 0:
        return {"timed_out": True, "why": f"not started: the {STRICT_BUDGET}s outer budget was spent"}
    timeout = min(limit, remaining)
    which = f"the {limit}s per-file timeout" if timeout >= limit else f"the {STRICT_BUDGET}s outer budget"
    work = tempfile.mkdtemp(prefix="mw-suite-")
    proc = None
    try:
        env = {"PATH": os.environ.get("PATH", "/usr/bin:/bin"), "MW_SUITE_FILE": str(path),
               "MW_SUITE_ROOT": str(ROOT), "MW_SUITE_TMP": work}
        try:
            proc = subprocess.Popen(argv, cwd=work, env=env, stdin=subprocess.DEVNULL, stdout=subprocess.PIPE,
                                    stderr=subprocess.PIPE, text=True, errors="replace", start_new_session=True)
        except (OSError, ValueError, subprocess.SubprocessError) as why:
            return {"config": f"the framework interpreter cannot start: {why}"}
        with _live_lock:
            _live.add(proc)
            if _stopping.is_set():
                kill_group(proc)
        timed_out = False
        try:
            out, err = proc.communicate(timeout=timeout)
        except subprocess.TimeoutExpired:
            timed_out = True
            kill_group(proc)
            try:
                out, err = proc.communicate(timeout=STRICT_KILL_WAIT)
            except subprocess.TimeoutExpired:
                # A descendant left the group and still holds the output open.
                proc.kill()
                proc.wait()
                out, err = "", ""
        return strict_outcome(proc.returncode, out or "", err or "", timed_out, which)
    finally:
        if proc is not None:
            kill_group(proc)
            with _live_lock:
                _live.discard(proc)
        shutil.rmtree(work, ignore_errors=True)


def strict(frameworks, plan_only):
    """Strict local mode, selected only by the operator (docs/testing.md#strict-python-inventory-mode)."""
    for one in (signal.SIGTERM, signal.SIGINT, signal.SIGHUP):
        signal.signal(one, strict_stop)
    if os.environ.get("MW_REQUIRED_SUITES") or os.environ.get("MW_SUITE_RESULTS"):
        strict_refuse("strict mode is a local operator mode; MW_REQUIRED_SUITES and MW_SUITE_RESULTS must be unset")
    suites = strict_plan(frameworks)
    ids = [one for one, _, _, _ in suites]
    python_ids = [one for one in ids if one.startswith("python:")]
    if plan_only:
        for one in ids:
            print(f"PLAN {one}")
        print(f"strict plan: {len(python_ids)} Python file(s), each exactly once, and "
              f"{len(ids) - len(python_ids)} other suite(s); nothing ran")
        return
    deadline = time.monotonic() + STRICT_BUDGET
    python = strict_python()
    revision = os.environ.get("MW_REVISION")
    write_summary(revision, [], False)
    node_preflight(frameworks, {one.partition(":")[0] for one in ids})
    starts = {}

    def run(item):
        one, framework, path, _ = item
        with _live_lock:
            starts[one] = starts.get(one, 0) + 1
        try:
            if one in python_ids:
                return one, run_bounded([python, str(path)], path, deadline, STRICT_PYTHON_TIMEOUT)
            argv = [str(path) if part == "{path}" else part for part in framework["command"]]
            return one, run_bounded(argv, path, deadline, SUITE_TIMEOUT)
        except Exception as why:  # a runner fault is never a failed test
            return one, {"config": f"runner fault: {why!r}"}

    with concurrent.futures.ThreadPoolExecutor(max_workers=min(len(suites), 8)) as pool:
        results = dict(pool.map(run, suites))
    entries = [summary_entry(one, results[one]) if one in results else {"id": one, "status": "inconclusive"}
               for one in ids]
    write_summary(revision, entries, all(one in results for one in ids))
    failures, refusals, timeouts = [], [], []
    for one in ids:
        result = results.get(one)
        if result is None:
            refusals.append((one, "no outcome was recorded"))
        elif result.get("failed"):
            failures.append((one, result["why"]))
        elif result.get("timed_out"):
            timeouts.append((one, result["why"]))
        elif "config" in result:
            refusals.append((one, result["config"]))
        elif one in python_ids and (result["status"] != "passed" or result["cases"] < 1):
            refusals.append((one, f"no executed Python case ({result.get('skipped', 0)} skipped)"))
        else:
            print(f"{result['status'].upper()} {one} cases={result['cases']}")
        if one in python_ids and starts.get(one) != 1:
            refusals.append((one, f"started {starts.get(one, 0)} time(s), not exactly once"))
    for one, why in failures:
        print(f"FAIL {one}\n{why}", file=sys.stderr)
    for one, why in timeouts:
        print(f"TIMEOUT {one}: {why}", file=sys.stderr)
    for one, why in refusals:
        print(f"REFUSED {one}: {why}", file=sys.stderr)
    if failures:
        if timeouts or refusals:
            print(f"run-suites: strict: INCOMPLETE: {len(timeouts)} suite(s) timed out and {len(refusals)} gave "
                  f"no verdict beside the failures", file=sys.stderr)
        print(f"run-suites: strict: {len(failures)} suite(s) failed", file=sys.stderr)
        raise SystemExit(1)
    if refusals:
        print(f"run-suites: strict: REFUSED, no verdict: {len(refusals)} suite(s) gave no verdict"
              + (f" and {len(timeouts)} timed out" if timeouts else ""), file=sys.stderr)
        raise SystemExit(CONFIG_EXIT)
    if timeouts:
        print(f"run-suites: strict: TIMEOUT, no verdict: {len(timeouts)} suite(s) stopped by a trusted timeout", file=sys.stderr)
        raise SystemExit(TIMEOUT_EXIT)
    print(f"strict: every one of {len(python_ids)} Python file(s) ran exactly once with executed cases; "
          f"{len(ids) - len(python_ids)} other suite(s) passed or were honestly skipped")


def main():
    selection = strict_selection(sys.argv[1:])
    frameworks = load_frameworks()
    if selection:
        strict(frameworks, selection == "plan")
        return
    required = os.environ.get("MW_REQUIRED_SUITES")
    receipt = os.environ.get("MW_SUITE_RESULTS")
    if bool(required) != bool(receipt):
        config_error("MW_REQUIRED_SUITES and MW_SUITE_RESULTS must be given together")
    if required:
        coordinator(receipt, frameworks, required)
    else:
        local(frameworks)


if __name__ == "__main__":
    main()
