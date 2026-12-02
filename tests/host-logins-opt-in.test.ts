import { test } from 'node:test';
import assert from 'node:assert/strict';
import { mkdirSync, writeFileSync } from 'node:fs';
import { join } from 'node:path';
import { discoverHostLogins } from '../src/fleet.js';
import { temporaryDirectory } from './helpers/temp-dirs.js';

// A runtime's default login home is the person's own login: Mainworks proposes it only when asked (MAINWORKS_HOST_LOGINS=on).
test('unit:tests/host-logins-opt-in.test.ts — a logged-in default home is not adopted unless the operator turns it on', async () => {
  const root = await temporaryDirectory('host-logins'), home = join(root, 'home'), environments = join(root, 'coding_agents');
  mkdirSync(join(home, '.claude'), { recursive: true }); mkdirSync(environments, { recursive: true });
  writeFileSync(join(home, '.claude', '.credentials.json'), JSON.stringify({ claudeAiOauth: { accessToken: 'test-access', refreshToken: 'test-refresh', expiresAt: Date.now() + 3_600_000 } }), { mode: 0o600 });
  const options = { home, directory: environments, executables: () => false, probe: { quota: false } };
  delete process.env.MAINWORKS_HOST_LOGINS;
  assert.deepEqual((await discoverHostLogins(options)).filter(login => login.source === 'default-home'), [], 'the personal login is left alone');
  const adopted = (await discoverHostLogins({ ...options, defaultHomes: true })).filter(login => login.source === 'default-home');
  assert.deepEqual(adopted.map(login => [login.runtime, login.home]), [['claude', join(home, '.claude')]], 'adopted once the operator asks');
});
