import { test } from 'node:test';
import assert from 'node:assert/strict';
import { join } from 'node:path';
import { temporaryDirectory } from './helpers/temp-dirs.js';
import { gitRepo } from './helpers/git-repo.js';
import { writeMachines } from '../src/master/verification-slots.js';
import { bootstrapGate, gateRecordPath, writeGateRecord } from '../src/batch-gate.js';
import { runBuilderTrial } from '../src/merge-writer/worker-check.js';
import type { MergeTrialInput, MergeTrialRun } from '../src/merge-writer/executor.js';
import type { TrialE2eCase } from '../src/merge-writer/e2e-trial.js';

// GY-5799: a Builder trial check does not fail a head for a check that is already known red on
// main's latest batch gate. runBuilderTrial already lists each failure; the ones whose check is
// in the gate's latest knownRed list are dropped and named as already red on main.
const build = 'gy-compute@build-a';
const red = 'tests/red.test.ts';
const fresh = 'tests/fresh.test.ts';

async function world(label: string, knownRed: string[] = []) {
  const root = await temporaryDirectory(label, process.cwd());
  const slots = await temporaryDirectory('slots', root), base = await temporaryDirectory('trials', root);
  writeMachines(slots, [
    { name: 'lead', local: true, away: false, cores: 6, busy: 0, celsius: 40 },
    { name: build, away: false, cores: 6, busy: 0, celsius: 40 },
  ]);
  const repo = await gitRepo({ root: join(root, 'repo'), files: { 'mainworks.json': JSON.stringify({ gate: { core: [] } }) } });
  const head = repo.head;
  // The release check's latest verified batch: `results[verified]` is true for each check that failed on main's tip too.
  await writeGateRecord(gateRecordPath(repo.root), {
    ...bootstrapGate('cryptob1/project', head), verified: head, verifiedAt: new Date().toISOString(),
    results: { [head]: Object.fromEntries(knownRed.map(check => [check, true])) },
  });
  const run = (failing: string[], e2e: TrialE2eCase[] = []) => runBuilderTrial({
    root: repo.root, base, baseBranch: 'main', head, slots, pollMs: 10,
    work: { key: 'GY-5799', criteria: [] },
    trial: async (_input: MergeTrialInput): Promise<MergeTrialRun> => ({
      build: 'pass', tests: { passed: 0, failed: failing, files: failing.length }, durationMs: 5,
      logTail: 'the trial ran the two test files', files: [], proofs: {}, e2e,
      assertions: { [red]: 'AssertionError: the heading is empty', [fresh]: 'AssertionError: 1 !== 2' },
    }),
  });
  return { repo, head, run };
}

test('unit:tests/builder-check-skips-known-red.test.ts — AC-1: a Builder check whose only failure is a check known red on main passes and names it as already red on main', async () => {
  const { head, run } = await world('builder-known-red-only', [`test:${red}`]);
  const result = await run([red]);
  assert.equal(result.passed, true, JSON.stringify(result));
  assert.deepEqual(result.failures, [], 'the known-red check is not a failure of the Builder check');
  assert.match(result.output, new RegExp(`already red on main: test ${red}`), 'the output names the check and that it is already red on main');
  assert.equal(result.head, head);
});

test('unit:tests/builder-check-skips-known-red.test.ts — AC-2: a failure in a check that is not known red on main still fails the Builder check as today', async () => {
  const known = await world('builder-known-red-mixed', [`test:${red}`]);
  const mixed = await known.run([red, fresh]);
  assert.equal(mixed.passed, false, 'the unrelated failure still fails the check');
  assert.deepEqual(mixed.failures, [`test ${fresh}: AssertionError: 1 !== 2`], 'only the unrelated failure is reported as a failure');
  assert.match(mixed.output, new RegExp(`already red on main: test ${red}: AssertionError: the heading is empty`), 'the known-red check is named beside it');

  // With nothing in the gate's latest knownRed list, both failures fail the check as before.
  const plain = await world('builder-known-red-none');
  const all = await plain.run([red, fresh]);
  assert.equal(all.passed, false);
  assert.deepEqual(all.failures, [`test ${red}: AssertionError: the heading is empty`, `test ${fresh}: AssertionError: 1 !== 2`]);
  assert.doesNotMatch(all.output, /already red on main/);
});

test('unit:tests/builder-check-skips-known-red.test.ts — AC-1: a release check that saw a case red excuses that browser spec, never a different spec in the same browser check', async () => {
  const { repo, head, run } = await world('builder-known-red-browser');
  const at = new Date().toISOString();
  await writeGateRecord(gateRecordPath(repo.root), {
    ...bootstrapGate('cryptob1/project', head), verified: head, verifiedAt: at,
    diagnosticFailures: { 'e2e:ui-architecture': { commit: head, detail: 'step 1 map destination', at } },
  });
  const spec = 'browser-tests/ui-architecture.spec.ts';
  const only = await run([spec]);
  assert.equal(only.passed, true, JSON.stringify(only));
  assert.match(only.output, new RegExp(`already red on main: test ${spec}`));

  const other = 'browser-tests/ui-shell-all-pages.spec.ts';
  const mixed = await run([spec, other]);
  assert.equal(mixed.passed, false, 'another spec in the same browser check still fails the Builder check');
  assert.deepEqual(mixed.failures, [`test ${other}`]);
});

test('unit:tests/builder-check-skips-known-red.test.ts — AC-2: a test file named only in the output of a case red on main still fails the Builder check', async () => {
  const { repo, head, run } = await world('builder-known-red-detail');
  const at = new Date().toISOString();
  // A timed-out command step keeps its last output, which names every test file the runner started, passing or not.
  await writeGateRecord(gateRecordPath(repo.root), {
    ...bootstrapGate('cryptob1/project', head), verified: head, verifiedAt: at,
    diagnosticFailures: { 'e2e:slow-case': { commit: head, detail: `still running: npm test\nmainworks: test file started: ${fresh}\nmainworks: test file ended: ${fresh}`, at } },
  });
  const result = await run([fresh]);
  assert.equal(result.passed, false, JSON.stringify(result));
  assert.deepEqual(result.failures, [`test ${fresh}: AssertionError: 1 !== 2`]);
  assert.doesNotMatch(result.output, /already red on main/);
});

test('unit:tests/builder-check-skips-known-red.test.ts — AC-2: a head that has no file for a case red on main still fails the Builder check', async () => {
  const { run } = await world('builder-known-red-missing', ['e2e:known-red']);
  const missing = await run([], [{ proof: 'e2e:known-red', case: 'known-red', executed: 0, failed: 1, missing: true }]);
  assert.equal(missing.passed, false, JSON.stringify(missing));
  assert.deepEqual(missing.failures, ['e2e case known-red: the head has no e2e/cases/known-red.json']);
  assert.doesNotMatch(missing.output, /already red on main/);

  // The same case run and failed on the head is excused, as main already has it red.
  const ran = await run([], [{ proof: 'e2e:known-red', case: 'known-red', executed: 1, failed: 1, failingStep: 'step 2 map destination' }]);
  assert.equal(ran.passed, true, JSON.stringify(ran));
  assert.match(ran.output, /already red on main: e2e case known-red: step 2 map destination/);
});
