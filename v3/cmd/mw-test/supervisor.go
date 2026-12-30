package main

// Executed on the trusted Docker host, outside the container. The first
// stdout byte is a framing byte from inside, before candidate execution.
// No candidate output is parsed. A timer firing during extraction, a dead
// client, lost state or an unsuccessful kill cannot certify a timeout.
const hostSupervisor = `
import os, shutil, signal, subprocess, sys, threading, time

deadline = int(sys.argv[1]) / 1000
name = sys.argv[2]
group = sys.argv[3]
argv = sys.argv[4:]
docker = argv[:argv.index('run')]
wall_start = time.time()
mono_start = time.monotonic()
end = mono_start + (deadline - wall_start)
started = threading.Event()
lost = threading.Event()
parent = os.getppid()
removed = False

def interrupt(*args):
    lost.set()

for sig in (signal.SIGHUP, signal.SIGINT, signal.SIGTERM):
    signal.signal(sig, interrupt)

def control(*args):
    return subprocess.run(docker + list(args), stdin=subprocess.DEVNULL,
                          stdout=subprocess.PIPE, timeout=2, check=True).stdout.strip()

def state():
    return control('inspect', '--format', '{{.State.Running}} {{.State.OOMKilled}} {{.State.ExitCode}}', name)

def joined():
    pid = control('inspect', '--format', '{{.State.Pid}}', name)
    if not pid.isdigit() or int(pid) <= 0:
        return False
    for root, _, files in os.walk(group):
        if 'cgroup.procs' in files:
            with open(os.path.join(root, 'cgroup.procs'), 'rb') as members:
                if pid in members.read().split():
                    return True
    return False

def relay(proc):
    try:
        if group:
            # Only the pinned image is running. Do not even extract the
            # candidate archive until the container init is in our subtree.
            if os.read(proc.stdout.fileno(), 1) != b'\x02' or not joined():
                print("cgroup containment not verified", file=sys.stderr)
                lost.set()
                return
            if lost.is_set() or time.monotonic() >= end:
                lost.set()
                return
            with proc.stdin:
                shutil.copyfileobj(sys.stdin.buffer, proc.stdin)
        if os.read(proc.stdout.fileno(), 1) != b'\x01':
            lost.set()
            return
        if time.monotonic() < end:
            started.set()
            # Private one-byte admission attestation, sent by this trusted
            # supervisor only after the verified container start and before
            # any candidate output. The coordinator strips and consumes it
            # privately; the candidate can neither mint nor suppress it.
            os.write(1, b'\x03')
        while True:
            data = os.read(proc.stdout.fileno(), 65536)
            if not data:
                return
            while data:
                data = data[os.write(1, data):]
    except (OSError, subprocess.SubprocessError):
        lost.set()

def supervise(proc):
    global removed
    while proc.poll() is None:
        if lost.is_set() or os.getppid() != parent:
            return 75
        left = end - time.monotonic()
        if left <= 0:
            wall_left = deadline - time.time()
            if wall_left <= 0:
                break
            if wall_left > 1:
                return 75
            left = wall_left
        try:
            proc.wait(timeout=min(left, .1))
        except subprocess.TimeoutExpired:
            pass
    expired = proc.poll() is None
    if expired:
        if not started.is_set() or time.time() < deadline:
            return 75
        before = state()
        if b' true ' in before:
            return 81
        if before != b'true false 0' or proc.poll() is not None:
            return 75
        control('rm', '--force', name)
        removed = True
        proc.wait(timeout=2)
        output.join(timeout=2)
        if lost.is_set() or output.is_alive():
            return 75
        return 78 if proc.returncode == 137 else 75
    output.join(timeout=2)
    final = state()
    if b' true ' in final:
        return 81
    if lost.is_set() or output.is_alive() or not started.is_set():
        return 75
    if proc.returncode in (0, 42) and final == b'false false %d' % proc.returncode:
        return proc.returncode
    return 75

result = 75
proc = None
try:
    if end - time.monotonic() < .2:
        sys.exit(75)
    # Keep the cleanup owner alive when the Coordinator kills its group.
    # A changed parent or a closed transport also triggers forced removal.
    if os.getpgrp() != os.getpid():
        os.setsid()
    proc = subprocess.Popen(argv, stdin=subprocess.PIPE if group else None,
                            stdout=subprocess.PIPE, start_new_session=True)
    output = threading.Thread(target=relay, args=(proc,), daemon=True)
    output.start()
    result = supervise(proc)
except (OSError, subprocess.SubprocessError):
    result = 75
finally:
    if proc is not None:
        if not removed:
            try:
                control('rm', '--force', name)
                removed = True
            except (OSError, subprocess.SubprocessError):
                result = 75
        try:
            os.killpg(proc.pid, signal.SIGKILL)
        except ProcessLookupError:
            pass
        try:
            proc.wait(timeout=1)
        except subprocess.TimeoutExpired:
            result = 75
if lost.is_set() or os.getppid() != parent:
    result = 75
sys.exit(result)
`
