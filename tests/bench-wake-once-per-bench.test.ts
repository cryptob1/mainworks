import { mock, test } from 'node:test';
import assert from 'node:assert/strict';
import { join } from 'node:path';
import { writeFile } from 'node:fs/promises';
import type { ChildRun } from '../src/child-runner.js';
import { hostShimDigest, hostShimVerbs } from '../src/host-shim.js';
import { benchHost, readHostReadings } from '../src/hosts.js';
import type { Principal, Work } from '../src/model.js';
import { encodeLoopHosts, loopHostsHeader, loopPresenceHeader, loopRegistry } from '../src/model/loop-presence.js';
import { overviewBottleneck, type Bottleneck } from '../src/model/overview-bottleneck.js';
import { emptyDaemonState } from '../src/daemon/state.js';
import { runCycle } from '../src/daemon/cycle.js';
import { coordinationViewHeader } from '../src/server/work-view.js';
import type { Engine } from '../src/engine.js';
import { apiOk } from './helpers/api.js';
import { loopConfig, loopEffects } from './helpers/loop-fixture.js';
import { temporaryDirectory } from './helpers/temp-dirs.js';
import { useTestStore } from './helpers/test-store.js';

// GY-5601: Huck's Lead got 8+ identical 'Test machine benched' wakes in 10 minutes for one bench (12-09 23:15Z). A
// bench's wake is keyed on the host and the bench's end, so one bench wakes once whatever its probe time, the item
// or the banner's age; a new bench or another host wakes once more; 0 affected still never wakes (GY-5557).

const minute = 60_000;
const hostA = 'gy-compute@host-a', hostB = 'gy-compute@host-b';
const probeAnswer = ['shim ' + hostShimDigest, 'verbs ' + hostShimVerbs.join(' '), 'user 1001 gy-compute', 'cores 32', 'load 1.70', 'temp-median 51', 'cpu 100 0 100 800 0 0 0 0 0 0', 'runs 0'].join('\n');
const answersProbe: ChildRun = async (command, args) => {
  if (command === 'sh' || (command === 'ssh' && args.some(arg => arg.startsWith('gy-compute@')))) return probeAnswer;
  throw new Error(`unexpected command: ${command} ${args.join(' ')}`);
};
const operator: Principal = { id: 'owner', role: 'admin', sessionKind: 'human' };
const coordinator: Principal = { id: 'master-loop', role: 'coordinator', sessionKind: 'ai' };
const credentials = [operator, coordinator].map(principal => ({ ...principal, token: `bench-wake-once-${principal.id}-${'x'.repeat(32)}` }));
const token = (principal: Principal) => credentials.find(entry => entry.id === principal.id)!.token;
let url = '', engine: Engine;
useTestStore('bench-wake-once-per-bench', { leaseSeconds: 300, repository: 'owner/bench-wake', credentials }, ctx => { url = ctx.url; engine = ctx.engine; });
const call = (as: Principal, path: string, body?: unknown, headers: Record<string, string> = {}) => apiOk(url, token(as), path, { method: body === undefined ? 'GET' : 'POST', body, headers });

test('unit:bench-wake-once-per-bench — one bench wakes the Lead once while its probe time advances every cycle; a new bench on that host and a bench on another host wake once more; 0 affected never wakes', async () => {
  const dir = await temporaryDirectory('bench-wake-once-per-bench');
  const file = join(dir, 'hosts.json');
  await writeFile(file, JSON.stringify([hostB, hostA].map(target => ({ target, addedAt: '2026-12-09T00:00:00.000Z' }))));
  const config = loopConfig({ credentialFile: join(dir, 'coordinator.token'), cliPath: '/bin/mainworks', hostId: 'test-host', masterAgentName: 'master', run: { masterHeartbeatMinutes: 240 } });
  const state = emptyDaemonState(config), wakes: string[] = [];
  let fail = false;
  const start = Date.now();
  mock.timers.enable({ apis: ['Date'], now: start });
  try {
    let now = start;
    const work = async (headers: Record<string, string> = {}) => (await call(coordinator, 'work-snapshot', undefined, { [coordinationViewHeader]: 'coordination', ...headers })).work as Work[];
    const effects = loopEffects({
      // Each cycle reads the machines as the loop does and names them to the control plane on its coordination read.
      snapshot: async () => {
        state.hosts = await readHostReadings(state.hosts, { file, knownHosts: join(dir, 'known_hosts'), run: answersProbe, local: 'here' });
        const items = await work({ [loopPresenceHeader]: '60', [loopHostsHeader]: encodeLoopHosts(state.hosts) });
        return { work: items, now: new Date(now).toISOString() };
      },
      // The Overview's bottleneck from the hosts the control plane holds, aged by the loop's clock.
      flow: async () => ({ ...await call(coordinator, 'not-moving'), bottleneck: overviewBottleneck({ hosts: loopRegistry(engine).hosts(new Date(now)) }, await work(), now) }),
      herdr: () => ({ agents: [{ name: 'master', pane_id: 'pM', agent_status: 'idle' }], available: true }),
      dispatch: async () => { throw new Error('no worker launches in this test'); },
      masterSession: { wake: async (_target, text) => { if (fail) throw new Error('delivery unavailable'); wakes.push(text); }, launch: async () => { assert.fail('the master is already visible'); } },
    });
    const cycleAt = async (minutes: number) => { now = start + minutes * minute; mock.timers.setTime(now); await runCycle(config, state, effects, () => now); };
    const benchWakes = () => wakes.filter(text => text.includes('Test machine benched'));
    const banner = async (): Promise<Bottleneck | null> => overviewBottleneck({ hosts: loopRegistry(engine).hosts(new Date(now)) }, await work(), now);
    const host = (name: string) => state.hosts.find(entry => entry.host === name)!;

    // The merge writer benches host-a for a silent shard. Its probe keeps answering, so its probe time moves every cycle.
    await benchHost(hostA, 'shard 3 silent for 5 min with no CPU use or output', { file });
    for (const at of [5, 10, 15]) await cycleAt(at);
    // Benched again before the first bench ends (another silent shard): the machine is away the whole time.
    await benchHost(hostA, 'shard 1 silent for 5 min with no CPU use or output', { file });
    for (const at of [20, 25, 30, 35]) await cycleAt(at);
    // No open work: the banner shows the bench, aged from when the machine went away, but nothing is affected, so the Lead is never woken.
    const idle = await banner();
    assert.equal(idle?.title, 'Test machine benched');
    assert.equal(idle?.count, 0);
    assert.equal(idle?.at, new Date(start + 5 * minute).toISOString());
    assert.equal(host(hostA).at, new Date(start + 35 * minute).toISOString(), 'the probe time moved with each cycle');
    assert.equal(benchWakes().length, 0, wakes.join('\n---\n'));

    // Work is filed: one wake for this bench once it has stood 30 minutes, none on later cycles as the probe time keeps moving.
    const filed = await call(operator, 'work', { type: 'chore', title: 'Export the monthly report', why: 'Owners need it', simplest: 'Export it', criteria: [{ id: 'AC-1', text: 'Works', proofs: ['e2e:fixture'] }], policy: { checks: ['test'], review: true } }) as Work;
    await call(operator, `work/${filed.id}/ready`, { expectedRevision: filed.revision, reason: 'Ready to build' });
    await cycleAt(36);
    assert.equal(benchWakes().length, 1, wakes.join('\n---\n'));
    assert.match(benchWakes()[0]!, /The Overview shows "Test machine benched · 31m", 1 affected\. Next action: Test machine gy-compute@host-a is benched until \d\d:\d\dZ: shard 1 silent for 5 min with no CPU use or output\./);
    for (const at of [37, 40, 44]) await cycleAt(at);
    assert.equal(host(hostA).at, new Date(start + 44 * minute).toISOString());
    assert.equal(benchWakes().length, 1, 'the same bench wakes once while its probe time advances\n' + benchWakes().join('\n---\n'));

    // A new bench on the same machine, which never came back in between: one more wake. A wake that could not be delivered is retried for that same bench.
    await benchHost(hostA, 'image send stalled', { file });
    fail = true;
    await cycleAt(45);
    fail = false;
    await cycleAt(46);
    assert.equal(benchWakes().length, 2, 'a new bench end wakes once more\n' + benchWakes().join('\n---\n'));
    assert.match(benchWakes()[1]!, /Test machine gy-compute@host-a is benched until \d\d:\d\dZ: image send stalled\./);
    for (const at of [47, 50, 55]) await cycleAt(at);
    assert.equal(benchWakes().length, 2, benchWakes().join('\n---\n'));

    // Another machine is benched: once it has been away five minutes it takes the banner, and it wakes once when its bench has stood 30 minutes.
    await benchHost(hostB, 'shard 2 silent for 5 min with no CPU use or output', { file });
    await cycleAt(56);
    assert.match((await banner())?.next ?? '', /^Test machine gy-compute@host-a is benched until/, 'a bench under five minutes old does not show yet');
    await cycleAt(60);
    await benchHost(hostB, 'shard 2 silent for 5 min with no CPU use or output', { file });
    await cycleAt(61);
    assert.match((await banner())?.next ?? '', /^Test machine gy-compute@host-b is benched until/);
    assert.equal(benchWakes().length, 2, 'a bench under 30 minutes old does not wake');
    await cycleAt(86);
    assert.equal(benchWakes().length, 3, wakes.join('\n---\n'));
    assert.match(benchWakes()[2]!, /Test machine gy-compute@host-b is benched until/);
    await cycleAt(87);
    assert.equal(benchWakes().length, 3, benchWakes().join('\n---\n'));

    // Both benches end: the machines answer again, the banner clears, and nothing wakes for a bench that is gone.
    await cycleAt(90);
    assert.equal(await banner(), null);
    assert.equal(state.master.subjects.bottleneck, undefined);
    assert.equal(benchWakes().length, 3, wakes.join('\n---\n'));
  } finally { mock.timers.reset(); }
});
