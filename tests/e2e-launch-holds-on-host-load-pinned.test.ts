import { test } from 'node:test';
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';

// GY-5721: the batch gate failed e2e:launch-holds-on-host-load at its last step with "[TimeoutError: The
// operation was aborted due to timeout]". The case starts three times the cores of nice 10, idle-I/O load and
// reads /api/status and /api/work-snapshot under it, each bounded by the wall clock it took, with a 5 s abort.
// That clock is the runner's: the control plane in the case is the test process, and under a CPU quota (the
// gate's build-machine e2e containers run with --cpus, src/host-shim-script.ts) or beside equal-priority work
// it waits for the CPU with the load, whatever its nice. Beside 150 busy shells the same reads took 3940 ms
// and 615 ms for 33 ms and 6 ms of CPU. The case now bounds each read by the CPU it costs, which a wait adds
// nothing to. The one-second budget and the three-times-the-cores load are unchanged, and a 60 s abort only
// stops a hung read.
const source = readFileSync(new URL('./launch-holds-on-host-load.test.ts', import.meta.url), 'utf8');

test('unit:e2e-launch-holds-on-host-load-pinned — the case bounds each API read by the CPU it costs under three times the cores, and no longer by the wall clock its runner takes', () => {
  const start = source.indexOf('const admin = harness.token');
  assert.ok(start > 0, 'the case reads its control plane under the load');
  const bound = source.slice(start, source.indexOf('} finally {', start));
  assert.match(bound, /availableParallelism\(\) \* 3/, 'the load stays three times the cores');
  assert.match(bound, /timed\('status'\)/, '/api/status is read under the load');
  assert.match(bound, /timed\('work-snapshot'\)/, '/api/work-snapshot is read under the load');
  assert.match(bound, /process\.cpuUsage\(before\)/, 'a read is measured by the CPU it costs');
  assert.equal([...bound.matchAll(/\.cpuMs < 1_000/g)].length, 2, '/api/status and /api/work-snapshot are each bounded by one second of CPU work');
  assert.doesNotMatch(bound, /wallMs\s*</, 'no read is bounded by the wall clock its runner takes');
  assert.doesNotMatch(bound, /AbortSignal\.timeout\(5_000\)/, 'a read is not aborted for waiting five seconds');
  assert.match(bound, /AbortSignal\.timeout\(60_000\)/, 'a hung read still fails');
});
