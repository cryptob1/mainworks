#!/usr/bin/env python3
"""Run tests/dashboard-http.sh as one executed case of the v3/tests/*.py checks.

Run with python3 tests/dashboard-http.py from v3/ on Linux with bash, curl,
jq and flock. The shell test uses fake curl and bwrap functions, disposable
directories and the account's real shared test lock in /run/user/UID. It
checks contention, release, exclusivity while the observer runs, the wait
bound, the assignment deadline, safe diagnostics and cancellation of
scripts/dashboard-producer. Its EXIT trap frees a held lock when an assertion
fails, and a timeout here kills the whole process group.

The shell output goes to stderr, so only this wrapper writes TAP to stdout:
one "ok 1" after every shell assertion passed and "not ok 1" with exit 1 when
one failed. A shell that refused with exit 75, was killed by a signal, could
not run a command (126 or more) or stalled past the timeout gives no verdict:
"Bail out!" and exit 75, like a refusing suite in the strict runner.
"""
import os
import signal
import subprocess
import sys
from pathlib import Path

V3 = Path(__file__).resolve().parents[1]
SCRIPT = V3 / "tests" / "dashboard-http.sh"
KEEP = ("PATH", "LANG", "LC_ALL", "TMPDIR", "USER", "LOGNAME")
TIMEOUT = 80
CASE = "dashboard-producer waits for a held test slot, times out, cancels and keeps its checks"


def kill_group(proc):
    try:
        os.killpg(proc.pid, signal.SIGKILL)
    except OSError:
        pass


def main():
    env = {key: value for key, value in os.environ.items() if key in KEEP}
    env.setdefault("PATH", "/usr/local/bin:/usr/bin:/bin")
    sys.stdout.flush()
    proc = subprocess.Popen(["bash", str(SCRIPT)], cwd=V3, env=env, stdin=subprocess.DEVNULL, stdout=2,
                            start_new_session=True)
    try:
        code = proc.wait(timeout=TIMEOUT)
    except subprocess.TimeoutExpired:
        kill_group(proc)
        proc.wait()
        print(f"Bail out! dashboard-http.sh gave no verdict within {TIMEOUT}s", flush=True)
        return 75
    except BaseException:
        kill_group(proc)
        proc.wait()
        raise
    finally:
        kill_group(proc)
    if code == 75 or code < 0 or code >= 126:
        print(f"Bail out! dashboard-http.sh gave no verdict (exited {code})", flush=True)
        return 75
    if code != 0:
        print(f"not ok 1 - {CASE} # dashboard-http.sh exited {code}")
        print("1..1")
        return 1
    print(f"ok 1 - {CASE}")
    print("1..1")
    return 0


if __name__ == "__main__":
    sys.exit(main())
