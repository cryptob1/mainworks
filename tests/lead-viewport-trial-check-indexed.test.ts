import { test } from 'node:test';
import assert from 'node:assert/strict';
import { readFile } from 'node:fs/promises';
import type pg from 'pg';
import { Engine } from '../src/engine.js';
import type { Principal } from '../src/model.js';
import { withDatabase, planAsRows } from './helpers/postgres.js';
import { lifecycle } from './helpers/work-lifecycle.js';
import { passTrialCheck } from './helpers/builder-check.js';
import { explainAnalyzeBuffers } from './helpers/query-plan.js';

// The Lead viewport fixture (tests/helpers/lead-viewport-server.ts) delivers 4,000 items through
// mergeDelivered, and each delivery keeps a Builder trial check through passTrialCheck. The old
// `WHERE id::text = $1 OR document->>'key' = $1` could not use an index, so every call read the
// whole work_items table (detoasting each document for its key): quadratic fixture build time,
// the repeated cost behind the 11.4 min case. Fixture size, lifecycle commands and checks are unchanged;
// only the helper's ref lookup goes through work_index, as the plane's own reads do.
const owner: Principal = { id: 'owner', role: 'admin', sessionKind: 'human' };

test('unit:lead-viewport-trial-check-indexed — passTrialCheck finds one item by id or key without scanning work_items', { timeout: 120_000 }, async () => {
  const source = await readFile(new URL('./helpers/builder-check.ts', import.meta.url), 'utf8');
  assert.doesNotMatch(source, /id::text = \$1 OR/);
  assert.match(source, /FROM work_index WHERE/);

  const store = await withDatabase('trial-check-indexed');
  await store.init();
  try {
    const engine = new Engine(store, 120, 'owner/project');
    engine.gitRunner = null;
    const items = [];
    for (let n = 0; n < 40; n++) {
      items.push(await lifecycle(engine, owner, { type: 'chore', title: `Indexed check ${n + 1}`, criteria: [{ id: 'AC-1', text: 'Fixture delivery', proofs: ['e2e:fixture'] }] }));
    }
    const byId = items[7]!, byKey = items[23]!;
    await passTrialCheck(engine, byId.id, 'c'.repeat(40));
    await passTrialCheck(engine, byKey.key, 'd'.repeat(40));
    assert.equal((await store.workItem(byId.id))!.passedTrialCheck?.head, 'c'.repeat(40));
    assert.equal((await store.workItem(byKey.id))!.passedTrialCheck?.head, 'd'.repeat(40));
    // Only the named items changed.
    const marked = await store.pool.query(`SELECT count(*)::int AS n FROM work_items WHERE document ? 'passedTrialCheck'`);
    assert.equal(marked.rows[0].n, 2);

    // Plan as on the fixture's 4,030-item ledger and read the rows each lookup touches.
    const pool = store.pool as unknown as pg.Client;
    await store.pool.query('ANALYZE work_items; ANALYZE work_index');
    await planAsRows(pool, 'work_items', 4030);
    await planAsRows(pool, 'work_index', 4030);
    const check = JSON.stringify({ head: 'e'.repeat(40), host: 'test', at: new Date().toISOString() });
    const current = {
      id: await explainAnalyzeBuffers(pool, `UPDATE work_items SET document = jsonb_set(document, '{passedTrialCheck}', $2::jsonb) WHERE id = (SELECT id FROM work_index WHERE id = $1::uuid)`, [byId.id, check]),
      key: await explainAnalyzeBuffers(pool, `UPDATE work_items SET document = jsonb_set(document, '{passedTrialCheck}', $2::jsonb) WHERE id = (SELECT id FROM work_index WHERE key = $1)`, [byKey.key, check]),
    };
    const previous = await explainAnalyzeBuffers(pool, `UPDATE work_items SET document = jsonb_set(document, '{passedTrialCheck}', $2::jsonb) WHERE id::text = $1 OR document->>'key' = $1`, [byKey.key, check]);
    for (const [ref, plan] of Object.entries(current)) {
      assert.ok(plan.rowsScanned('work_items') <= 1, `${ref}: ${plan.summary}`);
      assert.ok(!plan.seqScans.includes('work_items'), `${ref}: ${plan.summary}`);
      assert.ok(plan.rowsScanned('work_index') <= 1, `${ref}: ${plan.summary}`);
    }
    // The old match read every item, so 4,000 deliveries read the table 4,000 times.
    assert.ok(previous.rowsScanned('work_items') >= items.length, previous.summary);
  } finally { await store.close(); }
});
