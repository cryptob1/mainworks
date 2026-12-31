import { test } from 'node:test';
import assert from 'node:assert/strict';
import { randomUUID } from 'node:crypto';
import { rename, writeFile } from 'node:fs/promises';
import { join } from 'node:path';
import { loopEffects } from './helpers/loop-fixture.js';
import { gitRepo } from './helpers/git-repo.js';
import { coordinatorToken, pipelineWorld } from './helpers/pipeline-world.js';
import { apiOk } from './helpers/api.js';
import { emptyDaemonState, daemonStatePath, type DaemonState } from '../src/daemon/state.js';
import { runCycle } from '../src/daemon/cycle.js';
import type { DaemonEffects } from '../src/daemon/effects.js';
import { masterStatusReport } from '../src/cli/master-status.js';
import { herdrSubcommand, isHerdrCommand } from '../src/master/herdr.js';
import type { WorkerProfile } from '../src/master/profiles.js';
import type { Principal } from '../src/model.js';

const hour = 60 * 60_000;
const operator: Principal = { id: 'operator', role: 'admin' };
const worker: Principal = { id: 'worker', role: 'worker' };

test('e2e:stall-alarm-throughput-and-p0-loop — running test install raises stallAlarm on zero-merge throughput stall and looping P0 repair, and clears once a merge lands', { timeout: 120_000 }, async () => {
  const world = await pipelineWorld('stall-alarm-throughput-and-p0-loop');
  try {
    const workers: WorkerProfile[] = Array.from({ length: 2 }, (_, i) => ({
      name: `w${i + 1}`,
      principal: `worker-${i + 1}`,
      agentName: `agent-w${i + 1}`,
      mode: 'launch',
      kind: 'claude',
      credentialFile: `/outside/w${i + 1}.token`,
      agentArgs: [],
      environment: {},
    } as unknown as WorkerProfile));
    const config = { ...world.config, credentialFile: join(world.root, 'coordinator.token'), workers };
    const masterApi = (path: string) => apiOk(world.url, coordinatorToken, path);

    // 1. Create a real P0 item and advance it to attempt 3 with an active worker session via the real Postgres engine.
    let p0 = await world.engine.execute(operator, 'create', null, {
      title: 'Hotfix: restore failing base test',
      why: 'Unblock the merge queue.',
      simplest: 'Fix the failing test.',
      type: 'bug',
      priority: 0,
      criteria: [{ id: 'AC-1', text: 'Base test passes', proofs: ['unit:base-fix', 'e2e:fixture'] }],
      policy: { checks: ['test'], review: true },
    }, randomUUID());
    const p0Key = p0.key;
    p0 = await world.engine.execute(operator, 'ready', p0.id, {}, randomUUID());

    for (let attempt = 1; attempt <= 3; attempt++) {
      p0 = await world.engine.execute(worker, 'claim', p0.id, {}, randomUUID());
      if (attempt < 3) {
        p0 = await world.engine.execute(worker, 'release', p0.id, { epoch: p0.epoch }, randomUUID());
      }
    }

    const now = Date.now();
    await world.engine.execute(operator, 'session', p0.id, {
      id: 'worker-1:3',
      kind: 'implementation',
      state: 'running',
      principal: 'worker-1',
      runtime: 'claude',
      host: config.hostId,
      subject: `${p0Key}:3`,
    }, randomUUID());

    const state = emptyDaemonState(config);
    state.lock = {
      id: 'lock',
      pid: process.pid,
      host: config.hostId,
      startedAt: new Date(now - 3 * hour).toISOString(),
      heartbeatAt: new Date(now).toISOString(),
    };
    state.mergeWriter.lastMergeAt = new Date(now - 10 * 60_000).toISOString();

    const wakes: string[] = [];
    // The cycle persists in the background (persistQuietly) as well as at its end. Concurrent
    // truncating writes to one file can leave it half-written or let an older snapshot land last,
    // and status then reads no cursor at all. Writes are serialized and atomic (temporary file and
    // rename), and each cycle waits for every write it started before status is read.
    let writes: Promise<void> = Promise.resolve();
    const writeState = (next: DaemonState) => {
      const text = JSON.stringify(next), file = daemonStatePath(config);
      writes = writes.catch(() => {}).then(async () => {
        const temporary = `${file}.${randomUUID()}.tmp`;
        await writeFile(temporary, text);
        await rename(temporary, file);
      });
      return writes;
    };
    const runOneCycle = async (at: number) => {
      await runCycle(
        config,
        state,
        loopEffects({
          snapshot: async () => masterApi('work-snapshot'),
          agents: () => [{ name: config.masterAgentName, pane_id: 'pLead', agent_status: 'idle' }],
          herdr: () => ({ agents: [{ name: config.masterAgentName, pane_id: 'pLead', agent_status: 'idle' }], available: true }),
          credentials: async () => Object.fromEntries(workers.map(w => [w.name, { available: false, reason: 'held by test' }])),
          persist: async (next: DaemonState) => {
            await writeState(next);
          },
          masterSession: {
            wake: async (_target: string, text: string) => { wakes.push(text); },
            launch: async () => ({
              agentName: config.masterAgentName,
              pane: 'pLead',
              runtime: 'codex',
              account: 'account',
              session: 'lead-session',
            }),
          },
        } as unknown as DaemonEffects),
        () => at,
      );
      await writeState(state);
    };

    const { root } = await gitRepo({ label: 'stall-alarm-e2e-status' });
    const readStatus = () =>
      masterStatusReport(
        root,
        config,
        masterApi,
        async (command, args) =>
          isHerdrCommand(command)
            ? herdrSubcommand(args)[1] === 'list'
              ? JSON.stringify({ agents: [] })
              : ''
            : `${world.base}\n`,
      );

    // Cycle 1: P0 loop alarm fires even with active worker session.
    await runOneCycle(now);
    const p0Report = await readStatus();
    assert.equal(Object.keys(p0Report)[0], 'stallAlarm', 'stallAlarm heads master status');
    assert.ok(p0Report.stallAlarm, 'P0 loop raises stallAlarm');
    assert.match(p0Report.stallAlarm, /looping P0 repair/i);
    assert.match(p0Report.stallAlarm, new RegExp(p0Key));
    assert.match(p0Report.stallAlarm, /attempt 3/i);
    assert.match(p0Report.stallAlarm, /worker session active/i);
    assert.ok(wakes.some(text => text.includes('looping P0 repair')), 'Lead woken on looping P0 repair');

    // Hold the P0 repair with a recorded reason so the throughput stall names both the base failure and held repair chain.
    await world.engine.execute(operator, 'hold', p0.id, { reason: 'waiting on fixture reset' }, randomUUID());

    // 2. Create a second item queued in merge/test with 0 merges for >2 hours.
    let queued = await world.engine.execute(operator, 'create', null, {
      title: 'Feature waiting on merge queue',
      why: 'Verify throughput stall.',
      simplest: 'Queue item.',
      type: 'feature',
      priority: 1,
      criteria: [{ id: 'AC-1', text: 'Works', proofs: ['unit:q', 'e2e:fixture'] }],
      policy: { checks: ['test'], review: true },
    }, randomUUID());
    queued = await world.engine.execute(operator, 'ready', queued.id, {}, randomUUID());

    const baseTip = 'e'.repeat(40);
    const headSha = 'f'.repeat(40);
    state.mergeWriter.lastMergeAt = new Date(now - 3 * hour).toISOString();
    state.mergeWriter.queue = [
      {
        key: queued.key,
        id: queued.id,
        head: headSha,
        submittedAt: new Date(now - hour).toISOString(),
        waitingMs: hour,
      },
    ];
    state.mergeWriter.refusals = [
      {
        key: queued.key,
        head: headSha,
        reason: `base failure: tests tests/base.test.ts fail on the base tip ${baseTip} too: base broken`,
        at: new Date(now - 30 * 60_000).toISOString(),
      },
    ];

    await runOneCycle(now + 60_000);
    const throughputReport = await readStatus();
    assert.ok(throughputReport.stallAlarm, 'zero-merge throughput stall raises stallAlarm');
    assert.match(throughputReport.stallAlarm, /zero-merge throughput stall/i);
    assert.match(throughputReport.stallAlarm, new RegExp(queued.key));
    assert.match(throughputReport.stallAlarm, /tests\/base\.test\.ts/);
    assert.match(throughputReport.stallAlarm, new RegExp(p0Key));
    assert.match(throughputReport.stallAlarm, /waiting on fixture reset/);

    // 3. Once the P0 item is no longer P0/looping and a merge lands, the alarm clears automatically.
    await world.engine.execute(operator, 'priority', p0.id, { priority: 1, reason: 'Resolved for merge clear check' }, randomUUID());
    state.mergeWriter.lastMergeAt = new Date(now + 120_000).toISOString();
    await runOneCycle(now + 120_000);
    const clearedReport = await readStatus();
    assert.equal(clearedReport.stallAlarm, null, 'stallAlarm clears automatically once a merge lands');
  } finally {
    await world.close();
  }
});
