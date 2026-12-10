import { test } from 'node:test';
import assert from 'node:assert/strict';
import { spawn } from 'node:child_process';
import { writeFile } from 'node:fs/promises';
import { join } from 'node:path';
import { fileURLToPath, pathToFileURL } from 'node:url';
import { temporaryDirectory } from './helpers/temp-dirs.js';
import { refreshed } from '../src/server/status-refresh.js';

const root = fileURLToPath(new URL('..', import.meta.url));

/**
 * GY-5716: e2e:status-answered-from-memory failed on main with 'round 0 tab 4: 123 ms' and 'round 0 tab 2:
 * 113 ms' against 'every status answer takes under 100 ms'. The answers were the refresher's memory; the
 * harness delivers them late, because its client and server share one process on a host the suite shares with
 * every other run (a no-op loopback server answers fifteen concurrent reads in 66-100 ms there). The case now
 * times the answer at the server, so this seam delivers every answer 150 ms late and the case must still pass.
 * The base tip measures the client's round trip, so the same seam fails it with its own assertion.
 */
const lateDelivery = `
const realFetch = globalThis.fetch;
globalThis.fetch = async (input, init) => {
  const response = await realFetch(input, init);
  // The server has answered and flushed; the harness hands the response over 150 ms later, as an overloaded host does.
  if (String(input).includes('/api/')) await new Promise(resolve => setTimeout(resolve, 150));
  return response;
};
`;

test('unit:e2e-status-answered-from-memory-pinned — the case passes when the host delivers every in-memory answer 150 ms late, where the base tip fails its client round-trip bound', { timeout: 600_000 }, async () => {
  const dir = await temporaryDirectory('status-memory-pinned');
  const seam = join(dir, 'late-delivery.mjs');
  await writeFile(seam, lateDelivery, 'utf8');
  const env = Object.fromEntries(Object.entries(process.env).filter(([name]) => name !== 'NODE_TEST_CONTEXT'));
  const result = await new Promise<{ code: number | null; output: string }>(resolve => {
    const child = spawn(process.execPath, ['--import', 'tsx', '--import', pathToFileURL(seam).href, '--test', 'tests/status-answered-from-memory.test.ts'],
      { cwd: root, env, stdio: ['ignore', 'pipe', 'pipe'], timeout: 420_000 });
    const chunks: string[] = [];
    child.stdout.on('data', chunk => chunks.push(String(chunk)));
    child.stderr.on('data', chunk => chunks.push(String(chunk)));
    child.on('close', code => resolve({ code, output: chunks.join('') }));
  });
  assert.equal(result.code, 0, `the case failed when the host delivered its answers late:\n${result.output.slice(-3000)}`);
  assert.match(result.output, /✔ e2e:status-answered-from-memory — five tabs/, 'the case ran and passed');
});

test('unit:e2e-status-answered-from-memory-pinned — a read right after a slow computation answers the result it has instead of waiting for the next one', async () => {
  const realNow = Date.now;
  let now = Date.now();
  Date.now = () => now;
  let release!: () => void;
  const slow = new Promise<void>(resolve => { release = resolve; });
  let computes = 0;
  // The second computation is still running when the next read arrives, as a status read over a loaded host is.
  const compute = async () => { const count = ++computes; if (count === 1) now += 12_000; else await slow; return count; };
  const key = {};
  const read = refreshed(key, compute, now);
  try {
    const first = await read;
    assert.equal(first.value, 1);
    // The refresher's own timer fires at once after a computation that overran its 5 s cadence, starting the next one.
    await new Promise(resolve => setTimeout(resolve, 25));
    assert.equal(computes, 2);
    const second = await Promise.race([refreshed(key, compute, now), new Promise(resolve => setTimeout(() => resolve(null), 100))]);
    assert.ok(second, 'the read answers from memory instead of waiting for the next computation');
    assert.equal((second as { value: number }).value, 1);
    assert.equal((second as { at: number }).at, first.at, 'the answer is as old as when its computation finished');
  } finally {
    Date.now = realNow;
    release();
  }
});
