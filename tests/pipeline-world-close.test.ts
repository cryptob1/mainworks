import { test } from 'node:test';
import assert from 'node:assert/strict';
import { mkdir, readFile, readdir, rm } from 'node:fs/promises';
import { basename } from 'node:path';
import { keptBaseBuild } from '../src/merge-writer/trial-environment.js';
import { tempOwnerMarker, writeTempOwner } from '../src/tmp-reclaim.js';
import { loopReads, pipelineWorld, worldLoop } from './helpers/pipeline-world.js';

test('integration:pipeline-world-close — teardown joins a release trial waiting for a live kept build', { timeout: 60_000 }, async () => {
  const world = await pipelineWorld('pipeline-close');
  const lock = `${keptBaseBuild(world.trials, world.base)}.lock`, owner = tempOwnerMarker(lock);
  const caller = new AbortController();
  let closing: Promise<void> | undefined;
  let trial: Promise<unknown> | undefined;
  try {
    await mkdir(lock, { recursive: true });
    await writeTempOwner(lock);
    const before = await readFile(owner, 'utf8');
    const loop = worldLoop(world, { gate: true });
    const reads = loopReads({ ...world, snapshot: world.work }, { gate: true });
    let waiting!: () => void;
    const entered = new Promise<void>(resolve => { waiting = resolve; });
    const start = () => reads.trial(world.base, [], { key: 'batch-gate', type: 'chore', criteria: [] }, world.base,
      step => { if (step === 'waiting for base build') waiting(); }, undefined, undefined, undefined, caller.signal, 30_000);
    trial = start();
    const outcome = trial.then(() => 'completed', () => 'rejected');
    assert.equal(await Promise.race([entered, outcome]), undefined, 'the release trial reached real lock contention');
    assert.equal(world.trialLog[0]?.endedAt, undefined);
    closing = world.close();
    await closing;
    assert.ok(world.trialLog[0]?.endedAt, 'close waited for trial cleanup');
    assert.equal(await outcome, 'rejected');
    assert.equal(caller.signal.aborted, false);
    assert.equal(await readFile(owner, 'utf8'), before);
    assert.deepEqual((await readdir(world.trials)).filter(name => name.startsWith(basename(lock, '.lock'))).sort(), [basename(lock), basename(owner)].sort());
    await assert.rejects(start(), { name: 'AbortError' });
    await assert.rejects(loop.cycle(), { name: 'AbortError' });
    assert.equal(world.trialLog.length, 1);
  } finally {
    caller.abort();
    await trial?.catch(() => {});
    await (closing ?? world.close());
    await rm(lock, { recursive: true, force: true });
    await rm(owner, { force: true });
  }
});
