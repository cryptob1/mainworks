import { test } from 'node:test';
import assert from 'node:assert/strict';
import { randomUUID } from 'node:crypto';
import { join } from 'node:path';
import { useTestStore } from './helpers/test-store.js';
import { temporaryDirectory } from './helpers/temp-dirs.js';
import type { Engine } from '../src/engine.js';
import type { Store } from '../src/store.js';
import type { Principal } from '../src/model.js';
import type { WorkerProfile } from '../src/master/profiles.js';
import { loopConfig, loopEffects } from './helpers/loop-fixture.js';
import { emptyDaemonState } from '../src/daemon/state.js';
import { runCycle } from '../src/daemon/cycle.js';
import { reworkCapHeld, reworkCapLabel } from '../src/model/rework-ground.js';

let store: Store, engine: Engine;
useTestStore('session-budget-goes-to-the-lead', { leaseSeconds: 7200 }, ctx => { ({ store, engine } = ctx); });

test('e2e:session-budget-goes-to-the-lead — six sessions without a merge hold dispatch for the Lead, and a Lead rework grants six more', async () => {
  engine.operatorAuthorizer = async (_db, _now, actor) => actor;
  const master: Principal = { id: 'mainworks-master-project-operator', role: 'operator-agent', scope: { repositories: ['owner/project'], workItems: ['*'] } };
  const builder: Principal = { id: 'mainworks-stub-builder', role: 'worker' };
  let work = await engine.execute(master, 'create', null, {
    reason: 'fixture', title: 'Session budget item', type: 'feature',
    criteria: [{ id: 'AC-1', text: 'Works', proofs: ['e2e:session-budget-goes-to-the-lead'] }],
  }, randomUUID());
  work = await engine.execute(master, 'ready', work.id, { reason: 'fixture', expectedRevision: work.revision }, randomUUID());

  const dir = await temporaryDirectory('session-budget');
  const worker: WorkerProfile = {
    name: 'stub-builder', principal: builder.id, agentName: 'builder-stub', mode: 'launch', kind: 'codex',
    credentialFile: join(dir, 'builder.token'), agentArgs: [], approvals: 'auto', environment: {},
  };
  const config = loopConfig({ credentialFile: join(dir, 'coordinator.token'), cliPath: '/bin/mainworks', hostId: 'test-host', masterAgentName: 'master', workers: [worker], run: { masterHeartbeatMinutes: 240 }, githubAppId: undefined });
  let now = Date.now();
  const launches: number[] = [], wakes: string[] = [];
  // Stub Builder: each session claims, then ends without a submission (it ran out its attempt bound).
  const effects = loopEffects({
    agents: () => [{ name: 'master', pane_id: 'pM', agent_status: 'working' }], herdr: undefined,
    credentials: async () => ({ [worker.name]: { available: true, reason: null } }),
    snapshot: async () => ({ work: await store.list(), now: new Date(now).toISOString() }),
    dispatch: async item => {
      const claimed = await engine.execute(builder, 'claim', item.id, {}, randomUUID());
      await engine.execute(builder, 'release', item.id, { epoch: claimed.epoch, cause: `session ${claimed.epoch} ran out its attempt bound` }, randomUUID());
      launches.push(claimed.epoch);
      return { epoch: claimed.epoch };
    },
    masterSession: { wake: async (_target, text) => { wakes.push(text); }, launch: async () => assert.fail('master is visible') },
  });
  const state = emptyDaemonState(config);
  const cycle = async () => { now += 60_000; await runCycle(config, state, effects, () => now); };
  const reload = async () => (await store.list()).find(entry => entry.id === work.id)!;

  for (let i = 0; i < 8; i++) await cycle();
  assert.deepEqual(launches, [1, 2, 3, 4, 5, 6], 'the 6th session launches and the 7th is held');
  const held = await reload();
  assert.equal(reworkCapHeld(held), true);
  assert.equal(reworkCapLabel(held), 'needs the Lead: 6 sessions without a merge');
  const leadWakes = wakes.filter(text => text.includes('Held after 6 sessions without a merge: split it or change the approach.'));
  assert.equal(leadWakes.length, 1, `one Lead decision: ${JSON.stringify(wakes)}`);

  await engine.execute(master, 'rework', work.id, { reason: 'Take the smaller approach the notes describe', previousWorkerStopped: true }, randomUUID());
  for (let i = 0; i < 8; i++) await cycle();
  assert.deepEqual(launches, [1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12], 'a Lead rework grants six more sessions, then holds again');
});

test('the session budget holds only an item waiting for its next session, and items under the budget are not held', () => {
  const base = { stage: 'build' as const, reworkHistory: [], lease: null, submission: null, reworkRequested: false };
  assert.equal(reworkCapHeld({ ...base, epoch: 5 }), false, 'five sessions: the sixth may launch');
  assert.equal(reworkCapHeld({ ...base, epoch: 6 }), true);
  assert.equal(reworkCapHeld({ ...base, epoch: 6, lease: { owner: 'w', epoch: 6, expiresAt: new Date(Date.now() + 60_000).toISOString() } }), false, 'the sixth session is still running');
  assert.equal(reworkCapHeld({ ...base, epoch: 6, submission: { epoch: 6, pr: 1 } }), false, 'the sixth session handed in a head that is under review');
  assert.equal(reworkCapHeld({ ...base, epoch: 6, submission: { epoch: 6, pr: 1 }, reworkRequested: true }), true);
  assert.equal(reworkCapHeld({ ...base, epoch: 9, reworkHistory: [{ attempt: 4, reason: 'Lead rework', binding: null, at: '' }] }), false, 'five sessions since the Lead decision');
});
