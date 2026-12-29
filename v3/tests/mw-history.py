"""A split on a side branch must have the same history on a remote worker."""
from pathlib import Path
import os
import subprocess
import tempfile

script = Path(__file__).resolve().parents[1] / "scripts" / "mw-history"
env = dict(PATH=os.environ["PATH"], GIT_CONFIG_GLOBAL="/dev/null", GIT_CONFIG_NOSYSTEM="1")

def run(root, *args, data=None, status=0):
    result = subprocess.run(args, cwd=root, input=data, capture_output=True, env=env)
    assert result.returncode == status, (args, result.returncode, result.stderr)
    return result.stdout.strip() if args[0] == "git" else result.stdout

with tempfile.TemporaryDirectory() as tmp:
    root = Path(tmp)
    git = lambda *args, **kw: run(root, "git", *args, **kw).decode()
    git("init", "--bare", "-q", "--template=")
    # Keep this fixture small while exercising the 300-commit first-parent floor.
    stream = []
    for i in range(301):
        stream += [f"commit refs/heads/main\nmark :{i+1}\ncommitter Test <test@example.org> {1700000000+i} +0000\ndata 4\nbase\n"]
        if not i:
            stream += ["M 100644 inline package-lock.json\ndata 2\n{}\nM 100644 inline original\ndata 3\nold\n"]
        stream += ["\n"]
    for ref, mark, parents, edit in [
        ("side",302,"from :301","D original"),
        ("side",303,"from :302","M 100644 inline area\ndata 3\nnew"),
        ("main",304,"from :301\nmerge :303","D original\nM 100644 inline area\ndata 3\nnew"),
    ]:
        stream.append(f"commit refs/heads/{ref}\nmark :{mark}\ncommitter Test <test@example.org> {1700000000+mark} +0000\ndata 4\nwork\n{parents}\n{edit}\n\n")
    git("fast-import", "--quiet", data="".join(stream).encode())
    head, base = git("rev-parse","main"), git("rev-parse","main^")
    packet = run(root, script, "pack", head, base)
    assert git("rev-parse", "--is-shallow-repository") == "false"
    checkout = root / "job"
    checkout.mkdir()
    run(checkout, script, "unpack", head, base, data=packet)
    deleted = run(checkout, "git", "log", "-1", "--format=%H", "--diff-filter=D", "--", "original").decode()
    assert deleted == git("rev-parse", "side^")
    assert run(checkout, "git", "show", f"{deleted}^:original") == b"old"
    assert run(checkout, "git", "rev-parse", "HEAD").decode() == head
    assert (checkout / "area").read_text() == "new"
    for bad in [packet[:-30], packet.replace(b"history-v3", b"history-v2", 1)]:
        with tempfile.TemporaryDirectory() as job:
            run(job, script, "unpack", head, base, data=bad, status=75)
    run(root, script, "pack", head, git("rev-parse","side"), status=75)
    print("ok 1 - remote merge history, damaged packets and wrong base")
