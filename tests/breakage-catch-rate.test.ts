import { test } from 'node:test';
import assert from 'node:assert/strict';
import { execFile } from 'node:child_process';
import { writeFile } from 'node:fs/promises';
import { join } from 'node:path';
import { promisify } from 'node:util';
import { fileURLToPath } from 'node:url';
import { bootstrapGate, gateRecordPath, readGateRecord, writeGateRecord, type GateRecord } from '../src/batch-gate.js';
import { backfillBreakages, breakageReport, forgetInnocent, recordBreakage, type Breakage } from '../src/breakages.js';
import { masterStatusReport } from '../src/cli/master-status.js';
import { scopeOf } from '../src/merge-writer/base-failure-hold.js';
import { gitRepo } from './helpers/git-repo.js';
import { commandCase, cycleUntil, git, pipelineWorld, repository, worldLoop } from './helpers/pipeline-world.js';

// GY-5662: every main breakage is recorded once with its culprit's head, the failing case and step, and judged by the
// Builder check's selection: caught when the failing step's tests reach a file the culprit changed, missed when not.
// A record gives way only to proof that it was mistaken: another culprit is named for the same failure before main
// verified past it, or the culprit's own change lands again unchanged and main verifies. A culprit that was fixed and
// re-landed broke main, so its record stays through later breakages of the same case.

const library = 'module.exports = 1;\n', libraryTest = "const value = require('../src/lib.cjs');\nif (value !== 1) process.exit(1);\n";
/** A library reading a constant an earlier landing added: the constant alone breaks nothing; wired in, it fails lib-core. */
const wired = (file: string) => `module.exports = require("./${file}");\n`;

test('e2e:breakage-catch-rate — release-check reverts and merged Main red or hotfix items record each breakage once; a fixed, re-landed culprit\'s record stays; a mistaken one gives way to proof; lead status shows the catch rate and the misses', { timeout: 900_000 }, async () => {
  const world = await pipelineWorld('breakage-catch-rate', {
    'src/lib.cjs': library, 'tests/lib.test.cjs': libraryTest, 'e2e/cases/lib-core.json': commandCase('lib-core', 'node tests/lib.test.cjs'),
  });
  const gateFile = gateRecordPath(world.checkout), gate = () => readGateRecord(gateFile)!;
  const breakages = () => (gate().breakages ?? []).map(({ item, check, step, reached, via }) => ({ item, check, step, reached, via }));
  const item = async (id: string) => (await world.work()).find(entry => entry.id === id)!;
  const done = async (id: string) => (await item(id)).stage === 'done';
  const verified = async () => gate().verified === world.main();
  /** The re-land the loop filed for a reverted item. */
  const relandOf = async (key: string) => {
    const filed = (await world.work()).find(entry => entry.title?.startsWith(`Re-land ${key}`) && entry.stage !== 'done');
    assert.ok(filed, `the loop filed ${key}'s re-land`);
    return filed;
  };
  try {
    await writeGateRecord(gateFile, { ...bootstrapGate(repository, world.base), diagnosticsAt: new Date().toISOString() });
    const loop = worldLoop(world, { gate: true });
    const reverted = (key: string) => () => gate().lastOutcome?.outcome === 'reverted' && gate().lastOutcome.reason!.startsWith(`reverted ${key} `);

    // AC-1, AC-2: a landing whose changed file the core case's test imports is reverted, and recorded as caught.
    const changed = await world.submit('Change the library', { 'src/lib.cjs': 'module.exports = 2;\n' });
    await cycleUntil(loop, `the release check reverts ${changed.key}`, reverted(changed.key), 150_000);
    assert.match(gate().lastOutcome!.reason!, new RegExp(`^reverted ${changed.key} for failing e2e:lib-core`));
    const changedRecord = gate().breakages![0]!;
    assert.equal(gate().breakages!.length, 1, 'the revert records one breakage');
    assert.equal(changedRecord.item, changed.key);
    assert.equal(changedRecord.head, (await item(changed.id)).mergeLedger!.head, 'the record names the culprit\'s head');
    assert.equal(changedRecord.mergeSha, (await item(changed.id)).mergeLedger!.mergeSha);
    assert.equal(changedRecord.check, 'e2e:lib-core');
    assert.equal(changedRecord.step, 'step 1 lib-core');
    assert.deepEqual(changedRecord.tests, ['tests/lib.test.cjs']);
    assert.deepEqual(changedRecord.reached, ['src/lib.cjs'], 'the failing step\'s test imports the file the culprit changed: caught');

    // A landing that breaks smoke through no test file is reverted, and recorded as missed.
    const smoke = await world.submit('Break smoke', { broken: 'yes\n' });
    await cycleUntil(loop, `the release check reverts ${smoke.key}`, reverted(smoke.key), 150_000);
    assert.deepEqual(breakages().at(-1), { item: smoke.key, check: 'e2e:smoke', step: 'step 1 smoke', reached: [], via: 'release check revert' });
    const kept = breakages();

    // The first culprit re-lands with its change fixed. It broke main, so its record stays as it was.
    const filed = await relandOf(changed.key);
    const fixed = await world.submit(filed.title!, { 'src/lib.cjs': 'module.exports = 1; // again\n' }, { item: filed });
    await cycleUntil(loop, `${fixed.key} lands and verifies`, async () => await done(fixed.id) && await verified(), 150_000);
    assert.equal(gate().breakagesBackfilled, true, 'the first verified commit after reverts already recorded breakages still judges the 12-10 breakages');
    assert.deepEqual(breakages(), kept, 'a fixed re-land broke nothing: the culprit\'s own record stays');

    // A later breakage of the same case: one landing adds a constant, a later one wires it into the library. The release check
    // names the wiring; the first culprit's record, fixed and re-landed, survives it.
    const constant = await world.submit('Add a constant', { 'src/times.cjs': 'module.exports = 2;\n' });
    const wiring = await world.submit('Read the constant', { 'src/lib.cjs': wired('times.cjs') });
    await cycleUntil(loop, `the release check reverts ${wiring.key}`, reverted(wiring.key), 150_000);
    assert.deepEqual(breakages(), [...kept, { item: wiring.key, check: 'e2e:lib-core', step: 'step 1 lib-core', reached: ['src/lib.cjs'], via: 'release check revert' }],
      'the later breakage of the same case is recorded beside the first culprit\'s, which stays');

    // A hotfix names the constant's landing as the culprit before main verifies: the wiring's record was mistaken, and the real culprit's replaces it.
    loop.gating(false);
    const hotfix = await world.submit(`hotfix: e2e:lib-core step 1 broke when ${constant.key} added the constant`, { 'src/times.cjs': 'module.exports = 1;\n' });
    await cycleUntil(loop, `${hotfix.key} lands before main verifies`, () => done(hotfix.id), 150_000);
    assert.notEqual(gate().verified, world.main(), 'main is not verified past the hotfix yet');
    loop.gating(true);
    await cycleUntil(loop, 'the gate verifies the hotfix', verified, 150_000);
    const constantRecord = { item: constant.key, check: 'e2e:lib-core', step: 'step 1', reached: [], via: hotfix.key };
    assert.deepEqual(breakages(), [kept[0], kept[1], constantRecord], 'another culprit named for the same failure before main verified replaces the mistaken record');

    // The same breakage again. This time main verifies before a 'Main red' item names the real culprit: both records stand until
    // the wiring is shown innocent.
    const other = await world.submit('Add another constant', { 'src/times2.cjs': 'module.exports = 2;\n' });
    const wiring2 = await world.submit('Read the other constant', { 'src/lib.cjs': wired('times2.cjs') });
    await cycleUntil(loop, `the release check reverts ${wiring2.key}`, reverted(wiring2.key), 150_000);
    const wiringRecord = { item: wiring2.key, check: 'e2e:lib-core', step: 'step 1 lib-core', reached: ['src/lib.cjs'], via: 'release check revert' };
    assert.deepEqual(breakages(), [kept[0], kept[1], constantRecord, wiringRecord], 'the first culprit\'s record survives a second later breakage of the same case');
    const mainRed = await world.submit(`Main red: e2e:lib-core step 1 fails since ${other.key} added the other constant`, { 'src/times2.cjs': 'module.exports = 1;\n' });
    await cycleUntil(loop, `${mainRed.key} lands and verifies`, async () => await done(mainRed.id) && await verified(), 150_000);
    const otherRecord = { item: other.key, check: 'e2e:lib-core', step: 'step 1', reached: [], via: mainRed.key };
    assert.deepEqual(breakages(), [kept[0], kept[1], constantRecord, wiringRecord, otherRecord], 'main verified past the revert, so the culprit a Main red item names is recorded beside it');

    // The wiring's own change lands again unchanged, the constant now fixed, and main verifies it: its record was a mistake and
    // is forgotten. A hotfix naming the culprit already recorded adds nothing.
    const again = await relandOf(wiring2.key);
    const relanded = await world.submit(again.title!, { 'src/lib.cjs': wired('times2.cjs') }, { item: again });
    const repeat = await world.submit(`hotfix: e2e:lib-core step 1 broke when ${other.key} added the other constant`, { 'hotfix.txt': 'again\n' });
    await cycleUntil(loop, `${relanded.key} and ${repeat.key} land and verify`, async () => await done(relanded.id) && await done(repeat.id) && await verified(), 150_000);
    assert.deepEqual(breakages(), [kept[0], kept[1], constantRecord, otherRecord], 'a change that landed again unchanged and verified never broke main: its record goes, and the culprit named twice is recorded once');

    // AC-1: each record names the culprit as it landed.
    for (const entry of gate().breakages!) assert.equal(entry.before, git(world.checkout, 'rev-parse', `${entry.mergeSha}^1`), `${entry.item}'s record names the tip before its landing`);

    // AC-2: lead status shows the 30-day catch rate and names each miss.
    const status = await masterStatusReport(world.checkout, world.config, async () => ({ work: await world.work(), now: new Date().toISOString() }));
    assert.deepEqual(status.breakages, {
      line: 'Builder checks would have caught 1 of 4 main breakages in 30 days (25%)', catchRate: 25,
      misses: [`${smoke.key} broke e2e:smoke at step 1 smoke: missed, its test reaches no file ${smoke.key} changed`,
        `${constant.key} broke e2e:lib-core at step 1: missed, its test reaches no file ${constant.key} changed`,
        `${other.key} broke e2e:lib-core at step 1: missed, its test reaches no file ${other.key} changed`],
      caught: [`${changed.key} broke e2e:lib-core at step 1 lib-core: caught, its test reaches src/lib.cjs`],
    });
  } finally { await world.close(); }
});

test('e2e:breakage-catch-rate — only a culprit\'s own unchanged change, landing again in a run that passes its case, shows its record mistaken', async () => {
  const { root } = await gitRepo({ label: 'breakage-innocent', files: { 'src/lib.cjs': library } });
  const run = async (args: string[]) => (await promisify(execFile)('git', ['-C', root, ...args])).stdout;
  const ports = { git: run, files: async (from: string, to: string) => (await run(['diff', '--name-only', from, to])).split('\n').filter(Boolean) };
  const commit = async (message: string, text: string) => { await writeFile(join(root, 'src/lib.cjs'), text); git(root, 'commit', '-qam', message); return (await run(['rev-parse', 'HEAD'])).trim(); };
  const base = (await run(['rev-parse', 'HEAD'])).trim();
  const broke = await commit('Change the library', 'module.exports = 2;\n'), undo = await commit('Revert the library', library);
  const record: { breakages?: Breakage[]; verifiedAt: string | null } = { verifiedAt: null };
  await recordBreakage(ports, record, { landing: { item: 'GY-1', sha: broke, before: base, head: broke }, check: 'e2e:lib-core', step: 'step 1 lib-core', tests: [], at: '2026-12-10T10:00:00Z', via: 'release check revert' });
  const recorded = record.breakages!;
  assert.equal(recorded.length, 1, 'the landing is recorded once');
  // The very change lands again, from the same content.
  const again = await commit('Land the change again', 'module.exports = 2;\n');
  const relanded = [{ sha: again, before: undo, item: { key: 'GY-9', title: 'Re-land GY-1: Change the library' } }];
  await forgetInnocent(ports, record, relanded, ['build', 'e2e:smoke']);
  assert.deepEqual(record.breakages, recorded, 'a run that did not pass the failing case shows nothing');
  await forgetInnocent(ports, record, relanded, ['build', 'e2e:lib-core']);
  assert.deepEqual(record.breakages, [], 'the very change landed again and the run passed its case: the record was mistaken');
  // A re-land that changed anything keeps the record, from the same content.
  const undoAgain = await commit('Revert the library again', library);
  const fixed = await commit('Land the change fixed', 'module.exports = 1; // fixed\n');
  record.breakages = recorded;
  await forgetInnocent(ports, record, [{ sha: fixed, before: undoAgain, item: { key: 'GY-10', title: 'Re-land GY-1: Change the library' } }], ['build', 'e2e:lib-core']);
  assert.deepEqual(record.breakages, recorded, 'a re-land that changed anything keeps the record');
});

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
