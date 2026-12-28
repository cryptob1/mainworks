#!/usr/bin/python3
"""Offline tests for scripts/launch-guard-example.py with the real interpreter.

Run: python3 tests/launch-adapter.py
Every case prints one TAP line, so tests/run-suites.py counts each executed
case instead of reporting the file as skipped.
"""
import json
import os
import runpy
import subprocess
import sys
import tempfile
import unittest
from datetime import datetime, timezone
from pathlib import Path

SCRIPTS = Path(__file__).resolve().parent.parent / "scripts"
GUARD = SCRIPTS / "launch-guard-example.py"
SNAPSHOT = SCRIPTS / "mw-account-snapshot"


class LaunchGuard(unittest.TestCase):
    def setUp(self):
        self.dir = Path(tempfile.mkdtemp())
        self.code = self.dir / "launch-code"
        self.status = self.dir / "status.json"

    def run_guard(self, record=None, alias="review-a", raw=None, code_file=True, extra=None):
        env = {k: v for k, v in os.environ.items() if not k.startswith("MW_")}
        env["MW_ACCOUNT"] = alias
        env["MW_ACCOUNT_STATUS"] = str(self.status)
        if code_file:
            env["MW_LAUNCH_CODE"] = str(self.code)
        env.update(extra or {})
        if raw is not None:
            self.status.write_text(raw)
        elif record is not None:
            self.status.write_text(json.dumps({"review-a": record}))
        result = subprocess.run([sys.executable, "-I", str(GUARD)], env=env,
                                capture_output=True, text=True, timeout=30)
        code = self.code.read_text() if self.code.exists() else None
        return result.returncode, code, result.stdout + result.stderr

    def bindings(self, binary):
        """The operator's runtime bindings file, shared by the probe and the guard."""
        path = self.dir / "runtimes.json"
        path.write_text(json.dumps({"review-a": str(binary)}))
        return path

    def probe(self, path):
        """The registry state the trusted probe publishes from the same bindings."""
        module = runpy.run_path(str(SNAPSHOT))
        now = datetime.now(timezone.utc)
        row = dict(name="review-a", host="here", roles=[dict(role="reviewer")], held=[], eligible=True,
                   loggedIn=True, quota="available", maxSessions=1, liveSessions=[], observedAt=now.isoformat())
        return module["snapshot"]([row], now, module["load_runtimes"](path))["review-a"]["state"]

    def test_healthy_account_reaches_main(self):
        status, code, out = self.run_guard({"state": "available", "signin_required": False, "quota_exceeded": False})
        self.assertEqual((status, code), (0, None), out)
        self.assertIn("launching as review-a", out)

    def test_newly_unavailable_records_availability(self):
        self.assertEqual(self.run_guard({"state": "paused"})[:2], (75, "availability"))

    def test_explicit_signin_and_quota(self):
        self.assertEqual(self.run_guard({"state": "available", "signin_required": True})[:2], (75, "signin"))
        self.code.unlink()
        self.assertEqual(self.run_guard({"state": "exhausted", "quota_exceeded": True})[:2], (75, "quota"))

    def test_missing_fields_prove_nothing(self):
        self.assertEqual(self.run_guard({"state": "available"})[:2], (0, None))

    def test_no_evidence_stays_unknown(self):
        for raw in ("{not json", json.dumps({"someone-else": {"state": "paused"}}), "[]"):
            self.assertEqual(self.run_guard(raw=raw)[:2], (75, None), raw)
        self.status.unlink()
        self.assertEqual(self.run_guard()[:2], (75, None))

    def test_without_code_file_still_exits_75(self):
        self.assertEqual(self.run_guard({"state": "paused"}, code_file=False)[:2], (75, None))

    def test_missing_runtime_records_runtime_missing(self):
        missing = str(self.dir / "absent" / "agent")
        status, code, out = self.run_guard({"state": "available"}, extra={"MW_RUNTIME_BINARY": missing})
        self.assertEqual((status, code), (75, "runtime_missing"), out)
        self.assertNotIn(missing, out)

    def test_present_runtime_reaches_main(self):
        result = self.run_guard({"state": "available"}, extra={"MW_RUNTIME_BINARY": sys.executable})
        self.assertEqual(result[:2], (0, None), result[2])

    def test_absent_configured_runtime_with_healthy_login(self):
        path = self.bindings(self.dir / "absent" / "agent")
        self.assertEqual(self.probe(path), "runtime_missing")
        status, code, out = self.run_guard({"state": "available"}, extra={"MW_RUNTIME_BINDINGS": str(path)})
        self.assertEqual((status, code), (75, "runtime_missing"), out)
        self.assertNotIn("absent", out)

    def test_runtime_present_at_probe_absent_at_launch(self):
        agent = self.dir / "agent"
        agent.write_text("#!/bin/sh\n")
        agent.chmod(0o755)
        path = self.bindings(agent)
        extra = {"MW_RUNTIME_BINDINGS": str(path)}
        self.assertEqual(self.probe(path), "available")
        self.assertEqual(self.run_guard({"state": "available"}, extra=extra)[:2], (0, None))
        agent.unlink()
        self.assertEqual(self.run_guard({"state": "available"}, extra=extra)[:2], (75, "runtime_missing"))
        # The next probe of the same binding suppresses new assignments.
        self.assertEqual(self.probe(path), "runtime_missing")

    def test_unproven_runtime_stays_unknown(self):
        plain = self.dir / "plain"
        plain.write_text("")
        for binding in (plain, "relative/agent"):
            path = self.bindings(binding)
            extra = {"MW_RUNTIME_BINDINGS": str(path)}
            self.assertEqual(self.run_guard({"state": "available"}, extra=extra)[:2], (75, None), binding)
            self.assertEqual(self.probe(path), "unavailable")
        broken = self.dir / "broken.json"
        broken.write_text("{not json")
        extra = {"MW_RUNTIME_BINDINGS": str(broken)}
        self.assertEqual(self.run_guard({"state": "available"}, extra=extra)[:2], (75, None))

    def test_output_never_leaks_status(self):
        status, code, out = self.run_guard({"state": "paused", "token": "secret-value"})
        self.assertEqual(code, "availability")
        self.assertNotIn("secret-value", out)

    def test_no_traceback_line_inference(self):
        source = GUARD.read_text()
        for marker in ("f_back", "f_lineno", "tb_lineno", "tb_frame", "traceback"):
            self.assertNotIn(marker, source)


def main():
    """Run every case and print one TAP line each for tests/run-suites.py."""
    tests = list(unittest.defaultTestLoader.loadTestsFromTestCase(LaunchGuard))
    result = unittest.TextTestRunner(stream=sys.stderr, verbosity=2).run(unittest.TestSuite(tests))
    failed = {test.id() for test, _ in result.failures + result.errors}
    skipped = {test.id() for test, _ in result.skipped}
    for n, test in enumerate(tests, 1):
        name = test.id().rsplit(".", 1)[-1]
        if test.id() in failed:
            print(f"not ok {n} - {name}")
        elif test.id() in skipped:
            print(f"ok {n} - {name} # SKIP")
        else:
            print(f"ok {n} - {name}")
    return 0 if result.wasSuccessful() else 1


if __name__ == "__main__":
    sys.exit(main())
