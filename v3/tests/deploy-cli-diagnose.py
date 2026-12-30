"""Offline checks for scripts/deploy-cli-diagnose and unchanged #6070 outcomes.

Run with python3 tests/deploy-cli-diagnose.py from v3/ on Linux. No real
provider, network endpoint, or credential is contacted. Verifies bounded
private diagnostics on synthetic secret-bearing, oversized, multiline,
malformed, unknown, and recognized CLI stderr, and confirms #6070 outcomes
with scripts/release-observe against a loopback stub.
"""
import http.server
import json
import os
import stat
import subprocess
import sys
import tempfile
import threading
import time
from pathlib import Path

SCRIPTS = Path(__file__).resolve().parents[1] / "scripts"
DIAG = SCRIPTS / "deploy-cli-diagnose"
OBSERVE = SCRIPTS / "release-observe"
REV = "a" * 40
OTHER = "b" * 40
TARGET = "ohuck-staging"
MAX_LINE = 512
REQUIRED_KEYS = {"ts", "target", "revision", "exit", "elapsed_ms", "reason", "observed"}


def run_diag(args, env_extra=None, stdin_bytes=None, timeout=30):
    env = {"PATH": "/usr/bin:/bin", "MW_REVISION": REV}
    if env_extra:
        env.update(env_extra)
    return subprocess.run(
        [sys.executable, "-I", str(DIAG), *args],
        input=stdin_bytes,
        env=env,
        capture_output=True,
        timeout=timeout,
    )


def read_records(log_path):
    raw = log_path.read_bytes()
    lines = raw.splitlines()
    records = []
    for line in lines:
        if len(line) > MAX_LINE:
            raise AssertionError(f"log line exceeds {MAX_LINE} bytes: {len(line)}")
        text = line.decode("ascii")
        rec = json.loads(text)
        if set(rec.keys()) != REQUIRED_KEYS:
            raise AssertionError(f"unexpected record keys: {rec.keys()}")
        records.append(rec)
    return records


def assert_no_leaks(done, log_path, secrets):
    haystacks = [done.stdout, done.stderr]
    if log_path and log_path.exists():
        haystacks.append(log_path.read_bytes())
    for secret in secrets:
        needle = secret.encode("utf-8") if isinstance(secret, str) else secret
        for blob in haystacks:
            if needle in blob:
                raise AssertionError(f"leaked secret {secret!r}")


def make_fake_deploy(base, name="fake-railway", script=None):
    path = base / name
    if script is None:
        script = (
            f"#!{sys.executable}\n"
            "import os, sys\n"
            "src = os.environ.get('FAKE_ERR_FILE')\n"
            "if src:\n"
            "    with open(src, 'rb') as f:\n"
            "        sys.stderr.buffer.write(f.read())\n"
            "    sys.stderr.buffer.flush()\n"
            "out = os.environ.get('FAKE_OUT_TEXT', '')\n"
            "if out:\n"
            "    sys.stdout.write(out)\n"
            "    sys.stdout.flush()\n"
            "sys.exit(int(os.environ.get('FAKE_EXIT', '1')))\n"
        )
    path.write_text(script, encoding="utf-8")
    path.chmod(0o700)
    return path


def test_recognized_reasons():
    cases = [
        ("auth_required", b"Error: HTTP 401 Unauthorized - invalid token\n"),
        ("rate_limited", b"Error: 429 Too Many Requests (rate limit exceeded)\n"),
        ("timeout", b"request failed: context deadline exceeded\n"),
        ("dns_error", b"fetch failed: getaddrinfo ENOTFOUND backboard.railway.app\n"),
        ("tls_error", b"Error: TLS handshake failed: x509 certificate verify failed\n"),
        ("network_error", b"Error: read tcp: connection reset by peer\n"),
        ("upstream_unavailable", b"Error: 503 Service Unavailable\n"),
        ("deploy_in_progress", b"Error: deployment already in progress\n"),
        ("upload_failed", b"Error: failed to upload build archive\n"),
        ("build_failed", b"Error: image build failed at step 3\n"),
        ("target_not_found", b"Error: service not found in project\n"),
        ("cli_usage", b"error: unknown flag --ci-typo\n"),
    ]
    with tempfile.TemporaryDirectory(prefix="mw-diag-reasons-") as tmp:
        base = Path(tmp)
        cli = make_fake_deploy(base)
        log = base / "diag.jsonl"
        for expected, payload in cases:
            err_file = base / f"{expected}.err"
            err_file.write_bytes(payload)
            done = run_diag(
                ["run", "--out", str(log), "--target", TARGET, "--revision", REV, "--", str(cli), "up", "--ci"],
                env_extra={"FAKE_ERR_FILE": str(err_file), "FAKE_EXIT": "1"},
            )
            if done.returncode != 75:
                raise AssertionError(f"{expected}: got exit {done.returncode}, want 75")
            if len(done.stderr) > MAX_LINE or done.stdout:
                raise AssertionError(f"{expected}: unbounded or unexpected output")
        records = read_records(log)
        if len(records) != len(cases):
            raise AssertionError(f"got {len(records)} records, want {len(cases)}")
        for (expected, _), rec in zip(cases, records):
            if rec["reason"] != expected or rec["target"] != TARGET or rec["revision"] != REV:
                raise AssertionError(f"record mismatch for {expected}: {rec}")
            if rec["exit"] != 1 or rec["observed"] != "unavailable" or rec["elapsed_ms"] < 0:
                raise AssertionError(f"metadata mismatch for {expected}: {rec}")


def test_secret_redaction():
    secrets = [
        "rw_live_supersecret_token_999",
        "Bearer eyJhbGciOiJIUzI1NiJ9.secretpayload",
        "alice@customer-tenant.example",
        "cust_private_order_4242",
        "argv-secret-flag-777",
        "env-secret-token-888",
        "stdout-secret-account-555",
    ]
    with tempfile.TemporaryDirectory(prefix="mw-diag-secrets-") as tmp:
        base = Path(tmp)
        cli = make_fake_deploy(base)
        log = base / "diag.jsonl"
        err_recognized = base / "recognized.err"
        err_recognized.write_text(
            f"RAILWAY_TOKEN={secrets[0]} Authorization: {secrets[1]}\n"
            f"account={secrets[2]} customer={secrets[3]}\n"
            "HTTP 429 Too Many Requests\n",
            encoding="utf-8",
        )
        err_unknown = base / "unknown.err"
        err_unknown.write_text(
            f"unexpected error for {secrets[2]} token={secrets[0]} order={secrets[3]}\n",
            encoding="utf-8",
        )
        for err_file, want_reason in ((err_recognized, "rate_limited"), (err_unknown, "unknown")):
            done = run_diag(
                ["run", "--out", str(log), "--target", TARGET, "--revision", REV, "--",
                 str(cli), "up", "--ci", f"--token={secrets[4]}"],
                env_extra={
                    "FAKE_ERR_FILE": str(err_file),
                    "FAKE_OUT_TEXT": f"leaked {secrets[6]}\n",
                    "FAKE_EXIT": "1",
                    "RAILWAY_TOKEN": secrets[5],
                },
            )
            if done.returncode != 75:
                raise AssertionError(f"secret case {want_reason}: exit {done.returncode}")
            assert_no_leaks(done, log, secrets)
        records = read_records(log)
        if [r["reason"] for r in records] != ["rate_limited", "unknown"]:
            raise AssertionError(f"unexpected reasons: {records}")


def test_oversized_flood():
    with tempfile.TemporaryDirectory(prefix="mw-diag-flood-") as tmp:
        base = Path(tmp)
        flood_cli = make_fake_deploy(
            base,
            name="flood-railway",
            script=(
                f"#!{sys.executable}\n"
                "import sys\n"
                "chunk = b'FLOOD_SECRET_LINE_XYZ ' * 512 + b'\\n'\n"
                "for _ in range(256):\n"
                "    sys.stderr.buffer.write(chunk)\n"
                "sys.stderr.buffer.flush()\n"
                "sys.exit(1)\n"
            ),
        )
        log = base / "diag.jsonl"
        started = time.monotonic()
        done = run_diag(
            ["run", "--out", str(log), "--target", TARGET, "--revision", REV, "--timeout", "10", "--", str(flood_cli)]
        )
        elapsed = time.monotonic() - started
        if done.returncode != 75 or elapsed > 8:
            raise AssertionError(f"flood: exit={done.returncode} elapsed={elapsed:.2f}s")
        assert_no_leaks(done, log, ["FLOOD_SECRET_LINE_XYZ"])
        if len(done.stderr) > MAX_LINE:
            raise AssertionError(f"flood stderr too large: {len(done.stderr)}")
        records = read_records(log)
        if len(records) != 1 or records[0]["reason"] != "unknown":
            raise AssertionError(f"flood record mismatch: {records}")


def test_multiline_and_malformed():
    with tempfile.TemporaryDirectory(prefix="mw-diag-multi-") as tmp:
        base = Path(tmp)
        cli = make_fake_deploy(base)
        log = base / "diag.jsonl"
        multiline = base / "multi.err"
        multiline.write_bytes(
            b"\x1b[31mError deploying secret-tenant-alpha\x1b[0m\r\n"
            + b"  at step 1\r\n" * 10
            + b"\x1b[1mcaused by: Connection Reset by peer\x1b[0m\n"
        )
        malformed = base / "malformed.err"
        malformed.write_bytes(b'\xff\xfe\x00\x80\x81{"error": "\xff\x01\x02')
        for err_file, want in ((multiline, "network_error"), (malformed, "unknown")):
            done = run_diag(
                ["run", "--out", str(log), "--target", TARGET, "--revision", REV, "--", str(cli)],
                env_extra={"FAKE_ERR_FILE": str(err_file), "FAKE_EXIT": "1"},
            )
            if done.returncode != 75:
                raise AssertionError(f"case {want}: exit {done.returncode}")
            assert_no_leaks(done, log, ["secret-tenant-alpha", "\x1b"])
        records = read_records(log)
        if [r["reason"] for r in records] != ["network_error", "unknown"]:
            raise AssertionError(f"multiline/malformed mismatch: {records}")


def test_timeout_and_zero_exit():
    with tempfile.TemporaryDirectory(prefix="mw-diag-time-") as tmp:
        base = Path(tmp)
        slow_cli = make_fake_deploy(
            base,
            name="slow-railway",
            script=f"#!{sys.executable}\nimport time\ntime.sleep(10)\n",
        )
        ok_cli = make_fake_deploy(base, name="ok-railway")
        log = base / "diag.jsonl"
        started = time.monotonic()
        done = run_diag(
            ["run", "--out", str(log), "--target", TARGET, "--revision", REV, "--timeout", "0.4", "--", str(slow_cli)]
        )
        elapsed = time.monotonic() - started
        if done.returncode != 75 or elapsed > 5:
            raise AssertionError(f"timeout: exit={done.returncode} elapsed={elapsed:.2f}s")
        records = read_records(log)
        if len(records) != 1 or records[0]["reason"] != "timeout" or records[0]["exit"] != 124:
            raise AssertionError(f"timeout record mismatch: {records}")
        ok_done = run_diag(
            ["run", "--out", str(log), "--target", TARGET, "--revision", REV, "--", str(ok_cli)],
            env_extra={"FAKE_EXIT": "0", "FAKE_OUT_TEXT": "secret-stdout-ok\n"},
        )
        if ok_done.returncode != 0 or ok_done.stdout or ok_done.stderr:
            raise AssertionError(f"zero exit mismatch: rc={ok_done.returncode}")
        if len(read_records(log)) != 1:
            raise AssertionError("zero exit must not append a failure diagnostic record")
        # Default timeout is 0 (no wrapper cap) so existing deploy budgets are not shortened.
        if "DEFAULT_TIMEOUT_SECONDS = 0.0" not in DIAG.read_text(encoding="utf-8"):
            raise AssertionError("run mode default timeout must be 0.0 (disabled)")
        no_cap_ok = run_diag(
            ["run", "--out", str(log), "--target", TARGET, "--revision", REV, "--timeout", "0", "--", str(ok_cli)],
            env_extra={"FAKE_EXIT": "0"},
        )
        if no_cap_ok.returncode != 0 or no_cap_ok.stdout or no_cap_ok.stderr:
            raise AssertionError(f"--timeout 0 zero exit mismatch: rc={no_cap_ok.returncode}")
        no_cap_fail = run_diag(
            ["run", "--out", str(log), "--target", TARGET, "--revision", REV, "--timeout", "0", "--", str(ok_cli)],
            env_extra={"FAKE_EXIT": "1"},
        )
        if no_cap_fail.returncode != 75:
            raise AssertionError(f"--timeout 0 nonzero exit mismatch: rc={no_cap_fail.returncode}")
        if len(read_records(log)) != 2:
            raise AssertionError("--timeout 0 nonzero exit must append a diagnostic record")


def test_record_mode_and_file_safety():
    with tempfile.TemporaryDirectory(prefix="mw-diag-rec-") as tmp:
        base = Path(tmp)
        log = base / "private.jsonl"
        err_file = base / "err.txt"
        err_file.write_bytes(b"502 Bad Gateway token=secret-rec-1\n")
        cases = [
            ("0", "passed", TARGET, REV, TARGET, REV),
            ("1", "failed", TARGET, REV, TARGET, REV),
            ("75", "inconclusive", TARGET, REV, TARGET, REV),
            ("", "unavailable", "bad target\nsecret", "not-a-sha", "unknown", "unknown"),
            ("untrusted-customer-state", "unavailable", TARGET, REV, TARGET, REV),
        ]
        for obs_in, obs_want, tgt_in, rev_in, tgt_want, rev_want in cases:
            args = [
                "record", "--out", str(log), "--target", tgt_in, "--revision", rev_in,
                "--exit", "1", "--elapsed-ms", "3512", "--stderr-file", str(err_file),
            ]
            if obs_in:
                args += ["--observed", obs_in]
            done = run_diag(args)
            if done.returncode != 0:
                raise AssertionError(f"record mode failed: {done.returncode} {done.stderr}")
            assert_no_leaks(done, log, ["secret-rec-1", "bad target", "untrusted-customer-state"])
        mode = stat.S_IMODE(log.stat().st_mode)
        if mode != 0o600:
            raise AssertionError(f"private log mode {oct(mode)}, want 0o600")
        records = read_records(log)
        for (_, obs_want, _, _, tgt_want, rev_want), rec in zip(cases, records):
            if rec["observed"] != obs_want or rec["target"] != tgt_want or rec["revision"] != rev_want:
                raise AssertionError(f"record sanitize mismatch: {rec}")
            if rec["reason"] != "upstream_unavailable" or rec["elapsed_ms"] != 3512:
                raise AssertionError(f"record value mismatch: {rec}")
        # Stdin mode also classifies bounded input without leaks.
        stdin_log = base / "stdin.jsonl"
        done = run_diag(
            ["record", "--out", str(stdin_log), "--target", TARGET, "--revision", REV,
             "--exit", "1", "--elapsed-ms", "3400"],
            stdin_bytes=b"Error: project not found secret-stdin-9\n",
        )
        if done.returncode != 0 or read_records(stdin_log)[0]["reason"] != "target_not_found":
            raise AssertionError("stdin record mode failed")
        assert_no_leaks(done, stdin_log, ["secret-stdin-9"])
        # Symlink target must be refused (O_NOFOLLOW).
        victim = base / "victim.txt"
        victim.write_text("untouched", encoding="utf-8")
        link = base / "link.jsonl"
        link.symlink_to(victim)
        sym_done = run_diag(
            ["record", "--out", str(link), "--target", TARGET, "--revision", REV, "--exit", "1"],
            stdin_bytes=b"Error: 503 Service Unavailable\n",
        )
        if sym_done.returncode == 0 or victim.read_text(encoding="utf-8") != "untouched":
            raise AssertionError("symlink log target was not refused")


class ObserveStub(http.server.BaseHTTPRequestHandler):
    routes = {}

    def do_GET(self):
        reply = self.routes.get(self.path)
        if not reply:
            self.send_error(404)
            return
        body = reply.get("body", b"")
        self.send_response(reply.get("status", 200))
        for k, v in reply.get("headers", {}).items():
            self.send_header(k, v)
        self.send_header("Content-Length", str(len(body)))
        self.end_headers()
        self.wfile.write(body)

    def log_message(self, *args):
        pass


def run_observe(base, port, routes):
    ObserveStub.routes = routes
    receipt = base / "observed"
    if receipt.exists():
        receipt.unlink()
    cfg = base / "observe.json"
    cfg.write_text(json.dumps({
        "base_url": f"http://127.0.0.1:{port}",
        "seconds": 1,
        "limit": 4096,
        "version": {"path": "/api/version", "field": "revision", "cache_control": "no-store"},
        "health": {"path": "/api/health", "field": "ok"},
    }), encoding="utf-8")
    env = {"PATH": "/usr/bin:/bin", "HOME": str(base), "MW_REVISION": REV, "MW_OBSERVED_REVISION": str(receipt)}
    done = subprocess.run(
        [sys.executable, "-I", str(OBSERVE), str(cfg)],
        env=env,
        capture_output=True,
        text=True,
        timeout=30,
    )
    return done.returncode, receipt.read_text(encoding="utf-8") if receipt.exists() else None


def test_unchanged_6070_outcomes():
    server = http.server.ThreadingHTTPServer(("127.0.0.1", 0), ObserveStub)
    threading.Thread(target=server.serve_forever, daemon=True).start()
    port = server.server_address[1]
    healthy_routes = {
        "/api/version": {"body": json.dumps({"revision": REV}).encode(), "headers": {"Cache-Control": "no-store"}},
        "/api/health": {"body": b'{"ok": true}'},
    }
    try:
        with tempfile.TemporaryDirectory(prefix="mw-diag-6070-") as tmp:
            base = Path(tmp)
            cli = make_fake_deploy(base)
            log = base / "diag.jsonl"
            err_file = base / "deploy.err"
            err_file.write_bytes(b"503 Service Unavailable RAILWAY_TOKEN=secret-6070\n")
            # 1. Nonzero deploy CLI exit remains inconclusive (75) even when the
            # candidate is already served and healthy; observed state is recorded.
            deploy = run_diag(
                ["run", "--out", str(log), "--target", TARGET, "--revision", REV, "--", str(cli), "up", "--ci"],
                env_extra={"FAKE_ERR_FILE": str(err_file), "FAKE_EXIT": "1"},
            )
            if deploy.returncode != 75:
                raise AssertionError(f"nonzero deploy must stay 75, got {deploy.returncode}")
            obs_rc, obs_receipt = run_observe(base, port, healthy_routes)
            if obs_rc != 0 or obs_receipt != REV + "\n":
                raise AssertionError(f"healthy observe failed: {obs_rc} {obs_receipt!r}")
            rec_done = run_diag([
                "record", "--out", str(log), "--target", TARGET, "--revision", REV,
                "--exit", "1", "--elapsed-ms", "3500", "--observed", str(obs_rc),
                "--stderr-file", str(err_file),
            ])
            if rec_done.returncode != 0:
                raise AssertionError("record with observed state failed")
            assert_no_leaks(deploy, log, ["secret-6070"])
            records = read_records(log)
            if records[-1]["reason"] != "upstream_unavailable" or records[-1]["observed"] != "passed":
                raise AssertionError(f"unexpected observed diagnostic record: {records[-1]}")
            # 2. Deploy exit 0 still requires verified revision and health before success.
            ok_deploy = run_diag(
                ["run", "--out", str(log), "--target", TARGET, "--revision", REV, "--", str(cli), "up", "--ci"],
                env_extra={"FAKE_EXIT": "0"},
            )
            if ok_deploy.returncode != 0:
                raise AssertionError(f"zero deploy failed: {ok_deploy.returncode}")
            rc, receipt = run_observe(base, port, healthy_routes)
            if rc != 0 or receipt != REV + "\n":
                raise AssertionError(f"verified healthy release must pass: {rc} {receipt!r}")
            # 3. Wrong revision remains a real failure (1) with no receipt.
            rc, receipt = run_observe(base, port, {
                "/api/version": {"body": json.dumps({"revision": OTHER}).encode(), "headers": {"Cache-Control": "no-store"}},
                "/api/health": {"body": b'{"ok": true}'},
            })
            if rc != 1 or receipt is not None:
                raise AssertionError(f"wrong revision must exit 1: {rc} {receipt!r}")
            # 4. Explicit unhealthy remains a real failure (1) with no receipt.
            rc, receipt = run_observe(base, port, {
                "/api/version": {"body": json.dumps({"revision": REV}).encode(), "headers": {"Cache-Control": "no-store"}},
                "/api/health": {"body": b'{"ok": false}'},
            })
            if rc != 1 or receipt is not None:
                raise AssertionError(f"explicit unhealthy must exit 1: {rc} {receipt!r}")
            # 5. Unreadable 503 remains inconclusive (75) with no receipt.
            rc, receipt = run_observe(base, port, {
                "/api/version": {"status": 503},
                "/api/health": {"status": 503},
            })
            if rc != 75 or receipt is not None:
                raise AssertionError(f"503 without verdict must exit 75: {rc} {receipt!r}")
    finally:
        server.shutdown()


def test_record_wrapper_preserves_75():
    rollout_doc = Path(__file__).resolve().parents[1] / "docs" / "rollout.md"
    doc_text = rollout_doc.read_text(encoding="utf-8")
    diag_section = doc_text.split("### Diagnose inconclusive deploy CLI exits", 1)[1].split("\n## ", 1)[0]
    if "--stderr-file" in diag_section:
        raise AssertionError("rollout.md adoption snippet should not require --stderr-file")
    if "|| true\n   exit 75" not in diag_section:
        raise AssertionError("rollout.md record-mode snippet must ignore logger errors and exit 75")
    if "--timeout 0" not in diag_section:
        raise AssertionError("rollout.md must document run-mode --timeout 0 default")

    with tempfile.TemporaryDirectory(prefix="mw-diag-wrap-") as tmp:
        base = Path(tmp)
        wrapper = base / "record-adapter.sh"
        wrapper.write_text(
            "#!/bin/sh\n"
            "set -eu\n"
            '"$PYTHON_BIN" -I "$DIAG_BIN" record \\\n'
            '  --out "$OUT_LOG" \\\n'
            '  --target "$TARGET" \\\n'
            '  --revision "$MW_REVISION" \\\n'
            '  --exit "$DEPLOY_RC" \\\n'
            '  --elapsed-ms "$ELAPSED_MS" \\\n'
            '  --observed "${OBSERVE_RC:-unavailable}" \\\n'
            "  || true\n"
            "exit 75\n",
            encoding="utf-8",
        )
        wrapper.chmod(0o700)
        payload = b"Error: HTTP 429 Too Many Requests token=secret-wrap-1\n"

        def run_wrapper(out_log, observe_rc="75"):
            env = {
                "PATH": "/usr/bin:/bin",
                "PYTHON_BIN": sys.executable,
                "DIAG_BIN": str(DIAG),
                "OUT_LOG": str(out_log),
                "TARGET": TARGET,
                "MW_REVISION": REV,
                "DEPLOY_RC": "1",
                "ELAPSED_MS": "3500",
            }
            if observe_rc is not None:
                env["OBSERVE_RC"] = observe_rc
            return subprocess.run(
                ["/bin/sh", str(wrapper)],
                input=payload,
                env=env,
                capture_output=True,
                timeout=30,
            )

        # 1. Writable log: logger exits 0, wrapper still exits 75 and writes private record.
        writable_log = base / "diag.jsonl"
        done = run_wrapper(writable_log, observe_rc="75")
        if done.returncode != 75:
            raise AssertionError(f"writable wrapper exit={done.returncode}, want 75")
        if done.stdout or len(done.stderr) > MAX_LINE:
            raise AssertionError(f"writable wrapper output unbounded: stdout={done.stdout!r} stderr={done.stderr!r}")
        assert_no_leaks(done, writable_log, ["secret-wrap-1"])
        if stat.S_IMODE(writable_log.stat().st_mode) != 0o600:
            raise AssertionError("writable wrapper log mode != 0o600")
        records = read_records(writable_log)
        if len(records) != 1:
            raise AssertionError(f"expected 1 record, got {len(records)}")
        rec = records[0]
        if (
            rec["reason"] != "rate_limited"
            or rec["exit"] != 1
            or rec["elapsed_ms"] != 3500
            or rec["observed"] != "inconclusive"
            or rec["target"] != TARGET
            or rec["revision"] != REV
        ):
            raise AssertionError(f"writable wrapper record mismatch: {rec}")

        # 2. Absent parent directory: logger exits 1, wrapper under set -eu still exits 75.
        missing_log = base / "absent-dir" / "diag.jsonl"
        done_missing = run_wrapper(missing_log, observe_rc="75")
        if done_missing.returncode != 75:
            raise AssertionError(f"absent-dir wrapper exit={done_missing.returncode}, want 75")
        if done_missing.stdout or len(done_missing.stderr) > MAX_LINE:
            raise AssertionError("absent-dir wrapper output unbounded")
        if missing_log.parent.exists():
            raise AssertionError("absent parent dir should not be created")
        assert_no_leaks(done_missing, None, ["secret-wrap-1"])

        # 3. Symlink log target: logger refuses (exit 1), wrapper still exits 75.
        victim = base / "victim.txt"
        victim.write_text("untouched", encoding="utf-8")
        link = base / "link.jsonl"
        link.symlink_to(victim)
        done_link = run_wrapper(link, observe_rc="75")
        if done_link.returncode != 75:
            raise AssertionError(f"symlink wrapper exit={done_link.returncode}, want 75")
        if victim.read_text(encoding="utf-8") != "untouched":
            raise AssertionError("symlink victim was modified")
        assert_no_leaks(done_link, None, ["secret-wrap-1"])

        # 4. Unset OBSERVE_RC under set -eu still exits 75 and records unavailable.
        done_unset = run_wrapper(writable_log, observe_rc=None)
        if done_unset.returncode != 75:
            raise AssertionError(f"unset-observed wrapper exit={done_unset.returncode}, want 75")
        records = read_records(writable_log)
        if len(records) != 2 or records[-1]["observed"] != "unavailable":
            raise AssertionError(f"unset-observed record mismatch: {records}")


def main():
    tests = [
        ("recognized reasons", test_recognized_reasons),
        ("secret redaction across stderr, argv, env and stdout", test_secret_redaction),
        ("oversized stderr flood stays bounded", test_oversized_flood),
        ("multiline and malformed stderr", test_multiline_and_malformed),
        ("timeout and zero-exit behavior", test_timeout_and_zero_exit),
        ("record mode, observed-state sanitization and file safety", test_record_mode_and_file_safety),
        ("record-mode shell wrapper preserves exit 75 on all log outcomes", test_record_wrapper_preserves_75),
        ("unchanged #6070 outcomes with release-observe", test_unchanged_6070_outcomes),
    ]
    for idx, (label, fn) in enumerate(tests, 1):
        fn()
        print(f"ok {idx} - {label}")
    print("deploy-cli-diagnose checks passed")


if __name__ == "__main__":
    main()
