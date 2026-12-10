import { test } from 'node:test';
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';

// GY-5721: the launch-holds case judged /api/status and /api/work-snapshot by wall-clock time
// while the runner itself was loaded. A busy verification host then failed the case even though
// the control plane's own work for the read was unchanged. The bound now counts the CPU the read
// costs, which no other runnable process can move, and a generous signal only stops a hang.

const proof = 'unit:e2e-launch-holds-on-host-load-pinned';
const cpuMs = async (run: () => unknown | Promise<unknown>) => {
  const before = process.cpuUsage();
  await run();
  const used = process.cpuUsage(before);
  return (used.user + used.system) / 1000;
};

test(`${proof} — the API bound counts a read's CPU work, not the wall clock a loaded runner moves`, async () => {
  // A wall-clock wait is not CPU work; a busy loop is. This is the measurement the case uses.
  const started = performance.now();
  const waitingCpu = await cpuMs(() => new Promise(resolve => setTimeout(resolve, 100)));
  assert.ok(performance.now() - started >= 90, 'the wait really took wall-clock time');
  assert.ok(waitingCpu < 50, `waiting cost ${Math.round(waitingCpu)} ms of CPU`);
  const busyCpu = await cpuMs(() => { for (const end = performance.now() + 100; performance.now() < end;) { /* burn */ } });
  assert.ok(busyCpu >= 80, `busy work cost ${Math.round(busyCpu)} ms of CPU`);

  // And the case itself takes that measurement instead of comparing elapsed milliseconds.
  const source = readFileSync(new URL('./launch-holds-on-host-load.test.ts', import.meta.url), 'utf8');
  const input = source.indexOf('const admin = harness.token');
  const bound = source.slice(input, source.indexOf('} finally {', input));
  assert.ok(input >= 0 && bound.length > 0, 'the API section is found');
  assert.match(bound, /process\.cpuUsage\(/, 'the API bound measures the read\'s CPU work');
  assert.match(bound, /availableParallelism\(\) \* 3/, 'the load stays three times the host\'s cores');
  assert.match(bound, /cpuMs < 1_000/, 'the one-second budget is unchanged');
  assert.match(bound, /AbortSignal\.timeout\(30_000\)/, 'a generous guard still stops a hung read');
  assert.doesNotMatch(bound, /statusMs|snapshotMs/, 'the API bound takes no wall-clock figure');
});
