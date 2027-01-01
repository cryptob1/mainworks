import type pg from 'pg';

/**
 * Make every idle backend of `pools` publish its pending table statistics before a boundary sample.
 *
 * Postgres keeps a backend's counters (seq_scan among them) pending and flushes them when the
 * backend goes idle at most once a second, so a scan run just before a boundary can land in the
 * next measured phase, and a scan on a pool the sampler does not use (the lease pool) may not have
 * arrived when the phase is read. `pg_stat_force_next_flush()` flushes the backend's pending stats
 * before it reports ready for the next query, so once each call resolves its counters are visible.
 *
 * Only the clients already idle in each pool are taken (never more than it can supply, so nothing
 * waits on a busy pool or opens past its size), and every taken client is released.
 */
export async function flushBackendStats(pools: pg.Pool[]) {
  for (const pool of pools) {
    const count = pool.idleCount;
    const held = await Promise.allSettled(Array.from({ length: count }, () => pool.connect()));
    const clients = held.flatMap(result => result.status === 'fulfilled' ? [result.value] : []);
    try {
      const failed = held.find(result => result.status === 'rejected');
      if (failed) throw (failed as PromiseRejectedResult).reason;
      await Promise.all(clients.map(client => client.query('SELECT pg_stat_force_next_flush()')));
    } finally {
      for (const client of clients) client.release();
    }
  }
}

/** Sequential scan counts for `tables`, read through `sampler` after every backend of `pools` flushed. */
export async function flushedSeqScans(sampler: pg.Pool, pools: pg.Pool[], tables: string[]) {
  await flushBackendStats(pools);
  return rawSeqScans(sampler, tables);
}

/** Sequential scan counts for `tables` as the statistics system holds them now, without any flush. */
export async function rawSeqScans(sampler: pg.Pool, tables: string[]) {
  const { rows } = await sampler.query('SELECT relname, seq_scan::int AS scans FROM pg_stat_user_tables WHERE relname = ANY($1::text[])', [tables]);
  return Object.fromEntries(rows.map((r: { relname: string; scans: number }) => [r.relname, r.scans])) as Record<string, number>;
}
