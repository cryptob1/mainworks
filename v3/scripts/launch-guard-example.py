#!/usr/bin/python3
"""Worked example of a trusted launch guard for a Builder or Code Reviewer adapter.

The guard runs at module scope, before main() starts a model session. Each
requirement is one exact typed check that names its own code, because a line
number read inside a module-scope exception handler points at the handler,
never at the requirement that failed.

Contract, see docs/launch-failures.md:
- MW_ACCOUNT names the alias. MW_LAUNCH_CODE, when set, is a private file.
- On explicit evidence write exactly one code and exit 75.
- Without evidence write nothing. Unknown stays unknown.
- Never write secrets, provider output, stack traces or paths.

MW_ACCOUNT_STATUS is the path of a JSON object keyed by alias, for example
{"review-a": {"state": "available", "signin_required": false,
"quota_exceeded": false}}, written by the operator's trusted status probe.

MW_RUNTIME_BINDINGS is the path of a JSON object binding each alias to the
absolute path of the executable its launcher runs. The account probe reads the
same file (scripts/mw-account-snapshot --runtimes), so both check the same
binding. MW_RUNTIME_BINARY names one executable directly instead. Only a path
that does not exist counts as missing. A relative path, a file that is not
executable, a permission or other error, or an unreadable bindings file proves
nothing.
"""
import json
import os
import stat
import sys

CODES = ("availability", "signin", "quota", "infrastructure", "runtime_missing")


def record(code):
    """Write exactly one fixed launch code when the Coordinator asked for it."""
    if code not in CODES:
        raise ValueError("unknown launch code")
    path = os.environ.get("MW_LAUNCH_CODE")
    if path:
        with open(path, "w", encoding="ascii") as f:
            f.write(code)


def require(code, ok):
    """One launch requirement with its explicit code."""
    if not ok:
        record(code)
        sys.exit(75)


def status(alias):
    """The status record for alias, or None when there is no evidence."""
    try:
        with open(os.environ["MW_ACCOUNT_STATUS"], encoding="utf-8") as f:
            doc = json.load(f)
    except (KeyError, OSError, ValueError):
        return None
    entry = doc.get(alias) if isinstance(doc, dict) else None
    return entry if isinstance(entry, dict) else None


def runtime_binding(alias):
    """The executable bound to alias, "" without a binding, None without evidence."""
    path = os.environ.get("MW_RUNTIME_BINDINGS")
    if not path:
        return os.environ.get("MW_RUNTIME_BINARY", "")
    try:
        with open(path, encoding="utf-8") as f:
            doc = json.load(f)
    except (OSError, ValueError):
        return None
    binary = doc.get(alias, "") if isinstance(doc, dict) else None
    return binary if isinstance(binary, str) else None


def runtime_present(path):
    """True or False on explicit evidence, None when the check proves nothing."""
    if not os.path.isabs(path):
        return None
    try:
        info = os.stat(path)
    except FileNotFoundError:
        return False
    except OSError:
        return None
    return True if stat.S_ISREG(info.st_mode) and os.access(path, os.X_OK) else None


def main(alias):
    # A real adapter starts the model session here, without MW_LAUNCH_CODE.
    print("launching as " + alias)
    return 0


if __name__ == "__main__":
    alias = os.environ.get("MW_ACCOUNT", "")
    runtime = runtime_binding(alias)
    if runtime is None:
        # Unreadable bindings prove nothing about the cause. Stop unclassified.
        sys.exit(75)
    if runtime:
        present = runtime_present(runtime)
        if present is None:
            sys.exit(75)
        require("runtime_missing", present)
    account = status(alias)
    if account is None:
        # No readable status proves nothing about the cause. Stop unclassified.
        sys.exit(75)
    require("signin", account.get("signin_required") is not True)
    require("quota", account.get("quota_exceeded") is not True)
    require("availability", account.get("state") == "available")
    sys.exit(main(alias))
