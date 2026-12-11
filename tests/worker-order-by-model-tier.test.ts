import { test } from 'node:test';
import assert from 'node:assert/strict';
import { chooseSession, emptyRegistry, unobservedQuota, type AgentRegistry, type FleetSession } from '../src/model/registry.js';
import { runtimeSchema, modelSchema, accountSchema, roleSchema } from '../src/model-boundary/registry.js';
import { fleetOrder, workerOrder } from '../src/model/worker-preference.js';

/**
 * GY-5796: GY-1746 meant `strong` to keep cheap models off sensitive or reworked items, and used the
 * Pi runtime as a proxy for a cheap model. Each model now records its own tier, so the worker order
 * reads that: `strong` offers every strong and frontier account in the role's order (Pi included)
 * and leaves out fast models; `fast` puts fast models first, then the rest in the role's order.
 */
const HOST = 'tier-host';
const now = Date.parse('2026-12-11T06:00:00.000Z');
const iso = (offset: number) => new Date(now + offset).toISOString();

const accounts = [
  { name: 'pi-strong', runtime: 'pi', model: 'pi-strong' },
  { name: 'pi-fast', runtime: 'pi', model: 'pi-fast' },
  { name: 'claude-strong', runtime: 'claude', model: 'strong-model', maxSessions: null },
  { name: 'claude-frontier', runtime: 'claude', model: 'frontier-model' },
  { name: 'claude-fast', runtime: 'claude', model: 'fast-model' },
  { name: 'codex-strong', runtime: 'codex', model: 'strong-model' },
];

function registry(roleAccounts: string[], concurrency = 4): AgentRegistry {
  const base = emptyRegistry();
  base.runtimes = [
    runtimeSchema.parse({ name: 'pi', launch: { kind: 'pi' } }),
    runtimeSchema.parse({ name: 'claude', launch: { kind: 'claude' } }),
    runtimeSchema.parse({ name: 'codex', launch: { kind: 'codex' } }),
  ];
  base.models = [
    modelSchema.parse({ name: 'strong-model', capability: { tier: 'strong' } }),
    modelSchema.parse({ name: 'frontier-model', capability: { tier: 'frontier' } }),
    modelSchema.parse({ name: 'fast-model', capability: { tier: 'fast' } }),
    modelSchema.parse({ name: 'pi-strong', capability: { tier: 'strong' } }),
    modelSchema.parse({ name: 'pi-fast', capability: { tier: 'fast' } }),
  ];
  base.accounts = accounts.map(entry => ({
    ...accountSchema.parse({ ...entry, credential: { host: HOST, home: `/home/${entry.name}` } }),
    quota: { ...unobservedQuota, loggedIn: true },
    smoke: null,
  }));
  base.roles = [roleSchema.parse({ name: 'worker', accounts: roleAccounts, concurrency })];
  return base;
}
const live = (account: string, work: string): FleetSession => ({
  id: `worker-${account}-${work}`, role: 'worker', account, runtime: account.split('-')[0]!, model: 'strong-model', host: HOST,
  work, principal: null, selectedAt: iso(-60_000), selectedBy: 'master', reason: 'test', skipped: [], endedAt: null, endReason: null,
});

test('unit:tests/worker-order-by-model-tier.test.ts — a strong preference offers strong and frontier accounts, Pi included, in the role\'s order and leaves out every fast-tier model', () => {
  // Stored order mixes tiers; the fast accounts are left out and the strong and frontier ones stay in role order.
  const fleet = registry(['claude-fast', 'pi-strong', 'claude-frontier', 'pi-fast', 'claude-strong']);
  const role = fleet.roles[0]!;
  assert.deepEqual(workerOrder(fleet, role, 'strong'), ['pi-strong', 'claude-frontier', 'claude-strong']);
  assert.deepEqual(workerOrder(fleet, role, 'fast'), ['claude-fast', 'pi-fast', 'pi-strong', 'claude-frontier', 'claude-strong']);

  // The dispatch entrypoint offers the same: a strong-preferred item goes to the strong-tier Pi
  // account first, and the account after it is the next strong account, never a fast one.
  const chosen = chooseSession(fleet, { role: 'worker', host: HOST, prefer: 'strong' }, now);
  assert.equal(chosen.account?.name, 'pi-strong');
  assert.equal(chooseSession(fleet, { role: 'worker', host: HOST, prefer: 'strong', exclude: ['pi-strong'] }, now).account?.name, 'claude-frontier');

  // With only fast accounts left, a strong preference waits rather than launching a fast model.
  const fastOnly = registry(['pi-fast', 'claude-fast']);
  assert.deepEqual(workerOrder(fastOnly, fastOnly.roles[0]!, 'strong'), []);
  assert.equal(chooseSession(fastOnly, { role: 'worker', host: HOST, prefer: 'strong' }, now).account, null);

  // The fleet fallback for a strong preference keeps the same rule: a strong-tier Pi account is
  // eligible, a fast-tier account of any runtime is not.
  const fallback = fleetOrder(fleet, role, 'strong');
  assert.ok(fallback.includes('codex-strong'), 'a strong account outside the role is offered');
  assert.equal(fallback.includes('pi-strong'), false, 'the role\'s own account is not repeated');
  const onlyStrong = registry(['claude-strong']);
  assert.deepEqual(fleetOrder(onlyStrong, onlyStrong.roles[0]!, 'strong'), ['pi-strong', 'claude-frontier', 'codex-strong']);
});

test('unit:tests/worker-order-by-model-tier.test.ts — a fast preference puts fast-tier accounts first, then the rest in the role\'s order', () => {
  const fleet = registry(['claude-frontier', 'pi-strong', 'claude-fast', 'pi-fast', 'claude-strong']);
  assert.deepEqual(workerOrder(fleet, fleet.roles[0]!, 'fast'), ['claude-fast', 'pi-fast', 'claude-frontier', 'pi-strong', 'claude-strong']);
  assert.equal(chooseSession(fleet, { role: 'worker', host: HOST, prefer: 'fast' }, now).account?.name, 'claude-fast');

  // No preference leaves the role's stored order alone, and a non-worker role has none to apply.
  assert.deepEqual(workerOrder(fleet, fleet.roles[0]!, null), fleet.roles[0]!.accounts);
});

test('unit:tests/worker-order-by-model-tier.test.ts — a reworked item whose strong accounts are all at their session limit is dispatched to a strong-tier Pi account instead of waiting', () => {
  const fleet = registry(['claude-strong', 'pi-strong', 'claude-fast'], 4);
  const capped = fleet.accounts.find(entry => entry.name === 'claude-strong')!;
  capped.maxSessions = 1;
  fleet.sessions = [live('claude-strong', 'GY-1')];
  // The reworked item's preference is strong; its first strong account is full, so the next strong
  // account serves it in the same dispatch instead of the item waiting for claude-strong to free up.
  const choice = chooseSession(fleet, { role: 'worker', host: HOST, prefer: 'strong', work: 'GY-2' }, now);
  assert.equal(choice.account?.name, 'pi-strong');
  assert.equal(choice.account && fleet.models.find(model => model.name === choice.account!.model)!.capability.tier, 'strong');
});
