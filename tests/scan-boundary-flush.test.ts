import { test } from 'node:test';
import assert from 'node:assert/strict';
import { withDatabase } from './helpers/postgres.js';
import { flushedSeqScans, rawSeqScans } from './helpers/scan-stats.js';

// Proof for the boundary flush used by the 4,000-row lead-viewport regression: a scan run just
// before a boundary is counted before it, never in the next phase even when stats would arrive
// late, and a deliberate scan inside a measured phase is still counted on either pool.

test('unit:scan-boundary-flush attributes scans to the right phase on main and lease pools', async () => {
  const store = await withDatabase('scan-boundary-flush');
  try {
    await store.pool.query('CREATE TABLE scan_probe(n int); INSERT INTO scan_probe SELECT generate_series(1, 200)');
    const pools = [store.pool, store.leasePool, store.reportPool];
    const tables = ['scan_probe'];
    const scans = async () => (await flushedSeqScans(store.pool, pools, tables)).scan_probe ?? 0;

    for (const [name, pool] of [['main', store.pool], ['lease', store.leasePool]] as const) {
      // Several backends on the pool, so the scan below runs on one that just ran a statement
      // and still holds its counters pending.
      const warm = await Promise.all([pool.connect(), pool.connect()]);
      try { await Promise.all(warm.map(client => client.query('SELECT 1'))); } finally { for (const client of warm) client.release(); }

      const initial = await scans();
      const client = await pool.connect();
      try { await client.query('SELECT 1'); await client.query('SELECT count(*) FROM scan_probe'); } finally { client.release(); }
      const boundary = await scans();
      assert.equal(boundary - initial, 1, `${name}: the pre-boundary scan is counted before the boundary`);

      // Stats that would otherwise arrive after the flush interval (the 1.1 s reproduction) are
      // already in: nothing more lands after the boundary while the phase does no scan.
      await new Promise(resolve => setTimeout(resolve, 1100));
      assert.equal(((await rawSeqScans(store.pool, tables)).scan_probe ?? 0) - boundary, 0, `${name}: no late stats arrive after the boundary`);
      assert.equal((await scans()) - boundary, 0, `${name}: an empty phase measures zero scans`);

      // A deliberate scan inside a measured phase is still seen, so the zero-scan assertion fails.
      const start = await scans();
      const scanner = await pool.connect();
      try { await scanner.query('SELECT 1'); await scanner.query('SELECT count(*) FROM scan_probe'); } finally { scanner.release(); }
      const delta = (await scans()) - start;
      assert.equal(delta, 1, `${name}: a scan inside the measured phase is counted`);
      assert.throws(() => assert.equal(delta, 0), `${name}: the regression's zero-scan assertion fails on a measured scan`);
    }

    // The flush never leaks clients or grows a pool past what it supplies.
    for (const pool of pools) {
      assert.equal(pool.waitingCount, 0);
      assert.equal(pool.idleCount, pool.totalCount);
    }
    assert.ok(store.leasePool.totalCount <= 4);
  } finally {
    await store.close();
  }
});
