import { test } from 'node:test';
import assert from 'node:assert/strict';
import { execFileSync } from 'node:child_process';
import { mkdir, readFile, writeFile } from 'node:fs/promises';
import { dirname, join } from 'node:path';
import { hostShimDigest, hostShimVerbs } from '../src/host-shim.js';
import { dispatchWork } from '../src/master/dispatch.js';
import { capacityRefusal } from '../src/fleet.js';
import { loadRefusal } from '../src/remote-session.js';
import { isSlotWait } from '../src/daemon/master-stalled-delivery.js';
import { readyHost } from '../src/shard-placement.js';
import { temporaryDirectory } from './helpers/temp-dirs.js';
import { gitRepo } from './helpers/git-repo.js';
import { withEnv } from './helpers/env.js';
import { workFixture } from './helpers/work-fixture.js';
import { loopConfig, loopConfigWithToken, loopEffects } from './helpers/loop-fixture.js';
import { Launcher, runCycle } from '../src/daemon/cycle.js';
import { dispatchKey } from '../src/daemon/reconcile.js';
import { emptyDaemonState, writeDaemonState } from '../src/daemon/state.js';
import { masterStatusReport } from '../src/cli/master-status.js';

// GY-5074: before a Builder launches, the loop skips any machine whose one-minute load is at or over
// its core count and takes the next one, or waits a cycle when none qualifies. The wait comes before
// the claim, so it costs the item no attempt, and its line names each machine and its load. Runs the
// real dispatchWork with a stub ssh on PATH answering each host's probe; the Lead's own reading is
// the one the loop passes in.

const proof = 'unit:launch-needs-load-headroom';
const busy = 'gy-compute@busy-host', idle = 'gy-compute@idle-host';
const added = '2026-12-01T00:00:00.000Z';
const probeLines = (cores: number, load: number, celsius = 50) => [`shim ${hostShimDigest}`, `verbs ${hostShimVerbs.join(' ')}`, 'user 1001 gy-compute', `cores ${cores}`, `load ${load.toFixed(2)}`, `temp-median ${celsius}`, 'cpu 100 0 100 800 0 0 0 0 0 0', 'runs 0', 'launch-check claude-a pass'].join('\n');

async function fixture(hosts: Record<string, { cores: number; load: number }>) {
  const root = await temporaryDirectory('launch-needs-load-headroom');
  const machine = join(root, 'config', 'mainworks', 'machine');
  await mkdir(machine, { recursive: true });
  const file = join(machine, 'hosts.json');
  await writeFile(file, JSON.stringify(Object.keys(hosts).map(target => ({ target, sessions: 3, addedAt: added }))));
  const bin = join(root, 'bin'), log = join(root, 'ssh.log');
  await mkdir(bin, { recursive: true });
  const loads = join(root, 'loads');
  await mkdir(loads, { recursive: true });
  const setLoad = async (target: string, cores: number, load: number, celsius?: number) => writeFile(join(loads, target), probeLines(cores, load, celsius));
  for (const [target, { cores, load }] of Object.entries(hosts)) await setLoad(target, cores, load);
  // The stub answers each host from its loads file and logs every remote command, so the test sees nothing but probes ran.
  await writeFile(join(bin, 'ssh'), `#!/bin/sh
echo "$*" >> ${JSON.stringify(log)}
for arg; do case "$arg" in gy-compute@*) target="$arg";; esac; done
[ -f ${JSON.stringify(loads)}/"$target" ] && cat ${JSON.stringify(loads)}/"$target" && exit 0
exit 1
`, { mode: 0o755 });
  await writeFile(join(bin, 'claude'), '#!/bin/sh\nexit 0\n', { mode: 0o755 });
  const repo = await gitRepo({ root: join(root, 'repo'), files: { 'README.md': '# repo\n' } });
  const base = execFileSync('git', ['-C', repo.root, 'rev-parse', 'HEAD'], { encoding: 'utf8' }).trim();
  const home = join(root, 'claude-a-home');
  await mkdir(home, { recursive: true });
  await writeFile(join(home, '.credentials.json'), JSON.stringify({ claudeAiOauth: { accessToken: 'tok' } }), { mode: 0o600 });
  const tokenFile = join(root, 'worker.token'), cli = join(root, 'mainworks.mjs');
  await writeFile(tokenFile, `${'a'.repeat(40)}\n`, { mode: 0o600 });
  await writeFile(cli, '#!/usr/bin/env node\n', { mode: 0o755 });
  const profile = { name: 'worker-claude', mode: 'launch' as const, agentName: 'worker-claude', principal: 'worker-claude', credentialFile: tokenFile, kind: 'claude' as const, args: ['claude', '-p', '{prompt}'], environment: { CLAUDE_CONFIG_DIR: home, PATH: `${bin}:${process.env.PATH}` } };
  await mkdir(join(repo.root, '.mainworks'), { recursive: true });
  await writeFile(join(repo.root, '.mainworks', 'master.json'), JSON.stringify({ version: 1, url: 'http://127.0.0.1:1', hostId: 'lead-host', masterAgentName: 'lead', repository: 'owner/project', baseBranch: 'main',
    credentialFile: tokenFile, cliPath: cli, workers: [profile], reviewers: [], producers: [], run: { intervalSeconds: 20, producerTimeoutMinutes: 120 } }), { mode: 0o600 });
  const model = { name: 'claude-sonnet', id: 'claude-sonnet', tier: 'strong' as const };
  const account = { name: 'claude-a', runtime: 'claude', model: 'claude-sonnet', enabled: true, credential: { host: 'lead-host', home }, quota: { loggedIn: true, state: 'available' as const, usage: [], resetsAt: null, reason: null, since: added }, smoke: { result: 'pass' as const, reason: null } };
  const runtime = { name: 'claude', launch: { kind: 'claude', command: join(bin, 'claude'), args: ['-p', '{prompt}'], headlessArgs: ['-p', '{request}'], homeVariable: 'CLAUDE_CONFIG_DIR', environment: { PATH: `${bin}:${process.env.PATH}` } } };
  const ended: string[] = [];
  const probe = { cacheMs: 0, registry: {
    document: async () => ({ version: 1, revision: 1, runtimes: [runtime], accounts: [account], models: [model], sessions: [], roles: [{ name: 'worker', accounts: ['claude-a'], runtimes: ['claude'] }] }),
    select: async (input: { exclude?: string[] }) => input.exclude?.includes('claude-a') ? { selected: false, reason: 'no eligible accounts', skipped: [], revision: 1 } : ({ selected: true, account, runtime, model, session: { id: 'sess-5074', role: 'worker', account: 'claude-a', host: 'lead-host', startedAt: added }, reason: 'selected claude-a', skipped: [], revision: 1 }),
    end: async (session: string) => { ended.push(session); },
  } as any };

  /** One launch through dispatchWork, with the Lead machine's load as the loop reads it. */
  async function launch(lead: { load: number; cores: number }) {
    const work = workFixture({ id: 'w-5074', key: 'GY-5074', title: 'Load headroom', stage: 'build', criteria: [{ id: 'AC-1', text: 'waits for headroom', proofs: [] }] });
    let claims = 0, unclaims = 0, launched: string[] | null = null;
    const result = await withEnv({ MAINWORKS_CLUSTER_HOME: dirname(file), PATH: `${bin}:${process.env.PATH}` }, () => dispatchWork(repo.root, work, profile as any, {
      probe, allWork: [work], observedAt: new Date().toISOString(), verificationMaps: async () => [], startupMs: 0,
      leadLoad: () => ({ host: 'lead-host', ...lead }),
      prepare: async () => { claims++; return { epoch: 1, path: repo.root, branch: 'mainworks/gy-5074-1', base }; },
      release: async () => { unclaims++; },
      headless: async (_command, args) => { launched = args; return 'done'; },
    })).then(() => null, (error: unknown) => error);
    const args: string[] = launched ?? [];
    const at = args.indexOf('session');
    return { error: result, claims, unclaims, launched: launched !== null, host: at > 0 && args[at - 1] === 'host' ? args[at + 1] : launched ? 'lead' : null };
  }
  const sshCalls = async () => (await readFile(log, 'utf8').catch(() => '')).trim().split('\n').filter(Boolean);
  return { launch, setLoad, sshCalls, ended };
}

test(`${proof} — one host over its core count and one under: the Builder skips the busy one and starts on the idle one`, async () => {
  const yard = await fixture({ [busy]: { cores: 8, load: 8 }, [idle]: { cores: 8, load: 1 } });
  const run = await yard.launch({ load: 20, cores: 8 });
  assert.equal(run.error, null, String(run.error));
  assert.equal(run.host, idle, 'the busy host is skipped and the next eligible host takes the Builder');
  assert.equal(run.claims, 1);
});

test(`${proof} — both hosts and the Lead over their core counts: the launch waits a cycle, claims nothing and names each machine and its load`, async () => {
  const yard = await fixture({ [busy]: { cores: 8, load: 8 }, [idle]: { cores: 4, load: 6.5 } });
  const run = await yard.launch({ load: 8, cores: 8 });
  const wait = loadRefusal(run.error);
  assert.ok(wait, `the refusal is a load wait the loop retries next cycle, not a failed launch: ${String(run.error)}`);
  assert.equal(capacityRefusal(run.error), null, 'a load wait is not a worker slot wait');
  assert.equal(wait, `${busy} load 8 on 8 cores; ${idle} load 6 on 4 cores; lead-host load 8 on 8 cores`);
  assert.equal(run.claims, 0, 'the skip costs the item nothing: no lease is claimed, so no attempt is spent');
  assert.equal(run.unclaims, 0);
  assert.equal(run.launched, false, 'no session starts');

  // Inverse: once the Lead is under its core count the same launch starts there; once a host is, it starts on that host.
  const lead = await yard.launch({ load: 7.99, cores: 8 });
  assert.equal(lead.error, null, String(lead.error));
  assert.equal(lead.host, 'lead', 'the Lead under its core count takes the Builder when no host qualifies');
  await yard.setLoad(idle, 4, 1);
  const host = await yard.launch({ load: 8, cores: 8 });
  assert.equal(host.error, null, String(host.error));
  assert.equal(host.host, idle);
});

test(`${proof} — with no added hosts, the Lead at or over its core count waits a cycle and under it starts the Builder`, async () => {
  const none = await fixture({});
  const run = await none.launch({ load: 24, cores: 24 });
  assert.equal(loadRefusal(run.error), 'lead-host load 24 on 24 cores', `the Lead over its core count refuses the launch: ${String(run.error)}`);
  assert.equal(run.claims, 0);
  assert.equal(run.launched, false);
  const under = await none.launch({ load: 23.5, cores: 24 });
  assert.equal(under.error, null, String(under.error));
  assert.equal(under.host, 'lead');
});

test(`${proof} — an added host turned away for heat, not load, still leaves the Lead's own load to decide`, async () => {
  const yard = await fixture({ [idle]: { cores: 8, load: 1 } });
  await yard.setLoad(idle, 8, 1, 95);
  const run = await yard.launch({ load: 10, cores: 8 });
  assert.equal(loadRefusal(run.error), `${idle} hot (95°C/85°C); lead-host load 10 on 8 cores`);
  assert.equal(run.claims, 0);
  const under = await yard.launch({ load: 2, cores: 8 });
  assert.equal(under.error, null, String(under.error));
  assert.equal(under.host, 'lead');
});

test(`${proof} — the wait touches no running session, and the batch gate and merge writer keep placing on a host at its core count`, async () => {
  const yard = await fixture({ [busy]: { cores: 8, load: 9 } });
  const run = await yard.launch({ load: 12, cores: 8 });
  assert.ok(loadRefusal(run.error), String(run.error));
  assert.deepEqual(yard.ended, ['sess-5074'], 'only this launch\'s own reservation returns to the registry; no running session is ended');
  const calls = await yard.sshCalls();
  assert.ok(calls.length > 0 && calls.every(call => call.endsWith(' probe')), `the hosts are only probed, never told to stop anything: ${calls.join(' | ')}`);
  // Merge-trial and batch-gate shards place through readyHost; a host at its core count still takes them.
  assert.equal(readyHost({ name: busy, cores: 8, busy: 8, steal: 0, celsius: 50, limit: 90, away: false }), true, 'the Builder rule does not hold shards');
});

test(`${proof} — the loop records the load wait in its own phrase, never as a slot wait, retries next cycle, and the Builders line lists each host it considered`, async () => {
  // The build machine is under its core count (turned away only by its stricter shard-room rule), the Lead over it.
  const yard = await fixture({ [busy]: { cores: 8, load: 6.7 } });
  const refused = (await yard.launch({ load: 9, cores: 8 })).error;
  const { directory, credentialFile } = await loopConfigWithToken('launch-needs-load-headroom-loop');
  const credential = join(directory, 'worker.token');
  await writeFile(credential, 'worker-token-'.padEnd(40, 'x'), { mode: 0o600 });
  const master = loopConfig({ credentialFile, workers: [{ name: 'worker-1', principal: 'worker-1-principal', agentName: 'agent-worker-1', mode: 'launch', kind: 'codex', credentialFile: credential, agentArgs: [], approvals: 'auto', environment: {} }] });
  const at = Date.parse('2030-01-01T12:00:00Z'), item = workFixture({ key: 'GY-1', title: 'Item', createdAt: new Date(at - 3_600_000).toISOString(), updatedAt: new Date(at).toISOString(), stageEnteredAt: new Date(at - 3_600_000).toISOString() });
  let tries = 0;
  const effects = loopEffects({ credentials: async list => Object.fromEntries(list.map(entry => [entry.name, { available: true, reason: null }])), snapshot: async () => ({ work: [item], now: new Date(at).toISOString() }), dispatch: async () => { tries++; throw refused; } });
  const state = emptyDaemonState(master), launcher = new Launcher();
  for (let cycle = 0; cycle < 2; cycle++) { await runCycle(master, state, effects, () => at, launcher); await launcher.idle(); }
  assert.equal(tries, 2, 'the wait is retried on the next cycle');
  const action = state.actions[dispatchKey(item)];
  assert.equal(action?.state, 'waiting', action?.detail);
  const expectedMachines = `${busy} load 6 on 8 cores (no shard room); lead-host load 9 on 8 cores`;
  assert.equal(action.detail, `Dispatch of GY-1 waits for machine load headroom, retried next cycle: ${expectedMachines}`);
  assert.equal(isSlotWait(action.detail), false, 'stalled-delivery and status do not count it as a worker slot wait');
  assert.equal(Object.keys(state.launchBackoff).length, 0, 'no launch back-off is placed: the skip costs the item nothing');
  await writeDaemonState(master, state);
  const status = await masterStatusReport((await gitRepo({ root: await temporaryDirectory('launch-needs-load-headroom-root'), files: { 'README.md': '# repo\n' } })).root, master, async () => ({ work: [item], now: new Date(at).toISOString() }), async () => { throw new Error('no git in the fixture'); });
  const line = status.attention.find((entry: { subject: string }) => entry.subject === 'Builders');
  assert.ok(line, `Lead status carries the wait: ${JSON.stringify(status.attention)}`);
  assert.equal(line.text, `No machine has load headroom for a new Builder: ${expectedMachines}`);
  const row = status.items.find((entry: { key: string }) => entry.key === 'GY-1');
  assert.equal(row?.waiting, `waits for machine load headroom, retried next cycle: ${expectedMachines}`, JSON.stringify(row));
});
