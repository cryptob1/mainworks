"""Offline checks for scripts/claude-usage-gate with fake credentials and a fake provider.

Run from v3/ with python3 tests/claude-usage-gate.py. Every provider answer is a
fake, and any accidental real request is routed to a closed local port.
"""
import hashlib
import json
import os
import runpy
import shutil
import socket
import subprocess
import sys
import tempfile
import threading
import time
from datetime import datetime
from email.utils import formatdate
from pathlib import Path

if not __debug__:
    print("Bail out! assertions are disabled (python -O), so no check would execute")
    sys.exit(75)

CHECKS = []


def checked(name):
    """Record one block of checks that has actually executed."""
    CHECKS.append(name)

for name in ("https_proxy", "HTTPS_PROXY"):
    os.environ[name] = "http://127.0.0.1:9"
for name in ("no_proxy", "NO_PROXY"):
    os.environ.pop(name, None)

GATE = Path(__file__).resolve().parents[1] / "scripts" / "claude-usage-gate"
gate = runpy.run_path(str(GATE))
observe, status = gate["observe"], gate["status"]
T0 = 2_000_000_000.0  # a fixed fake clock
root = Path(tempfile.mkdtemp(prefix="claude-usage-gate-"))


def fingerprint(token):
    return hashlib.sha256(token.encode()).hexdigest()


def login(home, token="fixture", expires=None, subscription="max"):
    oauth = {"accessToken": token, "subscriptionType": subscription,
             "expiresAt": (T0 + 7200) * 1000 if expires is None else expires}
    (Path(home) / ".credentials.json").write_text(json.dumps({"claudeAiOauth": oauth}))


def account(name, directory, **changes):
    entry = dict(name=name, runtime="claude", host=socket.gethostname(), home=str(directory), enabled=True, eligible=True)
    entry.update(changes)
    return entry


def setup(**changes):
    home = Path(tempfile.mkdtemp(dir=root))
    login(home)
    return home, {"accounts": [account("a", home, **changes)]}


def saved(home):
    return json.loads((Path(home) / ".mainworks-usage" / "state.json").read_text())


class Provider:
    """A fake usage endpoint that counts requests."""

    def __init__(self, answer):
        self.answer, self.calls, self.lock = answer, 0, threading.Lock()

    def __call__(self, url, headers, timeout):
        assert url == "https://api.anthropic.com/api/oauth/usage", url
        assert headers["Authorization"].startswith("Bearer ") and 0 < timeout <= 10
        with self.lock:
            self.calls += 1
        return self.answer(headers)


def usage(*percents, extra=False):
    body = json.dumps({"extra_usage": {"is_enabled": extra}, "limits": [{"percent": p} for p in percents]}).encode()
    return lambda headers: (200, {}, body)


def limited(retry_after=None):
    return lambda headers: (429, {"Retry-After": retry_after} if retry_after else {}, b"")


def unreachable(headers):
    raise OSError("the provider is unreachable")


# Repeated refreshes share one observation and never extend its freshness.
home, policy = setup()
provider = Provider(usage(13, 40))
for at in (0, 60, 120, 179):
    outcome = observe("a", policy, provider, T0 + at)
    assert outcome == {"state": "available", "valid_until": T0 + 180}, (at, outcome)
assert provider.calls == 1, provider.calls
assert saved(home)["observation"]["observed_at"] == T0, "a cached read keeps the source time"
assert "fixture" not in json.dumps(saved(home)), "the token itself is never stored"
second_load = runpy.run_path(str(GATE))["status"]
assert second_load("a", policy, provider, T0 + 90) == "available" and provider.calls == 1, "an independent load shares it"
assert status("a", policy, provider, T0 + 180) == "available" and provider.calls == 2
assert saved(home)["observation"]["observed_at"] == T0 + 180
checked("repeated refreshes share one observation without extending its freshness")

# HTTP 429 honors Retry-After for every caller until the cooldown expires, and the published
# valid_until stays within the registry's two-minute row validity even for a long cooldown.
home, policy = setup()
refused = Provider(limited("360"))
outcome = observe("a", policy, refused, T0)
assert outcome == {"state": "unavailable", "valid_until": T0 + 120}, outcome
assert saved(home)["cooldown"] == {"at": T0, "until": T0 + 360, "failures": 1, "status": 429}, saved(home)
for at in (1, 120, 359):
    assert status("a", policy, refused, T0 + at) == "unavailable"
assert refused.calls == 1, "no request during the cooldown"
recovered = Provider(usage(10))
assert status("a", policy, recovered, T0 + 360) == "available" and recovered.calls == 1
assert "cooldown" not in saved(home), "a successful read clears the cooldown"
home, policy = setup()
long_outcome = observe("a", policy, Provider(limited("1800")), T0)
assert long_outcome == {"state": "unavailable", "valid_until": T0 + 120}, long_outcome
assert saved(home)["cooldown"]["until"] == T0 + 1800, "the shared cooldown itself keeps the provider's window"
checked("HTTP 429 honors Retry-After within the two-minute row validity")

# Without Retry-After a failed request waits a bounded cooldown that doubles.
home, policy = setup()
refused = Provider(limited())
observe("a", policy, refused, T0)
assert saved(home)["cooldown"]["until"] == T0 + 120
observe("a", policy, refused, T0 + 119)
assert refused.calls == 1
observe("a", policy, refused, T0 + 120)
assert refused.calls == 2
assert saved(home)["cooldown"] == {"at": T0 + 120, "until": T0 + 360, "failures": 2, "status": 429}
down = Provider(unreachable)
assert status("a", policy, down, T0 + 360) == "unavailable" and down.calls == 1
assert saved(home)["cooldown"] == {"at": T0 + 360, "until": T0 + 840, "failures": 3, "status": None}
observe("a", policy, Provider(limited("86400")), T0 + 840)
assert saved(home)["cooldown"]["until"] == T0 + 840 + 3600, "Retry-After is kept within one hour"
home, policy = setup()
observe("a", policy, Provider(limited("5")), T0)
assert saved(home)["cooldown"]["until"] == T0 + 60, "Retry-After waits at least one minute"
home, policy = setup()
observe("a", policy, Provider(limited(formatdate(T0 + 600, usegmt=True))), T0)
assert saved(home)["cooldown"]["until"] == T0 + 600, "an HTTP-date Retry-After is honored"
checked("a failed request without Retry-After waits a bounded doubling cooldown")

# The cooldown runs from the provider's answer, not from when the request was sent.
home, policy = setup()
fake = {"now": T0}


def slow_refusal(headers):
    fake["now"] += 4
    return 429, {"Retry-After": "300"}, b""


real_time = time.time
time.time = lambda: fake["now"]
try:
    slow = Provider(slow_refusal)
    assert status("a", policy, slow) == "unavailable"
    assert saved(home)["cooldown"] == {"at": T0 + 4, "until": T0 + 304, "failures": 1, "status": 429}, saved(home)
    fake["now"] = T0 + 301
    assert status("a", policy, slow) == "unavailable" and slow.calls == 1, "no request before the answer's cooldown ends"
    fake["now"] = T0 + 304
    recovered = Provider(lambda headers: (fake.__setitem__("now", fake["now"] + 4), usage(10)(headers))[1])
    assert status("a", policy, recovered) == "available" and recovered.calls == 1
    assert saved(home)["observation"]["observed_at"] == T0 + 304, "a slow answer never makes the observation fresher"
finally:
    time.time = real_time
checked("the cooldown runs from the provider's answer, not from the request")

# Concurrent callers on one login send one request and share its outcome.
for answer, expected in ((limited("600"), "unavailable"), (usage(20), "available")):
    home, policy = setup()
    provider = Provider(lambda headers, answer=answer: (time.sleep(0.2), answer(headers))[1])
    results = []
    threads = [threading.Thread(target=lambda: results.append(status("a", policy, provider, T0))) for _ in range(8)]
    for thread in threads:
        thread.start()
    for thread in threads:
        thread.join()
    assert provider.calls == 1, provider.calls
    assert results == [expected] * 8, results
checked("concurrent callers on one login send one request and share its outcome")

# Shared state that exists but cannot be used fails closed before any request; only a missing file is a first read.
for broken in ("directory", "not json", "[]"):
    home, policy = setup()
    (home / ".mainworks-usage").mkdir(mode=0o700)
    if broken == "directory":
        (home / ".mainworks-usage" / "state.json").mkdir()
    else:
        (home / ".mainworks-usage" / "state.json").write_text(broken)
    provider = Provider(usage(5))
    for at in (0, 40, 43):
        assert status("a", policy, provider, T0 + at) == "unavailable", (broken, at)
        assert observe("a", policy, provider, T0 + at)["state"] == "unavailable", (broken, at)
    assert provider.calls == 0, (broken, provider.calls)
checked("unusable shared state fails closed before any request")

# Disabled, ineligible, foreign or misconfigured accounts read nothing and send nothing.
for changes in ({"enabled": False}, {"eligible": False}, {"host": "another-host"}, {"runtime": "codex"},
                {"enabled": False, "home": "/missing-on-this-host"}):
    home, policy = setup(**changes)
    provider = Provider(usage(1))
    assert status("a", policy, provider, T0) == "unavailable", changes
    assert provider.calls == 0 and not (home / ".mainworks-usage").exists(), changes
home, policy = setup()
provider = Provider(usage(1))
assert status("b", policy, provider, T0) == "unavailable" and provider.calls == 0, "an unknown alias is unavailable"
checked("disabled, ineligible, foreign or misconfigured accounts send nothing")

# Expired, unverifiable or non-subscription logins are never sent.
for oauth in ({"expires": T0 * 1000 - 1}, {"expires": "soon"}, {"subscription": "pro"}, {"token": ""}):
    home, policy = setup()
    login(home, **oauth)
    provider = Provider(usage(1))
    assert status("a", policy, provider, T0) == "unavailable" and provider.calls == 0, oauth
home, policy = setup()
os.remove(home / ".credentials.json")
provider = Provider(usage(1))
assert status("a", policy, provider, T0) == "unavailable" and provider.calls == 0
home, policy = setup()
login(home, expires=(T0 + 100) * 1000)
provider = Provider(usage(1))
assert observe("a", policy, provider, T0) == {"state": "available", "valid_until": T0 + 100}, "valid_until ends with the token"
assert status("a", policy, provider, T0 + 101) == "unavailable" and provider.calls == 1, "an expired token reuses nothing"
checked("expired, unverifiable or non-subscription logins are never sent")

# The subscription-only checks are kept exactly.
for percents, extra, expected in (((89.9,), False, "available"), ((90,), False, "exhausted"), ((10, 95), False, "exhausted"),
                                  ((10,), True, "unavailable"), ((), False, "unavailable")):
    home, policy = setup()
    provider = Provider(usage(*percents, extra=extra))
    assert status("a", policy, provider, T0) == expected, (percents, extra)
    assert status("a", policy, provider, T0 + 60) == expected and provider.calls == 1, "a decided answer is reused"
for body in ({"limits": [{"percent": 1}]}, {"extra_usage": None, "limits": [{"percent": 1}]},
             {"extra_usage": {"is_enabled": False}, "limits": [{}]}, {"extra_usage": {"is_enabled": False}}):
    home, policy = setup()
    provider = Provider(lambda headers, body=body: (200, {}, json.dumps(body).encode()))
    assert status("a", policy, provider, T0) == "unavailable" and provider.calls == 1, body
home, policy = setup()
assert status("a", policy, Provider(lambda headers: (200, {}, b"not json")), T0) == "unavailable"
assert saved(home)["cooldown"]["status"] == 200, "an unreadable answer cools down instead of being retried at once"
checked("the subscription-only checks are kept exactly")

# A rotated login asks again; a login replaced in flight inherits nothing.
home, policy = setup()
provider = Provider(usage(10))
assert status("a", policy, provider, T0) == "available"
login(home, token="rotated")
assert status("a", policy, provider, T0 + 1) == "available" and provider.calls == 2
home, policy = setup()
replaced_home = home
provider = Provider(lambda headers: (login(replaced_home, token="different-login"), usage(13)(headers))[1])
assert status("a", policy, provider, T0) == "unavailable"
assert saved(home)["observation"]["login"] == fingerprint("fixture"), "the observation names the login that was sent"
second = Provider(lambda headers: (401, {}, b""))
assert status("a", policy, second, T0 + 1) == "unavailable" and second.calls == 1
checked("a rotated or replaced login inherits nothing")

# An observation dated in the future is not a fresh read.
home, policy = setup()
observe("a", policy, Provider(usage(12)), T0 + 3600)
provider = Provider(limited())
assert status("a", policy, provider, T0) == "unavailable" and provider.calls == 1
checked("an observation dated in the future is not a fresh read")

# One login's cooldown never blocks another; two aliases on one login are refused.
first, second_home = Path(tempfile.mkdtemp(dir=root)), Path(tempfile.mkdtemp(dir=root))
login(first)
login(second_home)
policy = {"accounts": [account("a", first), account("b", second_home)]}
assert status("a", policy, Provider(limited("600")), T0) == "unavailable"
provider = Provider(usage(5))
assert status("b", policy, provider, T0 + 1) == "available" and provider.calls == 1
link = root / "same-login"
os.symlink(first, link)
policy = {"accounts": [account("a", first), account("b", link)]}
provider = Provider(usage(5))
assert status("a", policy, provider, T0 + 700) == "unavailable" and status("b", policy, provider, T0 + 700) == "unavailable"
assert provider.calls == 0
checked("one login's cooldown never blocks another and shared logins are refused")

# The probe command and a launcher load share one decision without any request.
policy_path = root / "policy.json"
cli_a, cli_b = Path(tempfile.mkdtemp(dir=root)), Path(tempfile.mkdtemp(dir=root))
for home in (cli_a, cli_b):
    login(home, expires=(time.time() + 7200) * 1000)
policy_path.write_text(json.dumps({"accounts": [account("a", cli_a), account("b", cli_b)]}))
assert status("a", str(policy_path), Provider(usage(20))) == "available"
assert status("b", str(policy_path), Provider(limited("600"))) == "unavailable"
cooling = saved(cli_b)["cooldown"]
env = {"PATH": os.environ.get("PATH", ""), "MW_ACCOUNT_POLICY": str(policy_path),
       "https_proxy": "http://127.0.0.1:9", "HTTPS_PROXY": "http://127.0.0.1:9"}


def probe(*arguments, environment=env):
    return subprocess.run([sys.executable, "-I", str(GATE), *arguments], env=environment,
                          capture_output=True, text=True, timeout=60)


run = probe("a")
assert run.returncode == 0 and run.stdout == "available\n", run
answer = json.loads(probe("--json", "a").stdout)
assert answer["state"] == "available" and datetime.fromisoformat(answer["valid_until"]).timestamp() <= time.time() + 180, answer
run = probe("b")
assert run.returncode == 0 and run.stdout == "unavailable\n", run
assert saved(cli_b)["cooldown"] == cooling, "the cooldown is shared and nothing was asked again"
# A long shared cooldown is still published as a row expiring within two minutes (the registry
# consumer rejects any valid_until further ahead than that).
limited_answer = json.loads(probe("--json", "b").stdout)
assert limited_answer["state"] == "unavailable", limited_answer
assert datetime.fromisoformat(limited_answer["valid_until"]).timestamp() <= time.time() + 120, limited_answer
os.environ["MW_ACCOUNT_POLICY"] = str(policy_path)
launcher = runpy.run_path(str(GATE))["status"]
assert launcher("a") == "available" and launcher("b") == "unavailable"
assert saved(cli_b)["cooldown"] == cooling
run = probe("a", environment={"PATH": os.environ.get("PATH", "")})
assert run.returncode == 75 and run.stdout == "unavailable\n", run
checked("the probe command and a launcher load share one decision without any request")

shutil.rmtree(root, ignore_errors=True)
# Every block above ran with assertions enabled; only now is any case reported.
assert len(CHECKS) == 13, CHECKS
for number, name in enumerate(CHECKS, 1):
    print(f"ok {number} - {name}")
print(f"1..{len(CHECKS)}")
print("# claude-usage-gate checks passed")
