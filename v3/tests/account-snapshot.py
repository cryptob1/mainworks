from datetime import datetime, timedelta, timezone
from pathlib import Path
import runpy
import sys
import tempfile

snapshot = runpy.run_path(str(Path(__file__).resolve().parents[1] / 'scripts/mw-account-snapshot'))['snapshot']
now = datetime.now(timezone.utc)
account = dict(name="one", host="here", roles=[dict(role="worker"),dict(role="reviewer")],
               held=[dict(role="reviewer")], eligible=True, loggedIn=True, quota="available",
               maxSessions=2, liveSessions=[{}], observedAt=now.isoformat())


def status(**changes):
    return snapshot([account | changes], now)["one"]


assert status()["roles"] == ["worker"]
assert status()["slots"] == 1 and status()["state"] == "available"
assert status(liveSessions=[{}, {}])["state"] == "unavailable"
assert status(quota="exhausted")["state"] == "exhausted"
assert status(eligible=False)["state"] == "unavailable"
assert status(observedAt=(now - timedelta(hours=1)).isoformat())["state"] == "stale"
assert status(observedAt=None)["state"] == "stale"
assert status(maxSessions=0, liveSessions=[])["state"] == "unavailable"

# The runtime binding is checked on the exact path the launcher runs. Only a
# path that does not exist is runtime_missing, and the path is never published.
scratch = Path(tempfile.mkdtemp())
missing = str(scratch / "absent" / "agent")
plain = scratch / "plain"
plain.write_text("")


def bound(binary, **changes):
    return snapshot([account | changes], now, {"one": binary})["one"]


assert bound(sys.executable)["state"] == "available"
assert bound(missing)["state"] == "runtime_missing" and missing not in repr(bound(missing))
assert bound(str(plain))["state"] == "unavailable"
assert bound("relative/agent")["state"] == "unavailable"
assert bound(missing, quota="exhausted")["state"] == "exhausted"
assert snapshot([account], now, {"other": missing})["one"]["state"] == "available"

# TAP line the repository runner (tests/run-suites.py) counts as an executed case;
# the assertions above print nothing, which alone would be a skip.
print("ok 1 - account-snapshot checks ran to completion")
