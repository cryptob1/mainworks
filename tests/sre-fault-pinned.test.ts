// GY-5435: a live account check must borrow through the login-home lease, not read the account home
// directly. Before the fix, checkAccountLive -> smokeRegistryAccount spawned `claude -p` with
// CLAUDE_CONFIG_DIR set to the real home; sessionsOutsideLease counted that process as a person's
// own sign-in and the login home answered 409 to every remote worker launch for the duration.
import { test } from 'node:test';
import assert from 'node:assert/strict';
import { spawn } from 'node:child_process';
import { once } from 'node:events';
import { Readable } from 'node:stream';
import { existsSync } from 'node:fs';
import { chmod, mkdir, readFile, writeFile } from 'node:fs/promises';
import { join } from 'node:path';
import { dispatchWork } from '../src/master/dispatch.js';
import type { HeadlessExec } from '../src/headless-session.js';
import type { MasterConfig, WorkerProfile } from '../src/master/profiles.js';
import { checkAccountLive } from '../src/fleet.js';
import { hostAccountsVariable } from '../src/host-accounts.js';
import { createLoginHomeClient, ensureLoginHomeTokenFile, sessionsOutsideLease } from '../src/login-home.js';
import { startLoginHomeServer } from '../src/login-home-service.js';
import { proposedRuntimes, type FleetAccount, type FleetRuntime } from '../src/model/registry.js';
import { smokeRegistryAccount } from '../src/runner/roles.js';
import { runLogLines } from '../src/session-watch.js';
import { patchEnv, withEnv } from './helpers/env.js';
import { git, gitRepo } from './helpers/git-repo.js';
import { memoryRegistry } from './helpers/registry-fixture.js';
import { temporaryDirectory } from './helpers/temp-dirs.js';
import { workFixture } from './helpers/work-fixture.js';

const proof = 'unit:sre-fault-pinned';

test(`${proof} — a live account check borrows through the login-home lease so a remote lend is not refused for a session outside the lease`, { timeout: 120_000 }, async () => {
  const dir = await temporaryDirectory('gy-5435-live-check-lease');
  const accountHome = join(dir, 'claude-a');
  const bin = join(dir, 'bin');
  const tokenFile = join(dir, 'login-home.token');
  const readyFile = join(dir, 'ready');
  const doneFile = join(dir, 'done');
  const hostRecords = await temporaryDirectory('host-records', dir);
  await mkdir(accountHome, { recursive: true, mode: 0o700 });
  await mkdir(bin, { recursive: true, mode: 0o700 });
  await writeFile(join(accountHome, '.credentials.json'), JSON.stringify({ claudeAiOauth: { accessToken: 'access-1', refreshToken: 'refresh-1' } }), { mode: 0o600 });

  // Holds open until `done` appears, printing the login folder it actually reads so the test can see the lease copy.
  const holdClaude = join(bin, 'claude');
  await writeFile(holdClaude, `#!/usr/bin/env node
import { writeFileSync, existsSync } from 'node:fs';
writeFileSync(process.env.READY_FILE, process.env.CLAUDE_CONFIG_DIR ?? '', { mode: 0o600 });
process.stdout.write('ready\\n');
const end = Date.now() + 60_000;
while (!existsSync(process.env.DONE_FILE) && Date.now() < end) await new Promise(r => setTimeout(r, 50));
process.stdout.write('OK\\n');
`);
  await chmod(holdClaude, 0o755);

  const { token } = ensureLoginHomeTokenFile(tokenFile);
  const loginHome = await startLoginHomeServer({ host: 'lead-a', token, allowedHomes: [accountHome], home: dir, leaseTtlMs: 60_000 });
  const client = createLoginHomeClient({ url: loginHome.url, host: 'lead-a', token });
  const runtime = structuredClone(proposedRuntimes.find(entry => entry.name === 'claude')!) as FleetRuntime;
  const account = {
    name: 'claude-a', runtime: 'claude', model: 'opus', enabled: true, maxSessions: 2,
    credential: { host: 'lead-a', home: accountHome },
    quota: { loggedIn: null, state: 'unknown', usage: [], resetsAt: null, reason: null },
  } as unknown as FleetAccount;

  try {
    await withEnv({
      MAINWORKS_LOGIN_HOME_URL: loginHome.url,
      MAINWORKS_LOGIN_HOME_TOKEN_FILE: tokenFile,
      [hostAccountsVariable]: hostRecords,
      PATH: `${bin}:${process.env.PATH ?? ''}`,
      READY_FILE: readyFile,
      DONE_FILE: doneFile,
    }, async () => {
      // Real entrypoint: checkAccountLive's default smoke path (caretaker probe, loop recheck, account check).
      const live = checkAccountLive(account, runtime, {
        smoke: (target, options) => smokeRegistryAccount(target, { command: holdClaude, timeoutMs: 60_000, ...options }),
        smokeTimeoutMs: 60_000,
      });

      const ready = await new Promise<string>((resolve, reject) => {
        const end = Date.now() + 30_000;
        const tick = async () => {
          try {
            if (existsSync(readyFile)) return resolve(await readFile(readyFile, 'utf8'));
            if (Date.now() > end) return reject(new Error('live check never started its runtime'));
            setTimeout(tick, 50);
          } catch (error) { reject(error); }
        };
        void tick();
      });

      assert.match(ready, /mainworks-login-/, `the live check must read a borrowed login copy, not the account home; saw ${ready}`);
      assert.deepEqual(sessionsOutsideLease(accountHome), [], 'the live check must not count as a session outside the lease');

      // Remote lend is the refusal the fault named: without the fix this is 409 while the check runs.
      await client.checkHome(accountHome, { remote: true, account: 'claude-a' });
      const lent = await client.lend({ account: 'claude-a', home: accountHome, sessionId: 'remote-worker', holder: 'build-1', remote: true });
      assert.equal(lent.ok, true, 'a remote host can borrow the account while its live check runs');
      if (lent.leaseId) await client.release({ account: 'claude-a', leaseId: lent.leaseId });

      await writeFile(doneFile, '1', { mode: 0o600 });
      const quota = await live;
      assert.equal(quota.state, 'available', `live check should pass: ${quota.reason}`);
    });
  } finally {
    await writeFile(doneFile, '1', { mode: 0o600 }).catch(() => {});
    await loginHome.close();
  }
});

// GY-5462: the owner's own Claude sessions read claude-a's login home on and off. When a Builder on a build machine
// borrowed it, the login home answered 409, and every later dispatch tried claude-a on a build machine again.
test(`${proof} — a 409 for a session outside the lease passes the account over for other hosts on later dispatches, naming the shared sign-in`, { timeout: 120_000 }, async () => {
  const dir = await temporaryDirectory('gy-5462-shared-sign-in');
  const bin = join(dir, 'bin'), homeA = join(dir, 'login-user', 'claude-a'), homeB = join(dir, 'login-user', 'claude-b');
  for (const path of [bin, homeA, homeB]) await mkdir(path, { recursive: true, mode: 0o700 });
  for (const home of [homeA, homeB]) await writeFile(join(home, '.credentials.json'), JSON.stringify({ claudeAiOauth: { accessToken: 'access-1', refreshToken: 'refresh-1' } }), { mode: 0o600 });
  // The owner's own Claude session: it reads claude-a's home directly until killed.
  const owner = join(bin, 'claude');
  await writeFile(owner, "#!/usr/bin/env node\nconsole.log('ready'); setInterval(() => {}, 1000);\n");
  await chmod(owner, 0o755);
  const tokenFile = join(dir, 'login-home.token');
  const { token } = ensureLoginHomeTokenFile(tokenFile);
  const loginHome = await startLoginHomeServer({ host: 'lead-a', token, allowedHomes: [homeA, homeB], home: dir, leaseTtlMs: 60_000 });
  const client = createLoginHomeClient({ url: loginHome.url, host: 'lead-a', token });
  const ownerSession = async () => {
    const child = spawn(owner, [], { env: { ...process.env, CLAUDE_CONFIG_DIR: homeA }, stdio: ['ignore', 'pipe', 'ignore'] });
    await once(child.stdout!, 'data');
    return async () => { child.kill(); await once(child, 'exit').catch(() => {}); };
  };
  const repository = await gitRepo({ label: 'gy-5462-repo', root: join(dir, 'coordinator'), files: { 'README.md': 'fixture\n' } });
  const worktree = join(dir, 'GY-9-1');
  repository.git('worktree', 'add', '-q', '-b', 'graphyard/gy-9-1', worktree);
  const restore = patchEnv({ HOME: join(dir, 'lead-user') });
  try {
    const registry = memoryRegistry();
    registry.mutate('apply', {
      runtimes: [{ name: 'claude', launch: { kind: 'claude', args: [], environment: {}, homeVariable: 'CLAUDE_CONFIG_DIR', modelFlag: '--model', login: null, loginFile: '.credentials.json' } }],
      models: [{ name: 'opus', id: 'claude-opus-4-6' }],
      accounts: ['claude-a', 'claude-b'].map(name => ({ name, runtime: 'claude', model: 'opus', maxSessions: 2, credential: { host: 'lead-a', home: name === 'claude-a' ? homeA : homeB } })),
      roles: [{ name: 'worker', accounts: ['claude-a', 'claude-b'], concurrency: 2 }],
      reason: 'two accounts on the login home',
    });
    const workerToken = join(dir, 'worker.token');
    await writeFile(workerToken, `worker-${'t'.repeat(40)}\n`, { mode: 0o600 });
    await writeFile(join(dir, 'cli.mjs'), '');
    const worker: WorkerProfile = { name: 'worker-1', agentName: 'worker-1', principal: 'worker-1', credentialFile: workerToken, mode: 'launch', approvals: 'auto', agentArgs: [], environment: {} };
    const config = { version: 1, url: 'http://127.0.0.1:1', hostId: 'lead-a', masterAgentName: 'master-a', repository: 'owner/project', baseBranch: 'main', credentialFile: workerToken, cliPath: join(dir, 'cli.mjs'),
      workers: [worker], reviewers: [], producers: [], run: { intervalSeconds: 20, producerTimeoutMinutes: 120 }, loginHome: { url: loginHome.url, tokenFile } } as unknown as MasterConfig;
    await mkdir(join(repository.root, '.graphyard'), { recursive: true, mode: 0o700 });
    await writeFile(join(repository.root, '.graphyard', 'master.json'), JSON.stringify(config), { mode: 0o600 });
    // The build machine's session: it borrows the login from the real login home as the host session does. The owner's
    // session is running when claude-a borrows (it was not when dispatch asked), so the login home answers 409.
    const sessions: string[] = [];
    const headless: HeadlessExec = async (_command, args, options) => {
      const account = args[args.indexOf('--login-home-account') + 1]!, home = args[args.indexOf('--login-home-dir') + 1]!;
      sessions.push(account);
      const stop = account === 'claude-a' ? await ownerSession() : null;
      try {
        const lent = await client.lend({ account, home, sessionId: `remote-${sessions.length}`, holder: 'lead-a', remote: true });
        if (lent.leaseId) await client.release({ account, leaseId: lent.leaseId });
        return '';
      } catch (error) {
        const said = `mainworks: Preparing gy-compute@buildhost ... ${(error as Error).message}`;
        const stderr = Readable.from([`${said}\n`]);
        runLogLines(stderr, 'stderr', options.env.GRAPHYARD_RUN_LOG!);
        await once(stderr, 'end');
        throw Object.assign(new Error(`node exited with code 1: ${said}`), { output: said });
      } finally { await stop?.(); }
    };
    const work = workFixture({ id: 'w-5462', key: 'GY-9462', title: 'Shared sign-in', stage: 'build', criteria: [{ id: 'AC-1', text: 'works', proofs: [] }] });
    const probe = { registry: registry.client, quota: false, cacheMs: 0 };
    const prepared = { epoch: 1, path: worktree, branch: 'graphyard/gy-9-1', base: git(worktree, 'rev-parse', 'HEAD') };
    const dispatch = () => dispatchWork(repository.root, work, worker, { probe, remoteHost: async () => 'gy-compute@buildhost', prepare: async () => prepared, release: async () => {}, headless, startupMs: 60_000 }) as Promise<{ account: { environment: string } | null; passedOver?: { account: string; reason: string }[] }>;
    const shared = /claude-a is shared with the owner's sign-in: Builders for it run only on lead-a/;

    const first = await dispatch();
    assert.deepEqual(sessions, ['claude-a', 'claude-b'], 'the first dispatch met the 409 on claude-a, then ran claude-b');
    assert.equal(first.account?.environment, 'claude-b');
    assert.match(first.passedOver?.[0]?.reason ?? '', shared, 'the refusal names the shared sign-in');

    sessions.length = 0;
    const second = await dispatch();
    assert.deepEqual(sessions, ['claude-b'], 'the next dispatch passes claude-a over for the build machine; no session meets the 409 again');
    assert.equal(second.account?.environment, 'claude-b');
    assert.deepEqual(second.passedOver?.map(entry => entry.account), ['claude-a']);
    assert.match(second.passedOver?.[0]?.reason ?? '', shared);

    // GY-5114 unchanged: the login home still refuses to lend claude-a to another host while the owner's session reads it.
    const stop = await ownerSession();
    try {
      const refusal = await client.lend({ account: 'claude-a', home: homeA, sessionId: 'remote-check', holder: 'lead-a', remote: true }).then(() => null, (error: Error) => error.message);
      assert.match(refusal ?? '', /claude-a has a live session outside the lease on lead-a/);
    } finally { await stop(); }
  } finally {
    restore();
    await loginHome.close();
  }
});

// GY-5446: the caretaker brief listed `diagnose` with no argument, and the CLI then failed with
// "Unknown work item undefined". The brief names the argument and the CLI says how to call it.
test(`${proof} — diagnose with no work item prints its usage, and the caretaker brief names the item it needs`, async () => {
  const { main } = await import('../src/cli/index.js');
  const { caretakerPrompt } = await import('../src/master/caretaker-prompt.js');
  await assert.rejects(main(['diagnose']), { message: 'Usage: mainworks diagnose GY-N' });
  assert.match(caretakerPrompt('mainworks'), /mainworks diagnose GY-N/);
});
