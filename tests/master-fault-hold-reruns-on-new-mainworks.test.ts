import { mergeTrialRunFixture } from './helpers/merge-writer-cycle.js';
import { test } from 'node:test';
import assert from 'node:assert/strict';
import { gateHoldAttention, writeGateRecord } from '../src/batch-gate.js';
import { batchGateStep } from '../src/daemon/cycle-batch-gate.js';
import type { MergeTrialRun } from '../src/merge-writer/executor.js';
import { gateWorld, iso } from './helpers/gate-world.js';

// GY-4726: a batch-gate hold blaming a master (Mainworks) fault records the Mainworks commit the loop
// runs, and the next gate cycle after that commit changes runs the full gate again on the same tip.
// hello-huck/huck held 8268e9b8 for two days on a fault GY-4528 had fixed. A hold blaming the project
// still waits for main to move.

const featureMap = 'e2e:mainworks-feature-map';
const commit = (c: string) => c.repeat(40);

test('integration:master-fault-hold-reruns-on-new-mainworks — a tip held on a master fault records the serving Mainworks commit; the next cycle after that commit changes runs the full gate on the same tip and verifies it, while the same commit reruns nothing; a hold an older loop wrote without the commit reruns once; a hold blaming the project still waits for the tip to move', async () => {
  const yard = await gateWorld('master-fault-hold', {
    files: { 'mainworks.json': JSON.stringify({ featureMap: [] }), 'e2e/cases/smoke.json': '{}' },
  });
  // The Mainworks build the loop runs decides the feature-map check's result, as its e2e harness does:
  // the fault is fixed under b. A project fault fails the check on the tip alone, whatever build runs.
  let projectFault = false;
  const runs: { commit: string; files: readonly string[]; proofs: string[]; serving: string | null }[] = [];
  const reads = yard.reads({
    trial: async (commit, files, item, _base, _step, _timing, _heads, _share, signal) => {
      const proofs = item.criteria.flatMap(criterion => criterion.proofs), serving = cycle.state.release?.commit ?? null;
      // The gate's verdict checks run under its signal; the post-verify sweep's trials are not counted.
      if (signal) runs.push({ commit, files: [...files], proofs, serving });
      const fails = proofs.filter(proof => proof === featureMap && (projectFault ? commit !== yard.verified : !serving?.startsWith('b')));
      return mergeTrialRunFixture({ e2e: proofs.map(proof => ({ proof, case: proof.slice(4), executed: 1, failed: fails.includes(proof) ? 1 : 0 })) } as unknown as MergeTrialRun);
    },
    createWork: async () => ({ key: 'GY-99' }),
  });
  const cycle = yard.cycle(reads);
  const step = async () => { const flights = await batchGateStep(cycle); await flights?.gate; await flights?.diagnostics; };

  // Under Mainworks a the fault stands: the tip is held, and the hold names that commit.
  cycle.state.release = { commit: commit('a'), dirty: false };
  await step();
  const held = yard.record().held!;
  assert.equal(held.tip, yard.tip);
  assert.match(held.reason, /^Master fault: owner\/project/);
  assert.equal(held.serving, commit('a'), 'the hold records the serving Mainworks commit');
  const firstGate = runs.filter(run => run.commit === yard.tip)[0]!;
  assert.deepEqual(firstGate, { commit: yard.tip, files: [], proofs: [featureMap], serving: commit('a') }, 'the full gate ran on the tip: its build and the core case');
  assert.match(gateHoldAttention(yard.record(), yard.now())[0]!.next, /Mainworks commit changes/);

  // The same commit reruns nothing.
  await step();
  assert.equal(runs.length, 3, 'one gate: the tip, its re-run and the verified-commit probe');

  // Mainworks now serves b: the next cycle runs the full gate on the same tip, which verifies.
  cycle.state.release = { commit: commit('b'), dirty: false };
  await step();
  assert.equal(yard.record().verified, yard.tip, 'the held tip verifies under the fixed Mainworks commit');
  assert.equal(yard.record().held, null, 'the hold clears');
  const rerun = runs.filter(run => run.commit === yard.tip).at(-1)!;
  assert.deepEqual(rerun, { ...firstGate, serving: commit('b') }, 'the same full gate runs again on the same tip under the new commit');
  await step();
  assert.equal(runs.length, 4, 'a verified tip reruns nothing');

  // A hold an older loop wrote names no commit: it reruns once and then stands, like any other.
  projectFault = false;
  cycle.state.release = { commit: commit('a'), dirty: false };
  await writeGateRecord(yard.file, { ...yard.bootstrap(), diagnosticsAt: iso(yard.now()), held: { tip: yard.tip, reason: held.reason, at: iso(yard.now()) } });
  await step();
  assert.equal(yard.record().held?.serving, commit('a'), 'the rerun records the commit the older hold lacked');
  assert.equal(runs.length, 7, 'the tip, its re-run and the probe ran once more');
  await step();
  assert.equal(runs.length, 7, 'then the same commit reruns nothing');

  // A hold blaming the project records no commit and waits for the tip to move, whatever Mainworks serves.
  projectFault = true;
  cycle.state.release = { commit: commit('a'), dirty: false };
  await writeGateRecord(yard.file, { ...yard.bootstrap(), diagnosticsAt: iso(yard.now()) });
  await step();
  assert.match(yard.record().held!.reason, /no merged item in the batch is left to revert/);
  assert.equal(yard.record().held!.serving, undefined, 'a project hold records no Mainworks commit');
  assert.match(gateHoldAttention(yard.record(), yard.now())[0]!.next, /^The hold clears when a merge moves main off the held tip/);
  cycle.state.release = { commit: commit('b'), dirty: false };
  await step();
  assert.equal(runs.length, 10, 'a project hold reruns nothing on a new Mainworks commit');
});
