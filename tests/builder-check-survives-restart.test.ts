import { test, type TestContext } from 'node:test';
import assert from 'node:assert/strict';
import { withDatabase } from './helpers/postgres.js';
import { Engine } from '../src/engine.js';
import { server } from '../src/server.js';
import { listen } from './helpers/http-server.js';
import { lifecycle } from './helpers/work-lifecycle.js';
import { until } from './helpers/until.js';
import { api as request } from './helpers/api.js';
import type { Store } from '../src/store.js';
import type { Work } from '../src/model.js';

// GY-5811: a Builder check is a stored record, so a control-plane restart keeps each queued check in its place
// and the item's status shows one record per check: when it was requested, started and ended, where it ran and its outcome.

const operator = { id: 'operator', role: 'admin' as const, sessionKind: 'human' as const };
const builders = [{ id: 'builder-a', role: 'worker' as const, token: 'builder-a-test-token' }, { id: 'builder-b', role: 'worker' as const, token: 'builder-b-test-token' }];
const loop = { id: 'loop', role: 'coordinator' as const, token: 'loop-test-token' };
const principals = [operator, ...builders, loop];
const heads = ['a'.repeat(40), 'b'.repeat(40)];

async function fixture(t: TestContext) {
  const store = await withDatabase('builder-check-survives-restart'); await store.init(); t.after(() => store.close());
  const items: Work[] = [];
  const first = new Engine(store, 600, 'owner/project'); first.principals = principals;
  for (const [index, builder] of builders.entries())
    items.push(await lifecycle(first, operator, { type: 'chore', title: `Check ${index}`, criteria: [{ id: 'AC-1', text: 'Fixture', proofs: ['integration:fixture', 'e2e:fixture'] }] },
      { claim: builder, workspace: { host: 'build-host' } }));
  // One control-plane process: its own engine and HTTP server over the same database, as a deploy starts it.
  let plane = await start(store, t);
  const api = async (path: string, body?: unknown, token = loop.token) => {
    const result = await request(plane.url, token, path, { body });
    if (result.status >= 300) throw new Error(`${result.status}: ${JSON.stringify(result.body)}`);
    return result.body;
  };
  /** A Builder's `check trial`: resent, as the CLI resends it, while the control plane restarts. */
  const check = (index: number) => {
    const ask = (): Promise<any> => api(`work/${items[index]!.id}/worker-verification`, { mode: 'trial', head: heads[index], epoch: items[index]!.epoch }, builders[index]!.token)
      .catch(error => String(error).includes('fetch failed') ? until(() => plane.up, 'plane back', 10_000, 20).then(ask) : Promise.reject(error));
    return ask();
  };
  const restart = async () => { await plane.close(); plane = await start(store, t); };
  return { store, items, api, check, restart };
}

async function start(store: Store, t: TestContext) {
  const engine = new Engine(store, 600, 'owner/project'); engine.principals = principals;
  const plane = { ...await listen(server(engine, [...builders, loop])), up: true };
  const close = plane.close;
  plane.close = async () => { plane.up = false; await close(); };
  t.after(() => plane.up ? plane.close() : undefined);
  return plane;
}

const result = (head: string, passed: boolean) => ({ head, host: 'build-1', passed, failures: passed ? [] : ['tests/fixture.test.ts'], output: passed ? 'all passed' : 'one failed' });

test('unit:tests/builder-check-survives-restart.test.ts — a queued check keeps its place across a control-plane restart', async t => {
  const f = await fixture(t);
  // Empty state: an item with no checks yet reports an empty builderChecks list.
  assert.deepEqual((await f.api(`work/${f.items[0]!.key}`, undefined, builders[0]!.token)).builderChecks, []);
  const waiting = [f.check(0)];
  await until(async () => (await f.api('status')).workerVerifications.length === 1, 'first check queued', 5_000, 20);
  waiting.push(f.check(1));
  await until(async () => (await f.api('status')).workerVerifications.length === 2, 'second check queued', 5_000, 20);
  await f.restart();
  // The very first status read after a restart already shows both adopted checks in order.
  assert.deepEqual((await f.api('status')).workerVerifications.map((entry: any) => entry.key), f.items.map(item => item.key));
  // The loop's restart of its own runs leaves queued checks where they were.
  assert.deepEqual(await f.api('worker-verifications/restart', { host: 'build-host' }), { requeued: 0 });
  const taken = await f.api('worker-verifications/take', { host: 'build-host' });
  assert.deepEqual(taken.map((job: any) => job.work.key), f.items.map(item => item.key), 'each check keeps its place');
  // Each Builder's resent request joined its check: neither runs twice.
  await until(async () => (await f.store.pool.query(`SELECT count(*)::int AS n FROM worker_checks`)).rows[0].n === 2, 'one record each', 2_000, 20);
  assert.deepEqual(await f.api('worker-verifications/take', { host: 'build-host' }), []);
  await f.api('worker-verifications/finish', { id: taken[0].id, result: result(heads[0]!, true) });
  await f.api('worker-verifications/finish', { id: taken[1].id, result: result(heads[1]!, false) });
  assert.deepEqual(await Promise.all(waiting), [result(heads[0]!, true), result(heads[1]!, false)]);
});

test('unit:tests/builder-check-survives-restart.test.ts — a running check that fails across a restart before the Builder reconnects still returns its real fail verdict', async t => {
  const f = await fixture(t);
  // Start without auto-retry so we control when the Builder reconnects after the restart.
  const firstRequest = f.api(`work/${f.items[0]!.id}/worker-verification`, { mode: 'trial', head: heads[0], epoch: f.items[0]!.epoch }, builders[0]!.token).catch(() => null);
  await until(async () => (await f.api('status')).workerVerifications.length === 1, 'check queued', 5_000, 20);
  const [running] = await f.api('worker-verifications/take', { host: 'build-host' });
  await f.api('worker-verifications/progress', { id: running.id, host: 'build-1' });
  await f.restart();
  await firstRequest;
  // An unknown id is refused on the new plane; the adopted running check accepts its real fail verdict.
  await assert.rejects(f.api('worker-verifications/finish', { id: '00000000-0000-4000-8000-000000000000', result: result(heads[0]!, false) }), /409/);
  await f.api('worker-verifications/finish', { id: running.id, result: result(heads[0]!, false) });
  // The Builder's resent request arrives after finish and receives the real fail verdict without running again.
  const verdict = await f.api(`work/${f.items[0]!.id}/worker-verification`, { mode: 'trial', head: heads[0], epoch: f.items[0]!.epoch }, builders[0]!.token);
  assert.deepEqual(verdict, result(heads[0]!, false));
  assert.deepEqual(await f.api('worker-verifications/take', { host: 'build-host' }), []);
  const status = await f.api(`work/${f.items[0]!.key}`, undefined, builders[0]!.token);
  assert.equal(status.builderChecks.length, 1);
  assert.equal(status.builderChecks[0].outcome, 'fail');
  assert.equal(status.builderChecks[0].host, 'build-1');
  assert.ok(status.builderChecks[0].started && status.builderChecks[0].ended);
});

test('unit:tests/builder-check-survives-restart.test.ts — a loop restart puts its running check back in its place; each check leaves one record on the item status', async t => {
  const f = await fixture(t);
  const first = f.check(0);
  await until(async () => (await f.api('status')).workerVerifications.length === 1, 'first queued', 5_000, 20);
  const [running] = await f.api('worker-verifications/take', { host: 'build-host' });
  await f.api('worker-verifications/progress', { id: running.id, host: 'build-1' });
  const second = f.check(1).catch(error => error);
  await until(async () => (await f.api('status')).workerVerifications.length === 2, 'second queued', 5_000, 20);
  // The loop restarts: its running check goes back ahead of the one queued after it.
  assert.deepEqual(await f.api('worker-verifications/restart', { host: 'build-host' }), { requeued: 1 });
  await f.restart();
  const taken = await f.api('worker-verifications/take', { host: 'build-host' });
  assert.deepEqual(taken.map((job: any) => job.id), [running.id, (taken[1] as any).id]);
  assert.equal(taken[1].work.key, f.items[1]!.key);
  await f.api('worker-verifications/progress', { id: running.id, host: 'build-2' });
  await f.api('worker-verifications/finish', { id: running.id, result: { ...result(heads[0]!, true), host: 'build-2' } });
  await f.api('worker-verifications/progress', { id: taken[1].id, host: 'build-1' });
  await f.api('worker-verifications/finish', { id: taken[1].id, error: 'Build machine refused the check' });
  assert.equal((await first).passed, true);
  assert.match(String(await second), /Build machine refused the check/);

  const status = await f.api(`work/${f.items[0]!.key}`, undefined, builders[0]!.token);
  assert.equal(status.builderChecks.length, 1, 'one record per check');
  const [record] = status.builderChecks;
  assert.deepEqual(Object.keys(record).sort(), ['ended', 'head', 'host', 'mode', 'outcome', 'requested', 'started'].sort());
  assert.equal(record.mode, 'trial'); assert.equal(record.head, heads[0]); assert.equal(record.host, 'build-2'); assert.equal(record.outcome, 'pass');
  assert.ok(Date.parse(record.requested) <= Date.parse(record.started) && Date.parse(record.started) <= Date.parse(record.ended), JSON.stringify(record));
  const [failed] = (await f.api(`work/${f.items[1]!.key}`, undefined, builders[1]!.token)).builderChecks;
  assert.equal(failed.outcome, 'error'); assert.equal(failed.error, 'Build machine refused the check'); assert.equal(failed.host, 'build-1');
  assert.ok(failed.started && failed.ended, JSON.stringify(failed));
});
