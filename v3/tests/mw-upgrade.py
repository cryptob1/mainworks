#!/usr/bin/python3
"""Disposable checks for scripts/mw-upgrade with a fake systemctl and dashboard.

Run from v3/ with python3 tests/mw-upgrade.py. Nothing outside a new temporary
directory is read or changed and no real unit is touched.
"""
import hashlib
import http.server
import json
import os
from pathlib import Path
import re
import shutil
import signal
import subprocess
import sys
import tempfile
import threading

SCRIPT = Path(__file__).resolve().parent.parent / "scripts" / "mw-upgrade"
OLD, NEW = "a" * 40, "b" * 40
DECK = ["index.html", "manual.jpg", "poster.jpg", "story.mp4", "story.vtt", "story.txt", "Mainworks.pptx"]
FILM = ["architecture.mp4", "architecture.vtt", "architecture.txt"]
LAUNCHER = ["mw-launcher-context", "review-launcher", "review_reply.py"]
ENV = "MW_DATABASE_URL=postgres://mw:secret@127.0.0.1/mw\nMW_PROJECT=/srv/project.json\nMW_HELP_DECK=/old/deck\n"
UNITS = ["mw3-prod-demo.service", "mw3-coordinator-demo.service"]
CURRENT = []
SYSTEMCTL = r"""#!/bin/bash
set -eu
[[ $1 == --user ]] || exit 9
cmd=$2 unit=$3
case $unit in mw3-prod-demo.service|mw3-coordinator-demo.service) ;; *) exit 1;; esac
echo "$cmd $unit" >> "$FAKE/log"
if [[ ${FAKE_KILL_BEFORE:-} == "$cmd $unit" ]]; then kill -9 $PPID; exit 1; fi
case $cmd in
show)
    state=inactive exe=$FAKE_HERE/mw args=loop
    [[ -e $FAKE/$unit ]] && state=active
    [[ -n ${FAKE_OTHER:-} ]] && exe=/elsewhere/mw
    [[ $unit == mw3-prod-* ]] && args="serve -port $FAKE_PORT"
    echo LoadState=loaded
    echo "ActiveState=$state"
    echo "ExecStart={ path=$exe ; argv[]=$exe $args ; ignore_errors=no ; pid=0 }"
    echo "EnvironmentFiles=$FAKE_HERE/dashboard.env (ignore_errors=no)";;
stop) rm -f "$FAKE/$unit";;
start)
    if [[ -e $FAKE/nostart ]] || grep -q broken "$FAKE_HERE/mw"; then exit 1; fi
    touch "$FAKE/$unit"
    if [[ $unit == mw3-prod-* ]]; then cp "$FAKE_HERE/mw" "$FAKE/served"; cp "$FAKE_HERE/dashboard.env" "$FAKE/env"; fi;;
*) exit 9;;
esac
if [[ ${FAKE_KILL_AFTER:-} == "$cmd $unit" ]]; then kill -9 $PPID; fi
"""


class Dashboard(http.server.BaseHTTPRequestHandler):
    """Serves version, state and deck files like the unit started from FAKE."""

    def log_message(self, *args):
        pass

    def do_GET(self):
        status, body = 503, b""
        if self.path == "/help/deck/architecture.txt" and (FAKE / "kill-on-deck").exists():
            (FAKE / "kill-on-deck").unlink()
            os.kill(CURRENT[0].pid, signal.SIGKILL)
            return
        if (FAKE / UNITS[0]).exists() and "unhealthy" not in (FAKE / "served").read_text():
            status = 404
            if self.path == "/api/version":
                revision = re.search(r'"revision":"(\w+)"', (FAKE / "served").read_text())[1]
                status, body = 200, json.dumps({"revision": revision}).encode()
            elif self.path == "/api/state":
                status, body = 200, (FAKE / "state.json").read_bytes()
            elif self.path.startswith("/help/deck/"):
                deck = re.search(r"^MW_HELP_DECK=(.*)$", (FAKE / "env").read_text(), re.M)
                path = Path(deck[1], self.path.removeprefix("/help/deck/")) if deck else None
                if path and path.is_file():
                    status, body = 200, path.read_bytes()
        self.send_response(status)
        self.send_header("Content-Length", str(len(body)))
        self.end_headers()
        self.wfile.write(body)


ROOT = Path(tempfile.mkdtemp()).resolve()
FAKE, BIN, HERE = ROOT / "fake", ROOT / "bin", ROOT / "transfer"
for directory in (FAKE, BIN, HERE):
    directory.mkdir(mode=0o700)
(BIN / "systemctl").write_text(SYSTEMCTL)
(BIN / "systemctl").chmod(0o755)
server = http.server.ThreadingHTTPServer(("127.0.0.1", 0), Dashboard)
threading.Thread(target=server.serve_forever, daemon=True).start()
PORT = server.server_address[1]


def binary(revision, note=""):
    return f"#!/bin/sh\necho '{{\"revision\":\"{revision}\"}}'{note}\n"


def state(paused=True, busy=False):
    work = [{"id": 1, "stage": "live", "owner": ""}]
    if busy:
        work.append({"id": 2, "stage": "building", "owner": "Builder", "expires": "2026-12-17T12:00:00Z"})
    (FAKE / "state.json").write_text(json.dumps({"paused": paused, "work": work, "events": []}))


def reset():
    for path in [*HERE.iterdir(), *FAKE.iterdir()]:
        if path.is_dir() and not path.is_symlink():
            shutil.rmtree(path)
        else:
            path.unlink()
    (HERE / "mw").write_text(binary(OLD))
    (HERE / "mw").chmod(0o755)
    (HERE / "dashboard.env").write_text(ENV)
    (HERE / "dashboard.env").chmod(0o600)
    for unit in UNITS:
        (FAKE / unit).touch()
    shutil.copy(HERE / "mw", FAKE / "served")
    shutil.copy(HERE / "dashboard.env", FAKE / "env")
    state()


def bundle(revision=NEW, deck=DECK + FILM, note="", launchers=False):
    source = Path(tempfile.mkdtemp(dir=ROOT))
    (source / "mw").write_text(binary(revision, note))
    names = ["mw"]
    if launchers:
        for name in LAUNCHER:
            (source / name).write_text(f"#!/bin/sh\n# released {name} for {revision}\n")
            names.append(name)
    if deck:
        (source / "help-deck").mkdir()
    for name in deck:
        (source / "help-deck" / name).write_text(f"{name} for {revision}\n")
        names.append(f"help-deck/{name}")
    manifest = "".join(f"{hashlib.sha256((source / n).read_bytes()).hexdigest()}  {n}\n" for n in names)
    (source / "SHA256SUMS").write_text(manifest)
    return source, hashlib.sha256(manifest.encode()).hexdigest()


def run(mode, source=None, digest=None, revision=NEW, port=None, project="demo", **env):
    command = [sys.executable, str(SCRIPT), mode, "--project", project, "--port", str(port or PORT), "--timeout", "3"]
    if source:
        command += ["--bundle", str(source), "--manifest", str(source / "SHA256SUMS"), "--manifest-sha256", digest, "--revision", revision]
    environment = dict(os.environ, PATH=f"{BIN}:/usr/bin:/bin", FAKE=str(FAKE), FAKE_HERE=str(HERE), FAKE_PORT=str(PORT), **env)
    process = subprocess.Popen(command, cwd=HERE, env=environment, stdout=subprocess.PIPE, stderr=subprocess.PIPE, text=True)
    CURRENT[:] = [process]
    stdout, stderr = process.communicate()
    return subprocess.CompletedProcess(command, process.returncode, stdout, stderr)


def expect(result, code):
    assert result.returncode == code, (result.returncode, result.stdout, result.stderr)


def untouched(units=True):
    assert (HERE / "mw").read_text() == binary(OLD)
    assert (HERE / "dashboard.env").read_text() == ENV
    log = (FAKE / "log").read_text() if (FAKE / "log").exists() else ""
    assert not re.search(r"^(stop|start) ", log, re.M), log
    assert not units or all((FAKE / unit).exists() for unit in UNITS)


def refused(setup=None, units=True, **options):
    reset()
    source, digest = bundle(**{key: options.pop(key) for key in ("deck", "note") if key in options})
    if setup:
        setup(source)
    options.setdefault("digest", digest)
    expect(run("apply", source, **options), 1)
    untouched(units)


def symlinked(source):
    poster = source / "help-deck" / "poster.jpg"
    outside = ROOT / "poster.jpg"
    outside.write_bytes(poster.read_bytes())
    poster.unlink()
    poster.symlink_to(outside)


STATE = HERE / ".mw-upgrade"
PENDING, LAST = STATE / "pending.json", STATE / "last.json"


def quiet(mode, code, **options):
    """Run mode and require that it neither stops nor starts a unit."""
    (FAKE / "log").unlink(missing_ok=True)
    result = run(mode, **options)
    expect(result, code)
    log = (FAKE / "log").read_text() if (FAKE / "log").exists() else ""
    assert not re.search(r"^(stop|start) ", log, re.M), log
    return result


def interrupted(note="", deck_kill=False, **env):
    """Kill apply at a fake systemctl or dashboard step and check the pending record."""
    reset()
    source, digest = bundle(note=note)
    if deck_kill:
        (FAKE / "kill-on-deck").touch()
    expect(run("apply", source, digest, **env), -signal.SIGKILL)
    assert PENDING.exists() and not LAST.exists()
    assert PENDING.stat().st_mode & 0o777 == 0o600
    assert list(STATE.glob("stage-*")), "a killed apply leaves its stage"
    record = json.loads(PENDING.read_text())
    assert (record["project"], record["port"], record["revision"], record["previous_revision"]) == ("demo", PORT, NEW, OLD), record
    result = quiet("apply", 1, source=source, digest=digest)
    assert "recover" in result.stderr, result.stderr
    assert not list(STATE.glob("stage-*")), "the next run removes a stale stage"
    quiet("plan", 1, source=source, digest=digest)
    quiet("rollback", 1)


def recovered(disrupt=True):
    """Recover, check the previous files and services, then refuse to repeat."""
    if disrupt:
        expect(run("recover"), 0)
    else:
        quiet("recover", 0)
    assert (HERE / "mw").read_text() == binary(OLD)
    assert (HERE / "mw").stat().st_mode & 0o777 == 0o755
    assert (HERE / "dashboard.env").read_text() == ENV
    assert (FAKE / "served").read_text() == binary(OLD)
    assert all((FAKE / unit).exists() for unit in UNITS)
    assert json.loads((FAKE / "state.json").read_text())["paused"] is True
    assert not PENDING.exists() and not LAST.exists()
    backup, = STATE.glob("backup-*")
    assert (backup / "recovered.json").exists()
    assert not list(STATE.glob("stage-*"))
    quiet("recover", 1)


def checks():
    reset()
    source, digest = bundle()
    result = run("plan", source, digest)
    expect(result, 0)
    assert "Nothing changed" in result.stdout
    untouched()

    refused(digest="0" * 64)
    refused(lambda source: (source / "notes.txt").write_text("extra"))
    refused(lambda source: (source / "mw").write_text(binary(NEW, " # changed")))
    refused(symlinked)
    refused(deck=[name for name in DECK if name != "story.vtt"])
    refused(deck=DECK + FILM[:2])
    refused(revision="c" * 40)
    refused(lambda source: state(paused=False))
    refused(lambda source: state(busy=True))
    refused(lambda source: (FAKE / UNITS[1]).unlink(), units=False)
    refused(FAKE_OTHER="1")
    refused(port=PORT + 1)
    refused(project="../demo")

    reset()
    source, digest = bundle()
    expect(run("apply", source, digest), 0)
    deck = HERE / "help-decks" / NEW
    assert (HERE / "mw").read_text() == binary(NEW)
    assert (HERE / "mw").stat().st_mode & 0o777 == 0o755
    env = (HERE / "dashboard.env").read_text()
    assert env == ENV.replace("MW_HELP_DECK=/old/deck\n", "") + f"MW_HELP_DECK={deck}\n", env
    assert (HERE / "dashboard.env").stat().st_mode & 0o777 == 0o600
    assert deck.is_dir() and not deck.is_symlink() and deck.stat().st_mode & 0o077 == 0
    assert sorted(os.listdir(deck)) == sorted(DECK + FILM)
    backup, = (HERE / ".mw-upgrade").glob("backup-*")
    assert (backup / "mw").read_text() == binary(OLD)
    assert (backup / "dashboard.env").read_text() == ENV
    assert (backup / "dashboard.env").stat().st_mode & 0o777 == 0o600
    assert all((FAKE / unit).exists() for unit in UNITS)
    assert json.loads((FAKE / "state.json").read_text())["paused"] is True
    assert LAST.exists() and not PENDING.exists()
    quiet("recover", 1)

    state(paused=False)
    expect(run("rollback"), 1)
    assert (HERE / "mw").read_text() == binary(NEW)
    state()
    expect(run("rollback"), 0)
    assert (HERE / "mw").read_text() == binary(OLD)
    assert (HERE / "dashboard.env").read_text() == ENV
    assert not (HERE / ".mw-upgrade" / "last.json").exists()
    expect(run("rollback"), 1)

    reset()
    source, digest = bundle(deck=[])
    expect(run("apply", source, digest), 0)
    assert (HERE / "mw").read_text() == binary(NEW)
    assert (HERE / "dashboard.env").read_text() == ENV
    assert not (HERE / "help-decks").exists()

    # A bundle with the released launcher files installs them beside ./mw,
    # so the engine directory holds the released launchers, and rollback
    # restores the previous copies, removing files that did not exist.
    reset()
    source, digest = bundle(launchers=True)
    result = run("plan", source, digest)
    expect(result, 0)
    assert "launcher files" in result.stdout, result.stdout
    expect(run("apply", source, digest), 0)
    for name in LAUNCHER:
        path = HERE / name
        assert path.read_text() == f"#!/bin/sh\n# released {name} for {NEW}\n", name
        assert path.stat().st_mode & 0o777 == 0o755, name
    backup, = (HERE / ".mw-upgrade").glob("backup-*")
    assert LAST.exists()
    state(paused=False)
    expect(run("rollback"), 1)
    for name in LAUNCHER:
        assert (HERE / name).exists(), name
    state()
    expect(run("rollback"), 0)
    assert (HERE / "mw").read_text() == binary(OLD)
    for name in LAUNCHER:
        assert not (HERE / name).exists(), name
    assert not (HERE / ".mw-upgrade" / "last.json").exists()

    # A forked installation: launcher copies already exist, and rollback
    # restores exactly those files.
    reset()
    for name in LAUNCHER:
        fork = HERE / name
        fork.write_text(f"#!/bin/sh\n# installation fork of {name} (work 6402)\n")
        fork.chmod(0o755)
    source, digest = bundle(launchers=True)
    expect(run("apply", source, digest), 0)
    assert (HERE / LAUNCHER[0]).read_text() == f"#!/bin/sh\n# released {LAUNCHER[0]} for {NEW}\n"
    state()
    expect(run("rollback"), 0)
    for name in LAUNCHER:
        assert (HERE / name).read_text() == f"#!/bin/sh\n# installation fork of {name} (work 6402)\n", name

    # Upgrade -> mw release-launchers apply -> mw-upgrade rollback:
    # while a switched project (<project>-released.json) still references the
    # installed launchers, mw-upgrade rollback refuses with a non-zero exit
    # and preserves ./mw-launcher-context and ./review-launcher. Once
    # mw release-launchers rollback runs and MW_PROJECT is repointed,
    # mw-upgrade rollback succeeds.
    reset()
    source, digest = bundle(launchers=True)
    expect(run("apply", source, digest), 0)
    orig_env = (HERE / "dashboard.env").read_bytes()
    switched = HERE / "project-released.json"
    switched.write_text(json.dumps({
        "Builder": f"python3 -IB {HERE / 'mw-launcher-context'}",
        "Review": f"python3 -IB {HERE / 'review-launcher'}",
    }))
    (HERE / "dashboard.env").write_text(
        f"MW_DATABASE_URL=postgres://mw:secret@127.0.0.1/mw\nMW_PROJECT={switched}\nMW_HELP_DECK=/old/deck\n"
    )
    (HERE / "dashboard.env").chmod(0o600)
    state()
    result = run("rollback")
    expect(result, 1)
    assert "mw release-launchers rollback" in result.stderr, result.stderr
    assert (HERE / "mw-launcher-context").exists()
    assert (HERE / "review-launcher").exists()
    assert (HERE / "review_reply.py").exists()
    assert LAST.exists()
    # After rolling back the launcher switch and repointing MW_PROJECT,
    # mw-upgrade rollback succeeds.
    rollback_proj = HERE / "project-released-rollback.json"
    rollback_proj.write_text(json.dumps({
        "Builder": "python3 -IB /opt/fork/mw-launcher-context",
        "Review": "python3 -IB /opt/fork/review-launcher",
    }))
    (HERE / "dashboard.env").write_bytes(orig_env)
    (HERE / "dashboard.env").chmod(0o600)
    state()
    expect(run("rollback"), 0)
    assert (HERE / "mw").read_text() == binary(OLD)
    for name in LAUNCHER:
        assert not (HERE / name).exists(), name

    # Regression check on v3/docs/upgrade.md ('Move an installation onto the released launchers'):
    # must require running 'mw release-launchers rollback' before 'mw-upgrade rollback'
    # and must not claim that 'mw-upgrade rollback' alone restores recorded commands.
    upgrade_doc = (SCRIPT.parent.parent / "docs" / "upgrade.md").read_text(encoding="utf-8")
    section_start = upgrade_doc.index("## Move an installation onto the released launchers")
    section_end = upgrade_doc.index("\n## ", section_start + 1)
    section = upgrade_doc[section_start:section_end]
    assert "mw release-launchers rollback" in section, section
    assert "mw-upgrade rollback" in section, section
    assert section.index("mw release-launchers rollback") < section.rindex("mw-upgrade rollback"), section
    assert "`rollback` alone is enough to restore the previous engine version together with the recorded commands" not in section, section

    # A partial launcher bundle is refused.
    reset()
    source, digest = bundle(launchers=True)
    (source / "review_reply.py").unlink()
    manifest = "".join(
        f"{hashlib.sha256((source / n).read_bytes()).hexdigest()}  {n}\n"
        for n in (["mw"] + [n for n in LAUNCHER if n != "review_reply.py"] + [f"help-deck/{d}" for d in DECK + FILM])
    )
    (source / "SHA256SUMS").write_text(manifest)
    digest = hashlib.sha256(manifest.encode()).hexdigest()
    result = run("apply", source, digest)
    expect(result, 1)
    untouched()

    reset()
    source, digest = bundle(note=" # broken")
    result = run("apply", source, digest)
    expect(result, 1)
    assert "restored" in result.stderr, result.stderr
    assert (HERE / "mw").read_text() == binary(OLD)
    assert (HERE / "dashboard.env").read_text() == ENV
    assert all((FAKE / unit).exists() for unit in UNITS)
    assert not (HERE / ".mw-upgrade" / "last.json").exists()
    assert not PENDING.exists()
    backup, = STATE.glob("backup-*")
    assert (backup / "failed.json").exists()
    quiet("recover", 1)

    # Killed before the first stop: the previous service runs, so recovery checks it and stops nothing.
    interrupted(FAKE_KILL_BEFORE="stop mw3-coordinator-demo.service")
    assert (HERE / "mw").read_text() == binary(OLD)
    assert all((FAKE / unit).exists() for unit in UNITS)
    state(paused=False)
    quiet("recover", 1)
    state(busy=True)
    quiet("recover", 1)
    state()
    (FAKE / "served").write_text(binary(OLD, " # unhealthy"))
    quiet("recover", 1)
    (FAKE / "served").write_text(binary(OLD))
    assert PENDING.exists()
    recovered(disrupt=False)

    # Only the Coordinator stopped: the previous dashboard must still report paused and idle.
    interrupted(FAKE_KILL_AFTER="stop mw3-coordinator-demo.service")
    assert (FAKE / UNITS[0]).exists() and not (FAKE / UNITS[1]).exists()
    state(paused=False)
    quiet("recover", 1)
    state(busy=True)
    quiet("recover", 1)
    state()
    recovered()

    interrupted(FAKE_KILL_AFTER="stop mw3-prod-demo.service")
    assert (HERE / "mw").read_text() == binary(OLD)
    assert not any((FAKE / unit).exists() for unit in UNITS)
    recovered()

    interrupted(FAKE_KILL_BEFORE="start mw3-prod-demo.service")
    assert (HERE / "mw").read_text() == binary(NEW)
    assert f"MW_HELP_DECK={HERE / 'help-decks' / NEW}\n" in (HERE / "dashboard.env").read_text()
    assert not any((FAKE / unit).exists() for unit in UNITS)
    recovered()

    # The new dashboard answers, so it must report paused and idle too.
    interrupted(FAKE_KILL_AFTER="start mw3-prod-demo.service")
    assert (FAKE / UNITS[0]).exists() and not (FAKE / UNITS[1]).exists()
    state(paused=False)
    quiet("recover", 1)
    state()
    recovered()

    # Both new units run but the dashboard never answers, so rollback cannot check it.
    interrupted(note=" # unhealthy", FAKE_KILL_AFTER="start mw3-coordinator-demo.service")
    assert all((FAKE / unit).exists() for unit in UNITS)
    assert (FAKE / "served").read_text() == binary(NEW, " # unhealthy")
    recovered()

    # Verified, but killed before the pending record became last.json.
    interrupted(deck_kill=True)
    assert (FAKE / "served").read_text() == binary(NEW)
    recovered()

    # Unexpected files, a changed backup or another installation refuse without restarting.
    interrupted(FAKE_KILL_BEFORE="start mw3-prod-demo.service")
    installed = (HERE / "dashboard.env").read_text()
    (HERE / "dashboard.env").write_text(installed + "EXTRA=1\n")
    quiet("recover", 1)
    (HERE / "dashboard.env").write_text(installed)
    (HERE / "mw").write_text(binary(NEW, " # edited"))
    quiet("recover", 1)
    (HERE / "mw").write_text(binary(NEW))
    backup, = STATE.glob("backup-*")
    (backup / "mw").write_text(binary(OLD, " # edited"))
    quiet("recover", 1)
    (backup / "mw").write_text(binary(OLD))
    quiet("recover", 1, port=PORT + 1)
    quiet("recover", 1, project="other")
    quiet("recover", 1, FAKE_OTHER="1")
    assert PENDING.exists()
    recovered()

    # An interrupted recovery is finished by running recover again.
    interrupted(FAKE_KILL_AFTER="start mw3-coordinator-demo.service")
    expect(run("recover", FAKE_KILL_BEFORE="start mw3-prod-demo.service"), -signal.SIGKILL)
    assert PENDING.exists() and (HERE / "mw").read_text() == binary(OLD)
    recovered()

    # Restoration itself failed: apply exits 3 and keeps the pending record.
    reset()
    source, digest = bundle()
    (FAKE / "nostart").touch()
    result = run("apply", source, digest)
    expect(result, 3)
    assert "recover" in result.stderr, result.stderr
    assert PENDING.exists() and not LAST.exists()
    quiet("rollback", 1)
    (FAKE / "nostart").unlink()
    recovered()


try:
    checks()
finally:
    server.shutdown()
    shutil.rmtree(ROOT)
print("mw-upgrade checks passed")

# TAP line the repository runner (tests/run-suites.py) counts as an executed case;
# the prose above alone is a skip, not executed evidence.
print("ok 1 - mw-upgrade checks ran to completion")
