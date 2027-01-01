import { test } from 'node:test';
import assert from 'node:assert/strict';
import { openTestStore, useTestStore, type TestStoreDbContext } from './helpers/test-store-db.js';
import type { Principal } from '../src/model.js';

const admin: Principal = { id: 'db-fixture-admin', role: 'admin', sessionKind: 'human' };
let context!: TestStoreDbContext;

useTestStore('test-store-db', { principals: [admin], repository: 'owner/db-fixture' }, ctx => {
  context = ctx;
});

test('integration:test-store-db — useTestStore initializes real DB store and engine without HTTP context', async () => {
  assert.ok(context.store);
  assert.ok(context.engine);
  assert.equal('http' in context, false, 'DB-only context exposes no fake http handle');
  assert.equal('url' in context, false, 'DB-only context exposes no fake url');
  assert.deepEqual(context.engine.principals, [admin]);
  assert.equal(Object.hasOwn(context.engine, 'execute'), true, 'checkedSubmissions is wired by default');
  assert.deepEqual(await context.store.list(), []);
  const row = await context.store.pool.query('SELECT 1 AS ok');
  assert.equal(row.rows[0].ok, 1);
});

test('integration:test-store-db — openTestStore supports builderCheck required and closes the pool on cleanup', async () => {
  const opened = await openTestStore('test-store-db-open', { principals: [admin], builderCheck: 'required' });
  try {
    assert.deepEqual(opened.engine.principals, [admin]);
    assert.equal(Object.hasOwn(opened.engine, 'execute'), false, 'builderCheck required leaves execute unwrapped');
    assert.equal(opened.store.pool.ended, false);
    const row = await opened.store.pool.query('SELECT 1 AS ok');
    assert.equal(row.rows[0].ok, 1);
  } finally {
    await opened.close();
  }
  assert.equal(opened.store.pool.ended, true, 'close() ends the database pool');
});
