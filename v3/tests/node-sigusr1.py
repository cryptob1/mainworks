#!/usr/bin/env python3
"""Offline, disposable SIGUSR1 probe for the trusted V3 Node test launches.

See docs/testing.md#node-sigusr1-inspector-activation. It checks that
SIGUSR1 never starts the Node inspector in the node command of suites.json,
that the per-file child of ``node --test`` inherits --disable-sigusr1, that a
control without the flag does start the inspector (so the probe can see it),
that every suite helper or child started with process.execPath, the candidate
worker self-check and the documented gate and QA producer commands pass the
flag, that run-suites.py refuses a node command without the flag, with an
inspector flag or with a node that rejects the flag before any suite runs,
that the documented v3/tests/v3-candidate-gate.test.ts command really runs the
nested repository suite (real passes, no recursive-run skip),
that normal checks still pass and failures still propagate, and that every
process it started is gone. Each process runs in its own session in a
temporary directory with only PATH in its environment; the inspector only
ever binds loopback, so nothing leaves the host.
"""
import json
import os
import pathlib
import re
import shutil
import signal
import subprocess
import sys
import tempfile
import time

HERE = pathlib.Path(__file__).resolve().parent
RUNNER = HERE / "run-suites.py"
CONFIG = HERE / "suites.json"
WORKER = HERE.parent / "scripts" / "mw-candidate-worker"
ROOT = HERE.parent.parent
DOCS = [HERE.parent / "docs" / name for name in ("testing.md", "candidate-worker.md", "v3-candidate-gate.md", "remote.md", "qa.md")]
FLAG = "--disable-sigusr1"
BANNER = "Debugger listening"
ENV = {"PATH": os.environ.get("PATH", "/usr/bin:/bin")}
# A helper Node process a suite starts itself: process.execPath, [<first argument>, ...].
HELPER = re.compile(r"process\.execPath\s*,\s*\[\s*([^,\]\s]+)")
# Suites that start a Node helper themselves; each must be found and flagged. The candidate gate wrapper is
# checked at runtime by gate_suite_cases, not only by its text.
HELPER_SUITES = {"architecture-source.mjs", "archive-source.mjs"}
# A documented node invocation of the gate, its suite or a QA producer: the flags before the script.
GATE_RUN = re.compile(r"\bnode\s+([^`\n]*?)(?:scripts/v3-candidate-gate\.ts|tests/v3-candidate-gate\.test\.ts)")
QA_RUN = re.compile(r"\bnode\s+([^`\n]*?)/opt/\S*qa-(?:dashboard|interactive|interactive-wrapper)\.cjs")
# A QA producer executed through its own #!/usr/bin/node line, which passes no flag.
BARE_QA = re.compile(r"\bexec\s+/opt/\S*qa-(?:dashboard|interactive|interactive-wrapper)\.cjs")

results = []
procs = []

SIGNAL_SCRIPT = r"""
const fs = require('node:fs')
const inspector = require('node:inspector')
fs.writeFileSync(process.argv[2] + '.tmp', String(process.pid))
fs.renameSync(process.argv[2] + '.tmp', process.argv[2])
setTimeout(() => { process.stdout.write('url=' + String(inspector.url()) + '\n') }, 2500)
"""

CHILD_FIXTURE = r"""
import { test } from 'node:test'
import { renameSync, writeFileSync } from 'node:fs'
import inspector from 'node:inspector'

test('test child under the configured command', async () => {
  const out = process.env.PROBE_OUT
  writeFileSync(out + '.tmp', JSON.stringify({ pid: process.pid, execArgv: process.execArgv }))
  renameSync(out + '.tmp', out)
  await new Promise(resolve => setTimeout(resolve, 2500))
  writeFileSync(out + '.url', String(inspector.url()))
})
"""

PASS = "import { test } from 'node:test'\n\ntest('passes', () => {})\n"
FAIL = ("import assert from 'node:assert/strict'\nimport { test } from 'node:test'\n\n"
        "test('fails', () => { assert.equal(1, 2) })\n")
MARKER = "import {{ writeFileSync }} from 'node:fs'\nimport {{ test }} from 'node:test'\n\nwriteFileSync({}, 'ran')\ntest('marker', () => {{}})\n"


def check(ok, desc, detail=""):
    results.append(bool(ok))
    print(f"{'ok' if ok else 'not ok'} {len(results)} - {desc}", flush=True)
    if not ok and detail:
        for line in str(detail).strip().splitlines()[-12:]:
            print(f"# {line}", flush=True)


def spawn(argv, cwd, env=None):
    proc = subprocess.Popen(argv, cwd=cwd, env=env or ENV, stdout=subprocess.PIPE, stderr=subprocess.PIPE,
                            text=True, errors="replace", start_new_session=True)
    procs.append(proc)
    return proc


def kill(proc):
    try:
        os.killpg(proc.pid, signal.SIGKILL)
    except (ProcessLookupError, PermissionError):
        pass


def finish(proc, seconds):
    """Wait for a process; a hung one is killed and reported with exit None."""
    try:
        out, err = proc.communicate(timeout=seconds)
    except subprocess.TimeoutExpired:
        kill(proc)
        out, err = proc.communicate()
        return None, out or "", err or ""
    return proc.returncode, out or "", err or ""


def wait_for(path, seconds, proc):
    deadline = time.monotonic() + seconds
    while time.monotonic() < deadline:
        if path.exists():
            return True
        if proc.poll() is not None:
            return path.exists()
        time.sleep(0.05)
    return False


def group_alive(pgid):
    """Whether any live (non-zombie) process remains in a process group."""
    proc_dir = pathlib.Path("/proc")
    if not proc_dir.is_dir():
        try:
            os.killpg(pgid, 0)
        except ProcessLookupError:
            return False
        except PermissionError:
            pass
        return True
    for entry in proc_dir.iterdir():
        if not entry.name.isdigit():
            continue
        try:
            stat = (entry / "stat").read_text()
        except OSError:
            continue
        fields = stat[stat.rfind(")") + 2:].split()
        if len(fields) > 2 and fields[0] != "Z" and fields[2] == str(pgid):
            return True
    return False


def gone(pgid, seconds=10):
    deadline = time.monotonic() + seconds
    while group_alive(pgid) and time.monotonic() < deadline:
        time.sleep(0.05)
    return not group_alive(pgid)


def node_command():
    """The node framework command of the real suites.json, or None."""
    for framework in json.loads(CONFIG.read_text(encoding="utf-8"))["frameworks"]:
        argv = framework.get("command") or []
        if argv and pathlib.PurePosixPath(argv[0]).name in ("node", "nodejs"):
            return argv
    return None


def static_cases():
    """Node launches outside node --test: suite helpers, the worker self-check and documented commands."""
    found, bad = set(), []
    paths = [*HERE.glob("*.mjs"), *HERE.glob("*.test.ts"), HERE.parent / "scripts/qa-interactive-wrapper.cjs"]
    if (ROOT / "tests/v3-candidate-gate.test.ts").is_file():
        paths.append(ROOT / "tests/v3-candidate-gate.test.ts")
    for path in sorted(paths):
        for match in HELPER.finditer(path.read_text(encoding="utf-8")):
            found.add(path.name)
            if match.group(1).strip("'\"") != FLAG:
                bad.append(f"{path.name}: {match.group(0)}")
    check(HELPER_SUITES <= found and not bad,
          "every suite helper or child started with process.execPath passes --disable-sigusr1 first",
          "\n".join(bad) or f"found {sorted(found)}")
    worker = WORKER.read_text(encoding="utf-8")
    check(f'[node, "{FLAG}", "--import", "tsx", "scripts/v3-candidate-gate.ts"]' in worker,
          "the candidate worker self-check starts the gate with node --disable-sigusr1")
    flagged = 0
    unflagged = []
    for doc in DOCS:
        for number, line in enumerate(doc.read_text(encoding="utf-8").splitlines(), 1):
            for match in (*GATE_RUN.finditer(line), *QA_RUN.finditer(line)):
                if FLAG not in match.group(1).split():
                    unflagged.append(f"{doc.name}:{number}: {match.group(0)}")
                else:
                    flagged += 1
            unflagged.extend(f"{doc.name}:{number}: {match.group(0)}" for match in BARE_QA.finditer(line))
    check(flagged > 0 and not unflagged,
          "the documented gate, gate suite and QA producer commands start node with --disable-sigusr1",
          "\n".join(unflagged) or "no documented gate or QA producer commands matched")


def signal_cases(work, node):
    script = work / "signal.cjs"
    script.write_text(SIGNAL_SCRIPT, encoding="utf-8")

    def probe(tag, flags):
        ready = work / f"ready-{tag}"
        proc = spawn([node, *flags, str(script), str(ready)], work)
        if not wait_for(ready, 30, proc):
            kill(proc)
            rc, out, err = finish(proc, 10)
            return None, out, "the probe never became ready\n" + err, proc
        os.kill(int(ready.read_text()), signal.SIGUSR1)
        rc, out, err = finish(proc, 30)
        return rc, out, err, proc

    rc, out, err, proc = probe("disabled", [FLAG, "--inspect-port=0"])
    started = BANNER in err or "url=ws" in out
    survived = rc == 0 and "url=undefined" in out
    terminated = rc == -signal.SIGUSR1
    check(rc is not None and not started and (survived or terminated),
          "node --disable-sigusr1 starts no inspector on SIGUSR1", f"exit {rc}\n{out}\n{err}")
    check(gone(proc.pid), "the flagged probe process is gone")
    rc, out, err, proc = probe("control", ["--inspect-port=0"])
    check(rc == 0 and BANNER in err and "url=ws" in out,
          "control: without the flag the same SIGUSR1 starts the inspector, so the probe sees it",
          f"exit {rc}\n{out}\n{err}")
    check(gone(proc.pid), "the control probe process is gone")


def child_cases(work, command):
    fixture = work / "child-contract.mjs"
    fixture.write_text(CHILD_FIXTURE, encoding="utf-8")
    report = work / "child.json"
    url = work / "child.json.url"
    argv = [str(fixture) if part == "{path}" else part for part in command]
    proc = spawn(argv, work, dict(ENV, PROBE_OUT=str(report)))
    if not wait_for(report, 60, proc):
        kill(proc)
        rc, out, err = finish(proc, 10)
        check(False, "the configured node --test command starts its test child", f"exit {rc}\n{out}\n{err}")
        return
    info = json.loads(report.read_text(encoding="utf-8"))
    child = info.get("pid")
    check(isinstance(child, int) and child != proc.pid and FLAG in info.get("execArgv", []),
          "node --test runs the file in a child process that inherits --disable-sigusr1", json.dumps(info))
    os.kill(child, signal.SIGUSR1)
    rc, out, err = finish(proc, 120)
    seen = url.read_text(encoding="utf-8") if url.exists() else None
    started = BANNER in out + err or (seen is not None and seen != "undefined")
    survived = rc == 0 and seen == "undefined" and "ok 1" in out
    terminated = rc not in (0, None) and seen is None
    check(not started and (survived or terminated), "SIGUSR1 to the test child starts no inspector",
          f"exit {rc} url {seen}\n{out}\n{err}")
    check(gone(proc.pid), "the test runner and its test child are gone")


def runner_cases(work, node, command):
    def tree(name, framework_command, files):
        tests = work / name / "v3" / "tests"
        tests.mkdir(parents=True)
        shutil.copy2(RUNNER, tests / "run-suites.py")
        config = {"frameworks": [{"id": "node", "pattern": "^v3/tests/[^/]+\\.mjs$", "command": framework_command}]}
        (tests / "suites.json").write_text(json.dumps(config), encoding="utf-8")
        for file_name, body in files.items():
            (tests / file_name).write_text(body, encoding="utf-8")
        return tests / "run-suites.py"

    def run(script, env=ENV):
        proc = spawn([sys.executable, str(script)], script.parent, env)
        rc, out, err = finish(proc, 300)
        return rc, out, err, gone(proc.pid)

    rc, out, err, clean = run(tree("pass", command, {"pass.mjs": PASS}))
    check(rc == 0 and "PASSED node:v3/tests/pass.mjs cases=1" in out and clean,
          "run-suites passes a normal node suite under the configured command", f"exit {rc}\n{out}\n{err}")
    rc, out, err, clean = run(tree("fail", command, {"fail.mjs": FAIL}))
    check(rc == 1 and "FAIL node:v3/tests/fail.mjs" in err and clean,
          "run-suites still reports a failing node suite as exit 1", f"exit {rc}\n{out}\n{err}")
    refused = {
        "negated": [node, FLAG, "--no-disable-sigusr1", "--test", "--test-reporter=tap", "{path}"],
        "separator": [node, "--", FLAG, "--test", "--test-reporter=tap", "{path}"],
        "substitution": ["other", FLAG, "--test", "--test-reporter=tap", "{path}"],
        "missing": [node, "--test", "--test-reporter=tap", "{path}"],
        "after-path": [node, "--test", "--test-reporter=tap", "{path}", FLAG],
        "inspector": [node, FLAG, "--inspect-port=0", "--test", "--test-reporter=tap", "{path}"],
    }
    for name, framework_command in refused.items():
        marker = work / f"{name}-ran"
        files = {"marker.mjs": MARKER.format(json.dumps(str(marker)))}
        rc, out, err, clean = run(tree(name, framework_command, files))
        check(rc == 75 and "configuration fault" in err and not marker.exists() and clean,
              f"run-suites refuses a node command ({name}) with exit 75 before any suite runs",
              f"exit {rc}\n{out}\n{err}")
    fake = work / "old-node" / "node"
    fake.parent.mkdir()
    ran = work / "old-node-ran"
    fake.write_text(f"#!/bin/sh\ncase \" $* \" in *\" --test \"*) : > '{ran}' ;; esac\n"
                    f"if [ \"$1\" = {FLAG} ]; then echo 'node: bad option: {FLAG}' >&2; exit 9; fi\nexit 0\n",
                    encoding="utf-8")
    fake.chmod(0o755)
    rc, out, err, clean = run(tree("old-node", command, {"pass.mjs": PASS}),
                              {"PATH": str(fake.parent) + os.pathsep + ENV["PATH"]})
    check(rc == 75 and "bad option: " + FLAG in err and not ran.exists() and clean,
          "a node that rejects --disable-sigusr1 is a setup fault (75), never a run without the flag",
          f"exit {rc}\n{out}\n{err}")


def gate_suite_cases(work, node):
    """Run the documented gate suite command from v3/ and check that the nested repository suite really ran.

    A wrapper whose child inherits the outer node:test context prints "skipping running files" in that child and
    passes with no test. The fixed wrapper reports the nested counts as a diagnostic, which this case requires.
    """
    if not (ROOT / "node_modules" / "tsx" / "package.json").is_file():
        results.append(True)
        print(f"ok {len(results)} - the documented gate suite command runs the repository suite # SKIP tsx is not installed",
              flush=True)
        return
    home = work / "gate-home"
    home.mkdir()
    argv = [node, FLAG, "--import", "tsx", "--test", "tests/v3-candidate-gate.test.ts"]
    proc = spawn(argv, HERE.parent, dict(ENV, HOME=str(home)))
    rc, out, err = finish(proc, 960)
    text = out + err
    ran = re.search(r"repository candidate gate suite: pass ([1-9]\d*) fail 0\b", text)
    check(rc == 0 and ran is not None and "skipping running files" not in text,
          "the documented gate suite command (cd v3 && node --disable-sigusr1 --import tsx --test "
          "tests/v3-candidate-gate.test.ts) runs the nested repository suite with real passes",
          f"exit {rc}\n{out}\n{err}")
    check(gone(proc.pid), "the gate suite command and its test children are gone")


def main():
    command = node_command()
    if not command or "{path}" not in command:
        check(False, "suites.json declares a node framework naming {path}")
        print(f"1..{len(results)}")
        return 1
    node = command[0]
    if shutil.which(node, path=ENV["PATH"]) is None:
        print(f"1..0 # SKIP {node} is unavailable here")
        return 0
    check(FLAG in command[1:command.index("{path}")],
          "suites.json passes --disable-sigusr1 to node before {path}", json.dumps(command))
    static_cases()
    work = pathlib.Path(tempfile.mkdtemp(prefix="mw-sigusr1-", dir=os.environ.get("MW_SUITE_TMP") or None))
    cases = (("signal", lambda: signal_cases(work, node)), ("child", lambda: child_cases(work, command)),
             ("runner", lambda: runner_cases(work, node, command)), ("gate-suite", lambda: gate_suite_cases(work, node)))
    try:
        for name, case in cases:
            try:
                case()
            except Exception as why:  # a broken case is a failure, never a silent pass
                check(False, f"the {name} cases ran to the end", repr(why))
    finally:
        for proc in procs:
            if proc.poll() is None or group_alive(proc.pid):
                kill(proc)
            try:
                proc.wait(timeout=10)
            except subprocess.TimeoutExpired:
                pass
        check(all(gone(proc.pid, 5) for proc in procs), "every process the probe started is gone")
        shutil.rmtree(work, ignore_errors=True)
        check(not work.exists(), "the disposable directory is removed")
    print(f"1..{len(results)}")
    return 0 if all(results) else 1


if __name__ == "__main__":
    sys.exit(main())
