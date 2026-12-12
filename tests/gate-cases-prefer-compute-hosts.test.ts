import { after, before, test } from 'node:test';
import assert from 'node:assert/strict';
import { mkdir, writeFile } from 'node:fs/promises';
import { dirname } from 'node:path';
import { hostsFile } from '../src/hosts.js';
import { trialStartOrder, trialStartWho, gateTrialKey } from '../src/merge-writer/trial-load.js';
import { takeHostLaneSlot, writeMachines, type HeldSlot, type Machine } from '../src/master/verification-slots.js';
import { patchEnv } from './helpers/env.js';
import { temporaryDirectory } from './helpers/temp-dirs.js';
import { trialDockerHost } from './helpers/merge-writer-cycle.js';
import { recordingCase, trialE2eHosts } from './helpers/trial-e2e-hosts.js';
import { until } from './helpers/until.js';

// GY-5810: a release check's hostable cases run on a ready compute host whatever the Lead's load,
// and a post-verify sweep never holds the half of a machine's container slots the release check needs.

const proof = 'unit:tests/gate-cases-prefer-compute-hosts.test.ts';
const hostTarget = 'gy-compute@a';
let fixture: Awaited<ReturnType<typeof trialE2eHosts>>, restoreEnv: () => void, restoreHosts: () => void;

before(async () => {
  const home = await temporaryDirectory('gy-5810-config');
  await mkdir(dirname(hostsFile(home)), { recursive: true });
  await writeFile(hostsFile(home), JSON.stringify([{ target: hostTarget }]));
  restoreHosts = patchEnv({ MAINWORKS_CONFIG_HOME: home });
  fixture = await trialE2eHosts('gy-5810-gate-hosts', { a: null }, (_port, ranLog) => ({
    'e2e/cases/smoke.json': recordingCase('smoke', ranLog),
  }));
});
after(() => { fixture.restore(); restoreHosts(); restoreEnv?.(); });

const where = (ran: Awaited<ReturnType<typeof fixture.trial>>) => Object.fromEntries(['e2e:smoke', 'e2e:alpha', 'e2e:delta'].map(id => [id, ran.where(id.slice(4))]));

const machines: Machine[] = [
  { name: 'lead-box', local: true, away: false, cores: 8, busy: 0, celsius: 50 },
  { name: hostTarget, away: false, cores: 8, busy: 0, celsius: 50 },
];

/** A slots directory whose one heavy-job slot on the compute host a sweep's lane already holds. */
async function slotsWithSweepLane(label: string): Promise<{ slots: string; held: HeldSlot }> {
  const slots = await temporaryDirectory(label);
  writeMachines(slots, machines);
  const held = await takeHostLaneSlot(slots, hostTarget, 'test merge sweep', 'owner/project');
  assert.ok(held, 'the sweep takes the compute host lane slot');
  restoreEnv = patchEnv({ MAINWORKS_VERIFICATION_SLOTS_DIR: slots, MAINWORKS_HEAVY_JOB_PROJECT: 'owner/project' });
  return { slots, held };
}

test(`${proof} — a release check puts every hostable case on a ready compute host while a sweep holds its lane slot, whatever the Lead's load, and keeps only local-only cases here`, { timeout: 300_000 }, async () => {
  const { held } = await slotsWithSweepLane('gy-5810-lane-slots');
  try {
    for (const [lead, busy] of [['at its cores', 8], ['under its cores', 0]] as const) {
      const ran = await fixture.trial([], ['e2e:smoke', 'e2e:alpha', 'e2e:delta'], () => ({}), { key: gateTrialKey, e2eOnly: true, thisMachine: { busy } });
      assert.deepEqual(where(ran), { 'e2e:smoke': ['a'], 'e2e:alpha': ['a'], 'e2e:delta': [] },
        `with the Lead ${lead}, every hostable case ran on ${hostTarget} and the secret-declaring case never did\n${JSON.stringify(ran.result.e2e)}\n${ran.result.logTail}`);
      const commands = (await fixture.commands(hostTarget)).join('\n');
      assert.match(commands, /run-e2e/, `the hostable cases were sent to ${hostTarget}`);
      assert.doesNotMatch(commands, /delta/, `the local-only case is never sent to ${hostTarget}`);
    }
  } finally { held.release(); }
});

test(`${proof} — with sweeps trying to take every container slot, they hold none of the release check's half and it starts its first container within one loop cycle`, { timeout: 120_000 }, async () => {
  const host = await trialDockerHost('gy-5810-sweep-cap');
  const cap = 4, sweeps = 4, half = 2;
  try {
    const launched = Array.from({ length: sweeps }, (_, index) =>
      host.launch(host.load(trialStartOrder[trialStartWho(gateTrialKey, true)], { cap, holder: `sweep ${index + 1}`, sweep: true, pollSeconds: 0.05 })));
    await until(() => launched.filter(sweep => sweep.said().includes('waiting')).length === sweeps - half, 'the sweeps past the merge half wait', 15_000, 50);
    assert.equal(await host.started(), half, 'the sweeps hold only the merge trials\' half');
    assert.match(launched.map(sweep => sweep.said()).join('\n'), /waiting: the release check keeps 2 of the 4 trial containers \(held by sweep \d; sweep \d\)/);
    const at = Date.now(), release = host.launch(host.load(trialStartOrder[trialStartWho(gateTrialKey, false)], { cap, holder: 'release check tip', pollSeconds: 0.05 }));
    await until(async () => await host.started() === half + 1, 'the release check starts while the sweeps run', 5_000, 50);
    assert.ok(Date.now() - at < 1_000, `the release check starts within a loop cycle, not after a sweep: ${Date.now() - at} ms`);
    assert.doesNotMatch(release.said(), /waiting/, 'it never waits on the sweeps');
  } finally { await host.close(); }
});

test(`${proof} — a release check queued behind a running sweep starts ahead of the queued sweep and its wait names the real holder`, { timeout: 120_000 }, async () => {
  const host = await trialDockerHost('gy-5810-sweep-priority');
  try {
    const running = host.launch(host.load(trialStartOrder[trialStartWho(gateTrialKey, true)], { cap: 1, holder: 'sweep 7', sweep: true, pollSeconds: 0.05 }));
    await until(async () => await host.started() === 1, 'the sweep holds the only slot', 15_000, 50);
    const release = host.launch(host.load(trialStartOrder[trialStartWho(gateTrialKey, false)], { cap: 1, holder: 'release check 42', pollSeconds: 0.05 }));
    await until(() => release.said().includes('waiting: the machine-wide cap of 1 trial containers is reached (held by sweep 7)'), 'the release check names the sweep it waits for', 15_000, 50);
    const queued = host.launch(host.load(trialStartOrder[trialStartWho(gateTrialKey, true)], { cap: 1, holder: 'sweep 8', sweep: true, pollSeconds: 0.05 }));
    await until(() => queued.said().includes('waiting'), 'the second sweep queues behind', 15_000, 50);
    await host.end(running.child);
    await until(() => release.said().includes('starting'), 'the freed slot goes to the release check', 15_000, 50);
    await new Promise(resolve => setTimeout(resolve, 300));
    assert.equal(queued.said().includes('starting'), false, 'the queued sweep starts only after the release check');
  } finally { await host.close(); }
});

test('unit:tests/gate-cases-prefer-compute-hosts.test.ts — only the release check is gate class; a sweep is a merge-class start', () => {
  assert.equal(trialStartWho(gateTrialKey, false), 'gate');
  assert.equal(trialStartWho(gateTrialKey, true), 'merge');
  assert.equal(trialStartWho('GY-1', false), 'merge');
  assert.ok(trialStartOrder.gate < trialStartOrder.merge);
});
