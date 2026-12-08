// GY-5435: a live account check must borrow through the login-home lease, not read the account home
// directly. Before the fix, checkAccountLive -> smokeRegistryAccount spawned `claude -p` with
// CLAUDE_CONFIG_DIR set to the real home; sessionsOutsideLease counted that process as a person's
// own sign-in and the login home answered 409 to every remote worker launch for the duration.
import { test } from 'node:test';
import assert from 'node:assert/strict';
import { existsSync } from 'node:fs';
import { chmod, mkdir, readFile, writeFile } from 'node:fs/promises';
import { join } from 'node:path';
import { checkAccountLive } from '../src/fleet.js';
import { hostAccountsVariable } from '../src/host-accounts.js';
import { createLoginHomeClient, ensureLoginHomeTokenFile, sessionsOutsideLease } from '../src/login-home.js';
import { startLoginHomeServer } from '../src/login-home-service.js';
import { proposedRuntimes, type FleetAccount, type FleetRuntime } from '../src/model/registry.js';
import { smokeRegistryAccount } from '../src/runner/roles.js';
import { withEnv } from './helpers/env.js';
import { temporaryDirectory } from './helpers/temp-dirs.js';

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

// GY-5446: the caretaker brief listed `diagnose` with no argument, and the CLI then failed with
// "Unknown work item undefined". The brief names the argument and the CLI says how to call it.
test(`${proof} — diagnose with no work item prints its usage, and the caretaker brief names the item it needs`, async () => {
  const { main } = await import('../src/cli/index.js');
  const { caretakerPrompt } = await import('../src/master/caretaker-prompt.js');
  await assert.rejects(main(['diagnose']), { message: 'Usage: mainworks diagnose GY-N' });
  assert.match(caretakerPrompt('mainworks'), /mainworks diagnose GY-N/);
});
