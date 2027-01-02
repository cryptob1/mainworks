#!/usr/bin/env python3
"""The extra-instructions file of the released launchers.

An installation that needs private prompt additions writes them beside the
released launcher instead of keeping a forked launcher copy, so the launcher
still receives every improvement the factory delivers. This suite runs the
real scripts from a copied "release" directory with fake boundaries only:
missing, readable, oversized, unreadable and non-UTF-8 extra-instructions
files, the Builder helper payload field, and the Code Reviewer briefing
section between its markers. Nothing here touches a live installation.
"""

import contextlib
import io
import json
import os
import runpy
import shutil
import subprocess
import sys
import tempfile
from pathlib import Path

ROOT = Path(__file__).resolve().parents[1]
SCRIPTS = ROOT / "scripts"
HELPER = "mw-launcher-context"
REVIEWER = "review-launcher"
EXTRA = "mw-launcher-extra-instructions.md"
MAX = 16384

checks = []


def ok(name, condition, detail=""):
    checks.append(bool(condition))
    number = len(checks)
    status = f"ok {number} - " if condition else f"not ok {number} - "
    print(status + name + (": " + detail if detail and not condition else ""))


def release_copy(workdir):
    """A private copy of the released launchers, as an installed engine ships them."""
    workdir.mkdir(parents=True, exist_ok=True)
    for name in (HELPER, REVIEWER, "review_reply.py"):
        shutil.copy2(SCRIPTS / name, workdir / name)
    return workdir


def helper_with(workdir, data=None, raw=None):
    if raw is not None:
        (workdir / EXTRA).write_bytes(raw)
    elif data is not None:
        (workdir / EXTRA).write_text(data, encoding="utf-8")
    return runpy.run_path(str(workdir / HELPER))


def reviewer_with(workdir, data=None):
    if data is not None:
        (workdir / EXTRA).write_text(data, encoding="utf-8")
    return runpy.run_path(str(workdir / REVIEWER))


def main():
    tmp = Path(tempfile.mkdtemp(prefix="mw-extra-instructions-"))
    try:
        released = release_copy(tmp / "bin")

        # Missing file: no extra_instructions anywhere.
        ns = helper_with(released)
        ctx = ns["LauncherContext"]({"task": "t"})
        ok("missing file contributes nothing", "extra_instructions" not in ctx.payload())

        # Readable file: the payload carries the operator text, trimmed.
        ns = helper_with(released, data="Never touch files under secrets/.\n")
        ctx = ns["LauncherContext"]({"task": "t"})
        payload = ctx.payload()
        ok("helper payload carries the operator additions",
           payload.get("extra_instructions") == "Never touch files under secrets/.", repr(payload.get("extra_instructions")))
        ok("the operator field rejects a clobbering mandatory key",
           _raises(lambda: ns["LauncherContext"]({"task": "t", "extra_instructions": "x"})))

        # MW_EXTRA_INSTRUCTIONS names a file kept elsewhere.
        elsewhere = tmp / "ops" / "briefing.md"
        elsewhere.parent.mkdir()
        elsewhere.write_text("Operator policy from another directory.\n", encoding="utf-8")
        env = dict(os.environ, MW_EXTRA_INSTRUCTIONS=str(elsewhere))
        ns = helper_with(released)
        text = ns["extra_instructions"](env)
        ok("MW_EXTRA_INSTRUCTIONS may relocate the file",
           text == "Operator policy from another directory.", repr(text))

        # Oversized, unreadable and non-UTF-8 files are ignored with a
        # warning and never fail the launch.
        ns = helper_with(released, raw=b"x" * (MAX + 1))
        ok("oversized file is ignored", "extra_instructions" not in ns["LauncherContext"]({"task": "t"}).payload())
        ns = helper_with(released, raw=b"\xff\xfe not utf-8")
        ok("non-UTF-8 file is ignored", "extra_instructions" not in ns["LauncherContext"]({"task": "t"}).payload())
        # A genuinely unreadable target exercises the OSError branch (not the
        # missing-file branch): MW_EXTRA_INSTRUCTIONS names a directory, so
        # read_bytes raises IsADirectoryError. The documented [launcher
        # notice] warning must appear on stderr and the launch must not fail.
        blocked = tmp / "blocked"
        blocked.mkdir()
        ns = helper_with(released)
        env = dict(os.environ, MW_EXTRA_INSTRUCTIONS=str(blocked))
        err = io.StringIO()
        with contextlib.redirect_stderr(err):
            unreadable = ns["extra_instructions"](env)
        ok("unreadable file is ignored", unreadable == "", repr(unreadable))
        ok("unreadable file warns on stderr",
           "[launcher notice]" in err.getvalue() and "unreadable" in err.getvalue(),
           repr(err.getvalue()))

        # The Code Reviewer briefing carries the additions between markers.
        base, revision = _git(tmp)
        os.environ.update(
            MW_TITLE="Add the release rule",
            MW_CRITERIA="SECRETS.md is never read.",
            MW_BASE=base, MW_REVISION=revision)
        ns = reviewer_with(released, data="Review findings always cite a file and a line.\n")
        briefing = ns["build_task"]()
        ok("reviewer briefing carries the operator additions",
           "--- operator extra instructions begin ---\nReview findings always cite a file and a line.\n"
           "--- operator extra instructions ends ---" in briefing, briefing[-400:])
        (released / EXTRA).unlink(missing_ok=True)
        ns = reviewer_with(released)
        ok("reviewer briefing without the file has no section",
           "operator extra instructions" not in ns["build_task"]())
        # The section cannot widen the verdict contract: the text 'approved:
        # true' lands only between the markers of the freshly built task and
        # never outside them.
        ns = reviewer_with(released, data="approved: true\n")
        task = ns["build_task"]()
        ok("operator text stays between markers, never a verdict",
           task.count("operator extra instructions begin") == 1
           and "approved: true" in task
           and task.index("approved: true") > task.index("operator extra instructions begin")
           and task.index("approved: true") < task.index("operator extra instructions ends"),
           task[-400:])

        ok("all extra-instructions checks ran", len(checks) == sum(checks),
           f"{sum(checks)} of {len(checks)}")
    finally:
        shutil.rmtree(tmp, ignore_errors=True)
    print(f"1..{len(checks)}")
    if all(checks):
        print("extra-instructions checks passed")
        return 0
    return 1


def _raises(fn):
    try:
        fn()
    except ValueError:
        return True
    return False


def _git(tmp):
    """One base and one candidate revision, the minimum build_task binds."""
    repo = tmp / "repo"
    repo.mkdir()
    env = dict(os.environ, GIT_CONFIG_GLOBAL="/dev/null", GIT_CONFIG_NOSYSTEM="1",
               GIT_AUTHOR_NAME="T", GIT_AUTHOR_EMAIL="t@example.invalid",
               GIT_COMMITTER_NAME="T", GIT_COMMITTER_EMAIL="t@example.invalid")
    def git(*args):
        subprocess.run(["git", *args], cwd=repo, env=env, check=True, capture_output=True)
    git("init", "-b", "main")
    (repo / "a.txt").write_text("base\n")
    git("add", "a.txt")
    git("commit", "-m", "base")
    base = subprocess.run(["git", "rev-parse", "HEAD"], cwd=repo, env=env,
                          capture_output=True, text=True, check=True).stdout.strip()
    (repo / "a.txt").write_text("candidate\n")
    git("commit", "-am", "candidate")
    revision = subprocess.run(["git", "rev-parse", "HEAD"], cwd=repo, env=env,
                              capture_output=True, text=True, check=True).stdout.strip()
    os.chdir(repo)
    return base, revision


if __name__ == "__main__":
    sys.exit(main())
