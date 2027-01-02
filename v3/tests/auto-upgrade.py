"""Disposable regression checks for scripts/auto-upgrade using fake commands.

Run with python3 tests/auto-upgrade.py from v3/. Everything happens in a temporary
directory with fake mw and mw-upgrade commands and a local HTTP stub. The fake
mw-upgrade enforces the real CLI contract: a bare --project name, the exact flag
set, a manifest inside the bundle and the inherited MW_PROJECT and MW_DATABASE_URL.
"""
import fcntl
import hashlib
import http.server
import json
import os
import shutil
import signal
import subprocess
import sys
import tempfile
import threading
import time
from pathlib import Path
from types import SimpleNamespace

SCRIPT = Path(__file__).resolve().parents[1] / "scripts" / "auto-upgrade"
PY = sys.executable
OLD, NEW = "a" * 40, "b" * 40
NAME = "opensdr"
DATABASE = "postgres://mw@127.0.0.1/mainworks"
ABSENT = "absent"

FAKE_MW = """
import json, os, sys
root = os.environ["FAKE_ROOT"]
def load(name):
    with open(os.path.join(root, name)) as f:
        return json.load(f)
def save(name, value):
    with open(os.path.join(root, name), "w") as f:
        json.dump(value, f)
with open(os.path.join(root, "log"), "a") as f:
    print("mw", *sys.argv[1:], file=f)
if (os.environ.get("MW_PROJECT"), os.environ.get("MW_DATABASE_URL")) != (os.environ["FAKE_MW_PROJECT"], os.environ["FAKE_MW_DATABASE_URL"]):
    print("mw: MW_PROJECT or MW_DATABASE_URL was not inherited", file=sys.stderr)
    sys.exit(3)
command = sys.argv[1:]
if command == ["version", "--json"]:
    print(json.dumps(load("installed.json")))
elif command == ["state"]:
    print(json.dumps(load("state.json")))
elif command in (["pause"], ["resume"]):
    state = load("state.json")
    state["paused"] = command == ["pause"]
    if state["paused"] and os.environ.get("FAKE_CLAIM_DURING_PAUSE"):
        state["work"] = (state.get("work") or []) + [{"id": 9, "stage": "building", "owner": "Builder"}]
    save("state.json", state)
else:
    sys.exit(2)
"""

FAKE_UPGRADE = """
import hashlib, json, os, re, subprocess, sys
root = os.environ["FAKE_ROOT"]
def log(*words):
    with open(os.path.join(root, "log"), "a") as f:
        print(*words, file=f)
def reject(why):
    log("contract", why)
    print("mw-upgrade:", why, file=sys.stderr)
    sys.exit(64)
args = sys.argv[1:]
log("upgrade", *args)
flags = ["--project", "--port", "--bundle", "--manifest", "--manifest-sha256", "--revision"]
if len(args) != 13 or args[0] != "apply" or args[1::2] != flags:
    reject("usage: apply --project NAME --port PORT --bundle DIR --manifest FILE --manifest-sha256 HASH --revision SHA")
project, port, bundle, manifest, digest, revision = args[2::2]
if not re.fullmatch(r"[a-z0-9][a-z0-9_-]*", project) or project != os.environ["FAKE_NAME"]:
    reject("--project must be the bare installation name, not " + project)
if not port.isdigit() or not os.path.isabs(bundle) or manifest != os.path.join(bundle, "SHA256SUMS"):
    reject("--port, --bundle or --manifest is invalid")
with open(manifest, "rb") as f:
    if hashlib.sha256(f.read()).hexdigest() != digest or not re.fullmatch("[0-9a-f]{40}", revision):
        reject("--manifest-sha256 or --revision is invalid")
if (os.environ.get("MW_PROJECT"), os.environ.get("MW_DATABASE_URL")) != (os.environ["FAKE_MW_PROJECT"], os.environ["FAKE_MW_DATABASE_URL"]):
    reject("MW_PROJECT and MW_DATABASE_URL must be inherited")
mode = os.environ["FAKE_UPGRADE"]
if mode == "ok":
    out = subprocess.run([os.path.join(bundle, "mw"), "version", "--json"], capture_output=True, check=True).stdout
    with open(os.path.join(root, "installed.json"), "wb") as f:
        f.write(out)
    with open(os.path.join(root, "served"), "w") as f:
        f.write(json.loads(out)["revision"])
    sys.exit(0)
if mode == "broken":
    with open(os.path.join(root, "served"), "w") as f:
        f.write("")
sys.exit(1)
"""


class Served(http.server.BaseHTTPRequestHandler):
    def do_GET(self):
        revision = (self.server.root / "served").read_text()
        if self.path != "/api/version" or not revision:
            self.send_error(503)
            return
        body = json.dumps({"revision": revision}).encode()
        self.send_response(200)
        self.send_header("Content-Type", "application/json")
        self.send_header("Content-Length", str(len(body)))
        self.end_headers()
        self.wfile.write(body)

    def log_message(self, *args):
        pass


def executable(path, body):
    path.write_text(f"#!{PY}\n{body}")
    path.chmod(0o755)


def sha(data):
    return hashlib.sha256(data).hexdigest()


def attempt(server, local="3.0.0", target="3.1.0", paused=False, work=(), upgrade="ok", tamper=False,
            reported=None, pin=None, hold_lock=False, claim=False, name=NAME, unset=(), mw_project=None):
    base = Path(tempfile.mkdtemp(prefix="mw-auto-upgrade-"))
    try:
        root, transfer, tools, feed = (base / name for name in ("root", "transfer", "bin", "feed"))
        for directory in (root, transfer, tools, feed):
            directory.mkdir(mode=0o700)
        shutil.copy(SCRIPT, tools / "auto-upgrade")
        executable(tools / "mw-upgrade", FAKE_UPGRADE)
        executable(transfer / "mw", FAKE_MW)
        installed = dict(version=local, revision=OLD, go="go1.25.0", os="linux", arch="amd64")
        (root / "installed.json").write_text(json.dumps(installed))
        (root / "served").write_text(OLD)
        state = {"paused": paused} if work == ABSENT else {"paused": paused, "work": None if work is None else list(work)}
        (root / "state.json").write_text(json.dumps(state))
        bundle = feed / NEW
        (bundle / "help-deck").mkdir(parents=True)
        (bundle / "help-deck" / "index.html").write_text("<h1>Help</h1>")
        info = dict(version=target, revision=NEW, go="go1.25.0", os="linux", arch="amd64") | (reported or {})
        executable(bundle / "mw", f"import json\nprint(json.dumps({info!r}))\n")
        names = ("help-deck/index.html", "mw")
        manifest = "".join(f"{sha((bundle / name).read_bytes())}  {name}\n" for name in names).encode()
        (bundle / "SHA256SUMS").write_bytes(manifest)
        latest = dict(version=target, revision=NEW, os="linux", arch="amd64", sha256=pin or sha(manifest))
        (feed / "latest.json").write_text(json.dumps(latest))
        if tamper:
            with open(bundle / "mw", "a") as f:
                f.write("# tampered\n")
        server.root = root
        config = str(base / "project.json")
        env = dict(os.environ, FAKE_ROOT=str(root), FAKE_UPGRADE=upgrade, FAKE_NAME=NAME,
                   FAKE_MW_PROJECT=config, FAKE_MW_DATABASE_URL=DATABASE,
                   MW_PROJECT=mw_project or config, MW_DATABASE_URL=DATABASE)
        env.pop("FAKE_CLAIM_DURING_PAUSE", None)
        if claim:
            env["FAKE_CLAIM_DURING_PAUSE"] = "1"
        for key in unset:
            env.pop(key)
        lock = os.open(transfer / ".mw-auto-upgrade.lock", os.O_RDWR | os.O_CREAT, 0o600)
        if hold_lock:
            fcntl.flock(lock, fcntl.LOCK_EX)
        command = [PY, str(tools / "auto-upgrade"), name, str(server.server_address[1]), str(feed)]
        done = subprocess.run(command, cwd=transfer, env=env, capture_output=True, text=True, timeout=60)
        os.close(lock)
        log = (root / "log").read_text().splitlines() if (root / "log").exists() else []
        return SimpleNamespace(code=done.returncode, out=done.stdout, err=done.stderr, log=log,
                               state=json.loads((root / "state.json").read_text()),
                               installed=json.loads((root / "installed.json").read_text()),
                               manifest=sha(manifest))
    finally:
        shutil.rmtree(base)


def upgrades(r):
    return [line for line in r.log if line.startswith("upgrade ")]


def expect(condition, label, r):
    if not condition:
        raise AssertionError(f"{label}: {r}")


def upgrade_cases(server):
    port = server.server_address[1]
    for local, target in (("3.0.0", "3.1.0"), ("3.1.0", "3.1.1"), ("3.0.0-dev", "3.0.1-dev"), ("3.1.2-dev", "3.1.3-dev"), ("3.1.7-dev", "3.1.8-dev"), ("3.1.8-dev", "3.1.9-dev"), ("3.1.9-dev", "3.1.10-dev"), ("3.1.10-dev", "3.1.11-dev"), ("3.1.11-dev", "3.1.12-dev"), ("3.1.12-dev", "3.1.13-dev"), ("3.1.13-dev", "3.1.14-dev"), ("3.1.14-dev", "3.1.15-dev"), ("3.1.15-dev", "3.1.16-dev"), ("3.1.16-dev", "3.1.17-dev"), ("3.1.17-dev", "3.1.18-dev"), ("3.1.18-dev", "3.1.19-dev"), ("3.1.19-dev", "3.1.20-dev"), ("3.1.20-dev", "3.1.21-dev"), ("3.1.21-dev", "3.1.22-dev"), ("3.1.22-dev", "3.1.23-dev"), ("3.1.23-dev", "3.1.24-dev"), ("3.1.24-dev", "3.1.25-dev"), ("3.1.25-dev", "3.1.26-dev"), ("3.1.26-dev", "3.1.27-dev"), ("3.1.27-dev", "3.1.28-dev"), ("3.1.28-dev", "3.1.29-dev"), ("3.1.29-dev", "3.1.30-dev"), ("3.1.30-dev", "3.1.31-dev"), ("3.1.31-dev", "3.1.32-dev"), ("3.1.32-dev", "3.1.33-dev"),
                          ("3.1.33-dev", "3.1.34-dev"), ("3.1.34-dev", "3.1.35-dev"),
                          ("3.1.35-dev", "3.1.36-dev"),
                          ("3.1.36-dev", "3.1.37-dev"),
                          ("3.1.37-dev", "3.1.38-dev"),
                          ("3.1.38-dev", "3.1.39-dev"),
                          ("3.1.39-dev", "3.1.40-dev"),
                          ("3.1.40-dev", "3.1.41-dev"),
                          ("3.1.41-dev", "3.1.42-dev"),
                          ("3.1.42-dev", "3.1.43-dev"),
                          ("3.1.43-dev", "3.1.44-dev"),
                          ("3.1.44-dev", "3.1.45-dev"),
                          ("3.1.45-dev", "3.1.46-dev"),
                          ("3.1.46-dev", "3.1.47-dev"),
                          ("3.1.47-dev", "3.1.48-dev"),
                          ("3.1.48-dev", "3.1.49-dev"),
                          ("3.1.49-dev", "3.1.50-dev"),
                          ("3.1.50-dev", "3.1.51-dev"),
                          ("3.1.51-dev", "3.1.52-dev"),
                          ("3.1.52-dev", "3.1.53-dev"),
                          ("3.1.53-dev", "3.1.54-dev"),
                          ("3.1.54-dev", "3.1.55-dev"),
                          ("3.1.55-dev", "3.1.56-dev"),
                          ("3.1.56-dev", "3.1.57-dev"),
                          ("3.1.57-dev", "3.1.58-dev"),
                          ("3.1.58-dev", "3.1.59-dev"),
                          ("3.1.59-dev", "3.1.60-dev"),
                          ("3.1.60-dev", "3.1.61-dev"),
                          ("3.1.61-dev", "3.1.62-dev"),
                          ("3.1.62-dev", "3.1.63-dev"),
                          ("3.1.63-dev", "3.1.64-dev"),
                          ("3.1.64-dev", "3.1.65-dev"),
                          ("3.1.65-dev", "3.1.66-dev"),
                          ("3.1.66-dev", "3.1.67-dev"),
                          ("3.1.67-dev", "3.1.68-dev"),
                          ("3.1.68-dev", "3.1.69-dev"),
                          ("3.1.69-dev", "3.1.70-dev"),
                          ("3.1.70-dev", "3.1.71-dev"),
                          ("3.1.71-dev", "3.1.72-dev"),
                          ("3.1.72-dev", "3.1.73-dev"),
                          ("3.1.73-dev", "3.1.74-dev"),
                          ("3.1.74-dev", "3.1.75-dev"),
                          ("3.1.75-dev", "3.1.76-dev"),
                          ("3.1.76-dev", "3.1.77-dev"),
                          ("3.1.77-dev", "3.1.78-dev"),
                          ("3.1.78-dev", "3.1.79-dev"),
                          ("3.1.79-dev", "3.1.80-dev"),
                          ("3.1.80-dev", "3.1.81-dev"),
                          ("3.1.81-dev", "3.1.82-dev"),
                          ("3.1.82-dev", "3.1.83-dev"),
                          ("3.1.83-dev", "3.1.84-dev"),
                          ("3.1.84-dev", "3.1.85-dev"),
                          ("3.1.85-dev", "3.1.86-dev"),
                          ("3.1.86-dev", "3.1.87-dev"),
                          ("3.1.87-dev", "3.1.88-dev"),
                          ("3.1.88-dev", "3.1.89-dev"),
                          ("3.1.89-dev", "3.1.90-dev"),
                          ("3.1.90-dev", "3.1.91-dev"),
                          ("3.1.91-dev", "3.1.92-dev"),
                          ("3.1.92-dev", "3.1.93-dev"),
                          ("3.1.93-dev", "3.1.94-dev"),
                          ("3.1.94-dev", "3.1.95-dev"),
                          ("3.1.95-dev", "3.1.96-dev"),
                          ("3.1.96-dev", "3.1.97-dev"),
                          ("3.1.97-dev", "3.1.98-dev"),
                          ("3.1.98-dev", "3.1.99-dev"),
                          ("3.1.99-dev", "3.1.100-dev"),
                          ("3.1.100-dev", "3.1.101-dev"),
                          ("3.1.101-dev", "3.1.102-dev"),
                          ("3.1.102-dev", "3.1.103-dev"),
                          ("3.1.103-dev", "3.1.104-dev"), ("3.1.104-dev", "3.1.105-dev"), ("3.1.105-dev", "3.1.106-dev"), ("3.1.106-dev", "3.1.107-dev"), ("3.1.107-dev", "3.1.108-dev"), ("3.1.108-dev", "3.1.109-dev"), ("3.1.109-dev", "3.1.110-dev"), ("3.1.110-dev", "3.1.111-dev"), ("3.1.111-dev", "3.1.112-dev"), ("3.1.112-dev", "3.1.113-dev"), ("3.1.113-dev", "3.1.114-dev"), ("3.1.114-dev", "3.1.115-dev"), ("3.1.115-dev", "3.1.116-dev"), ("3.1.116-dev", "3.1.117-dev"), ("3.1.117-dev", "3.1.118-dev")):
        r = attempt(server, local, target)
        calls = upgrades(r)
        expect(r.code == 0 and f"upgraded {local}" in r.out and len(calls) == 1, target, r)
        expect(calls[0].startswith(f"upgrade apply --project {NAME} --port {port} --bundle /"), "arguments", r)
        expect(f"--manifest-sha256 {r.manifest} --revision {NEW}" in calls[0] and "/SHA256SUMS " in calls[0], "pins", r)
        expect(not any(line.startswith("contract ") for line in r.log), "contract", r)
        expect(r.log.index("mw pause") < r.log.index(calls[0]) < r.log.index("mw resume"), "pause", r)
        expect(not r.state["paused"] and r.installed["version"] == target, "installed " + target, r)


def other_cases(server):
    for work in (None, ABSENT):
        for paused in (False, True):
            r = attempt(server, paused=paused, work=work)
            pauses = ["mw pause", "mw resume"] if not paused else []
            expect(r.code == 0 and "upgraded" in r.out and len(upgrades(r)) == 1, f"work {work} paused {paused}", r)
            expect([line for line in r.log if line in ("mw pause", "mw resume")] == pauses, "null work pause", r)
            expect(r.state["paused"] == paused, "null work state", r)

    contract = ({"name": "/srv/mainworks/project.json"}, {"name": "../opensdr"}, {"name": "opensdr-"}, {"unset": ("MW_PROJECT",)},
                {"unset": ("MW_DATABASE_URL",)}, {"mw_project": "project.json"})
    for options in contract:
        r = attempt(server, **options)
        expect(r.code == 2 and r.err and not r.log, f"contract {options}", r)

    refusals = (("3.1.33-dev", "3.1.33-dev", "up to date"), ("3.1.33-dev", "3.1.32-dev", "older"), ("3.1.33-dev", "3.1.33", "channels"), ("3.1.33-dev", "4.0.0-dev", "major"), ("3.1.32-dev", "3.1.32-dev", "up to date"), ("3.1.32-dev", "3.1.31-dev", "older"), ("3.1.32-dev", "3.1.32", "channels"), ("3.1.32-dev", "4.0.0-dev", "major"), ("3.1.31-dev", "3.1.31-dev", "up to date"), ("3.1.31-dev", "3.1.30-dev", "older"), ("3.1.31-dev", "3.1.31", "channels"), ("3.1.31-dev", "4.0.0-dev", "major"), ("3.1.30-dev", "3.1.30-dev", "up to date"), ("3.1.30-dev", "3.1.29-dev", "older"), ("3.1.30-dev", "3.1.30", "channels"), ("3.1.30-dev", "4.0.0-dev", "major"), ("3.1.29-dev", "3.1.29-dev", "up to date"), ("3.1.29-dev", "3.1.28-dev", "older"), ("3.1.29-dev", "3.1.29", "channels"), ("3.1.29-dev", "4.0.0-dev", "major"), ("3.1.28-dev", "3.1.28-dev", "up to date"), ("3.1.28-dev", "3.1.27-dev", "older"), ("3.1.28-dev", "3.1.28", "channels"), ("3.1.28-dev", "4.0.0-dev", "major"), ("3.1.27-dev", "3.1.27-dev", "up to date"), ("3.1.27-dev", "3.1.26-dev", "older"), ("3.1.27-dev", "3.1.27", "channels"), ("3.1.27-dev", "4.0.0-dev", "major"), ("3.1.26-dev", "3.1.26-dev", "up to date"), ("3.1.26-dev", "3.1.25-dev", "older"), ("3.1.26-dev", "3.1.26", "channels"), ("3.1.26-dev", "4.0.0-dev", "major"), ("3.1.25-dev", "3.1.25-dev", "up to date"), ("3.1.25-dev", "3.1.24-dev", "older"), ("3.1.25-dev", "3.1.25", "channels"), ("3.1.25-dev", "4.0.0-dev", "major"), ("3.1.24-dev", "3.1.24-dev", "up to date"), ("3.1.24-dev", "3.1.23-dev", "older"), ("3.1.24-dev", "3.1.24", "channels"), ("3.1.24-dev", "4.0.0-dev", "major"), ("3.1.23-dev", "3.1.23-dev", "up to date"), ("3.1.23-dev", "3.1.22-dev", "older"), ("3.1.23-dev", "3.1.23", "channels"), ("3.1.23-dev", "4.0.0-dev", "major"), ("3.1.22-dev", "3.1.22-dev", "up to date"), ("3.1.22-dev", "3.1.21-dev", "older"), ("3.1.22-dev", "3.1.22", "channels"), ("3.1.22-dev", "4.0.0-dev", "major"), ("3.1.21-dev", "3.1.21-dev", "up to date"), ("3.1.21-dev", "3.1.20-dev", "older"), ("3.1.21-dev", "3.1.21", "channels"), ("3.1.21-dev", "4.0.0-dev", "major"), ("3.1.20-dev", "3.1.20-dev", "up to date"), ("3.1.20-dev", "3.1.19-dev", "older"), ("3.1.19-dev", "3.1.19-dev", "up to date"), ("3.1.19-dev", "3.1.18-dev", "older"), ("3.1.18-dev", "3.1.19", "channels"), ("3.1.18-dev", "4.0.0-dev", "major"),
                ("3.1.18-dev", "3.1.18-dev", "up to date"), ("3.1.18-dev", "3.1.17-dev", "older"), ("3.1.0", "4.0.0", "major"), ("3.1.0", "3.0.9", "older"), ("3.0.0", "3.1.0-dev", "channels"), ("3.1.17-dev", "3.1.17-dev", "up to date"), ("3.1.17-dev", "3.1.16-dev", "older"),
                ("3.0.0-dev", "3.1.0", "channels"), ("3.1.0", "3.1.0", "up to date"), ("3.1.9-dev", "3.1.9-dev", "up to date"), ("3.1.10-dev", "3.1.10-dev", "up to date"), ("3.1.11-dev", "3.1.11-dev", "up to date"), ("3.1.12-dev", "3.1.12-dev", "up to date"), ("3.1.13-dev", "3.1.13-dev", "up to date"), ("3.1.14-dev", "3.1.14-dev", "up to date"), ("3.1.15-dev", "3.1.15-dev", "up to date"), ("3.1.16-dev", "3.1.16-dev", "up to date"), ("3.1.16-dev", "3.1.15-dev", "older"), ("3.1.15-dev", "3.1.14-dev", "older"), ("3.1.14-dev", "3.1.13-dev", "older"), ("3.1.13-dev", "3.1.12-dev", "older"), ("3.1.12-dev", "3.1.13", "channels"))
    refusals += (
        ("3.1.34-dev", "3.1.34-dev", "up to date"),
        ("3.1.34-dev", "3.1.33-dev", "older"),
        ("3.1.34-dev", "3.1.34", "channels"),
        ("3.1.34-dev", "4.0.0-dev", "major"),
        ("3.1.35-dev", "3.1.35-dev", "up to date"),
        ("3.1.35-dev", "3.1.34-dev", "older"),
        ("3.1.35-dev", "3.1.35", "channels"),
        ("3.1.35-dev", "4.0.0-dev", "major"),
        ("3.1.36-dev", "3.1.36-dev", "up to date"),
        ("3.1.36-dev", "3.1.35-dev", "older"),
        ("3.1.36-dev", "3.1.36", "channels"),
        ("3.1.36-dev", "4.0.0-dev", "major"),
        ("3.1.37-dev", "3.1.37-dev", "up to date"),
        ("3.1.37-dev", "3.1.36-dev", "older"),
        ("3.1.37-dev", "3.1.37", "channels"),
        ("3.1.37-dev", "4.0.0-dev", "major"),
        ("3.1.38-dev", "3.1.38-dev", "up to date"),
        ("3.1.38-dev", "3.1.37-dev", "older"),
        ("3.1.38-dev", "3.1.38", "channels"),
        ("3.1.38-dev", "4.0.0-dev", "major"),
        ("3.1.39-dev", "3.1.39-dev", "up to date"),
        ("3.1.39-dev", "3.1.38-dev", "older"),
        ("3.1.39-dev", "3.1.39", "channels"),
        ("3.1.39-dev", "4.0.0-dev", "major"),
        ("3.1.40-dev", "3.1.40-dev", "up to date"),
        ("3.1.40-dev", "3.1.39-dev", "older"),
        ("3.1.40-dev", "3.1.40", "channels"),
        ("3.1.40-dev", "4.0.0-dev", "major"),
        ("3.1.41-dev", "3.1.41-dev", "up to date"),
        ("3.1.41-dev", "3.1.40-dev", "older"),
        ("3.1.41-dev", "3.1.41", "channels"),
        ("3.1.41-dev", "4.0.0-dev", "major"),
        ("3.1.42-dev", "3.1.42-dev", "up to date"),
        ("3.1.42-dev", "3.1.41-dev", "older"),
        ("3.1.42-dev", "3.1.42", "channels"),
        ("3.1.42-dev", "4.0.0-dev", "major"),
        ("3.1.43-dev", "3.1.43-dev", "up to date"),
        ("3.1.43-dev", "3.1.42-dev", "older"),
        ("3.1.43-dev", "3.1.43", "channels"),
        ("3.1.43-dev", "4.0.0-dev", "major"),
        ("3.1.44-dev", "3.1.44-dev", "up to date"),
        ("3.1.44-dev", "3.1.43-dev", "older"),
        ("3.1.44-dev", "3.1.44", "channels"),
        ("3.1.44-dev", "4.0.0-dev", "major"),
        ("3.1.45-dev", "3.1.45-dev", "up to date"),
        ("3.1.45-dev", "3.1.44-dev", "older"),
        ("3.1.45-dev", "3.1.45", "channels"),
        ("3.1.45-dev", "4.0.0-dev", "major"),
        ("3.1.46-dev", "3.1.46-dev", "up to date"),
        ("3.1.46-dev", "3.1.45-dev", "older"),
        ("3.1.46-dev", "3.1.46", "channels"),
        ("3.1.46-dev", "4.0.0-dev", "major"),
        ("3.1.47-dev", "3.1.47-dev", "up to date"),
        ("3.1.47-dev", "3.1.46-dev", "older"),
        ("3.1.47-dev", "3.1.47", "channels"),
        ("3.1.47-dev", "4.0.0-dev", "major"),
        ("3.1.48-dev", "3.1.48-dev", "up to date"),
        ("3.1.48-dev", "3.1.47-dev", "older"),
        ("3.1.48-dev", "3.1.48", "channels"),
        ("3.1.48-dev", "4.0.0-dev", "major"),
        ("3.1.49-dev", "3.1.49-dev", "up to date"),
        ("3.1.49-dev", "3.1.48-dev", "older"),
        ("3.1.49-dev", "3.1.49", "channels"),
        ("3.1.49-dev", "4.0.0-dev", "major"),
        ("3.1.50-dev", "3.1.50-dev", "up to date"),
        ("3.1.50-dev", "3.1.49-dev", "older"),
        ("3.1.50-dev", "3.1.50", "channels"),
        ("3.1.50-dev", "4.0.0-dev", "major"),
        ("3.1.51-dev", "3.1.51-dev", "up to date"),
        ("3.1.51-dev", "3.1.50-dev", "older"),
        ("3.1.51-dev", "3.1.51", "channels"),
        ("3.1.51-dev", "4.0.0-dev", "major"),
        ("3.1.52-dev", "3.1.52-dev", "up to date"),
        ("3.1.52-dev", "3.1.51-dev", "older"),
        ("3.1.52-dev", "3.1.52", "channels"),
        ("3.1.52-dev", "4.0.0-dev", "major"),
        ("3.1.53-dev", "3.1.53-dev", "up to date"),
        ("3.1.53-dev", "3.1.52-dev", "older"),
        ("3.1.53-dev", "3.1.53", "channels"),
        ("3.1.53-dev", "4.0.0-dev", "major"),
        ("3.1.54-dev", "3.1.54-dev", "up to date"),
        ("3.1.54-dev", "3.1.53-dev", "older"),
        ("3.1.54-dev", "3.1.54", "channels"),
        ("3.1.54-dev", "4.0.0-dev", "major"),
        ("3.1.55-dev", "3.1.55-dev", "up to date"),
        ("3.1.55-dev", "3.1.54-dev", "older"),
        ("3.1.55-dev", "3.1.55", "channels"),
        ("3.1.55-dev", "4.0.0-dev", "major"),
        ("3.1.56-dev", "3.1.56-dev", "up to date"),
        ("3.1.56-dev", "3.1.55-dev", "older"),
        ("3.1.56-dev", "3.1.56", "channels"),
        ("3.1.56-dev", "4.0.0-dev", "major"),
        ("3.1.57-dev", "3.1.57-dev", "up to date"),
        ("3.1.57-dev", "3.1.56-dev", "older"),
        ("3.1.57-dev", "3.1.57", "channels"),
        ("3.1.57-dev", "4.0.0-dev", "major"),
        ("3.1.58-dev", "3.1.58-dev", "up to date"),
        ("3.1.58-dev", "3.1.57-dev", "older"),
        ("3.1.58-dev", "3.1.58", "channels"),
        ("3.1.58-dev", "4.0.0-dev", "major"),
        ("3.1.59-dev", "3.1.59-dev", "up to date"),
        ("3.1.59-dev", "3.1.58-dev", "older"),
        ("3.1.59-dev", "3.1.59", "channels"),
        ("3.1.59-dev", "4.0.0-dev", "major"),
        ("3.1.60-dev", "3.1.60-dev", "up to date"),
        ("3.1.60-dev", "3.1.59-dev", "older"),
        ("3.1.60-dev", "3.1.60", "channels"),
        ("3.1.60-dev", "4.0.0-dev", "major"),
        ("3.1.61-dev", "3.1.61-dev", "up to date"),
        ("3.1.61-dev", "3.1.60-dev", "older"),
        ("3.1.61-dev", "3.1.61", "channels"),
        ("3.1.61-dev", "4.0.0-dev", "major"),
        ("3.1.62-dev", "3.1.62-dev", "up to date"),
        ("3.1.62-dev", "3.1.61-dev", "older"),
        ("3.1.62-dev", "3.1.62", "channels"),
        ("3.1.62-dev", "4.0.0-dev", "major"),
        ("3.1.63-dev", "3.1.63-dev", "up to date"),
        ("3.1.63-dev", "3.1.62-dev", "older"),
        ("3.1.63-dev", "3.1.63", "channels"),
        ("3.1.63-dev", "4.0.0-dev", "major"),
        ("3.1.64-dev", "3.1.64-dev", "up to date"),
        ("3.1.64-dev", "3.1.63-dev", "older"),
        ("3.1.64-dev", "3.1.64", "channels"),
        ("3.1.64-dev", "4.0.0-dev", "major"),
        ("3.1.65-dev", "3.1.65-dev", "up to date"),
        ("3.1.65-dev", "3.1.64-dev", "older"),
        ("3.1.65-dev", "3.1.65", "channels"),
        ("3.1.65-dev", "4.0.0-dev", "major"),
        ("3.1.66-dev", "3.1.66-dev", "up to date"),
        ("3.1.66-dev", "3.1.65-dev", "older"),
        ("3.1.66-dev", "3.1.66", "channels"),
        ("3.1.66-dev", "4.0.0-dev", "major"),
        ("3.1.67-dev", "3.1.67-dev", "up to date"),
        ("3.1.67-dev", "3.1.66-dev", "older"),
        ("3.1.67-dev", "3.1.67", "channels"),
        ("3.1.67-dev", "4.0.0-dev", "major"),
        ("3.1.68-dev", "3.1.68-dev", "up to date"),
        ("3.1.68-dev", "3.1.67-dev", "older"),
        ("3.1.68-dev", "3.1.68", "channels"),
        ("3.1.68-dev", "4.0.0-dev", "major"),
        ("3.1.69-dev", "3.1.69-dev", "up to date"),
        ("3.1.69-dev", "3.1.68-dev", "older"),
        ("3.1.69-dev", "3.1.69", "channels"),
        ("3.1.69-dev", "4.0.0-dev", "major"),
        ("3.1.70-dev", "3.1.70-dev", "up to date"),
        ("3.1.70-dev", "3.1.69-dev", "older"),
        ("3.1.70-dev", "3.1.70", "channels"),
        ("3.1.70-dev", "4.0.0-dev", "major"),
        ("3.1.71-dev", "3.1.71-dev", "up to date"),
        ("3.1.71-dev", "3.1.70-dev", "older"),
        ("3.1.71-dev", "3.1.71", "channels"),
        ("3.1.71-dev", "4.0.0-dev", "major"),
        ("3.1.72-dev", "3.1.72-dev", "up to date"),
        ("3.1.72-dev", "3.1.71-dev", "older"),
        ("3.1.72-dev", "3.1.72", "channels"),
        ("3.1.72-dev", "4.0.0-dev", "major"),
        ("3.1.73-dev", "3.1.73-dev", "up to date"),
        ("3.1.73-dev", "3.1.72-dev", "older"),
        ("3.1.73-dev", "3.1.73", "channels"),
        ("3.1.73-dev", "4.0.0-dev", "major"),
        ("3.1.74-dev", "3.1.74-dev", "up to date"),
        ("3.1.74-dev", "3.1.73-dev", "older"),
        ("3.1.74-dev", "3.1.74", "channels"),
        ("3.1.74-dev", "4.0.0-dev", "major"),
        ("3.1.75-dev", "3.1.75-dev", "up to date"),
        ("3.1.75-dev", "3.1.74-dev", "older"),
        ("3.1.75-dev", "3.1.75", "channels"),
        ("3.1.75-dev", "4.0.0-dev", "major"),
        ("3.1.76-dev", "3.1.76-dev", "up to date"),
        ("3.1.76-dev", "3.1.75-dev", "older"),
        ("3.1.76-dev", "3.1.76", "channels"),
        ("3.1.76-dev", "4.0.0-dev", "major"),
        ("3.1.77-dev", "3.1.77-dev", "up to date"),
        ("3.1.77-dev", "3.1.76-dev", "older"),
        ("3.1.77-dev", "3.1.77", "channels"),
        ("3.1.77-dev", "4.0.0-dev", "major"),
        ("3.1.78-dev", "3.1.78-dev", "up to date"),
        ("3.1.78-dev", "3.1.77-dev", "older"),
        ("3.1.78-dev", "3.1.78", "channels"),
        ("3.1.78-dev", "4.0.0-dev", "major"),
        ("3.1.79-dev", "3.1.79-dev", "up to date"),
        ("3.1.79-dev", "3.1.78-dev", "older"),
        ("3.1.79-dev", "3.1.79", "channels"),
        ("3.1.79-dev", "4.0.0-dev", "major"),
        ("3.1.80-dev", "3.1.80-dev", "up to date"),
        ("3.1.80-dev", "3.1.79-dev", "older"),
        ("3.1.80-dev", "3.1.80", "channels"),
        ("3.1.80-dev", "4.0.0-dev", "major"),
        ("3.1.81-dev", "3.1.81-dev", "up to date"),
        ("3.1.81-dev", "3.1.80-dev", "older"),
        ("3.1.81-dev", "3.1.81", "channels"),
        ("3.1.81-dev", "4.0.0-dev", "major"),
        ("3.1.82-dev", "3.1.82-dev", "up to date"),
        ("3.1.82-dev", "3.1.81-dev", "older"),
        ("3.1.82-dev", "3.1.82", "channels"),
        ("3.1.82-dev", "4.0.0-dev", "major"),
        ("3.1.83-dev", "3.1.83-dev", "up to date"),
        ("3.1.83-dev", "3.1.82-dev", "older"),
        ("3.1.83-dev", "3.1.83", "channels"),
        ("3.1.83-dev", "4.0.0-dev", "major"),
        ("3.1.84-dev", "3.1.84-dev", "up to date"),
        ("3.1.84-dev", "3.1.83-dev", "older"),
        ("3.1.84-dev", "3.1.84", "channels"),
        ("3.1.84-dev", "4.0.0-dev", "major"),
        ("3.1.85-dev", "3.1.85-dev", "up to date"),
        ("3.1.85-dev", "3.1.84-dev", "older"),
        ("3.1.85-dev", "3.1.85", "channels"),
        ("3.1.85-dev", "4.0.0-dev", "major"),
        ("3.1.86-dev", "3.1.86-dev", "up to date"),
        ("3.1.86-dev", "3.1.85-dev", "older"),
        ("3.1.86-dev", "3.1.86", "channels"),
        ("3.1.86-dev", "4.0.0-dev", "major"),
        ("3.1.87-dev", "3.1.87-dev", "up to date"),
        ("3.1.87-dev", "3.1.86-dev", "older"),
        ("3.1.87-dev", "3.1.87", "channels"),
        ("3.1.87-dev", "4.0.0-dev", "major"),
        ("3.1.88-dev", "3.1.88-dev", "up to date"),
        ("3.1.88-dev", "3.1.87-dev", "older"),
        ("3.1.88-dev", "3.1.88", "channels"),
        ("3.1.88-dev", "4.0.0-dev", "major"),
        ("3.1.89-dev", "3.1.89-dev", "up to date"),
        ("3.1.89-dev", "3.1.88-dev", "older"),
        ("3.1.89-dev", "3.1.89", "channels"),
        ("3.1.89-dev", "4.0.0-dev", "major"),
        ("3.1.90-dev", "3.1.90-dev", "up to date"),
        ("3.1.90-dev", "3.1.89-dev", "older"),
        ("3.1.90-dev", "3.1.90", "channels"),
        ("3.1.90-dev", "4.0.0-dev", "major"),
        ("3.1.91-dev", "3.1.91-dev", "up to date"),
        ("3.1.91-dev", "3.1.90-dev", "older"),
        ("3.1.91-dev", "3.1.91", "channels"),
        ("3.1.91-dev", "4.0.0-dev", "major"),
        ("3.1.92-dev", "3.1.92-dev", "up to date"),
        ("3.1.92-dev", "3.1.91-dev", "older"),
        ("3.1.92-dev", "3.1.92", "channels"),
        ("3.1.92-dev", "4.0.0-dev", "major"),
        ("3.1.93-dev", "3.1.93-dev", "up to date"),
        ("3.1.93-dev", "3.1.92-dev", "older"),
        ("3.1.93-dev", "3.1.93", "channels"),
        ("3.1.93-dev", "4.0.0-dev", "major"),
        ("3.1.94-dev", "3.1.94-dev", "up to date"),
        ("3.1.94-dev", "3.1.93-dev", "older"),
        ("3.1.94-dev", "3.1.94", "channels"),
        ("3.1.94-dev", "4.0.0-dev", "major"),
        ("3.1.94-dev", "3.1.95", "channels"),
        ("3.1.95-dev", "3.1.95-dev", "up to date"),
        ("3.1.95-dev", "3.1.94-dev", "older"),
        ("3.1.95-dev", "3.1.95", "channels"),
        ("3.1.95-dev", "4.0.0-dev", "major"),
        ("3.1.95-dev", "3.1.96", "channels"),
        ("3.1.96-dev", "3.1.96-dev", "up to date"),
        ("3.1.96-dev", "3.1.95-dev", "older"),
        ("3.1.96-dev", "3.1.96", "channels"),
        ("3.1.96-dev", "4.0.0-dev", "major"),
        ("3.1.96-dev", "3.1.97", "channels"),
        ("3.1.97-dev", "3.1.97-dev", "up to date"),
        ("3.1.97-dev", "3.1.96-dev", "older"),
        ("3.1.97-dev", "3.1.97", "channels"),
        ("3.1.97-dev", "4.0.0-dev", "major"),
        ("3.1.97-dev", "3.1.98", "channels"),
        ("3.1.98-dev", "3.1.98-dev", "up to date"),
        ("3.1.98-dev", "3.1.97-dev", "older"),
        ("3.1.98-dev", "3.1.98", "channels"),
        ("3.1.98-dev", "4.0.0-dev", "major"),
        ("3.1.98-dev", "3.1.99", "channels"),
        ("3.1.99-dev", "3.1.99-dev", "up to date"),
        ("3.1.99-dev", "3.1.98-dev", "older"),
        ("3.1.99-dev", "3.1.100", "channels"),
        ("3.1.99-dev", "4.0.0-dev", "major"),
        ("3.1.100-dev", "3.1.100-dev", "up to date"),
        ("3.1.100-dev", "3.1.99-dev", "older"),
        ("3.1.100-dev", "3.1.101", "channels"),
        ("3.1.100-dev", "4.0.0-dev", "major"),
        ("3.1.101-dev", "3.1.101-dev", "up to date"),
        ("3.1.101-dev", "3.1.100-dev", "older"),
        ("3.1.101-dev", "3.1.102", "channels"),
        ("3.1.101-dev", "4.0.0-dev", "major"),
        ("3.1.102-dev", "3.1.102-dev", "up to date"),
        ("3.1.102-dev", "3.1.101-dev", "older"),
        ("3.1.102-dev", "3.1.103", "channels"),
        ("3.1.102-dev", "4.0.0-dev", "major"),
        ("3.1.103-dev", "3.1.103-dev", "up to date"),
        ("3.1.103-dev", "3.1.102-dev", "older"),
        ("3.1.103-dev", "3.1.104", "channels"),
        ("3.1.103-dev", "4.0.0-dev", "major"),
        ("3.1.104-dev", "3.1.104-dev", "up to date"),
        ("3.1.104-dev", "3.1.103-dev", "older"),
        ("3.1.104-dev", "3.1.105", "channels"),
        ("3.1.104-dev", "4.0.0-dev", "major"),
        ("3.1.105-dev", "3.1.105-dev", "up to date"),
        ("3.1.105-dev", "3.1.104-dev", "older"),
        ("3.1.105-dev", "3.1.106", "channels"),
        ("3.1.105-dev", "4.0.0-dev", "major"),
        ("3.1.106-dev", "3.1.106-dev", "up to date"),
        ("3.1.106-dev", "3.1.105-dev", "older"),
        ("3.1.106-dev", "3.1.107", "channels"),
        ("3.1.106-dev", "4.0.0-dev", "major"),
        ("3.1.107-dev", "3.1.107-dev", "up to date"),
        ("3.1.107-dev", "3.1.106-dev", "older"),
        ("3.1.107-dev", "3.1.108", "channels"),
        ("3.1.107-dev", "4.0.0-dev", "major"),
        ("3.1.108-dev", "3.1.108-dev", "up to date"),
        ("3.1.108-dev", "3.1.107-dev", "older"),
        ("3.1.108-dev", "3.1.109", "channels"),
        ("3.1.108-dev", "4.0.0-dev", "major"),
        ("3.1.109-dev", "3.1.109-dev", "up to date"),
        ("3.1.109-dev", "3.1.108-dev", "older"),
        ("3.1.109-dev", "3.1.110", "channels"),
        ("3.1.109-dev", "4.0.0-dev", "major"),
        ("3.1.110-dev", "3.1.110-dev", "up to date"),
        ("3.1.110-dev", "3.1.109-dev", "older"),
        ("3.1.110-dev", "3.1.111", "channels"),
        ("3.1.110-dev", "4.0.0-dev", "major"),
        ("3.1.111-dev", "3.1.111-dev", "up to date"),
        ("3.1.111-dev", "3.1.110-dev", "older"),
        ("3.1.111-dev", "3.1.112", "channels"),
        ("3.1.111-dev", "4.0.0-dev", "major"),
        ("3.1.112-dev", "3.1.112-dev", "up to date"),
        ("3.1.112-dev", "3.1.111-dev", "older"),
        ("3.1.112-dev", "3.1.113", "channels"),
        ("3.1.112-dev", "4.0.0-dev", "major"),
        ("3.1.113-dev", "3.1.113-dev", "up to date"),
        ("3.1.113-dev", "3.1.112-dev", "older"),
        ("3.1.113-dev", "3.1.114", "channels"),
        ("3.1.113-dev", "4.0.0-dev", "major"),
        ("3.1.114-dev", "3.1.114-dev", "up to date"),
        ("3.1.114-dev", "3.1.113-dev", "older"),
        ("3.1.114-dev", "3.1.115", "channels"),
        ("3.1.114-dev", "4.0.0-dev", "major"),
        ("3.1.115-dev", "3.1.115-dev", "up to date"),
        ("3.1.115-dev", "3.1.114-dev", "older"),
        ("3.1.115-dev", "3.1.116", "channels"),
        ("3.1.115-dev", "4.0.0-dev", "major"),
        ("3.1.116-dev", "3.1.116-dev", "up to date"),
        ("3.1.116-dev", "3.1.115-dev", "older"),
        ("3.1.116-dev", "3.1.117", "channels"),
        ("3.1.116-dev", "4.0.0-dev", "major"),
        ("3.1.117-dev", "3.1.117-dev", "up to date"),
        ("3.1.117-dev", "3.1.116-dev", "older"),
        ("3.1.117-dev", "3.1.118", "channels"),
        ("3.1.117-dev", "4.0.0-dev", "major"),
        ("3.1.118-dev", "3.1.118-dev", "up to date"),
        ("3.1.118-dev", "3.1.117-dev", "older"),
        ("3.1.118-dev", "3.1.119", "channels"),
        ("3.1.118-dev", "4.0.0-dev", "major"),
    )
    for local, target, reason in refusals:
        r = attempt(server, local, target)
        expect(r.code == 0 and reason in r.out and not upgrades(r) and "mw pause" not in r.log, reason, r)

    busy = (
        [{"id": 4, "stage": "building", "owner": "Builder", "expires": "2026-12-17T12:00:00Z"}],
        [{"id": 5, "stage": "review", "owner": "Code Reviewer"}],
        [{"id": 6, "stage": "merged", "owner": ""}],
        [{"id": 7, "stage": "released", "owner": ""}],
    )
    for work in busy:
        for paused in (False, True):
            r = attempt(server, paused=paused, work=work)
            untouched = "mw pause" not in r.log and "mw resume" not in r.log and r.state["paused"] == paused
            expect(r.code == 0 and "deferred" in r.out and not upgrades(r) and untouched, "busy", r)

    r = attempt(server, claim=True)
    expect(r.code == 0 and "deferred" in r.out and not upgrades(r) and not r.state["paused"], "claim", r)
    expect(r.log.index("mw pause") < r.log.index("mw resume"), "claim resumes", r)

    r = attempt(server, paused=True)
    untouched = "mw pause" not in r.log and "mw resume" not in r.log and r.state["paused"]
    expect(r.code == 0 and "upgraded" in r.out and len(upgrades(r)) == 1 and untouched, "paused", r)

    corrupt = ({"tamper": True}, {"pin": "0" * 64}, {"reported": {"revision": OLD}}, {"reported": {"arch": "arm64"}})
    for options in corrupt:
        r = attempt(server, **options)
        expect(r.code == 1 and "corrupt" in r.err and not upgrades(r) and "mw pause" not in r.log, str(options), r)

    r = attempt(server, upgrade="restored")
    expect(r.code == 1 and "restored and healthy" in r.err and "mw resume" in r.log and not r.state["paused"], "rollback", r)

    r = attempt(server, "3.1.111-dev", "3.1.112-dev", upgrade="restored")
    expect(r.code == 1 and "restored and healthy" in r.err and "mw resume" in r.log and not r.state["paused"], "rollback 3.1.112-dev", r)

    r = attempt(server, "3.1.112-dev", "3.1.113-dev", upgrade="restored")
    expect(r.code == 1 and "restored and healthy" in r.err and "mw resume" in r.log and not r.state["paused"], "rollback 3.1.113-dev", r)

    r = attempt(server, "3.1.113-dev", "3.1.114-dev", upgrade="restored")
    expect(r.code == 1 and "restored and healthy" in r.err and "mw resume" in r.log and not r.state["paused"], "rollback 3.1.114-dev", r)

    r = attempt(server, "3.1.114-dev", "3.1.115-dev", upgrade="restored")
    expect(r.code == 1 and "restored and healthy" in r.err and "mw resume" in r.log and not r.state["paused"], "rollback 3.1.115-dev", r)

    r = attempt(server, "3.1.115-dev", "3.1.116-dev", upgrade="restored")
    expect(r.code == 1 and "restored and healthy" in r.err and "mw resume" in r.log and not r.state["paused"], "rollback 3.1.116-dev", r)

    r = attempt(server, "3.1.116-dev", "3.1.117-dev", upgrade="restored")
    expect(r.code == 1 and "restored and healthy" in r.err and "mw resume" in r.log and not r.state["paused"], "rollback 3.1.117-dev", r)

    r = attempt(server, "3.1.117-dev", "3.1.118-dev", upgrade="restored")
    expect(r.code == 1 and "restored and healthy" in r.err and "mw resume" in r.log and not r.state["paused"], "rollback 3.1.118-dev", r)

    r = attempt(server, upgrade="broken")
    expect(r.code == 1 and "stays paused" in r.err and "mw resume" not in r.log and r.state["paused"], "broken", r)

    r = attempt(server, hold_lock=True)
    expect(r.code == 0 and "deferred" in r.out and not r.log, "lock", r)


GROUPS = {"upgrades": upgrade_cases, "checks": other_cases}


def available_cpus():
    if hasattr(os, "sched_getaffinity"):
        try:
            return len(os.sched_getaffinity(0))
        except OSError:
            pass
    return os.cpu_count() or 1


def run_group(group):
    server = http.server.ThreadingHTTPServer(("127.0.0.1", 0), Served)
    server.root = None
    threading.Thread(target=server.serve_forever, daemon=True).start()
    try:
        GROUPS[group](server)
    finally:
        server.shutdown()
        server.server_close()


def handle_signal(signum, _frame):
    raise SystemExit(128 + signum)


def install_signal_handlers():
    for name in ("SIGTERM", "SIGHUP"):
        sig = getattr(signal, name, None)
        if sig is not None and signal.getsignal(sig) != signal.SIG_IGN:
            signal.signal(sig, handle_signal)


def watch_parent(fd):
    try:
        while os.read(fd, 1):
            pass
    except OSError:
        pass
    finally:
        try:
            os.close(fd)
        except OSError:
            pass
    pgid = os.getpgrp()
    if pgid == os.getpid():
        signal_target = lambda sig: os.killpg(pgid, sig)
    else:
        signal_target = lambda sig: os.kill(os.getpid(), sig)
    try:
        signal_target(signal.SIGTERM)
    except ProcessLookupError:
        return
    time.sleep(0.5)
    try:
        signal_target(signal.SIGKILL)
    except ProcessLookupError:
        pass


def kill_groups(procs, sig):
    for _, proc in procs:
        if proc.poll() is None:
            try:
                os.killpg(proc.pid, sig)
            except ProcessLookupError:
                pass


def terminate_procs(procs):
    kill_groups(procs, signal.SIGTERM)
    deadline = time.monotonic() + 2.0
    try:
        for _, proc in procs:
            if proc.poll() is None:
                remaining = max(0.0, deadline - time.monotonic())
                try:
                    proc.wait(timeout=remaining)
                except subprocess.TimeoutExpired:
                    kill_groups(procs, signal.SIGKILL)
                    break
    finally:
        kill_groups(procs, signal.SIGKILL)
        for _, proc in procs:
            if proc.poll() is None:
                proc.wait()


def run_parallel(names):
    procs = []
    death_r, death_w = os.pipe()
    failed = []
    try:
        try:
            for name in names:
                out = tempfile.TemporaryFile(mode="w+", encoding="utf-8", errors="replace")
                err = tempfile.TemporaryFile(mode="w+", encoding="utf-8", errors="replace")
                try:
                    proc = subprocess.Popen(
                        [PY, str(Path(__file__).resolve()), "--group", name, "--parent-fd", str(death_r)],
                        stdin=subprocess.DEVNULL,
                        stdout=out,
                        stderr=err,
                        pass_fds=(death_r,),
                        start_new_session=True,
                    )
                except BaseException:
                    out.close()
                    err.close()
                    raise
                procs.append((name, proc, out, err))
        finally:
            os.close(death_r)
        for name, proc, out, err in procs:
            proc.wait()
            if proc.returncode != 0:
                out.seek(0)
                err.seek(0)
                failed.append((name, proc.returncode, out.read(), err.read()))
    except BaseException:
        terminate_procs([(name, proc) for name, proc, _, _ in procs])
        raise
    finally:
        os.close(death_w)
        for _, _, out, err in procs:
            out.close()
            err.close()
    if failed:
        for name, code, out, err in failed:
            if out:
                sys.stderr.write(out)
            if err:
                sys.stderr.write(err)
            print(f"auto-upgrade group {name} failed with exit {code}", file=sys.stderr)
        sys.exit(1)


def main():
    os.umask(0o077)
    install_signal_handlers()
    args = sys.argv[1:]
    if len(args) in (2, 4) and args[0] == "--group" and args[1] in GROUPS:
        if len(args) == 4:
            if args[2] != "--parent-fd" or not args[3].isdigit():
                sys.exit(f"usage: {sys.argv[0]} [--group {'|'.join(GROUPS)}]")
            parent_fd = int(args[3])
            os.set_inheritable(parent_fd, False)
            threading.Thread(target=watch_parent, args=(parent_fd,), daemon=True).start()
        run_group(args[1])
        return
    if args:
        sys.exit(f"usage: {sys.argv[0]} [--group {'|'.join(GROUPS)}]")
    names = tuple(GROUPS)
    started = time.monotonic()
    workers = min(2, len(names), available_cpus())
    if workers > 1:
        run_parallel(names)
    else:
        for name in names:
            run_group(name)
    elapsed = time.monotonic() - started
    print("auto-upgrade checks passed", flush=True)
    print(f"# auto-upgrade elapsed={elapsed:.2f}s workers={workers} groups={','.join(names)}", flush=True)
    # TAP line the repository runner (tests/run-suites.py) counts as an
    # executed case; the prose above alone is a skip, not executed evidence.
    print("ok 1 - auto-upgrade checks ran to completion", flush=True)


if __name__ == "__main__":
    main()
