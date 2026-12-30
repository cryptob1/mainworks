import assert from 'node:assert/strict';
import { spawnSync } from 'node:child_process';
import { hostname } from 'node:os';
import { mkdirSync, readFileSync, readdirSync, rmSync, writeFileSync } from 'node:fs';
import { join } from 'node:path';
import test, { type TestContext } from 'node:test';
import { createHash } from 'node:crypto';
import { hostAccountUsage, hostAccountUsageBackoff, hostAccountsVariable, hostAccountUsageLogin, recordHostAccountUsage, recordHostAccountUsageLogin, registerHostAccountSession } from '../src/host-accounts.js';
import { localRegistry } from '../src/v3-account-probe.js';
import { temporaryDirectory } from './helpers/temp-dirs.js';

async function fixture(t: TestContext) {
  const root = await temporaryDirectory('v3-accounts');
  const before = process.env[hostAccountsVariable];
  process.env[hostAccountsVariable] = root;
  t.after(() => { if (before === undefined) delete process.env[hostAccountsVariable]; else process.env[hostAccountsVariable] = before; });
  const home = await temporaryDirectory('login', root);
  const roles = ['worker', 'reviewer'].map(role => ({ role, accounts: ['a'], concurrency: 3 }));
  const a = { name: 'a', host: hostname(), home, runtime: 'claude', enabled: true, eligible: true,
    roles, held: [{ role: 'reviewer' }], maxSessions: 2, daily_cents: 400, max_cents: 20, remaining_credits: 3 };
  const policy = { roles, accounts: [a] };
  const save = (percent: number, at = Date.now()) => {
    recordHostAccountUsage(home, {
      key: null, at: new Date(at).toISOString(), health: null,
      quota: { loggedIn: true, state: 'available', resetsAt: null, reason: 'private observation', usage: [{ window: '5h', percent, resetsAt: null }] },
    });
    // The observation is only reusable for the login it was made with.
    login(home);
    recordHostAccountUsageLogin(home, { token: createHash('sha256').update('fixture').digest('hex'), expiresAt: null });
  };
  save(12);
  const dir = join(root, readdirSync(root).find(file => file !== home.slice(root.length + 1))!);
  return { root, home, dir, a, policy, save };
}

test('e2e:v3-account-probe — installed probe preserves only allowed fields and discounts a live host session', async t => {
  const { root, home, dir, policy } = await fixture(t);
  const session = await registerHostAccountSession('busy', home, { install: 'other', at: new Date().toISOString(), role: 'worker', account: 'a', work: null });
  assert.ok(session);
  t.after(session.clear);
  writeFileSync(join(dir, 'session-ended'), 'stale');
  const check = readFileSync(join(dir, 'check.json'));
  const path = join(root, 'policy.json');
  writeFileSync(path, JSON.stringify(policy));
  const started = Date.now();
  const result = spawnSync(process.execPath, ['--import', 'tsx', 'scripts/v3-account-probe.ts', path],
    { encoding: 'utf8', env: { PATH: process.env.PATH, HOME: root, [hostAccountsVariable]: root } });
  assert.equal(result.status, 0, result.stderr);
  const { valid_until, ...row } = JSON.parse(result.stdout).a;
  assert.ok(Date.parse(valid_until) > started && Date.parse(valid_until) <= Date.now() + 120_000);
  assert.deepEqual(row, { host: hostname(), roles: ['worker'], slots: 1, state: 'available', daily_cents: 400, max_cents: 20, remaining_credits: 3 });
  assert.deepEqual(readFileSync(join(dir, 'check.json')), check);
  assert.equal(readFileSync(join(dir, 'session-ended'), 'utf8'), 'stale');
});

test('ordinary review preference passes through without changing eligibility or usage reads', async t => {
  const { a, policy } = await fixture(t);
  const usage = provider(usageAnswer(5));
  const now = Date.now();
  const publish = async (review_first?: boolean, repair_review_first?: boolean) =>
    (await localRegistry({ ...policy, accounts: [{ ...a, review_first, repair_review_first }] }, usage.fetch, now)).a;
  const original = await publish();
  assert.equal('review_first' in original, false);
  assert.equal('repair_review_first' in original, false);
  assert.deepEqual(await publish(true), { ...original, review_first: true });
  assert.deepEqual(await publish(false), original);
  assert.deepEqual(await publish(true, true), { ...original, review_first: true, repair_review_first: true });
  assert.deepEqual(await publish(false, true), { ...original, repair_review_first: true });
  assert.deepEqual(original.roles, ['worker']);
  a.held = [];
  assert.deepEqual((await publish(true)).roles, ['reviewer', 'worker']);
  assert.equal(usage.seen.calls, 0);
});

test('unit:tests/v3-account-probe.test.ts — foreign, disabled, paused, held, exhausted and stale accounts cannot launch', async t => {
  const { policy, a, save, dir } = await fixture(t);
  for (const change of [{ host: 'another-host', home: '/missing-on-this-host' }, { eligible: false }, { enabled: false }, { held: a.roles }, { remaining_credits: 0 }]) {
    assert.equal((await localRegistry({ ...policy, accounts: [{ ...a, ...change }] })).a.state, 'unavailable');
  }
  policy.roles[0].concurrency = 0;
  assert.equal((await localRegistry(policy)).a.state, 'unavailable');
  a.held = [];
  policy.roles[1].concurrency = 1;
  assert.equal((await localRegistry(policy)).a.slots, 1);
  save(100);
  assert.equal((await localRegistry(policy)).a.state, 'exhausted');
  save(10, Date.now() - 600_000);
  assert.equal((await localRegistry(policy, offline)).a.state, 'unavailable');
  save(10);
  writeFileSync(join(dir, 'exhausted.json'), JSON.stringify({ until: new Date(Date.now() + 60_000) }));
  assert.equal((await localRegistry(policy)).a.slots, 0);
});

test('integration:v3-account-probe — an uncached observation uses only the provider usage endpoint', async t => {
  const { home, policy, save } = await fixture(t);
  save(10, Date.now() - 600_000);
  const calls: string[] = [];
  const result = await localRegistry(policy, async (url, init) => {
    calls.push((init?.method ?? 'GET') + ' ' + url);
    return Response.json({ five_hour: { utilization: 13 } });
  });
  assert.deepEqual(calls, ['GET https://api.anthropic.com/api/oauth/usage']);
  assert.equal(result.a.state, 'available');
  // The provider's answer is now the shared observation, so a refresh within three minutes asks nothing.
  const refused = provider(() => new Response('', { status: 429 }));
  assert.equal((await localRegistry(policy, refused.fetch)).a.state, 'available');
  assert.equal(refused.seen.calls, 0);
  assert.equal(hostAccountUsage(home)!.quota.usage[0]!.percent, 13);
});

test('a reviewer without credit, provider usage or a free slot leaves capacity for the next reviewer', async t => {
  const { a, home, root, policy, save } = await fixture(t);
  const second = await temporaryDirectory('second', root);
  recordHostAccountUsage(second, {
    key: null, at: new Date().toISOString(), health: null,
    quota: { loggedIn: true, state: 'available', resetsAt: null, reason: '', usage: [{ window: '5h', percent: 8, resetsAt: null }] },
  });
  recordHostAccountUsageLogin(second, { token: createHash('sha256').update('fixture').digest('hex'), expiresAt: null });
  writeFileSync(join(second, '.credentials.json'), JSON.stringify({ claudeAiOauth: { accessToken: 'fixture' } }));
  policy.roles[0].concurrency = 0;
  policy.roles[1].concurrency = 1;
  policy.roles[1].accounts.push('b');
  a.held = [];
  a.maxSessions = 1;
  policy.accounts.push({ ...a, name: 'b', home: second });
  const selected = async () => Object.entries(await localRegistry(policy, offline))
    .filter(([, entry]) => entry.state === 'available' && entry.roles.includes('reviewer') && entry.slots > 0)
    .map(([name]) => name);
  assert.deepEqual(await selected(), ['a']);
  a.remaining_credits = 0;
  assert.deepEqual(await selected(), ['b']);
  a.remaining_credits = 1;
  a.daily_cents = 10;
  assert.deepEqual(await selected(), ['b']);
  a.daily_cents = 400;
  save(10, Date.now() - 600_000);
  assert.deepEqual(await selected(), ['b']);
  save(100);
  assert.deepEqual(await selected(), ['b']);
  save(10);
  const busy = await registerHostAccountSession('reviewing', home, { install: 'other', at: new Date().toISOString(), role: 'reviewer', account: 'a', work: null });
  assert.ok(busy);
  t.after(busy.clear);
  assert.deepEqual(await selected(), ['b']);
  busy.clear();
  assert.deepEqual(await selected(), ['a']);
});

test('a session ending between listing and open does not interrupt the registry refresh', async t => {
  const { home, dir, policy } = await fixture(t);
  const sessions = new Map<string, () => void>();
  for (const id of ['one', 'two']) {
    const session = await registerHostAccountSession(id, home, { install: 'other', at: new Date().toISOString(), role: 'worker', account: 'a', work: null });
    assert.ok(session);
    sessions.set('session-' + id, session.clear);
    t.after(session.clear);
  }
  const [, second] = readdirSync(dir).filter(name => sessions.has(name));
  const pending = localRegistry(policy);
  // The scan has listed both records and is awaiting the first lock.
  sessions.get(second)!();
  const registry = await pending;
  assert.equal(registry.a.state, 'available');
  assert.equal(registry.a.slots, 1);
});

/** A fake usage endpoint that counts requests; no test reaches the real provider. */
function provider(answer: () => Response | Promise<Response>) {
  const seen = { calls: 0 };
  const fetch = (async (url: Parameters<typeof globalThis.fetch>[0]) => {
    assert.equal(String(url), 'https://api.anthropic.com/api/oauth/usage');
    seen.calls++;
    return answer();
  }) as typeof globalThis.fetch;
  return { seen, fetch };
}
const login = (home: string, oauth: Record<string, unknown> = {}) =>
  writeFileSync(join(home, '.credentials.json'), JSON.stringify({ claudeAiOauth: { accessToken: 'fixture', ...oauth } }));
const usageAnswer = (percent: number) => () => Response.json({ five_hour: { utilization: percent } });
const offline = (async () => { throw new Error('no provider is reachable in this test'); }) as typeof globalThis.fetch;
const iso = (at: number) => new Date(at).toISOString();
/** Run the actual macOS Keychain branch with injected fake readers only; the original platform is restored after the test. */
function darwin(t: TestContext) {
  const original = Object.getOwnPropertyDescriptor(process, 'platform')!;
  t.after(() => { Object.defineProperty(process, 'platform', original); });
  Object.defineProperty(process, 'platform', { value: 'darwin', configurable: true });
}

test('unit:v3-account-probe — repeated refreshes reuse one provider observation and never renew it', async t => {
  const { home, policy, save } = await fixture(t);
  const t0 = Date.now();
  save(10, t0 - 600_000);
  login(home);
  const usage = provider(usageAnswer(13));
  for (const at of [0, 60_000, 120_000, 179_000]) assert.equal((await localRegistry(policy, usage.fetch, t0 + at)).a.state, 'available');
  assert.equal(usage.seen.calls, 1, 'four refreshes within three minutes ask the provider once');
  assert.equal(hostAccountUsage(home)!.at, iso(t0), 'a cached read keeps the source observation time');
  assert.equal((await localRegistry(policy, usage.fetch, t0 + 180_000)).a.state, 'available');
  assert.equal(usage.seen.calls, 2);
  assert.equal(hostAccountUsage(home)!.at, iso(t0 + 180_000));
});

test('unit:v3-account-probe — HTTP 429 honors Retry-After across refreshes until the cooldown expires', async t => {
  const { home, policy, save } = await fixture(t);
  const t0 = Date.now();
  save(10, t0 - 600_000);
  login(home);
  const limited = provider(() => new Response('', { status: 429, headers: { 'retry-after': '600' } }));
  assert.equal((await localRegistry(policy, limited.fetch, t0)).a.state, 'unavailable');
  assert.deepEqual(hostAccountUsageBackoff(home), { at: iso(t0), until: iso(t0 + 600_000), failures: 1, status: 429 });
  for (const at of [60_000, 300_000, 599_999]) assert.equal((await localRegistry(policy, limited.fetch, t0 + at)).a.state, 'unavailable');
  assert.equal(limited.seen.calls, 1, 'no request during the cooldown');
  assert.equal(hostAccountUsage(home)!.at, iso(t0 - 600_000), 'a refusal never refreshes the old observation');
  const usage = provider(usageAnswer(20));
  assert.equal((await localRegistry(policy, usage.fetch, t0 + 600_000)).a.state, 'available');
  assert.equal(usage.seen.calls, 1);
  assert.equal(hostAccountUsageBackoff(home), null, 'a successful read clears the cooldown');
});

test('unit:v3-account-probe — without Retry-After a failed request waits a bounded cooldown that doubles', async t => {
  const { home, policy, save } = await fixture(t);
  const t0 = Date.now();
  save(10, t0 - 600_000);
  login(home);
  const limited = provider(() => new Response('', { status: 429 }));
  await localRegistry(policy, limited.fetch, t0);
  assert.equal(hostAccountUsageBackoff(home)!.until, iso(t0 + 120_000));
  await localRegistry(policy, limited.fetch, t0 + 119_000);
  assert.equal(limited.seen.calls, 1);
  await localRegistry(policy, limited.fetch, t0 + 120_000);
  assert.equal(limited.seen.calls, 2);
  assert.deepEqual(hostAccountUsageBackoff(home), { at: iso(t0 + 120_000), until: iso(t0 + 360_000), failures: 2, status: 429 });
  const down = provider(() => { throw new Error('offline'); });
  assert.equal((await localRegistry(policy, down.fetch, t0 + 360_000)).a.state, 'unavailable');
  assert.equal(down.seen.calls, 1);
  assert.deepEqual(hostAccountUsageBackoff(home), { at: iso(t0 + 360_000), until: iso(t0 + 840_000), failures: 3, status: null });
  const flood = provider(() => new Response('', { status: 429, headers: { 'retry-after': '86400' } }));
  await localRegistry(policy, flood.fetch, t0 + 840_000);
  assert.equal(hostAccountUsageBackoff(home)!.until, iso(t0 + 840_000 + 3_600_000), 'Retry-After is kept within one hour');
});

test('integration:v3-account-probe — concurrent project probes on one login share one request and its cooldown', async t => {
  const { home, policy, save } = await fixture(t);
  const t0 = Date.now();
  save(10, t0 - 600_000);
  login(home);
  const slow = provider(async () => { await new Promise(resolve => setTimeout(resolve, 50)); return new Response('', { status: 429 }); });
  const first = await Promise.all([0, 1, 2].map(() => localRegistry(structuredClone(policy), slow.fetch, t0)));
  assert.equal(slow.seen.calls, 1);
  for (const registry of first) assert.equal(registry.a.state, 'unavailable');
  await Promise.all([0, 1, 2].map(() => localRegistry(structuredClone(policy), slow.fetch, t0 + 60_000)));
  assert.equal(slow.seen.calls, 1, 'no project asks during the shared cooldown');
});

test('unit:v3-account-probe — disabled accounts, expired tokens and unverifiable usage stay unavailable', async t => {
  const { home, a, policy, save } = await fixture(t);
  const t0 = Date.now();
  save(10, t0 - 600_000);
  login(home);
  const usage = provider(usageAnswer(5));
  assert.equal((await localRegistry({ ...policy, accounts: [{ ...a, enabled: false }] }, usage.fetch, t0)).a.state, 'unavailable');
  assert.equal(usage.seen.calls, 0, 'a disabled account makes no usage call');
  login(home, { expiresAt: t0 - 1 });
  assert.equal((await localRegistry(policy, usage.fetch, t0)).a.state, 'unavailable');
  assert.equal(usage.seen.calls, 0, 'an expired token is never sent');
  assert.equal(hostAccountUsageBackoff(home), null);
  login(home);
  const empty = provider(() => Response.json({}));
  assert.equal((await localRegistry(policy, empty.fetch, t0)).a.state, 'unavailable');
  assert.equal((await localRegistry(policy, empty.fetch, t0 + 60_000)).a.state, 'unavailable');
  assert.equal(empty.seen.calls, 1);
});

test('unit:v3-account-probe — a disabled row reads no identity: no keychain or credential read for it', async t => {
  darwin(t);
  const { home, a, policy, save } = await fixture(t);
  const t0 = Date.now();
  save(10, t0 - 600_000);
  // No credentials file at all: any identity read has to come through the (counting) reader.
  rmSync(join(home, '.credentials.json'), { force: true });
  let reads = 0;
  const keychain = async () => { reads++; return null; };
  const usage = provider(usageAnswer(5));
  assert.equal((await localRegistry({ ...policy, accounts: [{ ...a, enabled: false }] }, usage.fetch, t0, keychain)).a.state, 'unavailable');
  assert.equal(usage.seen.calls, 0, 'a disabled account makes no usage call');
  assert.equal(reads, 0, 'no identity read when no usable slot requires it');
});

test('unit:v3-account-probe — a future observation timestamp is arbitrary data, not a fresh read', async t => {
  const { home, policy, save } = await fixture(t);
  const t0 = Date.now();
  save(12, t0 + 3_600_000);
  login(home);
  const limited = provider(() => new Response('', { status: 429 }));
  assert.equal((await localRegistry(policy, limited.fetch, t0)).a.state, 'unavailable');
  assert.equal(limited.seen.calls, 1, 'a negative-age observation is not trusted and the provider is asked');
  assert.equal(hostAccountUsageBackoff(home)!.status, 429);
});

test('unit:v3-account-probe — a saved success is reused only for the login that made it and valid_until never outlives it', async t => {
  const { home, policy, save } = await fixture(t);
  const t0 = Date.now();
  save(10, t0 - 600_000);
  login(home);
  const usage = provider(usageAnswer(13));
  // An observation written without its login cannot be verified, so the probe asks instead of inheriting it.
  save(12, t0 - 179_000);
  recordHostAccountUsageLogin(home, null);
  const first = await localRegistry(policy, usage.fetch, t0);
  assert.equal(usage.seen.calls, 1, 'a saved observation with no recorded login is refreshed, not trusted');
  assert.equal(first.a.state, 'available');
  assert.equal(hostAccountUsageLogin(home)!.expiresAt, null);
  // A reused observation keeps its source time, so the row expires when the observation does, not a fixed span later.
  save(12, t0 - 170_000);
  const reused = await localRegistry(policy, usage.fetch, t0);
  assert.equal(usage.seen.calls, 1, 'a fresh observation for the same login is reused');
  assert.equal(Date.parse(reused.a.valid_until), t0 + 10_000, 'valid_until is capped at the observation expiry');
  // A replaced login on the same home inherits no earlier allowance.
  login(home, { accessToken: 'replaced' });
  assert.equal((await localRegistry(policy, usage.fetch, t0)).a.state, 'available');
  assert.equal(usage.seen.calls, 2, 'a different access token forces a fresh request');
  // The row also ends when the login's own token does.
  login(home, { expiresAt: t0 + 30_000 });
  const expiring = await localRegistry(policy, usage.fetch, t0);
  assert.equal(usage.seen.calls, 3);
  assert.equal(expiring.a.state, 'available');
  assert.equal(Date.parse(expiring.a.valid_until), t0 + 30_000, 'valid_until is capped at the credential expiry');
  login(home, { expiresAt: t0 - 1 });
  assert.equal((await localRegistry(policy, usage.fetch, t0)).a.state, 'unavailable');
  assert.equal(usage.seen.calls, 3, 'an expired token is neither reused nor sent');
});

test('unit:v3-account-probe — a login replaced during a request cannot inherit its response', async t => {
  const { home, policy, save } = await fixture(t);
  const t0 = Date.now();
  save(10, t0 - 600_000);
  login(home);
  const usage = provider(() => {
    // The login is replaced while the first request is in flight.
    login(home, { accessToken: 'different-login' });
    return usageAnswer(13)();
  });
  // The answer belongs to the replaced login, so this very registry does not offer the alias.
  assert.equal((await localRegistry(policy, usage.fetch, t0)).a.state, 'unavailable');
  assert.equal(usage.seen.calls, 1);
  assert.equal(hostAccountUsageLogin(home)!.token, createHash('sha256').update('fixture').digest('hex'),
    'the recorded login is the token that was sent, not whatever is on disk afterwards');
  // The replaced login asks the provider again instead of inheriting the old allowance.
  const second = provider(() => new Response('', { status: 401 }));
  assert.equal((await localRegistry(policy, second.fetch, t0 + 1_000)).a.state, 'unavailable');
  assert.equal(second.seen.calls, 1, 'a replaced login never reuses the response made by the login it replaced');
});

test('unit:v3-account-probe — a login refreshed in place during a request cannot inherit its response', async t => {
  const { home, policy, save } = await fixture(t);
  const t0 = Date.now();
  save(10, t0 - 600_000);
  login(home);
  const usage = provider(() => {
    // Claude Code refreshes the token in place: a new access token and expiry while the request runs.
    login(home, { accessToken: 'refreshed', expiresAt: t0 + 600_000 });
    return usageAnswer(13)();
  });
  // The refreshed login did not make this request, so this registry fails closed for it.
  assert.equal((await localRegistry(policy, usage.fetch, t0)).a.state, 'unavailable');
  assert.equal(usage.seen.calls, 1);
  assert.deepEqual(hostAccountUsageLogin(home), { token: createHash('sha256').update('fixture').digest('hex'), expiresAt: null },
    'the recorded login is the token that was sent, with its own expiry');
  // The refreshed login asks the provider again instead of inheriting the old allowance.
  const second = provider(() => new Response('', { status: 401 }));
  const registry = await localRegistry(policy, second.fetch, t0 + 1_000);
  assert.equal(registry.a.state, 'unavailable');
  assert.equal(second.seen.calls, 1, 'a refreshed login never reuses the response made before the refresh');
});

test('unit:v3-account-probe — a Keychain login is read for identity and its successful reading is reused', async t => {
  darwin(t);
  const { home, policy, save } = await fixture(t);
  const t0 = Date.now();
  save(10, t0 - 600_000);
  // macOS Claude Code keeps this login in its Keychain entry, not in .credentials.json: no file is written.
  rmSync(join(home, '.credentials.json'), { force: true });
  const keychain = async (service: string) => {
    assert.equal(service, `Claude Code-credentials-${createHash('sha256').update(home).digest('hex').slice(0, 8)}`);
    return JSON.stringify({ claudeAiOauth: { accessToken: 'keychain-token' } });
  };
  const usage = provider(usageAnswer(13));
  const first = await localRegistry(policy, usage.fetch, t0, keychain);
  assert.equal(first.a.state, 'available', 'a successful reading stays usable when the login lives in the Keychain');
  assert.equal(usage.seen.calls, 1);
  assert.equal(hostAccountUsageLogin(home)!.token, createHash('sha256').update('keychain-token').digest('hex'),
    'the Keychain login that was sent is the one recorded with the observation');
  // The Keychain observation is reused like a file one, without another provider request.
  const reused = await localRegistry(policy, usage.fetch, t0 + 60_000, keychain);
  assert.equal(reused.a.state, 'available');
  assert.equal(usage.seen.calls, 1, 'a Keychain login reuses its own observation within three minutes');
});

test('unit:v3-account-probe — a replaced Keychain login inherits no earlier allowance', async t => {
  darwin(t);
  const { home, policy, save } = await fixture(t);
  const t0 = Date.now();
  save(10, t0 - 600_000);
  rmSync(join(home, '.credentials.json'), { force: true });
  let token = 'keychain-token';
  const keychain = async () => JSON.stringify({ claudeAiOauth: { accessToken: token } });
  const usage = provider(usageAnswer(13));
  assert.equal((await localRegistry(policy, usage.fetch, t0, keychain)).a.state, 'available');
  assert.equal(usage.seen.calls, 1);
  // The Keychain entry is replaced between refreshes: the new login must ask, not inherit.
  token = 'rotated-token';
  const second = provider(() => new Response('', { status: 401 }));
  assert.equal((await localRegistry(policy, second.fetch, t0 + 1_000, keychain)).a.state, 'unavailable');
  assert.equal(second.seen.calls, 1, 'a replaced Keychain login forces a fresh request');
  // Without any readable identity on either side, no request is made and the account stays unavailable.
  rmSync(join(home, '.credentials.json'), { force: true });
  const none = provider(usageAnswer(1));
  const noneKeychain = async () => null;
  assert.equal((await localRegistry(policy, none.fetch, t0, noneKeychain)).a.state, 'unavailable');
  assert.equal(none.seen.calls, 0, 'a login no source can read is neither reused nor sent');
});

test('unit:v3-account-probe — a shared record that exists but cannot be used fails closed without a request', async t => {
  const { home, dir, policy, save } = await fixture(t);
  const t0 = Date.now();
  save(10, t0 - 600_000);
  login(home);
  // The record file was replaced by a directory: it can neither be read nor rewritten.
  rmSync(join(dir, 'check.json'), { force: true });
  mkdirSync(join(dir, 'check.json'));
  const limited = provider(() => new Response('', { status: 429 }));
  for (const at of [0, 60_000, 300_000]) assert.equal((await localRegistry(policy, limited.fetch, t0 + at)).a.state, 'unavailable');
  assert.equal(limited.seen.calls, 0, 'an unusable shared record asks the provider nothing instead of flapping');
  assert.equal(hostAccountUsageBackoff(home), null);
  // Restored, the probe asks again normally.
  rmSync(join(dir, 'check.json'), { recursive: true });
  const usage = provider(usageAnswer(13));
  assert.equal((await localRegistry(policy, usage.fetch, t0 + 301_000)).a.state, 'available');
  assert.equal(usage.seen.calls, 1);
});

test('unit:v3-account-probe — a login never seen on this host makes one first read and then reuses it', async t => {
  const { home, dir, policy } = await fixture(t);
  const t0 = Date.now();
  // No record directory exists yet for this login on the host: it is a first read, not an unusable record.
  rmSync(dir, { recursive: true, force: true });
  login(home);
  const usage = provider(usageAnswer(9));
  const first = await localRegistry(policy, usage.fetch, t0);
  assert.equal(usage.seen.calls, 1, 'a fresh login sends exactly one usage read');
  assert.equal(first.a.state, 'available');
  const second = await localRegistry(policy, usage.fetch, t0 + 60_000);
  assert.equal(second.a.state, 'available');
  assert.equal(usage.seen.calls, 1, 'the first observation is reused without another request');
  assert.equal(hostAccountUsage(home)!.at, iso(t0), 'a cached read keeps the source observation time');
});
