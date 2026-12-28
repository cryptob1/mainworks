#!/usr/bin/python3
"""Offline tests for scripts/scratch-snapshot with disposable Git scratch copies.

Run: python3 tests/scratch-snapshot.py
Every case prints one TAP line for tests/run-suites.py. Nothing here touches
a live service; each case builds its own repository, scratch copy and export.
"""
import base64
import hashlib
import json
import os
import shutil
import signal
import subprocess
import sys
import tempfile
import time
import unittest
from pathlib import Path

ADAPTER = Path(__file__).resolve().parent.parent / "scripts" / "scratch-snapshot"


class ScratchSnapshot(unittest.TestCase):
    def setUp(self):
        self.dir = Path(tempfile.mkdtemp(prefix="mw-scratch-test-"))
        self.addCleanup(shutil.rmtree, self.dir, True)
        tree = self.dir / "tree"
        tree.mkdir()
        self.git(tree, "init", "-q")
        (tree / "README").write_text("base\n")
        (tree / "keep.txt").write_text("keep\n")
        (tree / ".gitignore").write_text("ignored\n")
        self.git(tree, "add", "-A")
        self.git(tree, "commit", "-qm", "base")
        base = self.git(tree, "rev-parse", "HEAD").strip()
        self.scratch = self.dir / "scratch"
        shutil.copytree(tree, self.scratch, symlinks=True)
        self.export = self.dir / "export"
        self.export.mkdir(mode=0o700)
        self.binding_path = self.export / "binding.json"
        self.binding = {"project": "/srv/repo.git", "work": 7, "brief": "b" * 64,
                        "base": base, "previous": "", "epoch": 3}
        self.write_binding(self.binding)

    def git(self, cwd, *args):
        env = {"PATH": os.environ.get("PATH", "/usr/bin:/bin"), "HOME": str(self.dir),
               "GIT_CONFIG_NOSYSTEM": "1", "GIT_CONFIG_GLOBAL": "/dev/null"}
        command = ["git", "-c", "user.email=test@local", "-c", "user.name=test", *args]
        return subprocess.run(command, cwd=cwd, env=env, check=True, capture_output=True, text=True).stdout

    def write_binding(self, binding):
        temporary = self.export / ".binding.tmp"
        temporary.write_text(json.dumps(binding))
        os.replace(temporary, self.binding_path)

    def env(self):
        return {"PATH": os.environ.get("PATH", "/usr/bin:/bin"), "MW_SNAPSHOT_DIR": str(self.export),
                "MW_SNAPSHOT_BINDING": str(self.binding_path)}

    def command(self, *args):
        return [sys.executable, "-I", str(ADAPTER), *args, str(self.scratch)]

    def run_adapter(self, *args, env=None):
        result = subprocess.run(self.command(*args), env=self.env() if env is None else env,
                                capture_output=True, text=True, timeout=60)
        return result.returncode, result.stderr

    def start(self):
        process = subprocess.Popen(self.command("--interval", "1"), env=self.env(),
                                   stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL)
        self.addCleanup(self.stop, process)
        return process

    @staticmethod
    def stop(process):
        if process.poll() is None:
            process.kill()
        process.wait()

    def snapshot(self):
        return json.loads((self.export / "snapshot.json").read_text())

    def wait_for(self, check, timeout=20):
        deadline = time.monotonic() + timeout
        while not check():
            if time.monotonic() > deadline:
                self.fail("timed out")
            time.sleep(0.05)

    def files(self):
        return {entry["name"]: entry for entry in self.snapshot()["files"]}

    def test_trusted_git_directory_and_symlink_parent(self):
        shutil.rmtree(self.scratch / ".git")
        (self.scratch / "README").write_text("copy\n")
        (self.scratch / "alias").symlink_to(self.dir)
        code, error = self.run_adapter("--once", "--git-dir", str(self.dir / "tree/.git"))
        self.assertEqual(code, 0, error)
        snapshot = json.loads((self.export / "snapshot.json").read_text())
        self.assertEqual([f["name"] for f in snapshot["files"]], ["README"])
        self.assertEqual(snapshot["omitted"], 1)

    def test_exports_scratch_changes(self):
        (self.scratch / "README").write_text("edited\n")
        (self.scratch / "keep.txt").unlink()
        (self.scratch / "src").mkdir()
        tool = self.scratch / "src" / "tool"
        tool.write_text("#!/bin/sh\n")
        tool.chmod(0o755)
        (self.scratch / "ignored").write_text("ignored\n")
        (self.scratch / ".env.local").write_text("private\n")
        (self.scratch / "notes").write_text("token=not-a-real-token\n")
        os.symlink("README", self.scratch / "alias")
        code, err = self.run_adapter("--once")
        self.assertEqual(code, 0, err)
        snapshot = self.snapshot()
        self.assertEqual((snapshot["version"], snapshot["complete"], snapshot["binding"]), (1, True, self.binding))
        self.assertEqual(snapshot["omitted"], 3)
        files = self.files()
        self.assertEqual(set(files), {"README", "keep.txt", "src/tool"})
        self.assertTrue(files["keep.txt"]["deleted"])
        readme = base64.b64decode(files["README"]["data"])
        self.assertEqual(readme, b"edited\n")
        self.assertEqual(files["README"]["sha256"], hashlib.sha256(readme).hexdigest())
        self.assertFalse(files["README"]["executable"])
        self.assertTrue(files["src/tool"]["executable"])
        self.assertEqual(os.stat(self.export / "snapshot.json").st_mode & 0o077, 0)
        for private in (".env.local", "notes", "alias", "not-a-real-token"):
            self.assertNotIn(private, err)
        self.assertNotIn(".env.local", json.dumps(snapshot))

    def test_requires_opt_in(self):
        code, err = self.run_adapter("--once", env={"PATH": os.environ.get("PATH", "/usr/bin:/bin")})
        self.assertEqual(code, 64, err)
        self.assertFalse((self.export / "snapshot.json").exists())

    def test_binding_change_stops_stale_writes(self):
        self.binding_path.unlink()
        self.assertEqual(self.run_adapter("--once")[0], 3)
        self.assertFalse((self.export / "snapshot.json").exists())
        self.write_binding(self.binding)
        (self.scratch / "README").write_text("first\n")
        process = self.start()
        self.wait_for(lambda: (self.export / "snapshot.json").exists())
        self.write_binding(dict(self.binding, epoch=self.binding["epoch"] + 1))
        (self.scratch / "README").write_text("after the move\n")
        self.assertEqual(process.wait(timeout=20), 3)
        snapshot = self.snapshot()
        self.assertEqual(snapshot["binding"], self.binding)
        self.assertEqual(base64.b64decode(self.files()["README"]["data"]), b"first\n")

    def test_oversized_files_are_omitted(self):
        (self.scratch / "big.bin").write_bytes(b"x" * 64)
        (self.scratch / "small.txt").write_text("ok\n")
        code, err = self.run_adapter("--once", "--limit", "16")
        self.assertEqual(code, 0, err)
        self.assertEqual(set(self.files()), {"small.txt"})
        self.assertEqual(self.snapshot()["omitted"], 1)
        self.assertNotIn("big.bin", err)

    def test_sigkill_keeps_latest_complete_snapshot(self):
        process = self.start()
        self.wait_for(lambda: (self.export / "snapshot.json").exists())
        deadline = time.monotonic() + 2.5
        while time.monotonic() < deadline:
            (self.scratch / "churn.txt").write_text(os.urandom(256 * 1024).hex())
            time.sleep(0.05)
        process.send_signal(signal.SIGKILL)
        process.wait(timeout=10)
        snapshot = self.snapshot()
        self.assertTrue(snapshot["complete"])
        for entry in snapshot["files"]:
            if not entry.get("deleted"):
                data = base64.b64decode(entry["data"])
                self.assertEqual(hashlib.sha256(data).hexdigest(), entry["sha256"])

    def test_unchanged_scratch_is_not_rewritten(self):
        (self.scratch / "README").write_text("steady\n")
        process = self.start()
        path = self.export / "snapshot.json"
        self.wait_for(path.exists)
        first = path.stat().st_ino
        time.sleep(2.5)
        self.assertIsNone(process.poll())
        self.assertEqual(path.stat().st_ino, first)


def main():
    """Run every case and print one TAP line each for tests/run-suites.py."""
    tests = list(unittest.defaultTestLoader.loadTestsFromTestCase(ScratchSnapshot))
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
