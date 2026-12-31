import { mock, test } from 'node:test';
import assert from 'node:assert/strict';
import { watchShardSilence, type HostReading } from '../src/merge-writer/remote-shards.js';

// GY-4198, event 32853: the printing fixture in tests/silent-remote-shard-reruns-elsewhere.test.ts printed, then slept
// 300ms, then wrote its answers and exited. Exit, SSH close and cleanup under full-suite load add a tail after that with no
// output and no CPU, so the last 300ms plus the tail could pass the 800ms bound: host-a was dropped and the file ran again
// on host-b. The fixture now prints after each sleep and once more after its answers, leaving only the tail. These tests drive
// the real watcher on a fake clock, so each timing is exact: the tail alone is kept, the old gap plus tail is dropped, and a
// genuinely idle shard is still dropped once, promptly, with one line.

const target = 'gy-compute@host-a', silenceMs = 800, pollMs = 200, tailMs = 560;
const idle = { name: target, cores: 8, busy: 0, steal: 0, celsius: null, limit: 90, away: false } as HostReading;
const settle = () => new Promise<void>(resolve => setImmediate(resolve));

/** Run the watcher from 0 to `endAt` ms on a fake clock, with shard output at each of `outputs`. */
async function watch(outputs: readonly number[], endAt: number) {
  mock.timers.enable({ apis: ['setTimeout', 'Date'], now: 0 });
  const lines: string[] = [], seen = { droppedAt: null as number | null };
  const watcher = watchShardSilence(target, 1, silenceMs, pollMs, async () => idle, undefined, undefined, line => lines.push(line));
  watcher.opts.signal.addEventListener('abort', () => { seen.droppedAt ??= Date.now(); }, { once: true });
  try {
    for (let at = 0; at < endAt && seen.droppedAt === null; at += 10) {
      if (outputs.includes(at)) watcher.opts.onStdout(`line at ${at}\n`);
      await settle();
      mock.timers.tick(10);
      await settle();
    }
    return { droppedAt: seen.droppedAt, lines, reason: watcher.reason() };
  } finally { watcher.stop(); mock.timers.reset(); }
}

const every300 = (count: number) => Array.from({ length: count }, (_, index) => index * 300);

test('the printing fixture (progress after each 300ms sleep, a last line after its answers) is kept through a 560ms exit tail', async () => {
  const { droppedAt, lines, reason } = await watch(every300(7), 1_800 + tailMs);
  assert.equal(droppedAt, null, JSON.stringify(lines));
  assert.deepEqual(lines, []);
  assert.equal(reason, null);
});

test('the former fixture shape (300ms silent sleep before its answers, then the same tail) passes the bound and is dropped', async () => {
  // progress 0..5 at 0..1500ms, then 300ms of sleep, the answers and the tail, with no further output.
  const { droppedAt, lines } = await watch(every300(6), 1_500 + 300 + tailMs);
  assert.ok(droppedAt !== null && droppedAt >= 1_500 + silenceMs && droppedAt < 1_500 + 300 + tailMs, `dropped at ${droppedAt}`);
  assert.equal(lines.length, 1, JSON.stringify(lines));
});

test('a genuinely idle shard is dropped once within a poll of the bound, logging one line, without benching a host whose probe passes', async () => {
  const { droppedAt, lines, reason } = await watch([], 3 * silenceMs);
  assert.ok(droppedAt !== null && droppedAt >= silenceMs && droppedAt <= silenceMs + pollMs, `dropped at ${droppedAt}`);
  assert.match(reason ?? '', /shard 1 silent for/);
  assert.equal(lines.length, 1, JSON.stringify(lines));
  assert.match(lines[0]!, /dropped shard 1 on gy-compute@host-a/);
  assert.doesNotMatch(lines[0]!, /benching/);
});
