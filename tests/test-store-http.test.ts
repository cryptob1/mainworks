import { test } from 'node:test';
import assert from 'node:assert/strict';
import { fileURLToPath } from 'node:url';
import { useTestStore } from './helpers/test-store.js';
import type { Principal } from '../src/model.js';
import type { Store } from '../src/store.js';
import type { Engine } from '../src/engine.js';
import { dependencyMap, selectAffected, listTestFiles } from '../scripts/ci-tests.mjs';
import { readFileSync } from 'node:fs';
import { join } from 'node:path';

const root = fileURLToPath(new URL('../', import.meta.url));
const token = 'h'.repeat(32);
const admin: Principal = { id: 'http-fixture-admin', role: 'admin', sessionKind: 'human' };
let store: Store, engine: Engine, url: string;
let emptyUrl: string;

useTestStore('test-store-http', { principals: [admin], credentials: [{ ...admin, token }] }, ctx => {
  ({ store, engine, url } = ctx);
});

useTestStore('test-store-http-empty-creds', { credentials: [] }, ctx => {
  emptyUrl = ctx.url;
});

test('integration:test-store-http — useTestStore serves real HTTP requests over the shared DB lifecycle', async () => {
  assert.ok(url.startsWith('http://127.0.0.1:'));
  assert.deepEqual(engine.principals, [admin]);
  assert.deepEqual(await store.list(), []);

  const response = await fetch(`${url}/api/work-snapshot?view=full&cursor=0&pageSize=10`, {
    headers: { Authorization: `Bearer ${token}` },
  });
  assert.equal(response.status, 200);
  const body = await response.json() as { work: unknown[] };
  assert.deepEqual(body.work, []);

  // credentials: [] still binds a live HTTP server that enforces authentication.
  assert.ok(emptyUrl.startsWith('http://127.0.0.1:'));
  const unauth = await fetch(`${emptyUrl}/api/work-snapshot`, {
    headers: { Authorization: `Bearer ${'0'.repeat(32)}` },
  });
  assert.equal(unauth.status, 401);
});

test('unit:test-store-http — DB-only callers drop out of HTTP route selection while HTTP callers stay selected', () => {
  const subset = [
    'tests/test-store-db.test.ts',
    'tests/test-store-http.test.ts',
    'tests/lease-lifecycle.test.ts',
    'tests/lease-lapse.test.ts',
    'tests/action-queue.test.ts',
    'tests/map-architecture-cached.test.ts',
  ];
  const map = dependencyMap(root, subset);
  const picked = selectAffected(
    ['src/server/routes/architecture-overlays.ts', 'tests/map-architecture-cached.test.ts'],
    map,
    subset,
  ).files;
  assert.equal(picked.includes('tests/test-store-db.test.ts'), false, 'DB-only fixture test is not selected by route edits');
  assert.equal(picked.includes('tests/lease-lifecycle.test.ts'), false, 'migrated DB-only caller is not selected by route edits');
  assert.equal(picked.includes('tests/lease-lapse.test.ts'), false, 'migrated DB-only caller is not selected by route edits');
  assert.equal(picked.includes('tests/test-store-http.test.ts'), true, 'HTTP fixture test remains selected');
  assert.equal(picked.includes('tests/action-queue.test.ts'), true, 'credentialed HTTP caller remains selected');
  assert.equal(picked.includes('tests/map-architecture-cached.test.ts'), true, 'changed test itself remains selected');
});

test('unit:test-store-http — full-tree selection for a route + map-architecture-cached change drops the migrated DB-only callers and keeps every HTTP caller', () => {
  const changed = ['src/server/routes/architecture-overlays.ts', 'tests/map-architecture-cached.test.ts'];
  const fixture = 'tests/helpers/test-store-db.ts';
  const tests = listTestFiles(root);
  const map = dependencyMap(root, tests);
  const picked = new Set(selectAffected(changed, map, tests).files);
  // The changed test itself and the route/HTTP surface stay selected.
  assert.equal(picked.has('tests/map-architecture-cached.test.ts'), true, 'changed test remains selected');
  assert.equal(picked.has('tests/test-store-http.test.ts'), true, 'HTTP fixture test remains selected');
  assert.equal(picked.has('tests/test-store-db.test.ts'), false, 'DB-only fixture test stays out of route selection');
  assert.equal(picked.has('tests/architecture-overlays.test.ts'), true, 'route tests remain selected');
  assert.equal(picked.has('tests/action-queue.test.ts'), true, 'credentialed HTTP caller remains selected');
  // Every caller migrated to the DB-only fixture (no credentials, no serverOptions, literal options)
  // that stays selected must reach the changed route through imports that do not pass through the
  // DB-only fixture, or be picked through a non-import channel (a data reader or the changed test).
  const migrated = tests.filter(file => readFileSync(join(root, file), 'utf8').includes("from './helpers/test-store-db.js'")
    && !file.endsWith('test-store-db.test.ts'));
  assert.ok(migrated.length >= 125, `expected the mass migration to be present, found ${migrated.length}`);
  // Transitive importers of the route, once skipping the fixture's own importers (the migrated tests).
  // `reverse` and `listers` are built lazily by the walker and typed loosely upstream.
  const graph = map as unknown as { reverse?: Map<string, string[]>; listers?: Map<string, string[]>; readers?: Map<string, string[]> };
  const reachAvoiding = (skip: string | null) => {
    const seen = new Set([changed[0]]), queue = [changed[0]];
    while (queue.length) {
      for (const importer of graph.reverse?.get(queue.pop()!) ?? []) {
        if (importer === skip || seen.has(importer)) continue;
        seen.add(importer); queue.push(importer);
      }
    }
    return seen;
  };
  const noFixturePath = reachAvoiding(fixture);
  const readers = new Set([...(graph.readers?.get(changed[0]) ?? []), ...(graph.readers?.get(changed[1]) ?? [])]);
  const leaking = migrated.filter(file => picked.has(file)
    && !noFixturePath.has(file) && !readers.has(file) && file !== changed[1]
    && ![...(graph.listers?.get(changed[0]) ?? [])].includes(file));
  assert.deepEqual(leaking, [], `migrated DB-only callers selected only through the fixture: ${leaking.join(', ')}`);
  // The reduction is real: strictly more migrated callers drop out of the selection than stay.
  const dropped = migrated.filter(file => !picked.has(file));
  assert.ok(dropped.length > migrated.length - dropped.length,
    `expected the route edit to leave most migrated DB-only callers unselected, ${dropped.length} dropped of ${migrated.length}`);
});
