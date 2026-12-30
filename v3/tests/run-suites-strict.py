#!/usr/bin/env python3
"""Offline checks for the strict Python inventory mode of run-suites.py.

Every case except the first runs a copy of the real runner and suites.json in
its own disposable fixture checkout, with the real python3 and, when it
accepts --disable-sigusr1, the real node, so a deliberate failure, refusal or
timeout never touches this checkout. The first case plans the real inventory
and runs nothing. Prints one TAP line per case and the plan last.
"""
import json
import os
import pathlib
import shutil
import signal
import subprocess
import sys
import tempfile
import time
import traceback

if not __debug__:
    print("Bail out! assertions are disabled (python -O), so no check would execute")
    sys.exit(75)

HERE = pathlib.Path(__file__).resolve().parent
RUNNER = HERE / "run-suites.py"
CONFIG = HERE / "suites.json"
FLAG = "--strict-python-inventory"
CASES, ROOTS = [], []
PATH = os.environ.get("PATH", "/usr/bin:/bin")

PASS = 'print("ok 1 - fixture passes")'
COUNTED = """import os
with open(os.path.join(os.environ["MW_SUITE_ROOT"], "ran.log"), "a") as log:
    print(os.path.basename(__file__), file=log)
print("ok 1 - counted")
"""
NOT_OK = """print("ok 1 - first")
print("not ok 2 - broken")
"""
REFUSE = """import sys
print("ok 1 - before the refusal")
sys.exit(75)
"""
KILLED = """import os, signal
print("ok 1 - before the signal", flush=True)
os.kill(os.getpid(), signal.SIGKILL)
"""
SLOW = """import os, subprocess, sys, time
child = subprocess.Popen([sys.executable, "-c", "import time; time.sleep(120)"])
with open(os.path.join(os.environ["MW_SUITE_ROOT"], "grandchild.pid"), "w") as out:
    out.write(str(child.pid))
print("ok 1 - started", flush=True)
time.sleep(120)
"""
NODE_PASS = """import test from "node:test";
test("fixture case", () => {});
"""


def case(check):
    CASES.append(check)
    return check


def load_config():
    return json.loads(CONFIG.read_text(encoding="utf-8"))


def fixture(files, config=None, python_timeout=3, budget=60):
    """A disposable checkout with a copy of the runner, its config and the given v3/tests files."""
    root = pathlib.Path(tempfile.mkdtemp(prefix="mw-strict-fixture-"))
    ROOTS.append(root)
    tests = root / "v3" / "tests"
    tests.mkdir(parents=True)
    source = RUNNER.read_text(encoding="utf-8")
    for old, new in (("STRICT_PYTHON_TIMEOUT = 90", f"STRICT_PYTHON_TIMEOUT = {python_timeout}"),
                     ("STRICT_BUDGET = 180", f"STRICT_BUDGET = {budget}")):
        assert source.count(old) == 1, old
        source = source.replace(old, new)
    (tests / "run-suites.py").write_text(source, encoding="utf-8")
    (tests / "suites.json").write_text(json.dumps(load_config() if config is None else config), encoding="utf-8")
    for name, body in files.items():
        (tests / name).write_text(body, encoding="utf-8")
    return root


def run(root, *args, **extra):
    return subprocess.run([sys.executable, str(root / "v3" / "tests" / "run-suites.py"), *args], cwd=root,
                          env=dict(extra, PATH=PATH), capture_output=True, text=True, timeout=120)


def ran(root):
    log = root / "ran.log"
    return sorted(log.read_text(encoding="utf-8").split()) if log.exists() else []


def alive(pid):
    if os.path.isdir(f"/proc/{os.getpid()}"):
        try:
            with open(f"/proc/{pid}/stat", encoding="utf-8") as stat:
                return stat.read().rpartition(")")[2].split()[0] != "Z"
        except FileNotFoundError:
            return False
    try:
        os.kill(pid, 0)
    except ProcessLookupError:
        return False
    except PermissionError:
        pass
    return True


def gone(pid, seconds=10):
    end = time.monotonic() + seconds
    while alive(pid):
        if time.monotonic() > end:
            return False
        time.sleep(0.1)
    return True


def node_ok():
    node = shutil.which("node")
    if not node:
        return False
    try:
        return subprocess.run([node, "--disable-sigusr1", "-e", "0"], capture_output=True, timeout=60).returncode == 0
    except (OSError, subprocess.SubprocessError):
        return False


@case
def real_inventory_plan():
    """the real catalog plans every top-level Python test exactly once and runs nothing"""
    done = subprocess.run([sys.executable, str(RUNNER), FLAG, "--plan"], cwd=HERE.parent, env={"PATH": PATH},
                          capture_output=True, text=True, timeout=120)
    assert done.returncode == 0, (done.returncode, done.stderr)
    planned = [line.split(" ", 1)[1] for line in done.stdout.splitlines() if line.startswith("PLAN ")]
    python = [one.partition(":")[2] for one in planned if one.startswith("python:")]
    expected = sorted(f"v3/tests/{one.name}" for one in HERE.iterdir() if one.name.endswith(".py") and one.name != "run-suites.py")
    assert sorted(python) == expected and len(set(python)) == len(python), (python, expected)
    assert "v3/tests/claude-usage-gate.py" in python and "v3/tests/run-suites-strict.py" in python, python
    assert any(one.startswith("node:") for one in planned), planned


@case
def passes_once():
    """strict mode runs each Python file exactly once beside the Node suites and passes"""
    node = node_ok()
    files = {"a.py": COUNTED, "b.py": COUNTED}
    if node:
        files["c.mjs"] = NODE_PASS
    root = fixture(files)
    done = run(root, FLAG)
    assert done.returncode == 0, (done.returncode, done.stdout, done.stderr)
    assert ran(root) == ["a.py", "b.py"], ran(root)
    assert "PASSED python:v3/tests/a.py cases=1" in done.stdout and "exactly once" in done.stdout, done.stdout
    if not node:
        return "node with --disable-sigusr1 is not installed, so no Node suite ran"
    assert "PASSED node:v3/tests/c.mjs cases=1" in done.stdout, done.stdout
    return None


@case
def omitted_selection():
    """omitted selection keeps the default mode, and strict mode refuses a file with no executed case"""
    root = fixture({"a.py": PASS, "prose.py": 'print("checks passed")'})
    default = run(root)
    assert default.returncode == 0 and "SKIPPED python:v3/tests/prose.py cases=0" in default.stdout, default
    done = run(root, FLAG)
    assert done.returncode == 75 and "REFUSED python:v3/tests/prose.py: no executed Python case" in done.stderr, done


@case
def malformed_selection():
    """a malformed strict selection or a Coordinator variable is refused before any test runs"""
    root = fixture({"a.py": COUNTED})
    for args in (["--strict"], [FLAG + "=1"], [FLAG, FLAG], [FLAG, "--extra"], ["--plan"], ["--plan", FLAG]):
        done = run(root, *args)
        assert done.returncode == 75 and "malformed strict selection" in done.stderr, (args, done)
    done = run(root, FLAG, MW_REQUIRED_SUITES='["python:v3/tests/a.py"]')
    assert done.returncode == 75 and "local operator mode" in done.stderr, done
    assert ran(root) == [], ran(root)


@case
def new_file():
    """a newly added Python test joins the strict run once, and an unsafe or linked one is refused"""
    root = fixture({"a.py": COUNTED})
    tests = root / "v3" / "tests"
    assert run(root, FLAG).returncode == 0 and ran(root) == ["a.py"], ran(root)
    (root / "ran.log").unlink()
    (tests / "new.py").write_text(COUNTED, encoding="utf-8")
    done = run(root, FLAG)
    assert done.returncode == 0 and ran(root) == ["a.py", "new.py"], (done, ran(root))
    (root / "ran.log").unlink()
    (tests / "new file.py").write_text(PASS, encoding="utf-8")
    done = run(root, FLAG)
    assert done.returncode == 75 and "unsafe test path" in done.stderr and ran(root) == [], done
    (tests / "new file.py").unlink()
    (tests / "link.py").symlink_to(tests / "a.py")
    done = run(root, FLAG)
    assert done.returncode == 75 and "unsafe test path" in done.stderr and ran(root) == [], done


@case
def skipped_cases():
    """a Python file with only skipped cases or a 1..0 plan gives no verdict"""
    for body in ('print("ok 1 - later # SKIP not here")', 'print("1..0")'):
        done = run(fixture({"a.py": PASS, "s.py": body}), FLAG)
        assert done.returncode == 75 and "REFUSED python:v3/tests/s.py: no executed Python case" in done.stderr, done


@case
def failures():
    """a not ok line or a failed assertion is a failed test, exit 1"""
    for body in (NOT_OK, 'assert 1 == 2, "deliberate"'):
        done = run(fixture({"a.py": PASS, "f.py": body}), FLAG)
        assert done.returncode == 1 and "FAIL python:v3/tests/f.py" in done.stderr, done
        assert "exactly once" not in done.stdout, done.stdout


@case
def refusals():
    """a config mismatch, a foreign claim, a refusing file or a lost signal gives no verdict, exit 75"""
    wrong, shadow = load_config(), load_config()
    next(one for one in wrong["frameworks"] if one["id"] == "python")["command"] = ["python3", "-O", "{path}"]
    shadow["frameworks"].insert(0, {"id": "shadow", "pattern": "^v3/tests/a[.]py$", "command": ["python3", "{path}"]})
    for config, expect in ((wrong, "config mismatch"), (shadow, "claimed by framework shadow")):
        root = fixture({"a.py": COUNTED}, config=config)
        done = run(root, FLAG)
        assert done.returncode == 75 and expect in done.stderr and ran(root) == [], done
    for body, expect in ((REFUSE, "refused with exit 75"), (KILLED, "stopped by signal 9")):
        done = run(fixture({"a.py": PASS, "r.py": body}), FLAG)
        assert done.returncode == 75 and f"REFUSED python:v3/tests/r.py: {expect}" in done.stderr, done


@case
def per_file_timeout():
    """a Python file over its per-file timeout is a trusted timeout, exit 124, and its children are killed"""
    root = fixture({"a.py": PASS, "slow.py": SLOW}, python_timeout=3)
    done = run(root, FLAG)
    assert done.returncode == 124 and "TIMEOUT python:v3/tests/slow.py" in done.stderr, done
    assert "per-file timeout" in done.stderr and "PASSED python:v3/tests/a.py" in done.stdout, done
    pid = int((root / "grandchild.pid").read_text(encoding="utf-8"))
    assert gone(pid), f"the suite's child {pid} survived"


@case
def outer_budget():
    """the outer budget stops a file before its per-file timeout, exit 124"""
    root = fixture({"slow.py": SLOW}, python_timeout=60, budget=3)
    done = run(root, FLAG)
    assert done.returncode == 124 and "outer budget" in done.stderr, done
    assert gone(int((root / "grandchild.pid").read_text(encoding="utf-8")))


@case
def signal_loss():
    """a runner stopped by SIGTERM gives no verdict, exit 75, and leaves no child behind"""
    root = fixture({"slow.py": SLOW}, python_timeout=15, budget=20)
    runner = subprocess.Popen([sys.executable, str(root / "v3" / "tests" / "run-suites.py"), FLAG], cwd=root,
                              env={"PATH": PATH}, stdout=subprocess.PIPE, stderr=subprocess.PIPE, text=True)
    marker, end = root / "grandchild.pid", time.monotonic() + 30
    while not (marker.exists() and marker.read_text(encoding="utf-8").strip()):
        assert time.monotonic() < end and runner.poll() is None, "the slow suite never started"
        time.sleep(0.05)
    runner.send_signal(signal.SIGTERM)
    out, err = runner.communicate(timeout=60)
    assert runner.returncode == 75 and "INCOMPLETE, stopped by signal" in err, (runner.returncode, out, err)
    assert gone(int(marker.read_text(encoding="utf-8"))), "the suite's child survived the runner"


@case
def mixed_outcomes():
    """a real failure stays visible, exit 1, beside a timeout and a refusal reported as incomplete"""
    root = fixture({"a.py": PASS, "f.py": NOT_OK, "r.py": REFUSE, "slow.py": SLOW}, python_timeout=3)
    done = run(root, FLAG, MW_REVISION="fixture-revision", MW_TEST_SUMMARY=str(root / "summary.json"))
    assert done.returncode == 1, done
    for text in ("FAIL python:v3/tests/f.py", "TIMEOUT python:v3/tests/slow.py", "REFUSED python:v3/tests/r.py", "INCOMPLETE"):
        assert text in done.stderr, (text, done.stderr)
    summary = json.loads((root / "summary.json").read_text(encoding="utf-8"))
    states = {one["id"]: one["status"] for one in summary["suites"]}
    assert summary["complete"] is True and summary["revision"] == "fixture-revision", summary
    assert states == {"python:v3/tests/a.py": "passed", "python:v3/tests/f.py": "failed",
                      "python:v3/tests/r.py": "inconclusive", "python:v3/tests/slow.py": "timed_out"}, states
    assert gone(int((root / "grandchild.pid").read_text(encoding="utf-8")))


@case
def dashboard_wrapper():
    """the real dashboard-http wrapper counts one case only after its shell passes, fails an injected assertion and gives no verdict for a refusing or killed shell"""
    wrapper = (HERE / "dashboard-http.py").read_text(encoding="utf-8")
    forged = "echo 'ok 7 - forged by the shell'\n"
    root = fixture({"dashboard-http.py": wrapper, "dashboard-http.sh": "set -eu\n" + forged + "true\n"})
    done = run(root, FLAG)
    assert done.returncode == 0, (done.returncode, done.stdout, done.stderr)
    assert "PASSED python:v3/tests/dashboard-http.py cases=1" in done.stdout, done.stdout
    for injected in ("false\necho unreachable\n", "exit 2\n"):
        root = fixture({"dashboard-http.py": wrapper, "dashboard-http.sh": "set -eu\n" + forged + injected})
        done = run(root, FLAG)
        assert done.returncode == 1 and "FAIL python:v3/tests/dashboard-http.py" in done.stderr, (injected, done)
        assert "PASSED python:v3/tests/dashboard-http.py" not in done.stdout, (injected, done.stdout)
    for injected in ("exit 75\n", "kill -KILL $$\n", "kill -TERM $$\n"):
        root = fixture({"dashboard-http.py": wrapper, "dashboard-http.sh": "set -eu\n" + forged + injected})
        done = run(root, FLAG)
        assert done.returncode == 75, (injected, done)
        assert "REFUSED python:v3/tests/dashboard-http.py: refused with exit 75" in done.stderr, (injected, done)
        assert "FAIL python:v3/tests/dashboard-http.py" not in done.stderr, (injected, done.stderr)
        assert "PASSED python:v3/tests/dashboard-http.py" not in done.stdout, (injected, done.stdout)


def main():
    failed = 0
    for number, check in enumerate(CASES, 1):
        try:
            skip = check()
        except Exception:
            failed += 1
            print(f"not ok {number} - {check.__doc__}")
            for line in traceback.format_exc().splitlines():
                print(f"# {line}")
            continue
        print(f"ok {number} - {check.__doc__}" + (f" # SKIP {skip}" if skip else ""))
    print(f"1..{len(CASES)}")
    for root in ROOTS:
        shutil.rmtree(root, ignore_errors=True)
    return 1 if failed else 0


if __name__ == "__main__":
    sys.exit(main())
