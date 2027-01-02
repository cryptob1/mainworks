import { test } from 'node:test';
import assert from 'node:assert/strict';
import { randomUUID } from 'node:crypto';
import type { PoolClient } from 'pg';
import { databaseUrl as createDatabaseUrl } from './helpers/postgres.js';
import { main } from '../src/server/main.js';
import { Engine } from '../src/engine.js';
import { Store } from '../src/store.js';
import { workFixture } from './helpers/work-fixture.js';

/**
 * GY-5346: after a deploy, compactLedger (49.5 s) and vacuumEvents (11.9 s) ran as steps of the
 * reconciliation tick, so no tick finished for a minute and the dashboard showed 'Reconnecting...'.
 * Here the real server starts on an expired backlog whose deletes cost 3 ms a row, so its compaction
 * round takes many seconds; reconciliation must keep ticking while that round is still running.
 */
test('integration:compaction-off-reconciliation-tick — reconciliation keeps ticking while the server compacts a multi-second backlog', { timeout: 180_000 }, async t => {
  process.env.DATABASE_URL = await createDatabaseUrl('compaction-off-tick');
  process.env.MAINWORKS_PRINCIPALS = JSON.stringify([{ id: 'admin', role: 'admin', token: 'a'.repeat(32) }]);
  process.env.PORT = '0';
  process.env.HOST = '127.0.0.1';
  process.env.GITHUB_CI_APP_IDS = '15368';

  const store = new Store(process.env.DATABASE_URL);
  let gate: PoolClient | null = null;
  let instance: Awaited<ReturnType<typeof main>> | null = null;
  const releaseGate = async () => {
    const client = gate;
    if (!client) return;
    gate = null;
    try { await client.query('SELECT pg_advisory_unlock(5346, 1)').catch(() => {}); }
    finally { client.release(); }
  };
  t.after(async () => {
    await releaseGate();
    try { await instance?.close(); }
    finally { await store.close(); }
  });
  await store.init();
  for (let i = 0; i < 25; i++) {
    const id = randomUUID();
    const doc = workFixture({ id, key: `GY-CT${i}` });
    await store.pool.query('INSERT INTO work_items(id, document) VALUES($1,$2)', [id, JSON.stringify(doc)]);
    await store.pool.query(`INSERT INTO events(work_id, actor, kind, payload, created_at) VALUES($1,'fixture','create',$2, now() - interval '30 days')`, [id, JSON.stringify({ work: doc })]);
    await store.pool.query(`INSERT INTO events(work_id, actor, kind, payload, created_at)
      SELECT $1, 'fixture', 'github.observed', jsonb_build_object('work', jsonb_set($2::jsonb, '{revision}', to_jsonb(g + 1))), now() - interval '20 days' + g * interval '1 second'
      FROM generate_series(1, 100) g`, [id, JSON.stringify(doc)]);
    await store.pool.query(`INSERT INTO events(work_id, actor, kind, payload) VALUES($1,'fixture','github.observed',$2)`, [id, JSON.stringify({ work: { ...doc, revision: 200 } })]);
  }
  // Hold an advisory lock so deletes pace at 15 ms/row (375 ms per 25-row chunk, well under the
  // 4.5 s statement timeout) while we wait for reconciliation ticks, then run at full speed.
  gate = await store.pool.connect();
  await gate.query('SELECT pg_advisory_lock(5346, 1)');
  await store.pool.query(`CREATE FUNCTION slow_events_delete() RETURNS trigger LANGUAGE plpgsql AS $$
    BEGIN
      IF NOT pg_try_advisory_lock_shared(5346, 1) THEN PERFORM pg_sleep(0.015);
      ELSE PERFORM pg_advisory_unlock_shared(5346, 1); END IF;
      RETURN OLD;
    END $$;
    CREATE TRIGGER slow_events_delete BEFORE DELETE ON events FOR EACH ROW EXECUTE FUNCTION slow_events_delete();`);

  // Count the tick's reconcile passes; the real reconcile still runs.
  let reconciles = 0;
  const reconcile = Engine.prototype.reconcile;
  Engine.prototype.reconcile = function (this: Engine, ...args: Parameters<typeof reconcile>) { reconciles++; return reconcile.apply(this, args); };
  t.after(() => { Engine.prototype.reconcile = reconcile; });

  instance = await main({ port: 0 });

  // Wait until the round is deleting rows.
  const deleting = async () => Number((await store.pool.query(`SELECT count(*) FROM pg_stat_activity WHERE datname = current_database() AND state = 'active' AND query ILIKE '%DELETE FROM events%' AND pid <> pg_backend_pid()`)).rows[0].count) > 0;
  const started = Date.now();
  while (!(await deleting())) {
    assert.ok(Date.now() - started < 60_000, 'the server started a compaction round');
    await new Promise(resolve => setTimeout(resolve, 100));
  }
  const atStart = reconciles;
  const waitTicks = Date.now();
  while (reconciles - atStart < 2) {
    assert.ok(Date.now() - waitTicks < 60_000, `reconciliation ran ${reconciles - atStart} times while compaction ran; it must not wait for the round`);
    await new Promise(resolve => setTimeout(resolve, 100));
  }
  // The round is still deleting after those ticks, so every tick counted ran during it.
  const after = Date.now();
  while (!(await deleting())) {
    assert.ok(Date.now() - after < 15_000, 'the compaction round was still running after the reconciliation ticks');
    await new Promise(resolve => setTimeout(resolve, 50));
  }
  await releaseGate();
  const countRemaining = async () => Number((await store.pool.query(`SELECT count(*) FROM events WHERE kind = 'github.observed' AND created_at < now() - interval '7 days'`)).rows[0].count);
  const finish = Date.now();
  let remaining = await countRemaining();
  while (remaining >= 2_500) {
    assert.ok(Date.now() - finish < 30_000, `the round removed expired rows (${remaining} of 2,500 remain)`);
    await new Promise(resolve => setTimeout(resolve, 100));
    remaining = await countRemaining();
  }
  assert.ok(remaining < 2_500, `the round removed expired rows (${remaining} of 2,500 remain)`);
});
