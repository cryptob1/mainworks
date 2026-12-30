"""Regression checks for parallel execution and failure propagation in tests/auto-upgrade.py.

Runs offline in a disposable copy of scripts/auto-upgrade and tests/auto-upgrade.py
with fake tools and local loopback servers.
"""
import importlib.util
import json
import os
import shutil
import subprocess
import sys
import tempfile
from pathlib import Path

TESTS_DIR = Path(__file__).resolve().parent
V3_DIR = TESTS_DIR.parent
SRC_TEST = TESTS_DIR / "auto-upgrade.py"
SRC_SCRIPT = V3_DIR / "scripts" / "auto-upgrade"
PY = sys.executable

HARNESS = """
def _install_test_harness():
    trace_dir = os.environ.get("TEST_TRACE_DIR")
    fail_group = os.environ.get("TEST_FAIL_GROUP")
    cpus_override = os.environ.get("TEST_CPUS")
    if cpus_override:
        globals()["available_cpus"] = lambda: int(cpus_override)

    def _record(group, server):
        if trace_dir:
            (Path(trace_dir) / f"{group}.json").write_text(
                json.dumps({"group": group, "pid": os.getpid(), "port": server.server_address[1]}),
                encoding="utf-8",
            )

    def _fast_upgrades(server):
        _record("upgrades", server)
        if fail_group == "upgrades":
            raise AssertionError("injected failure in upgrades")
        r = attempt(server, "3.1.79-dev", "3.1.80-dev")
        expect(r.code == 0 and "upgraded 3.1.79-dev" in r.out and len(upgrades(r)) == 1, "fast upgrade", r)

    def _fast_checks(server):
        _record("checks", server)
        if fail_group == "checks":
            raise AssertionError("injected failure in checks")
        r = attempt(server, "3.1.80-dev", "3.1.80-dev")
        expect(r.code == 0 and "up to date" in r.out and not upgrades(r), "fast refusal", r)
        r = attempt(server, hold_lock=True)
        expect(r.code == 0 and "deferred" in r.out and not r.log, "fast lock", r)

    GROUPS["upgrades"] = _fast_upgrades
    GROUPS["checks"] = _fast_checks


if __name__ == "__main__":
    _install_test_harness()
    main()
"""


def check(condition, message):
    if not condition:
        raise AssertionError(message)


def load_module():
    spec = importlib.util.spec_from_file_location("auto_upgrade_test", SRC_TEST)
    mod = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(mod)
    return mod


def make_disposable_copy(root):
    scripts_dir = root / "scripts"
    tests_dir = root / "tests"
    scripts_dir.mkdir(mode=0o700)
    tests_dir.mkdir(mode=0o700)
    shutil.copy2(SRC_SCRIPT, scripts_dir / "auto-upgrade")
    source = SRC_TEST.read_text(encoding="utf-8")
    marker = 'if __name__ == "__main__":\n    main()\n'
    check(source.endswith(marker), "unexpected entrypoint in auto-upgrade.py")
    patched = source[: -len(marker)] + HARNESS.lstrip("\n")
    copy_path = tests_dir / "auto-upgrade.py"
    copy_path.write_text(patched, encoding="utf-8")
    return copy_path


def run_copy(copy_path, trace_dir, cpus, fail_group=None):
    env = dict(os.environ, TEST_TRACE_DIR=str(trace_dir), TEST_CPUS=str(cpus))
    env.pop("TEST_FAIL_GROUP", None)
    if fail_group is not None:
        env["TEST_FAIL_GROUP"] = fail_group
    return subprocess.run(
        [PY, str(copy_path)],
        cwd=copy_path.parent.parent,
        env=env,
        capture_output=True,
        text=True,
        timeout=60,
    )


def main():
    mod = load_module()
    check(not hasattr(mod, "current"), "shared mutable current state must be removed")
    check(list(mod.GROUPS) == ["upgrades", "checks"], f"unexpected groups: {list(mod.GROUPS)}")
    check(mod.available_cpus() >= 1, "available_cpus must be at least 1")

    with tempfile.TemporaryDirectory(prefix="mw-auto-upgrade-parallel-") as tmp:
        root = Path(tmp)
        copy_path = make_disposable_copy(root)

        trace = root / "trace-parallel"
        trace.mkdir(mode=0o700)
        res = run_copy(copy_path, trace, cpus=4)
        check(res.returncode == 0, f"parallel run failed: {res.stdout}\n{res.stderr}")
        check("auto-upgrade checks passed" in res.stdout, res.stdout)
        check("ok 1 - auto-upgrade checks ran to completion" in res.stdout, res.stdout)
        check("workers=2" in res.stdout, res.stdout)
        up = json.loads((trace / "upgrades.json").read_text(encoding="utf-8"))
        ch = json.loads((trace / "checks.json").read_text(encoding="utf-8"))
        check(up["pid"] != ch["pid"], f"expected two worker processes: {up} vs {ch}")
        check(up["port"] != ch["port"], f"expected separate loopback servers: {up} vs {ch}")
        print("ok 1 - auto-upgrade parallel mode uses two isolated workers and servers", flush=True)

        trace = root / "trace-serial"
        trace.mkdir(mode=0o700)
        res = run_copy(copy_path, trace, cpus=1)
        check(res.returncode == 0, f"serial run failed: {res.stdout}\n{res.stderr}")
        check("auto-upgrade checks passed" in res.stdout, res.stdout)
        check("ok 1 - auto-upgrade checks ran to completion" in res.stdout, res.stdout)
        check("workers=1" in res.stdout, res.stdout)
        up = json.loads((trace / "upgrades.json").read_text(encoding="utf-8"))
        ch = json.loads((trace / "checks.json").read_text(encoding="utf-8"))
        check(up["pid"] == ch["pid"], f"expected single process on 1 CPU: {up} vs {ch}")
        print("ok 2 - auto-upgrade single-CPU mode runs both groups serially in-process", flush=True)

        trace = root / "trace-fail-upgrades"
        trace.mkdir(mode=0o700)
        res = run_copy(copy_path, trace, cpus=4, fail_group="upgrades")
        check(res.returncode != 0, f"expected failure for upgrades group: {res.stdout}\n{res.stderr}")
        check("auto-upgrade checks passed" not in res.stdout, res.stdout)
        check("auto-upgrade checks passed" not in res.stderr, res.stderr)
        check("ok 1" not in res.stdout, res.stdout)
        check("injected failure in upgrades" in res.stderr, res.stderr)
        check("auto-upgrade group upgrades failed" in res.stderr, res.stderr)
        print("ok 3 - auto-upgrade propagates failure from upgrades group without success or TAP line", flush=True)

        trace = root / "trace-fail-checks"
        trace.mkdir(mode=0o700)
        res = run_copy(copy_path, trace, cpus=4, fail_group="checks")
        check(res.returncode != 0, f"expected failure for checks group: {res.stdout}\n{res.stderr}")
        check("auto-upgrade checks passed" not in res.stdout, res.stdout)
        check("auto-upgrade checks passed" not in res.stderr, res.stderr)
        check("ok 1" not in res.stdout, res.stdout)
        check("injected failure in checks" in res.stderr, res.stderr)
        check("auto-upgrade group checks failed" in res.stderr, res.stderr)
        print("ok 4 - auto-upgrade propagates failure from checks group without success or TAP line", flush=True)

        trace = root / "trace-fail-serial"
        trace.mkdir(mode=0o700)
        res = run_copy(copy_path, trace, cpus=1, fail_group="checks")
        check(res.returncode != 0, f"expected failure in serial mode: {res.stdout}\n{res.stderr}")
        check("auto-upgrade checks passed" not in res.stdout, res.stdout)
        check("auto-upgrade checks passed" not in res.stderr, res.stderr)
        check("ok 1" not in res.stdout, res.stdout)
        check("injected failure in checks" in res.stderr, res.stderr)
        print("ok 5 - auto-upgrade single-CPU mode propagates failure without success or TAP line", flush=True)


if __name__ == "__main__":
    main()
