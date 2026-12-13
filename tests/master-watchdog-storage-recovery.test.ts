import { test } from 'node:test';
import assert from 'node:assert/strict';
import { spawn, type ChildProcess } from 'node:child_process';
import { EventEmitter } from 'node:events';
import { randomUUID } from 'node:crypto';
import { readdir, readFile, mkdir, writeFile } from 'node:fs/promises';
import { join } from 'node:path';
import { fileURLToPath } from 'node:url';
import { useTestStore } from './helpers/test-store.js';
import { temporaryDirectory } from './helpers/temp-dirs.js';
import { loopConfigWithToken, loopEffects, loopState } from './helpers/loop-fixture.js';
import { workFixture } from './helpers/work-fixture.js';
import { retriedSnapshot } from '../src/daemon/effects.js';
import { cycleFailureIncident, snapshotWaitSource } from '../src/daemon/liveness.js';
import { runDaemon } from '../src/daemon/run.js';
import { deployUnitText, loopUnitText } from '../src/install/loop-unit-files.js';
import { alignLoopUnit } from '../src/install/loop-unit.js';
import { loopSnapshotTimeoutMs } from '../src/cli/master/loop.js';
import { coordinationViewHeader } from '../src/server/work-view.js';
import { loopPresenceHeader } from '../src/model/loop-presence.js';
import type { Work } from '../src/model.js';
import type { Store } from '../src/store.js';

// GY-5882: repeated master snapshot stalls and watchdog core dumps consumed shared storage and
// interrupted delivery across installs. These tests reproduce the measured wait (two 30 s read
// attempts inside one cycle), the systemd watchdog SIGABRT that followed, and the unit that now
// bounds the read and writes no core.

const timeoutError = () => Object.assign(new Error('The operation was aborted due to timeout'), { name: 'TimeoutError' });
const iso = () => new Date().toISOString();

// ---- The generated service: bounded restart, no core amplification --------------------------------

test('unit:master-watchdog-storage-recovery — the generated loop and deploy units bound core writes while keeping watchdog restart and the packaged example in step', async () => {
  const input = { root: '/home/op/repo', cliPath: '/home/op/repo/bin/mainworks.mjs', repository: 'owner/repo', intervalSeconds: 20, execPath: '/usr/bin/node' };
  for (const [name, text] of [['loop', loopUnitText(input)], ['deploy', deployUnitText(input)]] as const) {
    assert.match(text, /^LimitCORE=0$/m, `${name} unit writes no core on a watchdog SIGABRT`);
    assert.match(text, /^Restart=always$/m, `${name} unit still restarts`);
    assert.match(text, /^RestartSec=\d+$/m, `${name} unit keeps its bounded restart delay`);
  }
  const loop = loopUnitText(input);
  assert.match(loop, /^WatchdogSec=\d+$/m, 'the hung-loop watchdog remains');
  assert.match(loop, /^NotifyAccess=all$/m, 'the loop can still feed the watchdog');
  assert.match(loop, /^StartLimitIntervalSec=0$/m, 'restart retry stays bounded by backoff and the watchdog, not a dead unit');
  const example = await readFile(new URL('../examples/master/mainworks-master.service', import.meta.url), 'utf8');
  assert.match(example, /^LimitCORE=0$/m, 'the hand-copied packaged unit carries the same core bound');
});

test('unit:master-watchdog-storage-recovery — an upgrade reconciles a unit written before the core bound and the deploy unit beside it', async () => {
  const directory = await temporaryDirectory('watchdog-unit-upgrade');
  const root = join(directory, 'repo'), home = join(directory, 'home'), installDir = join(home, 'mainworks', 'owner-project');
  const unitDirectory = join(home, '.config', 'systemd', 'user');
  await mkdir(join(root, '.mainworks'), { recursive: true });
  await mkdir(join(root, 'bin'), { recursive: true });
  await mkdir(unitDirectory, { recursive: true });
  await writeFile(join(root, '.mainworks', 'master.json'), '{}\n');
  await writeFile(join(root, 'bin', 'mainworks.mjs'), '#!/usr/bin/env node\n');
  const input = { root, cliPath: join(root, 'bin', 'mainworks.mjs'), repository: 'owner/project', intervalSeconds: 20, execPath: '/usr/bin/node', installDir, unit: 'mainworks-master-owner-project.service' };
  // An install from before GY-5882: same unit, no core bound; the deploy unit is stale in the same way.
  const oldLoop = loopUnitText(input).replace(/^LimitCORE=0\n/m, '');
  const oldDeploy = deployUnitText(input).replace(/^LimitCORE=0\n/m, '');
  await writeFile(join(unitDirectory, input.unit), oldLoop);
  await writeFile(join(unitDirectory, 'mainworks-deploy-owner-project.service'), oldDeploy);
  const calls: string[][] = [];
  const host = { home, platform: 'linux' as const, temporaryDirectories: [], run: (command: string, args: string[]) => {
    calls.push([command, ...args]);
    return args.includes('is-enabled') ? 'enabled' : args.includes('is-active') ? 'active' : '';
  } };
  const aligned = await alignLoopUnit(input, host);
  assert.equal(aligned.wrote, 'updated');
  assert.equal(await readFile(join(unitDirectory, input.unit), 'utf8'), loopUnitText(input), 'the installed loop unit gains LimitCORE=0');
  assert.equal(await readFile(join(unitDirectory, 'mainworks-deploy-owner-project.service'), 'utf8'), deployUnitText(input), 'the deploy unit is reconciled too');
  // A second alignment finds both current and changes nothing.
  const again = await alignLoopUnit(input, { ...host, run: () => { throw new Error('a current unit must not be rewritten'); } });
  assert.equal(again.wrote, 'unchanged');
});

// ---- The snapshot wait and watchdog behavior ------------------------------------------------------

test('unit:master-watchdog-storage-recovery — one snapshot timeout is not retried; a connection failure is, and the loop records unit, revision and wait source', async () => {
  const { config: master } = await loopConfigWithToken('watchdog-snapshot-wait', { url: 'http://127.0.0.1:9' });
  const host = new EventEmitter() as unknown as NodeJS.Process;
  let reads = 0;
  const once = { intervalMs: 5, identity: { pid: process.pid, host: 'machine-a' }, signals: ['SIGUSR2'] as NodeJS.Signals[], process: host, log: () => {}, supervisorUnit: 'mainworks-master-cortex.service' };
  const state = loopState(master), beats: string[] = [];
  const loaded = 'a'.repeat(40);
  const result = await runDaemon(master, state, loopEffects({
    loadedRelease: { commit: loaded, dirty: false },
    snapshot: retriedSnapshot(async () => { reads += 1; if (reads === 1) throw timeoutError(); host.emit('SIGUSR2'); return { work: [], now: iso() }; }, () => 1),
    notify: async beat => { beats.push(beat); },
  }), { ...once, environment: { NOTIFY_SOCKET: '/run/systemd/notify', WATCHDOG_USEC: '180000000' } });
  assert.equal(reads, 2, 'the timed-out read was not repeated; the next cycle made one fresh read');
  assert.equal(result.failed.length, 1, 'one timeout is one failed cycle, not a doubled read');
  assert.deepEqual(beats, ['ready', 'alive', 'alive'], 'a failed cycle reports real progress, so a stalled read no longer trips the watchdog');
  const failure = state.failures.last!;
  assert.equal(failure.phase, 'cycle');
  assert.equal(failure.call, 'snapshot');
  assert.equal(failure.unit, 'mainworks-master-cortex.service', 'the failure names the exact unit');
  assert.equal(failure.revision, loaded, 'and the exact loaded revision');
  assert.equal(failure.wait, 'snapshot read timeout', 'and the wait source');
  assert.match(failure.reason, /aborted due to timeout/);
  assert.match(cycleFailureIncident({ ...state.failures, consecutive: 3 })!, /unit mainworks-master-cortex\.service, revision a{12}, wait snapshot read timeout/);
  // A connection failure is still retried once inside the cycle: the transient case the retry exists for.
  let transient = 0;
  const recovered = await runDaemon(master, loopState(master), loopEffects({ snapshot: retriedSnapshot(async () => {
    transient += 1; if (transient === 1) throw Object.assign(new Error('connect ECONNREFUSED'), { code: 'ECONNREFUSED' }); return { work: [], now: iso() };
  }, () => 1) }), { ...once, once: true, signals: [], process: undefined });
  assert.equal(transient, 2, 'a refused connection is tried again');
  assert.deepEqual(recovered.failed, []);
  assert.equal(snapshotWaitSource(timeoutError()), 'snapshot read timeout');
  assert.equal(snapshotWaitSource(Object.assign(new Error('canceling statement due to statement timeout'), { code: '57014' })), 'database statement timeout');
  assert.equal(snapshotWaitSource(Object.assign(new Error('connect ECONNREFUSED'), { code: 'ECONNREFUSED' })), 'control plane connection');
  assert.ok(loopSnapshotTimeoutMs < 60_000, 'the loop read fits inside the old 60 s cycle wait');
});

test('integration:master-watchdog-storage-recovery — a real master process that never answers is still restarted by its watchdog within the window, and with the unit\'s core bound it leaves no core behind', async () => {
  const child = fileURLToPath(new URL('./fixtures/master-watchdog-child.ts', import.meta.url));
  const coreLimit = /^LimitCORE=(\d+)$/m.exec(loopUnitText({ root: '/repo', cliPath: '/repo/bin/mainworks.mjs', repository: 'owner/repo', intervalSeconds: 20, execPath: '/usr/bin/node' }))![1]!;
  assert.equal(coreLimit, '0');
  const working = await temporaryDirectory('watchdog-core');
  const start = () => spawn('/bin/sh', ['-c', 'ulimit -c "$1" && shift && exec "$@"', 'sh', coreLimit, process.execPath, '--import', import.meta.resolve('tsx'), child, 'hang'],
    { cwd: working, stdio: ['ignore', 'ignore', 'pipe', 'ipc'] });
  const waitForBeat = (process: ChildProcess) => new Promise<string>((resolve, reject) => {
    const timer = setTimeout(() => reject(new Error('the child sent no supervisor beat')), 5_000);
    process.once('message', message => { clearTimeout(timer); resolve(String((message as { beat?: string }).beat ?? '')); });
  });
  let restarts = 0;
  for (let attempt = 0; attempt < 2; attempt++) {
    const process = start();
    assert.equal(await waitForBeat(process), 'ready', 'the hung master starts and reports ready');
    const outcome = await Promise.race([
      new Promise<'alive'>(resolve => process.once('message', message => { if ((message as { beat?: string }).beat === 'alive') resolve('alive'); })),
      new Promise<'recovered'>(resolve => setTimeout(() => resolve('recovered'), 1_500)),
    ]);
    // The test's supervisor is systemd: no beat for the window is a SIGABRT, and a restart follows.
    if (outcome === 'alive') { process.kill('SIGKILL'); assert.fail('a genuinely hung master fed the watchdog'); }
    const exited = new Promise<number | null>(resolve => process.once('exit', (status, signal) => resolve(signal ? null : status)));
    process.kill('SIGABRT');
    assert.equal(await exited, null, 'the watchdog signal ended the process');
    restarts += 1;
  }
  assert.equal(restarts, 2, 'the supervisor restarted the hung master each time');
  const cores = (await readdir(working)).filter(name => /^core(\.|$)|\.core$/.test(name));
  assert.deepEqual(cores, [], 'no core file was written into the project working directory');
});

test('integration:master-watchdog-storage-recovery — a real process whose snapshot keeps timing out keeps reporting progress instead of entering a watchdog restart storm', async () => {
  const child = fileURLToPath(new URL('./fixtures/master-watchdog-child.ts', import.meta.url));
  const working = await temporaryDirectory('watchdog-repeated-snapshot');
  const childProcess = spawn(process.execPath, ['--import', import.meta.resolve('tsx'), child, 'fail'], { cwd: working, stdio: ['ignore', 'ignore', 'pipe', 'ipc'] });
  const beats: string[] = [];
  const done = new Promise<void>((resolve, reject) => {
    const timer = setTimeout(() => reject(new Error(`too few alives: ${beats.join(', ')}`)), 8_000);
    childProcess.on('message', message => {
      const beat = (message as { beat?: string }).beat;
      if (beat) beats.push(beat);
      if (beats.filter(entry => entry === 'alive').length >= 3) { clearTimeout(timer); resolve(); }
    });
  });
  await done;
  assert.deepEqual(beats.slice(0, 4), ['ready', 'alive', 'alive', 'alive'], 'each failed snapshot is a completed failure the watchdog sees');
  assert.equal(childProcess.exitCode, null, 'the process was never restarted or killed by its watchdog');
  const exited = new Promise<number | null>(resolve => childProcess.once('exit', status => resolve(status)));
  childProcess.kill('SIGTERM');
  assert.equal(await exited, 0, 'the loop stops cleanly on SIGTERM');
});

// ---- The snapshot read itself: representative history under concurrent install reads ------------

const ITEMS = 80, HEADS = 8, DISPATCH = 24, QUEUE = 24;

function ledgerItem(index: number, now: Date): Work {
  const id = randomUUID(), key = `GY-S${index + 1}`, at = now.toISOString();
  const sha = (head: number) => `${index.toString(16).padStart(4, '0')}${head.toString(16).padStart(4, '0')}`.padEnd(40, 'a');
  const evidence = Array.from({ length: HEADS }, (_, head) => ({
    id: randomUUID(), proof: ['integration:alpha', 'integration:beta', 'e2e:gamma'][head % 3]!, sha: sha(head), baseSha: 'b'.repeat(40), policyRevision: 1,
    producer: 'proof-runner', trusted: true, result: 'pass', executed: 3, skipped: 0, at, environment: 'node 24',
    scopeFiles: Array.from({ length: 40 }, (_, file) => `src/module-${file}/part-${index}.ts`),
    artifacts: Array.from({ length: 3 }, (_, n) => ({ kind: 'report', label: `report ${n}`, mediaType: 'application/json', size: 10_000, digest: `sha256:${'d'.repeat(64)}`, availability: 'available' })),
  }));
  const dispatch = Array.from({ length: DISPATCH }, (_, n) => ({ id: randomUUID(), kind: n % 2 ? 'review' : 'producer', sha: sha(n % HEADS), baseSha: 'b'.repeat(40), policyRevision: 1, pr: index + 1, requestedAt: at, reason: 'submitted head', state: 'cancelled', resolvedAt: at, resolution: 'head changed', ...(n % 2 ? { provider: 'github' } : { group: 'integration', proofs: ['integration:alpha'] }) }));
  const work = workFixture({
    id, key, title: `Coordination history ${key}`, description: 'A long-lived item with the histories a live ledger accumulates. '.repeat(10), priority: index % 3,
    criteria: [{ id: 'AC-1', text: 'Behaves', proofs: ['integration:alpha'] }], policy: { checks: ['test', 'typecheck'], review: true }, stage: (['build', 'review', 'test', 'merge'] as const)[index % 4],
    revision: 300, createdAt: at, updatedAt: at, stageEnteredAt: at, epoch: 2, implementers: ['worker-a'], submission: { epoch: 2, pr: index + 1 },
    candidate: { sha: sha(HEADS - 1), baseSha: 'b'.repeat(40), pr: index + 1, branch: `mainworks/gy-${index + 1}-2`, author: 'worker-a' }, evidence,
    observation: { at, candidate: { sha: sha(HEADS - 1), baseSha: 'b'.repeat(40), pr: index + 1 }, files: ['src/server/index.ts'], checks: [{ name: 'test', conclusion: 'success' }], reviews: [], draft: false, prState: 'open', mergeable: true, baseTip: 'b'.repeat(40), baseTipContained: true,
      scopeFiles: Array.from({ length: 150 }, (_, file) => ({ path: `src/generated/file-${file}.ts`, sha: 'e'.repeat(40), base: 'f'.repeat(40), status: 'unchanged' })) },
    gates: [{ name: 'build', passed: true, reasons: [] }],
  } as never);
  work.autoDispatch = { review: null, producers: [], history: dispatch as never };
  work.actionQueue = { actions: [], history: Array.from({ length: QUEUE }, (_, n) => ({ id: `row-${n}`, kind: 'dispatch', work: id, key, state: 'done', inputs: { kind: 'dispatch' }, history: [{ at, event: 'finished', requester: 'mainworks', executor: 'executor-a', result: 'done', reason: 'complete' }] })) } as never;
  work.sessions = Array.from({ length: 8 }, (_, n) => ({ id: `finished-${n}`, kind: 'implementation', principal: 'worker-a', runtime: 'claude', host: 'machine-a', subject: key, startedAt: at, updatedAt: at, endedAt: at, state: 'finished', outcome: 'done' })) as never;
  return work;
}

let testStore: Store, testOrigin: string;
useTestStore('master-watchdog-storage-recovery', { credentials: [{ id: 'coordinator', role: 'coordinator', token: 'c'.repeat(40) }] }, ctx => {
  ({ store: testStore, url: testOrigin } = ctx);
});

async function snapshotWorkload(store: Store, origin: string) {
  const now = new Date();
  for (let index = 0; index < ITEMS; index++) {
    const item = ledgerItem(index, now);
    await store.pool.query('INSERT INTO work_items(id,document) VALUES($1,$2)', [item.id, JSON.stringify(item)]);
    await store.pool.query('INSERT INTO jobs(work_id) VALUES($1)', [item.id]);
  }
  const read = async () => {
    const started = performance.now();
    const response = await fetch(`${origin}/api/work-snapshot`, { headers: { Authorization: `Bearer ${'c'.repeat(40)}`, [coordinationViewHeader]: 'coordination', [loopPresenceHeader]: '20' }, signal: AbortSignal.timeout(30_000) });
    const text = await response.text();
    assert.equal(response.status, 200, text.slice(0, 300));
    return { body: JSON.parse(text), ms: performance.now() - started, bytes: text.length };
  };
  await read(); // warm up plans and connections
  // Eight concurrent reads stand in for the installs that share this host; each must complete bounded.
  const runs = await Promise.all(Array.from({ length: 8 }, read));
  const slowest = Math.max(...runs.map(run => run.ms));
  console.log(`[master-watchdog-storage-recovery] ${ITEMS} items with ${HEADS} heads each: 8 concurrent coordination reads, slowest ${slowest.toFixed(0)} ms, ${Math.max(...runs.map(run => run.bytes))} bytes`);
  assert.ok(slowest < 5_000, `the slowest concurrent coordination snapshot took ${slowest.toFixed(0)} ms`);
  for (const { body } of runs) {
    assert.equal(body.view, 'coordination');
    assert.equal(body.work.length, ITEMS, 'every open item is present');
    for (const item of body.work as Work[]) {
      assert.ok(item.stage && item.gates && item.criteria, 'the decision fields survive the bounded read');
      assert.equal((item.observation as { scopeFiles?: unknown }).scopeFiles, undefined, 'per-file scope stays out of the loop read');
      assert.ok(item.autoDispatch!.history.length <= 20);
    }
  }
}

test('integration:master-watchdog-storage-recovery — the coordination snapshot of representative histories completes bounded for concurrent install reads', async () => {
  await snapshotWorkload(testStore, testOrigin);
});
