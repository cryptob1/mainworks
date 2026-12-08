// GY-5114: a login lent to a remote session never goes stale because a local session on the same account
// refreshed it. The build machine is a stand-in for the shim's container: `ssh` runs the session boot
// exactly as the container does (the handover's argv and environment, in its working directory), without
// isolation. Each account reads its runtime's default `~/` home, which the login home and the build machine
// each read under their own user, as a container's tmpfs copy is its own.
import { after, before, test } from 'node:test';
import assert from 'node:assert/strict';
import { execFile, spawn, type ChildProcess } from 'node:child_process';
import { once } from 'node:events';
import { createServer } from 'node:http';
import { chmod, mkdir, readFile, writeFile } from 'node:fs/promises';
import { dirname, join } from 'node:path';
import { fileURLToPath } from 'node:url';
import { runCycle } from '../src/daemon/cycle.js';
import { emptyDaemonState } from '../src/daemon/state.js';
import { hostCommands } from '../src/cli/hosts.js';
import { dispatchWork } from '../src/master/dispatch.js';
import type { HeadlessExec } from '../src/headless-session.js';
import { createLoginHomeClient, ensureLoginHomeTokenFile, isLoginUnavailableMessage, LoginUnavailableError } from '../src/login-home.js';
import { startLoginHomeServer } from '../src/login-home-service.js';
import { runRemoteSession, type RemoteSession } from '../src/remote-session.js';
import { runLogLines } from '../src/session-watch.js';
import type { MasterConfig, WorkerProfile } from '../src/master/profiles.js';
import { patchEnv, withEnv } from './helpers/env.js';
import { git, gitRepo } from './helpers/git-repo.js';
import { memoryRegistry } from './helpers/registry-fixture.js';
import { temporaryDirectory } from './helpers/temp-dirs.js';
import { workFixture } from './helpers/work-fixture.js';

const proof = 'unit:login-lend-local-refresh';
const target = 'gy-compute@buildhost';
const realCli = fileURLToPath(new URL('../bin/mainworks.mjs', import.meta.url));
let dir: string, bin: string, cli: string, loginUser: string, root: string, worktree: string, restore: () => void;
const executable = async (path: string, text: string) => { await writeFile(path, text); await chmod(path, 0o755); };

/** OAuth stand-in with single-use refresh tokens: a reused refresh token signs the whole account out. */
async function startSingleUseTokenServer() {
  let version = 1, current = 'refresh-1', revoked = false, refreshes = 0;
  const valid = new Set(['access-1']), signals: Record<string, string> = {};
  const srv = createServer(async (req, res) => {
    const chunks: Buffer[] = [];
    for await (const chunk of req) chunks.push(chunk as Buffer);
    const body = chunks.length ? JSON.parse(Buffer.concat(chunks).toString('utf8')) : {};
    const send = (status: number, payload: unknown) => { res.writeHead(status, { 'Content-Type': 'application/json' }); res.end(JSON.stringify(payload)); };
    if (req.url === '/signal') { signals[body.name] = body.value; return send(200, { ok: true }); }
    if (req.url === '/signals') return send(200, signals);
    if (req.url === '/api') {
      const token = req.headers.authorization?.replace(/^Bearer /, '') ?? '';
      return revoked || !valid.has(token) ? send(401, { error: revoked ? 'OAuth session expired and could not be refreshed' : 'invalid access token' }) : send(200, { ok: true });
    }
    if (body.refreshToken !== current || revoked) { revoked = true; valid.clear(); return send(401, { error: 'refresh token reused: account signed out' }); }
    refreshes++; version++; current = `refresh-${version}`; valid.add(`access-${version}`);
    return send(200, { accessToken: `access-${version}`, refreshToken: current });
  });
  srv.listen(0, '127.0.0.1');
  await once(srv, 'listening');
  return { url: `http://127.0.0.1:${(srv.address() as { port: number }).port}`, stats: () => ({ revoked, refreshes }), signals, close: () => new Promise<void>(done => { srv.closeAllConnections?.(); srv.close(() => done()); }) };
}

/** A Claude Code stand-in where it reads its login ($CLAUDE_CONFIG_DIR/.credentials.json), talking to the token server. */
const claudeRuntime = `#!/usr/bin/env node
import { readFileSync, writeFileSync } from 'node:fs';
import { join } from 'node:path';
const server = process.env.TOKEN_SERVER_URL, tag = process.env.TAG;
if (tag === 'noop') process.exit(0);
if (tag === 'hold') { console.log('ready'); setInterval(() => {}, 1000); }
else {
  const credPath = join(process.env.CLAUDE_CONFIG_DIR, '.credentials.json');
  const read = () => JSON.parse(readFileSync(credPath, 'utf8')).claudeAiOauth;
  const post = async (path, body, headers = {}) => {
    const res = await fetch(server + path, { method: 'POST', headers: { 'Content-Type': 'application/json', ...headers }, body: JSON.stringify(body ?? {}) });
    if (!res.ok) throw new Error(tag + ' ' + path + ' answered ' + res.status + ': ' + await res.text());
    return res;
  };
  const api = async token => { await post('/api', {}, { Authorization: 'Bearer ' + token }); };
  const refresh = async refreshToken => {
    const next = await (await post('/refresh', { refreshToken })).json();
    writeFileSync(credPath, JSON.stringify({ claudeAiOauth: next }), { mode: 0o600 });
    return next;
  };
  const signal = (name, value = '1') => post('/signal', { name, value });
  const signalled = async name => (await (await post('/signals')).json())[name];
  const waitFor = async (check, what) => { const end = Date.now() + 20000; while (!await check()) { if (Date.now() > end) throw new Error(tag + ' timed out waiting for ' + what); await new Promise(resolve => setTimeout(resolve, 50)); } };
  // A session that needs a fresh token rereads its login until the access token changes, as the runtime rereads its credentials.
  const follow = async (started, done) => {
    const start = read();
    await api(start.accessToken);
    await signal(started, JSON.stringify({ refreshToken: start.refreshToken ?? null }));
    await waitFor(() => read().accessToken !== start.accessToken, 'a fresh access token in its login home');
    await api(read().accessToken);
    await signal(done, read().accessToken);
  };
  // A lease holder refreshes once the other session runs, then either authenticates again or ends, as TAG says.
  const hold = async (side, other, again) => {
    await api(read().accessToken);
    await signal(side + '-started');
    await waitFor(() => signalled(other + '-started'), 'the ' + other + ' session');
    await api((await refresh(read().refreshToken)).accessToken);
    await waitFor(() => signalled(other + '-done'), 'the ' + other + ' session to authenticate');
    if (again) await api((await refresh(read().refreshToken)).accessToken);
    await signal(side + '-done', read().accessToken);
  };
  // A session that outlives the holder takes the lease and refreshes on its own.
  const promoted = async (side, started, done) => {
    await follow(started, done);
    await waitFor(() => read().refreshToken, 'the lease');
    await api((await refresh(read().refreshToken)).accessToken);
    await signal(side + '-refreshed', read().accessToken);
  };
  if (tag === 'remote-holder') await hold('remote', 'local', true);
  else if (tag === 'local-follower') await follow('local-started', 'local-done');
  else if (tag === 'local-holder') await hold('local', 'remote', true);
  else if (tag === 'remote-follower') await follow('remote-started', 'remote-done');
  else if (tag === 'remote-holder-end') await hold('remote', 'local', false);
  else if (tag === 'local-holder-end') await hold('local', 'remote', false);
  else if (tag === 'remote-promoted') await promoted('remote', 'remote-started', 'remote-done');
  else if (tag === 'local-promoted') await promoted('local', 'local-started', 'local-done');
  else throw new Error('unknown TAG ' + tag);
}
`;

/** The shim's container, without isolation: the session boot runs with the handover's argv, environment and working directory. */
const sshStandIn = `#!/usr/bin/python3
import json, os, sys, tempfile
args = sys.argv[1:]
verb = args[-1] if args else ''
if not verb.startswith('run-session'):
    if verb.startswith('prepare-run'): print('run trial-login-lend')
    elif '-G' in args: print('hostname stand-in')
    sys.exit(0)
line = b''
while not line.endswith(b'\\n'):
    byte = os.read(0, 1)
    if not byte: break
    line += byte
request = json.loads(line)
# As the image does, the session's PATH holds its runtimes; the Lead forwards none.
request['env'].setdefault('PATH', os.environ.get('PATH', '/usr/bin:/bin'))
# Each container has its own /tmp: the boot's session folder is this run's, never a live session's.
session = tempfile.mkdtemp(prefix='login-lend-session-')
request['argv'] = [word.replace('/tmp/mainworks-session', session) for word in request['argv']]
if request['env'].get('SESSION_LOG'): open(request['env']['SESSION_LOG'], 'a').write(request['argv'][4] + '\\n')
os.chdir(request['cwd'])
os.execvpe(request['argv'][0], request['argv'], request['env'])
`;
const dockerStandIn = `#!/bin/sh
case "$1" in
  images) echo 'mainworks-warm:abababababab-none' ;;
  image) echo 'sha256:${'ab'.repeat(32)}' ;;
esac
exit 0
`;
/** The CLI the dispatch runs: the real entrypoint, behind a copy the handover may write its relay over. */
const cliCopy = `#!/usr/bin/env node
import { spawnSync } from 'node:child_process';
const run = spawnSync(process.execPath, [${JSON.stringify(realCli)}, ...process.argv.slice(2)], { stdio: 'inherit' });
process.exit(run.status ?? 1);
`;

before(async () => {
  dir = await temporaryDirectory('login-lend');
  loginUser = join(dir, 'login-user');
  bin = join(dir, 'bin');
  await mkdir(bin);
  await writeFile(join(bin, 'package.json'), JSON.stringify({ type: 'module' }));
  for (const program of ['claude', 'opencode']) await executable(join(bin, program), claudeRuntime);
  await executable(join(bin, 'ssh'), sshStandIn);
  await executable(join(bin, 'docker'), dockerStandIn);
  cli = join(dir, 'cli', 'mainworks.mjs');
  await mkdir(dirname(cli));
  const repository = await gitRepo({ label: 'login-lend-repo', root: join(dir, 'coordinator'), files: { 'README.md': 'fixture\n' } });
  root = repository.root;
  worktree = join(dir, 'GY-9-1');
  repository.git('worktree', 'add', '-q', '-b', 'mainworks/gy-9-1', worktree);
  repository.git('update-ref', 'refs/remotes/origin/main', repository.head);
  git(worktree, 'config', 'user.name', 'Worker'); git(worktree, 'config', 'user.email', 'worker@example.com');
  const buildUser = join(dir, 'build-user');
  restore = patchEnv({ HOME: buildUser, PATH: `${bin}:${dirname(process.execPath)}:${process.env.PATH}`, MAINWORKS_SESSION_SYNC_SECONDS: '0.2' });
});
after(() => restore?.());

const credentials = (home: string) => join(loginUser, home.slice(2), home === '~/.claude' ? '.credentials.json' : 'opencode/auth.json');
/** An account's login on the login-home machine: Claude's at its default home, OpenCode's at its own. */
async function accountWithLogin(home: string) {
  await mkdir(dirname(credentials(home)), { recursive: true, mode: 0o700 });
  await writeFile(credentials(home), JSON.stringify(home === '~/.claude' ? { claudeAiOauth: { accessToken: 'access-1', refreshToken: 'refresh-1' } } : { zai: { type: 'api_key', key: 'secret-opencode-b' } }), { mode: 0o600 });
  return home;
}
const storedLogin = async (home: string) => JSON.parse(await readFile(credentials(home), 'utf8')).claudeAiOauth;
const until = async (check: () => boolean | Promise<boolean>, what: string) => { const end = Date.now() + 20_000; while (!await check()) { if (Date.now() > end) throw new Error(`timed out waiting for ${what}`); await new Promise(resolve => setTimeout(resolve, 20)); } };

/** A session on the build machine through the real remote-session handover and login-home lend. */
async function remoteSession(loginHome: NonNullable<RemoteSession['loginHome']>, env: Record<string, string>) {
  await writeFile(cli, cliCopy);
  env = { SESSION_LOG: join(dir, 'sessions.log'), ...env };
  const output: string[] = [];
  const sink = { write: (text: string) => { output.push(String(text)); return true; } } as unknown as NodeJS.WritableStream;
  const code = await runRemoteSession({ target, worktree, homes: [], cli, syncSeconds: 0.2, loginHome, argv: [join(bin, 'claude')], env: { PATH: process.env.PATH!, CLAUDE_CONFIG_DIR: loginHome.home, TOKEN_SERVER_URL: process.env.TOKEN_SERVER_URL ?? '', ...env }, output: sink, errors: sink })
    .catch((error: Error) => { output.push(`mainworks: ${error.message}\n`); return -1; });
  return { code, output: output.join('') };
}

/** A session on the login-home machine through the real `host login-home run` entrypoint. */
async function localSession(url: string, tokenFile: string, account: string, home: string, session: string, tag: string) {
  const previous = process.exitCode;
  process.exitCode = undefined;
  try {
    await withEnv({ TAG: tag }, () => hostCommands.find(command => command.name === 'host')!.run({ id: 'login-home', args: ['run', '--url', url, '--host', 'lead-a', '--account', account, '--home', home, '--token-file', tokenFile,
      '--session-id', session, '--holder', 'lead-a', '--home-var', 'CLAUDE_CONFIG_DIR', '--', join(bin, 'claude')] } as any, undefined as any));
    return Number(process.exitCode ?? 0);
  } finally { process.exitCode = previous; }
}

for (const [holder, endsFirst] of [['remote', false], ['local', false], ['remote', true], ['local', true]] as const) {
  const other = holder === 'remote' ? 'local' : 'remote';
  const subject = endsFirst
    ? `after the ${holder} session holding the lease ends, a ${other} session lent the login takes the lease and refreshes on its own`
    : holder === 'remote' ? 'while a login is lent to a remote session, a local session on the account obtains a fresh token through the lease service' : 'while a local session holds the lease, a remote session lent the login obtains a fresh token through the lease service';
  test(`${proof} — AC-1: ${subject}, and both sessions keep authenticating on single-use refresh tokens`, { timeout: 120_000 }, async () => {
    const account = 'claude-a', home = await accountWithLogin('~/.claude');
    const tokens = await startSingleUseTokenServer();
    const tokenFile = join(dir, `${holder}-${endsFirst}.token`);
    const { token } = ensureLoginHomeTokenFile(tokenFile);
    const loginHome = await startLoginHomeServer({ host: 'lead-a', token, allowedHomes: [join(loginUser, home.slice(2))], home: loginUser, leaseTtlMs: 60_000 });
    const client = createLoginHomeClient({ url: loginHome.url, host: 'lead-a', token });
    try {
      await withEnv({ TOKEN_SERVER_URL: tokens.url }, async () => {
        // Whichever session starts first holds the refresh lease; the other borrows without the refresh token.
        const remote = (tag: string) => remoteSession({ client, account, home, sessionId: 'remote-session', holder: 'lead-a', homeVariable: 'CLAUDE_CONFIG_DIR' }, { TAG: tag });
        const local = async (tag: string) => ({ code: await localSession(loginHome.url, tokenFile, account, home, 'local-session', tag), output: '' });
        const start = (side: 'remote' | 'local', role: string) => (side === 'remote' ? remote : local)(`${side}-${role}`);
        const holderRun = start(holder, endsFirst ? 'holder-end' : 'holder');
        await until(() => loginHome.activeLease(account)?.sessionId === `${holder}-session`, `the ${holder} session to take the lease`);
        const [holderEnd, followerEnd] = await Promise.all([holderRun, start(other, endsFirst ? 'promoted' : 'follower')]);

        assert.equal(JSON.parse(tokens.signals[`${other}-started`]!).refreshToken, null, `the ${other} session never held the refresh token the ${holder} session holds`);
        assert.equal(followerEnd.code, 0, `the ${other} session authenticated on the ${holder} session's refreshed token${followerEnd.output.slice(-1500)}`);
        assert.equal(holderEnd.code, 0, `the ${holder} session kept working after the ${other} session did${holderEnd.output.slice(-1500)}`);
        assert.equal(tokens.signals[`${other}-done`], 'access-2', `the ${other} session read the refreshed access token in its borrowed home`);
        // The holder refreshes once for the other session and, when it outlives it, once more after; a session that outlives the holder refreshes once on its own.
        assert.equal(tokens.signals[`${holder}-done`], endsFirst ? 'access-2' : 'access-3', `the ${holder} session authenticated after the ${other} session did`);
        assert.equal(tokens.signals[`${other}-refreshed`], endsFirst ? 'access-3' : undefined, `the ${other} session ${endsFirst ? 'took the lease and refreshed on its own' : 'never refreshed itself'}`);
        assert.deepEqual(tokens.stats(), { revoked: false, refreshes: 2 }, 'no refresh token was ever reused');
        assert.deepEqual(await storedLogin(home), { accessToken: 'access-3', refreshToken: 'refresh-3' }, 'the login home holds the newest login');
        assert.equal(loginHome.activeLease(account), null, 'the lease is released at the end');
      });
    } finally { await loginHome.close(); await tokens.close(); }
  });
}

test(`${proof} — AC-2: an account with a live session outside the lease is not lent to a remote host; dispatch picks another eligible account and says why`, { timeout: 180_000 }, async () => {
  const homeA = await accountWithLogin('~/.claude'), homeB = await accountWithLogin('~/.local/share');
  const tokenFile = join(dir, 'login-home.token');
  const { token } = ensureLoginHomeTokenFile(tokenFile);
  const loginHome = await startLoginHomeServer({ host: 'lead-a', token, allowedHomes: [join(loginUser, homeA.slice(2)), join(loginUser, homeB.slice(2))], home: loginUser, leaseTtlMs: 60_000 });
  const client = createLoginHomeClient({ url: loginHome.url, host: 'lead-a', token });
  // The Lead's own session runs claude-a straight from its login home, outside the lease.
  const outside = spawn(join(bin, 'claude'), [], { env: { ...process.env, TAG: 'hold', CLAUDE_CONFIG_DIR: join(loginUser, homeA.slice(2)) }, stdio: ['ignore', 'pipe', 'ignore'] });
  let outsideB: ChildProcess | undefined;
  try {
    await once(outside.stdout!, 'data');
    const registry = memoryRegistry();
    registry.mutate('apply', {
      runtimes: [
        { name: 'claude', launch: { kind: 'claude', args: [], environment: { TAG: 'noop' }, homeVariable: 'CLAUDE_CONFIG_DIR', modelFlag: '--model', login: null, loginFile: '.credentials.json' } },
        { name: 'opencode', launch: { kind: 'opencode', args: [], environment: { TAG: 'noop', SESSION_LOG: join(dir, 'ac2.log') }, homeVariable: 'XDG_DATA_HOME', modelFlag: '--model', login: null, loginFile: 'opencode/auth.json' } },
      ],
      models: [{ name: 'opus', id: 'claude-opus-4-6' }],
      accounts: [{ name: 'claude-a', runtime: 'claude', model: 'opus', maxSessions: 2, credential: { host: 'lead-a', home: null } }, { name: 'opencode-b', runtime: 'opencode', model: 'opus', maxSessions: 2, credential: { host: 'lead-a', home: null } }],
      roles: [{ name: 'worker', accounts: ['claude-a', 'opencode-b'], concurrency: 2 }],
      reason: 'two accounts on the login home',
    });
    const workerToken = join(dir, 'worker.token');
    await writeFile(workerToken, `worker-${'t'.repeat(40)}\n`, { mode: 0o600 });
    const worker: WorkerProfile = { name: 'worker-1', agentName: 'worker-1', principal: 'worker-1', credentialFile: workerToken, mode: 'launch', approvals: 'auto', agentArgs: [], environment: {} };
    const config = { version: 1, url: 'http://127.0.0.1:1', hostId: 'lead-a', masterAgentName: 'master-a', repository: 'owner/project', baseBranch: 'main', credentialFile: workerToken, cliPath: cli,
      workers: [worker], reviewers: [], producers: [], run: { intervalSeconds: 20, producerTimeoutMinutes: 120 }, loginHome: { url: loginHome.url, tokenFile } } as unknown as MasterConfig;
    await mkdir(join(root, '.mainworks'), { recursive: true, mode: 0o700 });
    await writeFile(join(root, '.mainworks', 'master.json'), JSON.stringify(config), { mode: 0o600 });
    /** The supervisor's stand-in: the `host session` words dispatch built, run as the real CLI and logged as the supervisor logs a run. */
    const sessions: { account: string; exit: number | string | null; said: string }[] = [];
    const headless: HeadlessExec = async (command, args, options) => {
      const at = args.findIndex((word, index) => word === 'host' && args[index + 1] === 'session');
      assert.ok(at > 0, `expected the host session words in ${args.join(' ')}`);
      await writeFile(cli, cliCopy);
      sessions.push({ account: args[args.indexOf('--login-home-account', at) + 1]!, exit: null, said: '' });
      return new Promise<string>((resolve, reject) => {
        const child = execFile(process.execPath, [args[at - 1]!, ...args.slice(at)], { cwd: options.cwd, env: options.env, maxBuffer: 64 * 1024 * 1024 }, (error: (Error & { code?: number | string | null }) | null, stdout, stderr) => {
          sessions.at(-1)!.said = `${stdout.slice(-600)}\n${stderr.slice(-1500)}`;
          if (!error) { sessions.at(-1)!.exit = 0; resolve(''); return; }
          sessions.at(-1)!.exit = error.code ?? null;
          reject(Object.assign(new Error(`${command} exited with code ${error.code}: ${stderr.trim().slice(-400)}`), { output: `${stdout.slice(-4000)}\n${stderr}` }));
        });
        child.stdout && runLogLines(child.stdout, 'stdout', options.env.MAINWORKS_RUN_LOG!);
        child.stderr && runLogLines(child.stderr, 'stderr', options.env.MAINWORKS_RUN_LOG!);
      });
    };
    const work = workFixture({ id: 'w-5114', key: 'GY-9114', title: 'Lend a login', stage: 'build', criteria: [{ id: 'AC-1', text: 'works', proofs: [] }] });
    const probe = { registry: registry.client, quota: false, cacheMs: 0 }, prepared = { epoch: 1, path: worktree, branch: 'mainworks/gy-9-1', base: git(worktree, 'rev-parse', 'HEAD') };

    // A remote lend of claude-a is refused with the reason and takes no lease; a local session on it still borrows the access token without the refresh lease (GY-5296).
    const refusal = await client.lend({ account: 'claude-a', home: homeA, sessionId: 'remote-a', holder: 'lead-a', remote: true }).then(() => null, (error: Error) => error.message);
    assert.match(refusal ?? '', /claude-a has a live session outside the lease on lead-a/, 'the login home refuses to lend claude-a to another host');
    assert.ok(isLoginUnavailableMessage(refusal!), 'the refusal reads as an unusable login, so no strike is recorded for the account');
    assert.equal(loginHome.activeLease('claude-a'), null, 'the refused lend took no lease');
    const local = await client.lend({ account: 'claude-a', home: homeA, sessionId: 'local-a', holder: 'lead-a' });
    assert.equal(local.canRefresh, false, 'a local session borrows claude-a without the refresh lease while an outside reader runs');
    assert.equal(local.leaseId, null, 'no refresh lease is granted while an outside reader runs');
    const localCreds = JSON.parse(Buffer.from(local.files[join(homeA, '.credentials.json')]!, 'base64').toString('utf8')).claudeAiOauth;
    assert.equal(localCreds.refreshToken, undefined, 'the lent copy holds no refresh token');
    const heldRefusal = await client.lend({ account: 'claude-a', home: homeA, sessionId: 'remote-b', holder: 'lead-a', remote: true }).then(() => null, (error: Error) => error.message);
    assert.match(heldRefusal ?? '', /claude-a has a live session outside the lease on lead-a/, 'nor is claude-a lent to another host while the outside reader runs');

    // Dispatch to a remote host passes claude-a over and launches on opencode-b, saying why.
    const result = await dispatchWork(root, work, worker, { probe, remoteHost: async () => target, prepare: async () => prepared, release: async () => {}, headless, startupMs: 60_000 }) as { account: { environment: string } | null; passedOver?: { account: string; reason: string }[] };
    assert.deepEqual(sessions.map(entry => entry.account), ['claude-a', 'opencode-b'], `dispatch tried claude-a on the build machine, then opencode-b: ${JSON.stringify(sessions)}`);
    assert.notEqual(sessions[0]!.exit, 0, 'claude-a\'s session on the build machine did not start');
    assert.equal(sessions[1]!.exit, 0, 'opencode-b\'s session ran on the build machine');
    assert.deepEqual((await readFile(join(dir, 'ac2.log'), 'utf8')).split('\n').filter(Boolean), ['opencode'], 'only opencode-b\'s runtime started on the build machine: claude-a was refused before a session began');
    assert.equal(result.account?.environment, 'opencode-b');
    assert.deepEqual(result.passedOver?.map(entry => entry.account), ['claude-a'], 'dispatch says which account it passed over');
    assert.match(result.passedOver?.[0]?.reason ?? '', /claude-a has a live session outside the lease on lead-a/, 'dispatch says why it passed claude-a over');

    // A terminal session on opencode-b too: asked before any claim, each refusal costs no attempt and the dispatch gives up with the reason.
    outsideB = spawn(join(bin, 'opencode'), [], { env: { ...process.env, TAG: 'hold', XDG_DATA_HOME: join(loginUser, homeB.slice(2)) }, stdio: ['ignore', 'pipe', 'ignore'] });
    await once(outsideB.stdout!, 'data');
    const asked: string[] = [], claimed: number[] = [];
    await assert.rejects(
      () => dispatchWork(root, work, worker, { probe, remoteHost: async (_kind, account) => { asked.push(account ?? ''); return target; }, prepare: async () => { claimed.push(1); return prepared; }, release: async () => {} }),
      (error: Error) => error instanceof LoginUnavailableError && /opencode-b has a live session outside the lease on lead-a/.test(error.message),
      'dispatch asks the login home for each account and gives up with the reason',
    );
    assert.deepEqual(asked, ['claude-a', 'opencode-b'], 'each account was tried on the build machine in turn');
    assert.deepEqual(claimed, [], 'no attempt was claimed for an account the login home will not lend to another host');
    outsideB.kill();
    await once(outsideB, 'exit').catch(() => {});

    // The loop's own line for that dispatch names the account and the reason.
    const cycleWork = workFixture({ id: 'w-5114', key: 'GY-9114', title: 'Lend a login', stage: 'build', ready: true, epoch: 1 });
    const cycle = await runCycle(config, emptyDaemonState(config), {
      snapshot: async () => ({ now: new Date().toISOString(), work: [cycleWork] }) as never,
      persist: async () => {}, herdr: async () => ({ available: true, agents: [] }),
      credentials: async () => [{ name: 'worker-1', ok: true, principal: 'worker-1', role: 'worker' }],
      workerHealth: async () => ({ available: true, reason: null, accounts: [{ environment: 'opencode-b', healthy: true, reason: null, quota: 'available', resetsAt: null }], running: 0, failover: null }),
      dispatch: async () => ({ run: 'run-1', epoch: 1, runtime: 'claude', account: { environment: 'opencode-b' }, passedOver: result.passedOver }),
    } as never);
    const line = cycle.actions.find(action => action.kind === 'dispatch' && action.state === 'done')?.detail ?? '';
    assert.match(line, /Dispatched GY-9114 to opencode-b \(claude\)/);
    assert.match(line, /claude-a was passed over: .*claude-a has a live session outside the lease on lead-a/, line);

    // With no session reading it outside the lease, claude-a is lent to the build machine again.
    outside.kill();
    await once(outside, 'exit').catch(() => {});
    const again = await remoteSession({ client, account: 'claude-a', home: homeA, sessionId: 'remote-again', holder: 'lead-a', homeVariable: 'CLAUDE_CONFIG_DIR' }, { TAG: 'noop', SESSION_LOG: join(dir, 'ac2.log') });
    assert.equal(again.code, 0, `claude-a is lent to a remote host once no session reads it outside the lease: ${again.output.slice(-800)}`);
    assert.equal((await readFile(join(dir, 'ac2.log'), 'utf8')).trim().split('\n').at(-1), 'claude', 'its runtime started on the build machine');
    assert.deepEqual(await storedLogin(homeA), { accessToken: 'access-1', refreshToken: 'refresh-1' }, 'an untouched login returns as it was lent');
  } finally {
    for (const session of [outside, outsideB]) if (session && session.exitCode === null && session.signalCode === null) { session.kill(); await once(session, 'exit').catch(() => {}); }
    await loginHome.close();
  }
});
