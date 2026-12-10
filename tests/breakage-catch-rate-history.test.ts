import { test } from 'node:test';
import assert from 'node:assert/strict';
import { execFile } from 'node:child_process';
import { promisify } from 'node:util';
import { fileURLToPath } from 'node:url';
import type { GateRecord } from '../src/batch-gate.js';
import { backfillBreakages, breakageReport } from '../src/breakages.js';
import { scopeOf } from '../src/merge-writer/base-failure-hold.js';

// GY-5662 AC-3: the 12-10 breakages, found by hand before the release check recorded them, judged once over this repository's
// own history by the Builder check's selection. Its own file: the dependency map of two real tests takes minutes on a loaded
// machine, and a test file runs under the merge trial's per-file bound.

test('e2e:breakage-catch-rate — the 12-10 breakages are recorded from this repository\'s history, each with a verdict', { timeout: 280_000 }, async () => {
  const root = fileURLToPath(new URL('..', import.meta.url));
  const run = async (args: string[]) => (await promisify(execFile)('git', ['-C', root, ...args], { maxBuffer: 64 * 1024 * 1024 })).stdout;
  const tip = (await run(['rev-parse', 'HEAD'])).trim();
  const ports = { git: run, files: async (from: string, to: string) => (await run(['diff', '--name-only', from, to])).split('\n').filter(Boolean), testScope: (commit: string, file: string) => scopeOf(run, commit, [file]) };
  // A release-check revert recorded before the first verified commit after the upgrade does not skip the backfill.
  const reverted = { item: 'GY-1', head: tip, mergeSha: tip, before: tip, check: 'e2e:smoke', step: null, tests: [], at: '2026-12-10T17:00:00Z', via: 'release check revert', reached: [] };
  const record: Pick<GateRecord, 'breakages' | 'verifiedAt' | 'breakagesBackfilled'> = { verifiedAt: new Date().toISOString(), breakages: [reverted] };
  await backfillBreakages(ports, record, tip);
  assert.equal(record.breakagesBackfilled, true);
  assert.deepEqual(record.breakages![0], reverted, 'the revert\'s record stays');
  const byItem = Object.fromEntries(record.breakages!.map(entry => [entry.item, entry]));
  assert.equal(byItem['GY-5608']?.check, 'e2e:pipeline-gate-known-red');
  assert.equal(byItem['GY-5608']?.mergeSha, 'f1e4f08810f4a97ecbe3fb124ddd8c3011b75f29');
  assert.equal(byItem['GY-5608']?.head, 'd097acbadb907c94401b3273f58511b4c1cdd33c');
  assert.equal(byItem['GY-5025']?.check, 'e2e:create-work-item');
  assert.deepEqual(byItem['GY-5025']?.tests, ['tests/sre-report-fault.test.ts']);
  assert.equal(byItem['GY-5025']?.mergeSha, 'f4fc852fc7b59ed2fbaf9a652e4df27de63b6fcd');
  const report = breakageReport(record.breakages, Date.parse('2026-12-10T18:00:00Z'))!;
  const verdicts = [...report.caught, ...report.misses];
  for (const key of ['GY-5608', 'GY-5025']) assert.equal(verdicts.filter(line => line.startsWith(`${key} broke `)).length, 1, `the report gives ${key} one verdict`);
  assert.match(verdicts.find(line => line.startsWith('GY-5608'))!, /^GY-5608 broke e2e:pipeline-gate-known-red at step 1: (caught, its test reaches .+|missed, its test reaches no file GY-5608 changed)$/);
  assert.match(verdicts.find(line => line.startsWith('GY-5025'))!, /^GY-5025 broke e2e:create-work-item at step 61 \(sre-report-fault\): (caught, its test reaches .+|missed, its test reaches no file GY-5025 changed)$/);
  // Once judged, the backfill does not run again: a backfilled record later replaced stays replaced.
  record.breakages = [reverted];
  await backfillBreakages(ports, record, tip);
  assert.deepEqual(record.breakages, [reverted]);
});
