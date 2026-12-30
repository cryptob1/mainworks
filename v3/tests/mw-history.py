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
    # Reach the 1,000 matching subjects so the fallback cannot include the entire history.
    # The final merge has a nonmatching subject, putting the floor at main~1001.
    stream = []
    for mark in (1400, 1401):
        stream.append(f"commit refs/heads/main\nmark :{mark}\ncommitter Test <test@example.org> {1699999500+mark} +0000\ndata 4\nbase\n")
        if mark == 1401:
            stream.append("M 100644 inline tests/reconcile-tick-cause.test.ts\ndata 5\nproof\n")
        stream.append("\n")
    for i in range(1001):
        stream += [f"commit refs/heads/main\nmark :{i+1}\ncommitter Test <test@example.org> {1700001000+i} +0000\ndata 15\nMerge GY-1: fix\n"]
        if not i:
            stream += ["D tests/reconcile-tick-cause.test.ts\nM 100644 inline package-lock.json\ndata 2\n{}\nM 100644 inline original\ndata 3\nold\n"]
        elif i == 1:
            stream.append("M 100644 inline tests/reconcile-tick-cause.test.ts\ndata 6\ninside\n")
        elif i == 2:
            stream.append("D tests/reconcile-tick-cause.test.ts\n")
        stream += ["\n"]
    for ref, mark, parents, edit in [
        ("side",1002,"from :1001","D original"),
        ("side",1003,"from :1002","M 100644 inline area\ndata 3\nnew"),
        ("main",1004,"from :1001\nmerge :1003","D original\nM 100644 inline area\ndata 3\nnew"),
    ]:
        stream.append(f"commit refs/heads/{ref}\nmark :{mark}\ncommitter Test <test@example.org> {1700001000+mark} +0000\ndata 4\nwork\n{parents}\n{edit}\n\n")
    git("fast-import", "--quiet", data="".join(stream).encode())
    head, base = git("rev-parse","main"), git("rev-parse","main^")
    # Only this disposable operator installation uses synthetic pins.
    installed = script.read_text()
    pin = 'e9ee131bd60bc65672c075528ccf1f2d9d59f2d1'
    tree = '5d92580c88c29e5f30c98889510d590e5f4c1dc1'
    assert installed.count(pin) == installed.count(tree) == 1
    run(root, script, 'pack', head, base, status=75)
    floor = git('rev-parse', 'main~1001')
    fixture = git('rev-parse', 'main~1002')
    parent = git('rev-parse', fixture + '^')
    script = root / 'installed-history'
    script.write_text(installed.replace(pin, fixture))
    script.chmod(0o700)
    run(root, script, 'pack', head, base, status=75)
    script.write_text(installed.replace(pin, fixture).replace(tree, git('rev-parse', fixture + '^{tree}')))
    packet = run(root, script, "pack", head, base)
    assert git("rev-parse", "--is-shallow-repository") == "false"
    checkout = root / "job"
    checkout.mkdir()
    run(checkout, script, "unpack", head, base, data=packet)
    assert fixture in (checkout / '.git/shallow').read_text().splitlines()
    assert set((checkout / '.git/shallow').read_text().splitlines()) == {floor, fixture}
    assert run(checkout, 'git', 'show', fixture + ':tests/reconcile-tick-cause.test.ts') == b'proof'
    assert run(checkout, 'git', 'rev-list', '--count', fixture) == b'1'
    run(checkout, 'git', 'cat-file', '-e', parent, status=1)
    # An already reachable pin must leave its parent and the normal cutoff intact.
    inside = git('rev-parse', 'main~1000')
    inside_script = root / 'inside-history'
    inside_script.write_text(installed.replace(pin, inside).replace(tree, git('rev-parse', inside + '^{tree}')))
    inside_script.chmod(0o700)
    inside_packet = run(root, inside_script, 'pack', head, base)
    with tempfile.TemporaryDirectory() as job:
        run(job, inside_script, 'unpack', head, base, data=inside_packet)
        assert (Path(job) / '.git/shallow').read_text().splitlines() == [floor]
        assert run(job, 'git', 'rev-parse', inside + '^').decode() == floor
        assert run(job, 'git', 'show', inside + ':tests/reconcile-tick-cause.test.ts') == b'inside'
        run(job, 'git', 'cat-file', '-e', fixture, status=1)
    with tempfile.TemporaryDirectory() as job:
        wrong = root / 'wrong-tree'
        wrong.write_text(installed.replace(pin, fixture))
        wrong.chmod(0o700)
        run(job, wrong, 'unpack', head, base, data=packet, status=75)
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
