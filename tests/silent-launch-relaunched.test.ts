// GY-4719: a launched Builder session that writes no run log line within 5 minutes of launch is
// ended as a failed launch naming the silence and the item is redispatched in the next cycle;
// a session that has logged anything is unaffected.
import { test } from 'node:test';
import assert from 'node:assert/strict';
import { randomUUID } from 'node:crypto';
import { mkdir, readFile, writeFile } from 'node:fs/promises';
import { join } from 'node:path';
import { fileURLToPath } from 'node:url';
import { useTestStore } from './helpers/test-store.js';
import { temporaryDirectory } from './helpers/temp-dirs.js';
import { gitRepo } from './helpers/git-repo.js';
import { until } from './helpers/until.js';
import { AgentRegistry } from '../src/agent-registry.js';
import { runCycle } from '../src/daemon/cycle.js';
import { daemonEffects } from '../src/daemon/effects-production.js';
import { loopEffects } from './helpers/loop-fixture.js';
import { emptyDaemonState } from '../src/daemon/state.js';
import { earlyExitKey } from '../src/daemon/worker-launch-health.js';
import { loadMasterConfig, setupMaster } from '../src/master/config.js';
import { dispatchWork, prepareWorkerLaunch, workerCommand } from '../src/master/dispatch.js';
import { gitRunnerFor } from '../src/merge-writer/local-observation.js';
import { spawnHeadless } from '../src/headless-session.js';
import { clearRuns, liveRuns } from '../src/runner/registry.js';
import type { Principal, Work } from '../src/model.js';
import { Store } from '../src/store.js';
import { workFixture } from './helpers/work-fixture.js';
import { apiOk } from './helpers/api.js';

const coordinator: Principal = { id: 'mainworks-master', role: 'coordinator' };
const token = (principal: Principal) => `${principal.id}-token-${'x'.repeat(32)}`;
const launcher = fileURLToPath(new URL('../bin/mainworks.mjs', import.meta.url));
const minute = 60_000;

let store: Store, registry: AgentRegistry;
let root: string, scratch: string, bin: string, url: string;
const homes = new Map<string, string>();

useTestStore('silent-launch-relaunched', { leaseSeconds: 7200, credentials: [{ ...coordinator, token: token(coordinator) }] }, async ctx => {
  ({ store, url } = ctx);
  await mkdir(join(process.cwd(), '.mainworks'), { recursive: true });
  scratch = await temporaryDirectory('silent-launch', join(process.cwd(), '.mainworks'));
  root = await temporaryDirectory('coordinator', scratch);
  bin = await temporaryDirectory('bin', scratch);
  ctx.engine.gitRunner = gitRunnerFor(root);
  const { git } = await gitRepo({ root, files: { 'README.md': 'Fixture.\n' } });
  git('remote', 'add', 'origin', 'https://github.com/owner/project.git');
  git('update-ref', 'refs/remotes/origin/main', git('rev-parse', 'HEAD'));
  process.env.PATH = `${bin}:${process.env.PATH}`;
  const credentials = await temporaryDirectory('credentials', scratch);
  await setupMaster(root, { url, token: token(coordinator), cliPath: launcher, credentialDirectory: credentials, run: { worktreeRoot: await temporaryDirectory('checkouts', scratch) } });
  registry = new AgentRegistry(store);
  const hostId = (await loadMasterConfig(root)).hostId;

  const silentHome = await temporaryDirectory('silent-rt', scratch); homes.set('silent-rt', silentHome);
  await writeFile(join(bin, 'silent-rt'), `#!${process.execPath}
import fs from 'node:fs';
fs.writeFileSync(process.env.RUNTIME_HOME + '/started', String(process.pid));
setInterval(() => {}, 1000);
`, { mode: 0o755 });

  const loggedHome = await temporaryDirectory('logged-rt', scratch); homes.set('logged-rt', loggedHome);
  await writeFile(join(bin, 'logged-rt'), `#!${process.execPath}
import fs from 'node:fs';
console.log('builder started');
fs.writeFileSync(process.env.RUNTIME_HOME + '/started', String(process.pid));
setInterval(() => {}, 1000);
`, { mode: 0o755 });

  const runtimes = ['silent-rt', 'logged-rt'].map(name => ({
    name,
    launch: { kind: name, args: [], headlessArgs: ['one-task', '--prompt', '{request}'], environment: { PATH: `${bin}:/usr/bin:/bin`, HOME: homes.get(name)! }, homeVariable: 'RUNTIME_HOME', modelFlag: '--model' },
  }));
  const accounts = ['silent-rt', 'logged-rt'].map(name => ({
    enabled: true, maxSessions: null, name, runtime: name, model: 'fixture', credential: { host: hostId, home: homes.get(name)! },
  }));
  await registry.mutate(coordinator, 'apply', { runtimes, accounts, models: [{ name: 'fixture', id: 'fixture-model' }], roles: [{ name: 'worker', accounts: ['silent-rt', 'logged-rt'], concurrency: 1 }], reason: 'silent launch fixture' }, randomUUID());
  await registry.observe(coordinator, { host: hostId, observations: ['silent-rt', 'logged-rt'].map(account => ({ account, quota: { loggedIn: true, state: 'available' }, smoke: { result: 'pass', reason: null } })) }, randomUUID());
});

const api = (method: 'GET' | 'POST', path: string, body?: unknown) => apiOk(url, token(coordinator), path, { method, body });

test('integration:silent-launch-relaunched — a silent Builder session is ended as a failed launch after 5 minutes and redispatched, while a session that logged a line is unaffected', { timeout: 120_000 }, async t => {
  t.after(async () => { clearRuns(); await until(() => liveRuns().length === 0, 'runs cleared', 5_000, 25).catch(() => {}); });
  const work = workFixture({ id: randomUUID(), key: 'GY-9919', title: 'Silent launch item', description: 'Test silent launch.', type: 'bug', priority: 1, criteria: [{ id: 'AC-1', text: 'Works', proofs: ['integration:silent-launch-relaunched'] }] });
  await store.pool.query('INSERT INTO work_items(id, document) VALUES ($1,$2)', [work.id, JSON.stringify(work)]);

  let now = Date.now();
  const snapshot = async () => {
    const snap = await api('GET', 'work-snapshot') as { work: Work[]; now: string };
    return { work: snap.work, now: new Date(now).toISOString() };
  };
  const state = emptyDaemonState(await loadMasterConfig(root));
  const cycle = async () => {
    const config = await loadMasterConfig(root);
    const mutate = (path: string, data: unknown) => api('POST', path, data);
    const production = daemonEffects(root, () => config, { snapshot, mutate, headless: spawnHeadless });
    const effects = loopEffects({
      ...production,
      snapshot,
      agents: () => [],
      dispatchTick: undefined,
      mergeWriter: undefined,
      masterSession: undefined,
      caretaker: undefined,
      planner: undefined,
      diskVolumes: undefined,
      diskUseByKind: undefined,
      cpuPressure: undefined,
      hostReadings: undefined,
      persist: async () => {},
      dispatch: (item, profile, _agents, read, launch) => dispatchWork(root, item, profile, {
        allWork: read.work, observedAt: read.now, headless: spawnHeadless, startupMs: 500,
        prepare: (at, key, name, _run, claimBy, keep, fetched) => prepareWorkerLaunch(at, key, name, (command, args, options) => command === 'git' && args[0] === 'fetch' ? '' : workerCommand(command, args, options), claimBy, keep, fetched),
        capacity: event => mutate(`work/${item.id}/capacity`, event), ...launch,
      }),
    });
    await runCycle(config, state, effects, () => now, undefined, () => {});
  };
  const item = async () => (await snapshot()).work.find(entry => entry.id === work.id)!;
  // The launch bounds count from the session's own start, so the clock follows that, not this test's start: a slow
  // first cycle must not decide whether the launch looks silent.
  const startedAt = async (epoch: number) => {
    const session = (await item()).sessions?.find(entry => entry.kind === 'implementation' && entry.id.endsWith(`:${epoch}`));
    return Date.parse(session?.runtimeStartedAt ?? session?.startedAt ?? '');
  };

  // Dispatch epoch 1 onto silent-rt (which never writes a run log line).
  for (let i = 0; i < 4 && !(await item()).lease; i++) await cycle();
  const epoch1 = await item();
  assert.equal(epoch1.epoch, 1, 'epoch 1 was claimed');
  assert.ok(epoch1.lease, 'epoch 1 holds the lease');
  await until(async () => (await readFile(join(homes.get('silent-rt')!, 'started'), 'utf8').catch(() => '')).trim().length > 0, 'silent-rt stub process started', 30_000, 50);
  const silentPid = Number((await readFile(join(homes.get('silent-rt')!, 'started'), 'utf8')).trim());

  // At 4 minutes (inside the 5-minute bound), the session is still running.
  now = await startedAt(1) + 4 * minute;
  await cycle();
  const atFour = await item();
  assert.equal(atFour.epoch, 1);
  assert.ok(atFour.lease, 'lease stays live before the 5-minute bound');
  assert.equal(atFour.sessions?.find(entry => entry.kind === 'implementation')?.state, 'running');

  // Past 5 minutes with no run log line, the session is ended as a failed launch naming the silence.
  now = await startedAt(1) + 5 * minute + 5_000;
  await cycle();
  const afterBound = await item();
  assert.equal(afterBound.lease, null, 'the silent session lease is released after 5 minutes');
  const firstSession = afterBound.sessions?.find(entry => entry.kind === 'implementation');
  assert.equal(firstSession?.state, 'finished', 'the silent session handle is marked finished');
  assert.match(firstSession?.outcome ?? '', /no run log line|silent/i, 'the finished outcome names the silence');
  assert.equal(state.launchBackoff[`silent-rt:${work.id}`]?.failures, 1, 'the silent runtime backs off as a failed launch');
  assert.equal(state.actions[earlyExitKey(work)]?.state, 'failed', 'the launch failure incident is recorded');
  await until(() => !liveRuns().some(entry => entry.role === 'worker'), 'silent worker run removed from liveRuns', 10_000, 25);
  await until(() => { try { process.kill(silentPid, 0); return false; } catch { return true; } }, 'silent-rt stub process exited', 10_000, 25);

  // In the next cycle, the item is redispatched fresh onto logged-rt (which logs a line).
  now += 1_000;
  await cycle();
  const epoch2 = await item();
  assert.equal(epoch2.epoch, 2, 'the item was redispatched in the next cycle');
  assert.ok(epoch2.lease, 'epoch 2 holds the lease');
  await until(async () => (await readFile(join(homes.get('logged-rt')!, 'started'), 'utf8').catch(() => '')).trim().length > 0, 'logged-rt stub process started', 30_000, 50);

  // Past another 6 minutes, the session that logged a line is unaffected.
  now = await startedAt(2) + 6 * minute;
  await cycle();
  const stillRunning = await item();
  assert.equal(stillRunning.epoch, 2, 'logged session stays on epoch 2');
  assert.ok(stillRunning.lease, 'logged session keeps its lease past 5 minutes');
  const secondSession = stillRunning.sessions?.find(entry => entry.id.endsWith(':2'));
  assert.equal(secondSession?.state, 'running', 'logged session stays running');
});
