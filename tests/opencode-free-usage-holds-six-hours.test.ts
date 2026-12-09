import { test } from 'node:test';
import assert from 'node:assert/strict';
import { writeFile } from 'node:fs/promises';
import { join } from 'node:path';
import { nextLiveCheck, observeAccount, probeRegistryAccount } from '../src/fleet.js';
import { recordObservedExhaustion } from '../src/master/environments.js';
import type { MasterConfig } from '../src/master/profiles.js';
import { detectRuntimeExhaustion } from '../src/master/runtime-prompt.js';
import { chooseSession, fleetView, proposedRuntimes } from '../src/model/registry.js';
import { accountStatus } from '../web/agent-status.js';
import { opencodeProbe } from './helpers/opencode-fixture.js';
import { memoryRegistry } from './helpers/registry-fixture.js';
import { temporaryDirectory } from './helpers/temp-dirs.js';

// GY-5571: opencode-b's free-usage notice ended six Builder attempts in 6 h because the account was
// held only 30 minutes. The notice holds it 6 hours, still read as broken, never as spent.
const modelId = 'zai-coding-plan/glm-5.3';
const notice = 'Free usage limit reached. Connect a provider or subscribe to OpenCode Go to keep going, or switch models.';
const sixHours = 6 * 3_600_000;
const noSmoke = async () => { throw new Error('no live check runs while the account is held'); };

test('unit:opencode-free-usage-holds-six-hours — a Builder ending on the free-usage notice holds its account 6 hours as broken; every role launches on the next account', async () => {
  const root = await temporaryDirectory('opencode-free-usage-hold');
  const credentialFile = join(root, 'coordinator.token');
  await writeFile(credentialFile, 'token', { mode: 0o600 });
  const now = Date.parse('2026-12-09T12:00:00Z'), iso = (at: number) => new Date(at).toISOString();
  let clock = now;
  const mem = memoryRegistry(undefined, { now: () => clock });
  mem.mutate('apply', {
    runtimes: proposedRuntimes.filter(runtime => runtime.name === 'opencode'), models: [{ name: 'glm-5.3', id: modelId }],
    accounts: ['opencode-b', 'opencode-c'].map(name => ({ name, runtime: 'opencode', model: 'glm-5.3', credential: { host: 'host', home: null } })),
    roles: ['worker', 'reviewer', 'producer'].map(name => ({ name, accounts: ['opencode-b', 'opencode-c'], concurrency: 4 })), reason: 'fixture',
  });

  const signal = detectRuntimeExhaustion(`working...\n${notice}\n`, 'opencode', now);
  assert.ok(signal, 'the Builder\'s tail reads as the account\'s notice');
  assert.equal(signal.resetsAt, iso(now + sixHours), 'the notice names no reset, so its own default is 6 hours');
  const config = { credentialFile, hostId: 'host' } as Pick<MasterConfig, 'credentialFile' | 'hostId'>;
  const hold = await recordObservedExhaustion(config, 'opencode-b', { at: iso(now), resetsAt: signal.resetsAt, reason: signal.reason, role: 'worker', profile: 'builder', work: 'GY-5408' }, now, { registry: mem.client, smoke: noSmoke });
  assert.equal(hold.until, iso(now + sixHours));

  const held = mem.current().accounts.find(account => account.name === 'opencode-b')!;
  assert.equal(held.quota.state, 'broken', 'its plan model was not used: broken, never exhausted');
  assert.equal(held.quota.resetsAt, iso(now + sixHours));
  assert.match(held.quota.reason ?? '', /opencode-b's plan model zai-coding-plan\/glm-5\.3 was not used/);
  assert.equal(nextLiveCheck(held.quota), now + sixHours, 'its next live check waits out the hold');

  const runtime = mem.current().runtimes[0]!;
  for (const at of [now + 30 * 60_000 + 1, now + sixHours - 60_000]) {
    clock = at;
    const read = await observeAccount(held, runtime, { now: () => at, smoke: noSmoke }, mem.current().accounts, modelId);
    assert.equal(read.quota.state, 'broken', `still held at ${iso(at)}, with no live check`);
    // The caretaker's `caretaker registry account probe NAME` (src/master/caretaker.ts) asks through probeRegistryAccount: it too waits out the hold.
    const probed = await probeRegistryAccount(mem.current(), held, runtime, { now: () => at, smoke: noSmoke });
    assert.equal(probed.state, 'broken', `the caretaker's probe makes no live request at ${iso(at)}`);
    assert.equal(probed.resetsAt, iso(now + sixHours));
    for (const role of ['worker', 'reviewer', 'producer'] as const) {
      const choice = chooseSession(mem.current(), { role, host: 'host', work: `GY-${role}` }, at);
      assert.equal(choice.account?.name, 'opencode-c', `${role} launches on the next account at ${iso(at)}`);
    }
  }
  // At the hold's end the next live check runs, and a pass frees the account.
  const freed = await probeRegistryAccount(mem.current(), held, runtime, { now: () => now + sixHours, smoke: async () => ({ ok: true, error: null, output: 'OK' }) });
  assert.equal(freed.state, 'available', 'the check after the hold runs and a pass frees the account');
  const fleet = fleetView(mem.current(), now), shown = fleet.accounts.find(account => account.name === 'opencode-b')!;
  assert.equal(shown.quota, 'broken');
  assert.notEqual(accountStatus(shown, fleet, now).chip, 'spent');
});

test('unit:opencode-free-usage-holds-six-hours — a live check answered with the free-usage notice holds the account 6 hours as broken', async () => {
  const now = Date.parse('2026-12-09T12:00:00Z');
  const { check } = await opencodeProbe('opencode-free-usage-check', modelId, now, { at: now - 86_400_000 });
  const quota = await check({ smoke: async () => ({ ok: false, error: notice }) });
  assert.equal(quota.state, 'broken');
  assert.equal(quota.resetsAt, new Date(now + sixHours).toISOString());
  assert.equal(nextLiveCheck(quota), now + sixHours);
  const other = await check({ smoke: async () => ({ ok: false, error: `Model unavailable: ${modelId}` }) });
  assert.equal(nextLiveCheck(other), now + 30 * 60_000, 'any other broken check is rechecked within 30 minutes');
});
