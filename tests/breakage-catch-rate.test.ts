import { test } from 'node:test';
import assert from 'node:assert/strict';
import { execFile } from 'node:child_process';
import { promisify } from 'node:util';
import { fileURLToPath } from 'node:url';
import { bootstrapGate, gateRecordPath, readGateRecord, writeGateRecord, type GateRecord } from '../src/batch-gate.js';
import { backfillBreakages, breakageReport } from '../src/breakages.js';
import { masterStatusReport } from '../src/cli/master-status.js';
import { scopeOf } from '../src/merge-writer/base-failure-hold.js';
import { commandCase, cycleUntil, pipelineWorld, repository, worldLoop } from './helpers/pipeline-world.js';

// GY-5662: every main breakage is recorded once with its culprit's head, the failing case and step, and judged by the
// Builder check's selection: caught when the failing step's tests reach a file the culprit changed, missed when not.

const library = 'module.exports = 1;\n', libraryTest = "const value = require('../src/lib.cjs');\nif (value !== 1) process.exit(1);\n";

test('e2e:breakage-catch-rate — release-check reverts and merged Main red or hotfix items record each breakage once; a re-landed culprit\'s record is replaced; lead status shows the catch rate and the misses', { timeout: 400_000 }, async () => {
  const world = await pipelineWorld('breakage-catch-rate', {
    'src/lib.cjs': library, 'tests/lib.test.cjs': libraryTest, 'e2e/cases/lib-core.json': commandCase('lib-core', 'node tests/lib.test.cjs'),
  });
  const gateFile = gateRecordPath(world.checkout), gate = () => readGateRecord(gateFile)!;
  const breakages = () => (gate().breakages ?? []).map(entry => ({ item: entry.item, check: entry.check, step: entry.step, reached: entry.reached, via: entry.via }));
  const done = async (id: string) => (await world.work()).find(item => item.id === id)?.stage === 'done';
  try {
    await writeGateRecord(gateFile, { ...bootstrapGate(repository, world.base), diagnosticsAt: new Date().toISOString() });
    const loop = worldLoop(world, { gate: true });

    // AC-1, AC-2: a landing whose changed file the core case's test imports is reverted, and recorded as caught.
    const changed = await world.submit('Change the library', { 'src/lib.cjs': 'module.exports = 2;\n' });
    await cycleUntil(loop, `the release check reverts ${changed.key}`, () => gate().lastOutcome?.outcome === 'reverted', 150_000);
    assert.match(gate().lastOutcome!.reason!, new RegExp(`^reverted ${changed.key} for failing e2e:lib-core`));
    const changedLedger = (await world.work()).find(item => item.id === changed.id)!.mergeLedger!;
    let record = gate().breakages!;
    assert.equal(record.length, 1, 'the revert records one breakage');
    assert.equal(record[0]!.item, changed.key);
    assert.equal(record[0]!.head, changedLedger.head, 'the record names the culprit\'s head');
    assert.equal(record[0]!.mergeSha, changedLedger.mergeSha);
    assert.equal(record[0]!.check, 'e2e:lib-core');
    assert.equal(record[0]!.step, 'step 1 lib-core');
    assert.deepEqual(record[0]!.tests, ['tests/lib.test.cjs']);
    assert.deepEqual(record[0]!.reached, ['src/lib.cjs'], 'the failing step\'s test imports the file the culprit changed: caught');

    // A landing that breaks smoke through no test file is reverted, and recorded as missed.
    const smoke = await world.submit('Break smoke', { broken: 'yes\n' });
    await cycleUntil(loop, `the release check reverts ${smoke.key}`, () => gate().lastOutcome?.outcome === 'reverted' && gate().lastOutcome!.reason!.startsWith(`reverted ${smoke.key}`), 150_000);
    assert.deepEqual(breakages().at(-1), { item: smoke.key, check: 'e2e:smoke', step: 'step 1 smoke', reached: [], via: 'release check revert' });

    // The first culprit re-lands, another item edits the file the case's test imports, and a 'Main red' item naming that item merges:
    // the re-landed item's record was a mistake and is replaced. A hotfix naming the smoke culprit adds no second record.
    const filed = (await world.work()).find(item => item.title?.startsWith(`Re-land ${changed.key}`) && item.stage !== 'done');
    assert.ok(filed, `the loop filed ${changed.key}'s re-land`);
    const reland = await world.submit(filed.title!, { 'src/lib.cjs': 'module.exports = 1; // again\n' }, { item: filed });
    await cycleUntil(loop, `${reland.key} lands and verifies`, async () => await done(reland.id) && gate().verified === world.main(), 150_000);
    assert.equal(gate().breakagesBackfilled, true, 'the first verified commit after reverts already recorded breakages still judges the 12-10 breakages');
    assert.ok(gate().breakages!.find(entry => entry.item === changed.key)?.relanded, 'the re-landed culprit\'s record is marked');
    const edit = await world.submit('Tidy the library', { 'src/lib.cjs': 'module.exports = 1; // tidied\n' });
    await cycleUntil(loop, `${edit.key} lands and verifies`, async () => await done(edit.id) && gate().verified === world.main(), 150_000);
    const fix = await world.submit(`Main red: e2e:lib-core step 1 fails since ${edit.key} tidied the library`, { 'fix.txt': 'fix\n' });
    const hotfix = await world.submit(`hotfix: e2e:smoke step 1 broke when ${smoke.key} added a file`, { 'hotfix.txt': 'hotfix\n' });
    await cycleUntil(loop, `${fix.key} and ${hotfix.key} land and verify`, async () => await done(fix.id) && await done(hotfix.id) && gate().verified === world.main(), 150_000);
    assert.deepEqual(breakages(), [
      { item: smoke.key, check: 'e2e:smoke', step: 'step 1 smoke', reached: [], via: 'release check revert' },
      { item: edit.key, check: 'e2e:lib-core', step: 'step 1', reached: ['src/lib.cjs'], via: fix.key },
    ], 'the Main red item replaces the re-landed culprit\'s record; the hotfix records nothing twice');
    record = gate().breakages!;
    assert.equal(record[1]!.head, (await world.work()).find(item => item.id === edit.id)!.mergeLedger?.head);

    // AC-2: lead status shows the 30-day catch rate and names the miss.
    const status = await masterStatusReport(world.checkout, world.config, async () => ({ work: await world.work(), now: new Date().toISOString() }));
    assert.deepEqual(status.breakages, {
      line: 'Builder checks would have caught 1 of 2 main breakages in 30 days (50%)', catchRate: 50,
      misses: [`${smoke.key} broke e2e:smoke at step 1 smoke: missed, its test reaches no file ${smoke.key} changed`],
      caught: [`${edit.key} broke e2e:lib-core at step 1: caught, its test reaches src/lib.cjs`],
    });
  } finally { await world.close(); }
});

test('e2e:breakage-catch-rate — the 12-10 breakages are recorded from this repository\'s history, each with a verdict', { timeout: 280_000 }, async () => {
  const root = fileURLToPath(new URL('..', import.meta.url));
  const run = async (args: string[]) => (await promisify(execFile)('git', ['-C', root, ...args], { maxBuffer: 64 * 1024 * 1024 })).stdout;
  const tip = (await run(['rev-parse', 'HEAD'])).trim();
  const ports = { git: run, files: async (from: string, to: string) => (await run(['diff', '--name-only', from, to])).split('\n').filter(Boolean), testScope: (commit: string, file: string) => scopeOf(run, commit, [file]) };
  // A release-check revert recorded before the first verified commit after the upgrade does not skip the backfill.
  const reverted = { item: 'GY-1', head: tip, mergeSha: tip, check: 'e2e:smoke', step: null, tests: [], at: '2026-12-10T17:00:00Z', via: 'release check revert', reached: [] };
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
