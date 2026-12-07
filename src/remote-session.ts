// GY-3405, GY-4004, GY-4343: agent sessions on added compute hosts. Runs the runtime in a container via
// mainworks-host-shim `run-session`, streaming login files in memory only, mirroring checkout state back to
// this worktree, handing over the commits of the refs the item names (GY-5185), relaying `mainworks` CLI calls
// here, and delegating SSH spawn/env/cleanup to src/hosts.ts.
import { execFile, spawn } from 'node:child_process';
import { randomUUID } from 'node:crypto';
import { existsSync, readFileSync, statSync } from 'node:fs';
import { copyFile, mkdtemp, rm, writeFile } from 'node:fs/promises';
import { homedir, tmpdir } from 'node:os';
import { basename, dirname, isAbsolute, join, resolve } from 'node:path';
import { defaultChildRun, type ChildRun } from './child-runner.js';
import { cleanupSshSession, coolSessionHost, hostBench, probeHost, readHosts, sessionCooldown, spawnSshSession, sshSessionEnv, type HostRecord, type SessionCooldown } from './hosts.js';
import { remoteShardSession, shardSshSession } from './merge-writer/remote-shards.js';
import { trialImage } from './merge-writer/trial-container.js';
import { trialHotCelsius } from './merge-writer/trial-load.js';
import { borrowedEnvironment, conversationPaths, conversationSkippedLine, injectMemoryHomeIntoBwrap, lendWhole, LoginUnavailableError, tokenFiles, withBorrowedLogin, type LoginHomeClient } from './login-home.js';
import { checkHostAccountReadiness, defaultRemoteStartupTimeoutMs, recordHostAccountReadiness, remoteStartupGuard, type RemoteSessionHostOptions } from './host-account-readiness.js';
import { setting } from './setting.js';
import { noSessionSlotExit } from './host-shim.js';
import { expandLoginHome } from './model/login-homes.js';
import { detectLoggedOut } from './master/runtime-prompt.js';

export const remoteRuntimes: readonly string[] = ['claude', 'codex', 'opencode', 'cursor'];
export const loginFiles = ['.credentials.json', '.claude.json', 'settings.json', 'auth.json', 'config.toml', 'opencode/auth.json', 'cursor/auth.json', 'cli-config.json'];
const sessionDirectory = '/tmp/mainworks-session', marker = '\u001emainworks-', syncSeconds = 5;
/** GY-5122: the words a host's boot says when a lent file is not byte-identical to what the login home sent. */
const lentIncomplete = 'lent file arrived incomplete:';

/** Container boot process: installs handed-over files in tmpfs, relays calls/work frames over stderr, and returns changed login files. */
export const sessionBoot = String.raw`import base64, hashlib, json, os, shutil, subprocess, sys, threading, time
session = '${sessionDirectory}'
received = bytearray()
def line():
    while (end := received.find(b'\n')) < 0:
        chunk = os.read(0, 65536)
        if not chunk:
            data = bytes(received)
            received.clear()
            return data or None
        received.extend(chunk)
    data = bytes(received[:end])
    del received[:end + 1]
    return data
handover = json.loads(line())
files = {path: base64.b64decode(text) for path, text in handover['files'].items()}
for path, data in files.items():
    os.makedirs(os.path.dirname(path), mode=0o700, exist_ok=True)
    with os.fdopen(os.open(path, os.O_WRONLY | os.O_CREAT | os.O_TRUNC, 0o600), 'wb') as out_file: out_file.write(data)
for path, (size, digest) in handover.get('whole', {}).items():
    data = open(path, 'rb').read() if os.path.isfile(path) else b''
    if len(data) != size or hashlib.sha256(data).hexdigest() != digest:
        sys.stderr.write('mainworks: ${lentIncomplete} %s (%d of %d bytes) before the agent started\n' % (path, len(data), size))
        sys.exit(1)
# GY-5114: the token files this session was lent, as last written here or handed back, so each refresh is sent once.
login_lock = threading.Lock()
checkpoint = {path: files[path] for path in handover.get('tokens', [])}
def install(path, data):
    open(path + '.mainworks-part', 'wb').write(data)
    os.replace(path + '.mainworks-part', path)
def given(files_in):
    # The login home sends a login this session's lease holder refreshed.
    with login_lock:
        for path, data in files_in.items():
            if path in handover['back']:
                raw = base64.b64decode(data)
                install(path, raw)
                files[path] = raw
                checkpoint[path] = raw
def refreshed():
    # A login this session's own runtime refreshed goes back to the login home while it runs.
    with login_lock:
        changed = {}
        for path in handover.get('tokens', []):
            try: now = open(path, 'rb').read()
            except OSError: continue
            if now == checkpoint.get(path): continue
            # A token file its runtime is still writing is not whole JSON yet: it waits for the next tick.
            try: json.loads(now)
            except ValueError: continue
            checkpoint[path] = now
            changed[path] = base64.b64encode(now).decode()
        if changed: say('refresh', json.dumps(changed))
os.makedirs(os.environ['HOME'], mode=0o700, exist_ok=True)
os.makedirs(session, mode=0o700, exist_ok=True)
git = lambda *words, env=None: subprocess.run(['git'] + list(words), capture_output=True, env=env)
out = lambda *words, env=None: git(*words, env=env).stdout.decode().strip()
start = out('rev-parse', 'HEAD')
fifo_path = os.path.join(session, 'calls')
if os.path.exists(fifo_path): os.remove(fifo_path)
os.mkfifo(fifo_path, 0o600)
lock, state, pending, sent, unfinished = threading.Lock(), threading.Lock(), set(), {}, False
def write(data):
    while data: data = data[os.write(2, data):]
def say(kind, text):
    global unfinished
    with lock:
        write((b'\n' if unfinished else b'') + ('\x1emainworks-' + kind + ' ' + text + '\n').encode())
        unfinished = False
def unbundle(name, data):
    path = os.path.join(session, name)
    open(path, 'wb').write(base64.b64decode(data))
    return out('bundle', 'unbundle', path).split()
prior = handover.get('priorAttempts')
if prior:
    if prior.get('bundle'): unbundle('prior.bundle', prior['bundle'])
    for ref, oid in prior.get('refs', {}).items(): git('update-ref', ref, oid)
source = handover.get('sourceRefs')
if source:
    # GY-5185: the commits of the refs the item names, as one pack against the base; each under refs/mainworks/source/.
    if source.get('pack'):
        path = os.path.join(session, 'source.pack')
        open(path, 'wb').write(base64.b64decode(source['pack']))
        subprocess.run(['git', 'index-pack', '--stdin'], stdin=open(path, 'rb'), capture_output=True, check=True)
    for ref, oid in source.get('refs', {}).items(): git('update-ref', ref, oid)
def sync():
    try: send()
    except Exception: pass
def send():
    with state:
        head = out('rev-parse', 'HEAD')
        if not head: return
        merge_head = out('rev-parse', '-q', '--verify', 'MERGE_HEAD') or None
        unmerged = [entry for entry in out('diff', '--name-only', '--diff-filter=U').splitlines() if entry] if merge_head else []
        msg_path = merge_head and out('rev-parse', '--path-format=absolute', '--git-path', 'MERGE_MSG')
        merge_msg = open(msg_path, 'r', encoding='utf-8', errors='replace').read() if msg_path and os.path.exists(msg_path) else None
        index = os.path.join(session, 'index')
        shutil.copyfile(out('rev-parse', '--path-format=absolute', '--git-path', 'index'), index)
        env = dict(os.environ, GIT_INDEX_FILE=index, GIT_AUTHOR_NAME='Mainworks', GIT_AUTHOR_EMAIL='mainworks@localhost', GIT_COMMITTER_NAME='Mainworks', GIT_COMMITTER_EMAIL='mainworks@localhost')
        git('add', '-A', '--', '.', ':(exclude)node_modules', env=env)
        tree = out('write-tree', env=env)
        if sent.get('state') == (head, tree, merge_head, tuple(unmerged)): return
        work = head if tree == out('rev-parse', 'HEAD^{tree}') else out('commit-tree', tree, '-p', head, '-m', 'uncommitted work', env=env)
        if not work: return
        bundle = None
        if work != start:
            git('update-ref', 'refs/mainworks/work', work)
            path = os.path.join(session, 'work.bundle')
            if git('bundle', 'create', path, 'refs/mainworks/work', '^' + start, *(['^' + sent['head']] if sent.get('head') else [])).returncode == 0:
                bundle = base64.b64encode(open(path, 'rb').read()).decode()
        payload = {'head': head, 'work': work, 'bundle': bundle, **({'mergeHead': merge_head, 'unmerged': unmerged, 'mergeMsg': merge_msg} if merge_head else {})}
        say('work', json.dumps(payload))
        sent.update(head=head, state=(head, tree, merge_head, tuple(unmerged)))
def said():
    global unfinished
    while (data := os.read(runtime.stderr.fileno(), 65536)):
        with lock:
            write(data.replace(b'\x1e', b'^'))
            unfinished = not data.endswith(b'\n')
def calls():
    while True:
        with open(fifo_path) as fifo:
            for request in fifo:
                pending.add(json.loads(request)['id'])
                sync()
                say('call', request.strip())
def answers():
    while (text := line()) is not None:
        reply = json.loads(text)
        if reply.get('refresh'):
            given(reply['refresh'])
            continue
        if reply.get('commits'):
            with state:
                tips = unbundle('answer.bundle', reply['commits'])
                if tips: git('reset', '-q', '--hard', tips[0]) if out('rev-parse', '-q', '--verify', 'MERGE_HEAD') else git('merge', '-q', '--ff-only', tips[0])
                if reply.get('originRef') and reply.get('originSha'): git('update-ref', reply['originRef'], reply['originSha'])
        elif reply.get('merge'):
            merge = reply['merge']
            with state:
                if merge.get('bundle'): unbundle('merge.bundle', merge['bundle'])
                if merge.get('ref'): git('update-ref', merge['ref'], merge['head'])
                if out('rev-parse', '-q', '--verify', 'MERGE_HEAD') != merge['head']: git('merge', '--no-commit', '--no-edit', merge.get('ref') or merge['head'])
        target = os.path.join(session, 'answer-' + reply['id'] + '.json')
        open(target + '.part', 'wb').write(text)
        os.rename(target + '.part', target)
        pending.discard(reply['id'])
    runtime.terminate()
def watch():
    while True:
        time.sleep(handover.get('syncSeconds', ${syncSeconds}))
        if not pending: sync()
        refreshed()
runtime = subprocess.Popen(sys.argv[1:], stdin=subprocess.DEVNULL, stderr=subprocess.PIPE)
say('started', '{}')
errors = threading.Thread(target=said, daemon=True)
errors.start()
for task in (calls, answers, watch): threading.Thread(target=task, daemon=True).start()
code = runtime.wait()
errors.join(5)
sync()
paths = list(handover['back'])
for root in handover.get('conversation', []):
    if os.path.isfile(root) and not os.path.islink(root): paths.append(root)
    elif os.path.isdir(root) and not os.path.islink(root):
        for directory, dirs, names in os.walk(root):
            dirs[:] = [name for name in dirs if not os.path.islink(os.path.join(directory, name))]
            paths.extend(os.path.join(directory, name) for name in names if not os.path.islink(os.path.join(directory, name)))
back = {}
for path in paths:
    try: now = open(path, 'rb').read()
    except OSError: continue
    if path not in handover['back'] or now != files.get(path): back[path] = base64.b64encode(now).decode()
say('login', json.dumps(back))
sys.exit(code)
`;

const sessionRelay = `import { existsSync, readFileSync, writeFileSync } from 'node:fs';
import { randomUUID } from 'node:crypto';
const session = ${JSON.stringify(sessionDirectory)}, id = randomUUID();
writeFileSync(session + '/calls', JSON.stringify({ id, argv: process.argv.slice(2) }) + '\\n', { flag: 'a' });
const answer = session + '/answer-' + id + '.json';
while (!existsSync(answer)) Atomics.wait(new Int32Array(new SharedArrayBuffer(4)), 0, 0, 50);
const reply = JSON.parse(readFileSync(answer, 'utf8'));
process.stdout.write(reply.stdout); process.stderr.write(reply.stderr); process.exitCode = reply.status;
`;

export interface RemoteSession {
  target: string; worktree: string; hostsFile?: string; account?: string; startupTimeoutMs?: number;
  localArgv?: string[]; noLocal?: boolean; onLocal?: () => void;
  homes?: string[];
  loginHome?: { client: LoginHomeClient; account: string; home: string; sessionId: string; holder: string; factory?: string; homeVariable?: string | null; conversation?: string };
  cli: string; argv: string[]; env: Record<string, string>; confine?: string[];
  /** GY-5185: branches or commits of the coordinator repository the session receives under refs/mainworks/source/*. */
  sources?: string[];
  run?: ChildRun; image?: string; syncSeconds?: number; output?: NodeJS.WritableStream; errors?: NodeJS.WritableStream;
}

const droppedExit = 255;

/** GY-5185: the ref a session holds a source an item names under: the source without its refs/heads/ or refs/remotes/ prefix. */
const sourceSessionRef = (source: string) => `refs/mainworks/source/${source.replace(/^refs\/(?:heads|remotes)\//, '')}`;
/** GY-5185: the commit a source an item names in the repository at `directory`; one the repository lacks refuses in one line. */
export async function sourceCommit(run: ChildRun, directory: string, source: string): Promise<string> {
  const oid = (await Promise.resolve().then(() => run('git', ['-C', directory, 'rev-parse', '--verify', '--end-of-options', `${source}^{commit}`])).catch(() => '')).trim();
  if (!oid) throw new Error(`source ref ${JSON.stringify(source)} is not a branch or commit in the coordinator repository; name one it holds`);
  return oid;
}

/** GY-5004: a borrowed login home as a build machine reads it: a `~/` home lent from the login-home host becomes this
 * user's absolute home path, its lent files and every variable naming it moved there, since the host only binds absolute homes. */
export function borrowedSessionHome(lent: string, borrowed: { files: Record<string, string> }, env: Record<string, string>) {
  const home = expandLoginHome(lent, homedir());
  return {
    home,
    entries: Object.entries(borrowed.files).map(([path, data]): [string, string] => [path.startsWith(`${lent}/`) ? home + path.slice(lent.length) : path, data]),
    env: borrowedEnvironment(env, lent, home),
  };
}
/** GY-4131: exit code when `noLocal` is set and host preparation failed (distinct from 75 release handover). */
export const remoteFallbackExit = 76;

function remoteSettingsFiles(argv: readonly string[], worktree: string): string[] {
  const root = resolve(worktree), paths: string[] = [];
  for (let i = 1; i < argv.length; i++) {
    const word = argv[i]!, value = word === '--settings' ? argv[++i] : word.startsWith('--settings=') ? word.slice(11) : undefined;
    if (!value || !isAbsolute(value)) continue;
    const target = resolve(value);
    if (target === root || target.startsWith(`${root}/`)) continue;
    try { if (statSync(target).isFile()) paths.push(value); } catch {}
  }
  return [...new Set(paths)];
}

/** The attempt starts here instead: `host` pauses the host's sessions, `full` leaves it open, `account` keeps only this account off it. */
class SessionPreparationError extends Error { constructor(message: string, readonly scope: 'host' | 'full' | 'account' = 'host', readonly lent = false) { super(message); } }

/** Preparation never ends the attempt: the same supervisor starts its local command instead. */
export async function runRemoteSession(input: RemoteSession): Promise<number> {
  const paused = await sessionCooldown(input.target, input.hostsFile);
  try {
    if (paused) throw new SessionPreparationError(paused.reason);
    return await runOnHost(input);
  } catch (error) {
    if (!(error instanceof SessionPreparationError)) throw error;
    if (error.scope === 'full') (input.errors ?? process.stderr).write(`${input.target} has no free session slot. Starting this attempt on this machine.\n`);
    else {
      // GY-5122: a lent file that arrived incomplete is the transfer's fault, not the account's.
      if (input.account && !error.lent) await recordHostAccountReadiness(input.target, input.account, { ok: false, reason: error.message }, input.hostsFile).catch(() => {});
      if (error.scope === 'account') (input.errors ?? process.stderr).write(`${error.message}. Starting this attempt on this machine.\n`);
      else {
        if (!paused) await coolSessionHost(input.target, error.message, input.hostsFile);
        (input.errors ?? process.stderr).write(`Sessions paused on ${input.target}: ${error.message}. Starting this attempt on this machine.\n`);
      }
    }
    input.onLocal?.();
    if (input.noLocal) return remoteFallbackExit;
    const [command, ...args] = input.localArgv ?? [...input.confine ?? [], ...input.argv];
    const spawnLocal = (cmd: string, cmdArgs: string[], env: Record<string, string>) => new Promise<number>((done, fail) => {
      const child = spawn(cmd, cmdArgs, { cwd: input.worktree, env: { ...process.env, ...env }, stdio: ['ignore', 'pipe', 'pipe'] });
      child.stdout.on('data', chunk => (input.output ?? process.stdout).write(chunk));
      child.stderr.on('data', chunk => (input.errors ?? process.stderr).write(chunk));
      child.on('error', fail);
      child.on('close', code => done(code ?? droppedExit));
    });
    if (!input.loginHome) return spawnLocal(command!, args, input.env);
    const lh = input.loginHome;
    return withBorrowedLogin(lh.client, { account: lh.account, home: lh.home, sessionId: lh.sessionId, holder: lh.holder, conversation: lh.conversation, ...(lh.factory ? { factory: lh.factory } : {}) }, ({ memoryHome }) => {
      const localEnv = borrowedEnvironment(input.env, lh.home, memoryHome);
      if (lh.homeVariable) localEnv[lh.homeVariable] = memoryHome;
      return spawnLocal(command!, injectMemoryHomeIntoBwrap(command!, args, memoryHome, lh.homeVariable ?? undefined, lh.home), localEnv);
    }, { log: line => { (input.errors ?? process.stderr).write(line); } });
  }
}

/** Run one agent session on `target` and return its exit code; the commits it made are in the worktree after. */
async function runOnHost(input: RemoteSession): Promise<number> {
  const run = input.run ?? defaultChildRun, output = input.output ?? process.stdout, errors = input.errors ?? process.stderr;
  const git = async (...args: string[]) => String(await run('git', ['-C', input.worktree, ...args])).trim();
  const gitPath = (name: string) => git('rev-parse', '--path-format=absolute', '--git-path', name);
  const sha = await git('rev-parse', 'HEAD'), root = dirname(await git('rev-parse', '--path-format=absolute', '--git-common-dir'));
  // The session takes main's warm image, which the batch gate already sent to build machines and disk cleanup keeps,
  // not the newest one for its own head: that one is new to the host and can be removed while it is still being sent.
  const baseTip = await git('rev-parse', '-q', '--verify', 'refs/remotes/origin/main').catch(() => '') || undefined;
  const transport = shardSshSession(run);
  const shards = remoteShardSession({ root, sha, ...(baseTip ? { baseTip } : {}), image: input.image ?? trialImage(), run, deadline: Date.now() + 24 * 3600_000, transport });
  const scratch = await mkdtemp(join(tmpdir(), 'mainworks-session-'));
  let borrowed: Awaited<ReturnType<LoginHomeClient['lend']>> | null = null, borrowedReturned = false;
  // GY-5114: this session holds the refresh lease while it has one and hands each refresh straight back; without one it borrows again for the holder's.
  let leaseId: string | null = null, given: Record<string, string> = {}, tokens: [string, string][] = [];
  let loginTimer: ReturnType<typeof setInterval> | null = null, send: ((text: string) => void) | null = null, ended = false;
  try {
    // Sending a new test image takes minutes and prints nothing; this line keeps the Lead's 5-minute silent-launch stop from ending the attempt mid-send.
    errors.write(`Preparing ${input.target}: sending this commit and any test image it lacks\n`);
    let runName: string;
    try { runName = await shards.ready(input.target); }
    catch (error) { throw new SessionPreparationError(error instanceof Error ? error.message : String(error)); }
    let login: string[] = [], whole: Record<string, [number, string]> = {}, loginEntries: [string, string][] = [], containerHomes: string[] = [], containerHome = '', sessionEnv = input.env;
    if (input.loginHome) {
      const lh = input.loginHome;
      borrowed = await lendWhole(lh.client, { account: lh.account, home: lh.home, sessionId: lh.sessionId, holder: lh.holder, conversation: lh.conversation, remote: true, ...(lh.factory ? { factory: lh.factory } : {}) });
      if (!Object.keys(borrowed.files).length) {
        throw new LoginUnavailableError(`no usable login files for ${lh.account} from login home ${lh.client.host}`);
      }
      if (borrowed.conversationSkipped) errors.write(conversationSkippedLine(lh.account, borrowed.conversationSkipped));
      ({ entries: loginEntries, home: containerHome, env: sessionEnv } = borrowedSessionHome(lh.home, borrowed, input.env));
      login = loginEntries.map(([path]) => path);
      leaseId = borrowed.canRefresh ? borrowed.leaseId : null;
      tokens = loginEntries.filter(([path]) => tokenFiles.includes(path.slice(containerHome.length + 1)));
      given = Object.fromEntries(tokens);
      loginEntries.push(...Object.entries(borrowed.conversationFiles ?? {}).map(([name, data]): [string, string] => [join(containerHome, name), data]));
      whole = Object.fromEntries(Object.entries(borrowed.conversationDigests ?? {}).map(([name, digest]) => [join(containerHome, name), [digest.size, digest.sha256]]));
      containerHomes = [containerHome];
    }
    const harness = remoteSettingsFiles(input.argv, input.worktree);
    const files = Object.fromEntries([...loginEntries, ...harness.map(path => [path, readFileSync(path).toString('base64')]), [input.cli, Buffer.from(sessionRelay).toString('base64')]]);
    const [gitName, gitEmail] = [await git('config', 'user.name').catch(() => ''), await git('config', 'user.email').catch(() => '')];
    const request = {
      argv: ['python3', '-I', '-c', sessionBoot, basename(input.argv[0]!), ...input.argv.slice(1)],
      env: sshSessionEnv(sessionEnv, { cli: input.cli, gitName, gitEmail }),
      cwd: input.worktree, homes: [...new Set([...containerHomes, ...harness.map(dirname), dirname(input.cli)])],
    };
    const bundleToBase64 = async (name: string, refs: string | string[], before: string) => {
      const path = join(scratch, `${name}.bundle`);
      try { await git('bundle', 'create', path, ...(Array.isArray(refs) ? refs : [refs]), `^${before}`); return readFileSync(path).toString('base64'); }
      finally { await rm(path, { force: true }); }
    };
    const priorAttempts = async () => {
      const match = /^mainworks\/(.+)-(\d+)$/.exec(await git('rev-parse', '--abbrev-ref', 'HEAD').catch(() => ''));
      const epoch = match ? Number(match[2]) : 0;
      if (!match || epoch <= 1) return undefined;
      const refs: Record<string, string> = {};
      for (const line of (await git('for-each-ref', '--format=%(refname) %(objectname)', `refs/heads/mainworks/${match[1]}-*`).catch(() => '')).split('\n')) {
        const [ref, oid] = line.split(' '), prior = ref && /^refs\/heads\/mainworks\/(.+)-(\d+)$/.exec(ref);
        if (prior && prior[1] === match[1] && oid && Number(prior[2]) >= 1 && Number(prior[2]) < epoch) refs[ref] = oid;
      }
      const names = Object.keys(refs);
      if (!names.length) return undefined;
      const bundle = await git('rev-list', '-n', '1', ...names, '--not', sha).catch(() => '') ? await bundleToBase64('prior', names, sha) : null;
      return { refs, bundle };
    };
    // GY-5185: the commits the item's source refs add over the base, as one pack; `git bundle` takes only tips that are refs, and an item may name a bare commit.
    const packToBase64 = async (name: string, tips: readonly string[]) => {
      const path = join(scratch, `${name}.pack`);
      try {
        await run('sh', ['-c', 'git pack-objects --stdout --revs -q > "$1"', 'sh', path], { cwd: input.worktree, input: [...tips, `^${sha}`].join('\n') + '\n' });
        return readFileSync(path).toString('base64');
      } finally { await rm(path, { force: true }); }
    };
    const sourceRefs = async (names: readonly string[]) => {
      const refs: Record<string, string> = {};
      for (const name of names) refs[sourceSessionRef(name)] = await sourceCommit(run, input.worktree, name);
      return { refs, pack: await packToBase64('source', Object.values(refs)) };
    };
    const mirror = async (body: string) => {
      const { head, work, bundle, mergeHead, unmerged, mergeMsg } = JSON.parse(body) as {
        head: string; work: string; bundle: string | null; mergeHead?: string | null; unmerged?: string[]; mergeMsg?: string | null;
      };
      if (bundle) {
        const path = join(scratch, `${randomUUID()}.bundle`);
        await writeFile(path, Buffer.from(bundle, 'base64'));
        await git('bundle', 'unbundle', path);
        await rm(path, { force: true });
      }
      await git('reset', '-q', '--hard', head);
      await git('clean', '-fdq', '-e', 'node_modules');
      if (mergeHead) {
        if (!unmerged?.length) {
          await git('read-tree', '-u', '--reset', work);
          await writeFile(await gitPath('MERGE_HEAD'), `${mergeHead}\n`);
          await writeFile(await gitPath('MERGE_MSG'), mergeMsg ?? `Merge commit '${mergeHead}'\n`);
          return;
        }
        await git('merge', '--no-commit', '--no-edit', mergeHead).catch(() => '');
      }
      if (work !== head) {
        const index = join(scratch, `${randomUUID()}.index`), current = await gitPath('index');
        try {
          if (existsSync(current)) await copyFile(current, index);
          await run('git', ['-C', input.worktree, 'read-tree', '-u', '--reset', work], { env: { ...process.env, GIT_INDEX_FILE: index } });
        } finally { await rm(index, { force: true }); }
        if (mergeHead && unmerged?.length) {
          const still = new Set(unmerged);
          const resolved = (await git('diff', '--name-only', '--diff-filter=U').catch(() => '')).split('\n').filter(p => p && !still.has(p));
          if (resolved.length) await git('add', '--', ...resolved);
        }
      }
    };
    const originRefFor = async (oid: string) => (await git('for-each-ref', '--format=%(objectname) %(refname)', 'refs/remotes/origin/').catch(() => ''))
      .split('\n').map(line => line.split(' ')).find(([id, ref]) => id === oid && ref && ref !== 'refs/remotes/origin/HEAD')?.[1] ?? 'refs/remotes/origin/main';
    const relayCall = async (text: string, write: (data: string) => void) => {
      const { id, argv } = JSON.parse(text) as { id: string; argv: string[] };
      let reply: Record<string, unknown> = { status: 1, stdout: '', stderr: '', commits: null };
      try {
        const before = await git('rev-parse', 'HEAD');
        const [program, ...words] = [...input.confine ?? [], process.execPath, input.cli, ...argv];
        const ran = await new Promise<{ status: number; stdout: string; stderr: string }>(done => execFile(program!, words, { cwd: input.worktree, maxBuffer: 64 * 1024 * 1024 },
          (error, stdout, stderr) => done({ status: error ? (typeof error.code === 'number' ? error.code : 1) : 0, stdout: String(stdout), stderr: String(stderr) })));
        const after = await git('rev-parse', 'HEAD'), mergeHead = await git('rev-parse', '-q', '--verify', 'MERGE_HEAD').catch(() => '');
        if (after !== before) {
          const secondParent = await git('rev-parse', '-q', '--verify', 'HEAD^2').catch(() => '');
          reply = { ...ran, commits: await bundleToBase64(id, 'HEAD', before), ...(secondParent ? { originRef: await originRefFor(secondParent), originSha: secondParent } : {}) };
        } else if (mergeHead) {
          const ref = await originRefFor(mergeHead);
          const bundleRef = (await git('rev-parse', '-q', '--verify', ref).catch(() => '')) === mergeHead ? ref : 'MERGE_HEAD';
          reply = { ...ran, commits: null, merge: { head: mergeHead, ref, bundle: await bundleToBase64(`${id}-merge`, bundleRef, before) } };
        } else reply = { ...ran, commits: null };
      } catch (error) { reply.stderr = `mainworks relay: ${error instanceof Error ? error.message : String(error)}\n`; }
      write(`${JSON.stringify({ id, ...reply })}\n`);
    };
    const envSync = Number(setting('SESSION_SYNC_SECONDS'));
    const syncInterval = input.syncSeconds ?? (Number.isFinite(envSync) && envSync > 0 ? envSync : syncSeconds);
    const prior = await priorAttempts();
    const keepsConversation = Boolean(input.loginHome?.conversation && !borrowed?.conversationSkipped);
    const handover = { files, whole, back: login, tokens: tokens.map(([path]) => path), conversation: keepsConversation ? conversationPaths.map(name => join(containerHome, name)) : [], ...(syncInterval !== syncSeconds ? { syncSeconds: syncInterval } : {}), ...(prior ? { priorAttempts: prior } : {}), ...(input.sources?.length ? { sourceRefs: await sourceRefs(input.sources) } : {}) };
    // GY-5114: each tick renews the lease this session holds; without one, it borrows again and the container is sent any token the holder refreshed.
    const homePath = (path: string) => input.loginHome!.home + path.slice(containerHome.length);
    const follow = async () => {
      const lh = input.loginHome;
      if (!borrowed || !lh) return;
      if (leaseId) {
        await lh.client.renew({ account: lh.account, leaseId }).catch((error: Error) => { if (/refresh lease lost/.test(error.message)) leaseId = null; });
        return;
      }
      // Nothing reaches the container before its own first line says the pipe to it is open.
      if (!send) return;
      const again = await lh.client.lend({ account: lh.account, home: lh.home, sessionId: lh.sessionId, holder: lh.holder, remote: true, tokens: true, ...(lh.factory ? { factory: lh.factory } : {}) });
      // A borrow that answered after the session ended hands its lease straight back.
      if (ended) { if (again.canRefresh && again.leaseId) await lh.client.release({ account: lh.account, leaseId: again.leaseId }).catch(() => {}); return; }
      const fresh = Object.fromEntries(tokens.filter(([path]) => again.files[homePath(path)] !== undefined && again.files[homePath(path)] !== given[path]).map(([path]) => [path, again.files[homePath(path)]!]));
      if (again.canRefresh && again.leaseId) leaseId = again.leaseId;
      if (Object.keys(fresh).length) { send(`${JSON.stringify({ refresh: fresh })}\n`); given = { ...given, ...fresh }; }
    };
    let following = false;
    // As often as the session syncs its work, and at least every 20 seconds, so the renewal keeps the 60-second lease.
    loginTimer = setInterval(() => { if (following) return; following = true; void follow().catch(() => {}).finally(() => { following = false; }); }, Math.min(20_000, Math.max(100, syncInterval * 1000)));
    loginTimer.unref();
    let agentStarted = false, preparationError = '', stdoutTail = '', said = '', printed = false, queue = Promise.resolve(), exitStatus: number | null = null, exitSignal: NodeJS.Signals | null = null;
    const startup = remoteStartupGuard(input.startupTimeoutMs ?? (Number(setting('REMOTE_SESSION_STARTUP_MS')) || defaultRemoteStartupTimeoutMs));
    const code = await transport.session(input.target, words => spawnSshSession(words, `run-session ${runName}`, {
      stdin: `${JSON.stringify(request)}\n${JSON.stringify(handover)}\n`, signal: startup.signal,
      onStdout: chunk => { startup.clear(); printed = true; stdoutTail = (stdoutTail + chunk.toString('utf8')).slice(-1024); said = (said + chunk.toString('utf8')).slice(0, 4001); output.write(chunk); },
      onStderrLine: (line, write) => {
        send = write;
        if (!line.startsWith(marker)) { startup.clear(); printed = true; preparationError = (preparationError + line + '\n').slice(-500); said = (said + line + '\n').slice(0, 4001); errors.write(`${line}\n`); return; }
        const space = line.indexOf(' '), kind = line.slice(marker.length, space), body = line.slice(space + 1);
        queue = queue.then(async () => {
          if (kind === 'started') { startup.clear(); agentStarted = true; if (input.account) await recordHostAccountReadiness(input.target, input.account, { ok: true }, input.hostsFile).catch(() => {}); }
          else if (kind === 'call') await relayCall(body, write);
          else if (kind === 'work') await mirror(body);
          // GY-5114: a login the lease holder's runtime refreshed goes back to the login home while the session runs.
          else if (kind === 'refresh') {
            const back = JSON.parse(body) as Record<string, string>, lh = input.loginHome;
            if (lh && leaseId) {
              const answer = await lh.client.returnFiles({ account: lh.account, home: lh.home, leaseId, files: Object.fromEntries(Object.entries(back).filter(([p]) => login.includes(p)).map(([p, d]) => [homePath(p), d])), keep: true });
              if (answer.accepted) given = { ...given, ...back };
              else leaseId = null;
            }
          }
          else if (kind === 'login') {
            const back = JSON.parse(body) as Record<string, string>;
            if (input.loginHome && borrowed) {
              const lh = input.loginHome;
              if (Object.keys(back).length || lh.conversation) {
                const conversationFiles = keepsConversation ? Object.fromEntries(Object.entries(back).filter(([p]) => !login.includes(p) && p.startsWith(`${containerHome}/`)).map(([p, d]) => [p.slice(containerHome.length + 1), d])) : undefined;
                borrowedReturned = (await lh.client.returnFiles({ account: lh.account, home: lh.home, leaseId: leaseId ?? '', files: leaseId ? Object.fromEntries(Object.entries(back).filter(([p]) => login.includes(p)).map(([p, d]) => [homePath(p), d])) : {}, conversation: lh.conversation, conversationFiles })).accepted;
              }
            }
          }
        }).catch(error => { errors.write(`mainworks relay: ${error instanceof Error ? error.message : String(error)}\n`); });
      },
      onError: error => { preparationError = error.message; },
      onClose: (status, signal) => { startup.clear(); exitStatus = status; exitSignal = signal; },
      beforeClose: () => queue,
    }));
    startup.clear(); if (code === noSessionSlotExit && !agentStarted) throw new SessionPreparationError('no free session slot', 'full');
    // GY-5033: an agent whose whole output is its login refusal is signed out on this host, not failing its work: the
    // attempt runs here, where the account's login is, and this account stays off the host until its readiness recheck.
    const signedOut = code !== 0 && code !== droppedExit ? detectLoggedOut(said) : null;
    if (signedOut) throw new SessionPreparationError(`${input.account ?? 'the account'} is signed out on ${input.target}: ${signedOut.replace(/\.$/, '')}`, 'account');
    if (startup.timedOut() && !agentStarted && !printed) throw new SessionPreparationError('the remote session wrote no output before startup timeout');
    const tail = stdoutTail.trim().slice(-300), helperReason = `helper ${exitSignal ? `killed by ${exitSignal}` : `exited ${exitStatus ?? code}`} before the agent started${tail ? ` (stdout: ${tail})` : ''}`;
    if (code !== 0 && !agentStarted && preparationError.includes(lentIncomplete)) throw new SessionPreparationError(preparationError.trim(), 'host', true);
    if (code !== 0 && (!agentStarted || (!printed && code !== droppedExit))) throw new SessionPreparationError(preparationError.trim() || (agentStarted ? `the agent exited ${code} before writing any output` : helperReason));
    if (code === droppedExit) errors.write(`The session on ${input.target} ended: the host dropped, so the attempt ends and the item returns to the queue\n`);
    return code;
  } finally {
    ended = true;
    await cleanupSshSession({
      timer: loginTimer,
      tasks: [
        ...(input.loginHome && leaseId && !borrowedReturned
          ? [() => input.loginHome!.client.release({ account: input.loginHome!.account, leaseId: leaseId! })] : []),
        () => shards.close(),
      ],
      scratch,
    });
  }
}

/** GY-5074: no new Builder on a machine whose one-minute load is at or over its core count (added hosts keep their stricter shard-room rule); the wait names each machine and its load. */
export const overCores = (load: number, cores: number) => load >= cores;
export const hostLoadLine = (host: string, load: number, cores: number) => `${host} load ${Math.floor(load)} on ${cores} cores`;
export const loadWaitText = 'no machine has load headroom for a new Builder';
/** GY-5074: the loop's own phrase for a load wait, never a worker slot wait (src/daemon/master-stalled-delivery.ts isSlotWait). */
export const loadWaitPhrase = 'waits for machine load headroom, retried next cycle';
export const loadRefusal = (error: unknown): string | null => { const tag = error instanceof Error ? (error as Error & { loadWait?: unknown }).loadWait : null; return typeof tag === 'string' ? tag : null; };

/** A ready, cool added host open to sessions with room for one more of `kind` and shard room left; null keeps the session on this machine. */
export async function remoteSessionHost(kind: string, live: () => readonly string[], run: ChildRun = defaultChildRun, file?: string, options?: RemoteSessionHostOptions & { loaded?: string[] }): Promise<string | null> {
  if (!remoteRuntimes.includes(kind)) return null;
  for (const host of await readHosts(file).catch(() => [])) {
    if (await sessionCooldown(host.target, file) || await hostBench(host.target, file)) continue;
    const mine = live().filter(target => target === host.target).length;
    if (!host.sessions || mine >= host.sessions) continue;
    const probe = await probeHost(host.target, run);
    const shardRoom = probe.ok && probe.cores ? probe.cores - 2 - (probe.load ?? 0) : 0;
    const limit = typeof host.hotCelsius === 'number' && Number.isFinite(host.hotCelsius) ? host.hotCelsius : (probe.ok ? probe.limit : trialHotCelsius);
    if (probe.ok && probe.cores && overCores(probe.load ?? 0, probe.cores)) options?.loaded?.push(hostLoadLine(host.target, probe.load ?? 0, probe.cores));
    if (!probe.ok || !probe.verbs?.includes('run-session:1') || (probe.celsius !== null && probe.celsius >= limit) || shardRoom <= 0) continue;
    if (probe.share) {
      const room = Math.min(probe.share.sessionsTotal, Math.max(probe.share.sessions, Math.max(0, probe.share.sessionsTotal - probe.share.sessionsOthers)));
      if (probe.share.sessionsTotal <= 0 || mine >= Math.min(host.sessions, room)) continue;
    }
    if ((options?.account || options?.launchCheck || probe.launchChecks?.[kind]) && !(await checkHostAccountReadiness(host.target, { account: options?.account ?? kind, kind, homes: options?.homes, hasLoginHome: options?.hasLoginHome }, { run, file, probeLaunchChecks: probe.launchChecks, launchCheck: options?.launchCheck, loginFiles, readinessTtlMs: options?.readinessTtlMs })).ok) continue;
    return host.target;
  }
  return null;
}

export function builderSessionCounts(running: readonly (string | null)[], hosts: readonly (Pick<HostRecord, 'target' | 'sessions'> & { sessionCooldown?: SessionCooldown | null; takesNone?: string })[]) {
  return {
    coordinator: running.filter(host => !host).length,
    hosts: hosts.filter(host => host.sessions).map(host => ({ host: host.target, running: running.filter(entry => entry === host.target).length, room: host.sessions!, ...(host.takesNone ? { takesNone: host.takesNone } : {}), ...(host.sessionCooldown ? { sessionCooldown: host.sessionCooldown } : {}) })),
  };
}
