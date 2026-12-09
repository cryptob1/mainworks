import { mergeTrialRunFixture, mergeWriterReadsFixture } from './helpers/merge-writer-cycle.js';
import assert from 'node:assert/strict';
import { execFileSync } from 'node:child_process';
import { writeFile } from 'node:fs/promises';
import { join } from 'node:path';
import test from 'node:test';
import { bootstrapGate, gateRecordPath, readGateRecord, runGate, writeGateRecord } from '../src/batch-gate.js';
import { batchGateStep } from '../src/daemon/cycle-batch-gate.js';
import { emptyDaemonState } from '../src/daemon/state.js';
import type { MergeTrialRun } from '../src/merge-writer/executor.js';
import { git, gitRepo } from './helpers/git-repo.js';
import { gatePortsFixture } from './helpers/gate-world.js';

const start = Date.parse('2030-01-01T00:00:00Z'), short = 464_165;
const repository = 'owner/project', verified = 'a'.repeat(40), tip = 'b'.repeat(40);

test('integration:release-check-timeout-recovers — after a prior timeout the next attempt runs only the build and the core cases and verifies', async () => {
  const priorTimeout = { tip, outcome: 'timeout' as const, reason: 'past 45 minutes', finishedAt: new Date(start - 60_000).toISOString() };
  for (const seeded of [
    { ...bootstrapGate(repository, verified), catalogMs: short, attempt: { recuts: 0, timeouts: 1 }, lastOutcome: priorTimeout },
    { ...bootstrapGate(repository, verified), catalogMs: short, attempt: { recuts: 0, timeouts: 1 } },
    { ...bootstrapGate(repository, verified), catalogMs: short, lastOutcome: priorTimeout },
  ]) {
    const selections: string[][] = [];
    const ports = gatePortsFixture({ now: () => start, fetch: async () => tip, files: async () => ['app.ts'], catalog: async () => ['smoke', 'unrelated'],
      run: async (_commit, checks) => { selections.push([...checks]); return []; } });
    assert.equal((await runGate(ports, seeded)).outcome, 'verified');
    assert.deepEqual(selections, [['build']], 'the next attempt runs no affected tests and no unrelated catalog case');
    assert.equal(seeded.verified, tip);
    assert.equal(seeded.attempt.timeouts, 0);
  }
});

const env = { ...process.env, GIT_AUTHOR_NAME: 't', GIT_AUTHOR_EMAIL: 't@t', GIT_COMMITTER_NAME: 't', GIT_COMMITTER_EMAIL: 't@t' };

test('e2e:release-check-timeout-recovers — on a running test install a release check that timed out runs only its blocking checks next and verifies a commit', async () => {
  const { root: checkout, head: before } = await gitRepo({ label: 'release-check-timeout-recovers', origin: true,
    files: { 'mainworks.json': '{"featureMap":[]}', ...Object.fromEntries(['smoke', 'unrelated'].map(id => [`e2e/cases/${id}.json`, JSON.stringify({ id, steps: [] })])) } });
  await writeFile(join(checkout, 'app.ts'), 'export const recovered = true;\n');
  git(checkout, 'add', '.'); git(checkout, 'commit', '-qm', 'fix release check'); git(checkout, 'push', '-q', 'origin', 'HEAD:main');
  const head = git(checkout, 'rev-parse', 'HEAD'), file = gateRecordPath(checkout);
  await writeGateRecord(file, {
    ...bootstrapGate(repository, before),
    catalogMs: short,
    diagnosticsAt: new Date(start).toISOString(),
    attempt: { recuts: 0, timeouts: 1 },
    lastOutcome: { tip: head, outcome: 'timeout', reason: 'past 45 minutes', finishedAt: new Date(start - 60_000).toISOString() },
  });
  const selections: string[][] = [];
  const reads = mergeWriterReadsFixture({ now: () => start, fetch: async () => head,
    git: async (args, extra) => execFileSync('git', ['-C', checkout, ...args], { env: { ...env, ...extra }, encoding: 'utf8' }),
    trial: async (_commit, files, item) => {
      const proofs = item.criteria.flatMap(criterion => criterion.proofs);
      selections.push(proofs);
      assert.deepEqual(files, [], 'no test file blocks the release check');
      return mergeTrialRunFixture({ e2e: proofs.map(proof => ({ proof, case: proof.slice(4), executed: 1, failed: 0 })) } as unknown as MergeTrialRun);
    },
    merge: async () => { throw new Error('unused'); }, holds: async () => true,
    gate: { root: checkout, repository },
  });
  const cycle = { state: emptyDaemonState({ url: 'http://127.0.0.1:1', repository } as never), effects: { mergeWriter: reads } as never,
    snapshot: { work: [], now: new Date(start).toISOString() } as never, performed: [], now: () => start, log: () => {} };
  const step = await batchGateStep(cycle);
  await step!.gate; await step!.diagnostics;
  assert.deepEqual(selections, [['e2e:mainworks-feature-map']], 'the retry runs only the blocking cases, not unrelated catalog cases');
  const record = readGateRecord(file)!;
  assert.equal(record.verified, head);
  assert.equal(record.lastOutcome?.outcome, 'verified');
  assert.equal(record.attempt.timeouts, 0);
});
