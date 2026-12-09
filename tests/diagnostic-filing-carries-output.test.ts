import { test } from 'node:test';
import assert from 'node:assert/strict';
import { mkdir, writeFile } from 'node:fs/promises';
import { join } from 'node:path';
import { bootstrapGate, runDiagnostics, runGate } from '../src/batch-gate.js';
import { batchGatePorts } from '../src/daemon/cycle-batch-gate.js';
import { runTrialE2eGroup } from '../src/merge-writer/e2e-trial.js';
import { commandApplication } from '../src/merge-writer/serve-head.js';
import type { MergeTrialRun } from '../src/merge-writer/executor.js';
import type { MergeWriterReads } from '../src/daemon/cycle-merge-writer.js';
import { mergeTrialRunFixture, mergeWriterReadsFixture } from './helpers/merge-writer-cycle.js';
import { gateWorld } from './helpers/gate-world.js';
import { temporaryDirectory } from './helpers/temp-dirs.js';

// GY-3265: a diagnostic run on main whose e2e case fails at a named step files an item naming the
// case, the failing step and the last lines of that step's output; the trial record keeps none of it.

test('e2e:diagnostic-filing-carries-output — a fixture diagnostic run on main whose case fails at a named step files the case, the step and the last lines of its output (GY-3265)', async () => {
  const worktree = await temporaryDirectory('diagnostic-output');
  await mkdir(join(worktree, 'e2e/cases'), { recursive: true });
  await writeFile(join(worktree, 'e2e/cases/fixture-red.json'), JSON.stringify({
    id: 'fixture-red', title: 'A fixture case that fails', target: 'any', required: false,
    steps: [{ kind: 'command', name: 'solve the fixture', run: 'for i in $(seq 1 120); do echo "fixture line $i"; done; echo "expected 42, received 41"; exit 1', timeoutSeconds: 60 }],
  }));
  const target = commandApplication({ command: 'true', url: 'http://127.0.0.1:1', readySeconds: 1 });
  const filed: { key: string; description: string }[] = [];
  const reads = mergeWriterReadsFixture({
    git: async args => args[0] === 'ls-tree' ? 'fixture-red.json' : '',
    trial: async (_commit, _files, item) => {
      const proofs = item.criteria.flatMap(criterion => criterion.proofs);
      const e2e = proofs.length ? await runTrialE2eGroup(target, proofs, { worktree, mergeSha: 'a'.repeat(40), proofs, env: { PATH: process.env.PATH ?? '' }, scratch: worktree,
        budgetMs: 60_000, holds: async () => true, log: () => {} }, 'http://127.0.0.1:1') : [];
      return { build: 'pass', tests: { passed: 1, failed: [], files: 1 }, durationMs: 1, logTail: '', files: [], proofs: {}, e2e } as unknown as MergeTrialRun;
    },
    createWork: async (input, key) => { filed.push({ key, description: input.description }); return { key: 'GY-1' }; },
  });
  const record = bootstrapGate('owner/project', 'b'.repeat(40));
  assert.deepEqual(await runDiagnostics(batchGatePorts({ ...reads, git: reads.git! }, []), record), ['e2e:fixture-red']);
  const description = filed.find(entry => entry.key === 'diagnostic:e2e:fixture-red')?.description ?? '';
  assert.match(description, /failed e2e:fixture-red: step 1 solve the fixture: the command exited 1/, 'the case and its failing step');
  assert.match(description, /The last lines of its output:[\s\S]*fixture line 120\nexpected 42, received 41\n```$/, 'the step\'s last lines of output close the description');
  assert.doesNotMatch(description, /fixture line 10\n/, 'only the tail is kept');
});

// GY-5595: a test file that is itself a pin and fails on main is filed with that pin as its proof, never a new -pinned-pinned copy;
// any other failing test is still filed asking for a new pin.
test('e2e:diagnostic-filing-carries-output — a gate run on main filing a failing -pinned test binds that test itself as the proof (GY-5595)', async () => {
  const yard = await gateWorld('pinned-filing', { repository: 'hello-huck/huck', files: { 'README.md': 'base\n', 'package.json': JSON.stringify({ name: 'huck', scripts: { test: 'node --test' } }) },
    change: land => land.merge('item-1', 'src/f1.ts', 'ok\n', 'change 1', 'Merge GY-1: change 1') });
  const filings: { proofs: string[][]; key: string }[] = [];
  const reads = yard.reads({
    now: () => Date.parse('2030-04-01T00:00:00Z'),
    trial: async () => (mergeTrialRunFixture({ tests: { passed: 1, failed: ['tests/locked-read-pinned.test.ts', 'tests/board.test.ts'], files: 2 } } as never)) as unknown as MergeTrialRun,
    createWork: async (item, key) => { filings.push({ key, proofs: (item as { criteria: { proofs: string[] }[] }).criteria.map(criterion => criterion.proofs) }); return { key: 'GY-101' }; },
  }) as MergeWriterReads & { git: NonNullable<MergeWriterReads['git']> };
  const inFlight = { tip: yard.tip, startedAt: new Date(Date.parse('2030-04-01T00:00:00Z')).toISOString(), checks: ['build', 'affected'] };
  const outcome = await runGate(batchGatePorts(reads, []), { ...yard.bootstrap(), inFlight });
  assert.equal(outcome.outcome, 'verified', JSON.stringify(outcome));
  const proofs = Object.fromEntries(filings.map(entry => [entry.key, entry.proofs]));
  assert.deepEqual(Object.keys(proofs).sort(), ['known-red:test:tests/board.test.ts', 'known-red:test:tests/locked-read-pinned.test.ts'], 'each known red is filed once');
  assert.deepEqual(proofs['known-red:test:tests/locked-read-pinned.test.ts'], [['unit:locked-read-pinned'], ['manual:batch-gate-repaired', 'e2e:locked-read-pinned']], 'the failing pin is its own proof');
  assert.deepEqual(proofs['known-red:test:tests/board.test.ts'], [['unit:board-pinned'], ['manual:batch-gate-repaired', 'e2e:board-pinned']], 'any other failing test asks for a new pin');
});
