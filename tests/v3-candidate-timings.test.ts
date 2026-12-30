import assert from 'node:assert/strict';
import { mkdirSync, writeFileSync } from 'node:fs';
import { join } from 'node:path';
import test from 'node:test';
import { defaultChildRun, type ChildRun } from '../src/child-runner.js';
import { trialAttemptLog, type TrialAttempt } from '../src/merge-writer/trial-attempt-log.js';
import { runTrialAttempt, trialWaitReporter } from '../src/merge-writer/trial.js';
import { gateTimingCollector, timingReport } from '../src/daemon/v3-candidate-timings.js';
import { remoteShardSession, trialE2eOnHosts, type HostReading, type ShardSshSession } from '../src/merge-writer/remote-shards.js';
import type { TrialE2eCase } from '../src/merge-writer/e2e-trial.js';
import { patchEnv } from './helpers/env.js';
import { temporaryDirectory } from './helpers/temp-dirs.js';
import { gitIdentity, mergeGateConfigFixture } from './helpers/merge-writer-cycle.js';

const git = async (cwd: string, ...args: string[]) =>
  String(await defaultChildRun('git', ['-C', cwd, ...args], { env: { ...process.env, ...gitIdentity } })).trim();

test('unit:tests/v3-candidate-timings \u2014 a deliberately slow remote shard is identifiable, with overlap kept as overlap', () => {
  // Disposable fixture: one trial's step and wait measurements, two local shards running beside one slow remote shard.
  const timing = gateTimingCollector();
  for (const [step, durationMs] of [['checkout', 12_000], ['install: repository image', 30_000], ['install', 45_000], ['selection', 2_000],
    ['build', 60_000], ['tests: 4 lanes, breadth 2', 0], ['tests: shard 1', 115_000], ['tests: shard 2', 96_000],
    ['tests: shard 3 on gpu-box', 400_000], ['tests: e2e', 180_000], ['waiting for a trial container: slots busy', 90_000],
    ['waiting for a trial container: slots busy', 40_000], ['waiting for a free build machine: merge trials go first', 25_000]] as const)
    timing.onTiming(step, durationMs);
  const lines = timingReport({ steps: timing.steps, setupMs: 2_100, wallMs: 651_000, trialMs: 640_000, cleanupMs: 3_200,
    e2eCases: [{ durationMs: 60_000 }, { durationMs: 45_000, host: 'gpu-box' }, {}, { durationMs: 30_000 }, { durationMs: 45_000 }] });
  const text = lines.join('\n');
  assert.match(text, /timings: total 656\.3s = setup 2\.1s \+ wall 651s \+ cleanup 3\.2s, trial 640s/);
  assert.match(text, /setup: install 45s, checkout 12s/);
  assert.match(text, /image: install: repository image 30s/);
  assert.match(text, /selection: selection 2s/);
  assert.match(text, /build: build 60s/);
  assert.match(text, /shards local 2 shards sum 211s, slowest tests: shard 1 115s; remote 1 shard sum 400s, slowest tests: shard 3 on remote 400s \(remote\)/);
  assert.match(text, /queue\/wait local: waiting for a trial container: slots busy 130s \(2\u00d7\)/);
  assert.match(text, /queue\/wait remote: waiting for a free build machine: merge trials go first 25s/);
  assert.match(text, /e2e lane tests: e2e 180s; e2e cases 4 of 5 timed, sum 180s, slowest case #1 60s \(remote 1, sum 45s\)/);
  assert.match(text, /timings: remote e2e none measured; remote wait unknown/);
  assert.match(text, /local 3, sum 135s, slowest 60s; remote 1, sum 45s, slowest 45s/);
  assert.match(text, /longest step tests: shard 3 on remote 400s \(remote\)/);
  assert.match(text, /step times sum 1095s over wall 651s \(steps may overlap/);
  assert.ok(lines.every(line => line.length < 400), 'every timing line is bounded');
  assert.ok(!text.includes('gpu-box'), 'no host name in the report');
  // A host alias named in the middle of a label never reaches the report either.
  const midLabel = timingReport({ steps: [{ step: 'image pull skipped on gpu-box (busy)', durationMs: 3_000 }] }).join('\n');
  assert.ok(!midLabel.includes('gpu-box'), 'a mid-label host alias is dropped');
  assert.match(midLabel, /image: image pull skipped on remote \(busy\) 3s/);
  // Host labels in free-form placement steps are counted, never named, and add no time.
  const placement = timingReport({ steps: [{ step: 'placement: skipped gpu-box (load 8 on 8 cores)', durationMs: 0 }, { step: 'tests: proof runner on gpu-box', durationMs: 5_000 }] });
  assert.match(placement.join('\n'), /other steps 1, longest 5s/);
  assert.ok(!placement.join('\n').includes('gpu-box'));
  // A placement step that did take time is counted and named without its host.
  const named = timingReport({ steps: [{ step: 'placement: chose gpu-box', durationMs: 1_000 }] });
  assert.match(named.join('\n'), /placement steps 1 \(host detail withheld\)/);
  assert.ok(!named.join('\n').includes('gpu-box'));
  // Paths, endpoints and URLs in a step label never reach the report.
  const leaky = timingReport({ steps: [{ step: 'checkout: git at /opt/mainworks/repo https://secret.invalid/x', durationMs: 2_000 }, { step: 'tests: shard 1 on gpu-box', durationMs: 3_000 }] });
  const leakyText = leaky.join('\n');
  assert.doesNotMatch(leakyText, /\/opt|secret\.invalid|https/);
  assert.match(leakyText, /timings: shards local none measured; remote 1 shard sum 3s, slowest tests: shard 1 on remote 3s \(remote\)/);
  // A wait label naming a holder, a host or a slash-free endpoint in any position is redacted on the queue lines too.
  const waits = timingReport({ steps: [
    { step: 'waiting for a trial container: mw-a holds the last free slot', durationMs: 90_000 },
    { step: 'waiting for a trial container: contact build-pool.internal:2020', durationMs: 1_000 },
    { step: 'waiting for a free build machine: merge trials go first', durationMs: 25_000 },
  ] }).join('\n');
  assert.ok(!waits.includes('mw-a') && !waits.includes('build-pool') && !waits.includes('2020'), 'holder, host and endpoint stay out of the wait lines');
  assert.match(waits, /queue\/wait local: waiting for a trial container: \(detail withheld\) 91s/);
  assert.match(waits, /queue\/wait remote: waiting for a free build machine: merge trials go first 25s/);
});

test('unit:tests/v3-candidate-timings \u2014 measurements the trial never made stay unknown, never guessed', () => {
  assert.deepEqual(timingReport({ steps: [], wallMs: 1_000, cleanupMs: 5 }),
    ['timings: total unknown = setup unknown + wall 1s + cleanup 0s, trial unknown', 'timings: no step measurements; e2e unknown']);
  assert.match(timingReport({ steps: [{ step: 'checkout', durationMs: 1_000 }], trialMs: 2_000, e2eCases: [{}, {}] }).join('\n'), /e2e cases 0 of 2 timed, unknown/);
  // A non-measurement (negative or not a number) is not a time: setup falls back to the one valid step, and no NaN ever prints.
  const invalid = timingReport({ steps: [{ step: 'install', durationMs: -5 }, { step: 'build', durationMs: Number.NaN }, { step: 'checkout', durationMs: 1_000 }] });
  assert.match(invalid.join('\n'), /setup: checkout 1s/);
  assert.ok(!invalid.join('\n').includes('NaN'));
  assert.match(timingReport({ steps: [{ step: 'install', durationMs: -5 }, { step: 'build', durationMs: Number.NaN }] }).join('\n'), /no step measurements/);
  // Queue/wait with nothing measured stays unknown; queue steps with no time add nothing.
  assert.match(timingReport({ steps: [{ step: 'checkout', durationMs: 1_000 }, { step: 'waiting for base build', durationMs: 0 }] }).join('\n'), /queue\/wait local: unknown/);
  assert.match(timingReport({ steps: [{ step: 'checkout', durationMs: 1_000 }, { step: 'waiting for base build', durationMs: 4_000 }] }).join('\n'), /queue\/wait local: waiting for base build 4s/);
});

test('unit:tests/v3-candidate-timings — arbitrary labels and invalid measurements cannot enter diagnostics', () => {
  for (const step of ['tests: echo PRIVATE', 'build PRIVATE', 'waiting for base build PRIVATE',
    'waiting for a trial container: PRIVATE\nmore', 'tests: shard 2 PRIVATE', 'PRIVATE.internal', 'image PRIVATE']) {
    const lines = timingReport({ steps: [{ step, durationMs: 3000 }, { step: 'install', durationMs: Infinity },
      { step: 'tests: shard 4 on image-worker', durationMs: 2000 }], setupMs: -1, wallMs: NaN, trialMs: Infinity,
      e2eCases: [{ durationMs: Infinity }, { durationMs: -1 }] });
    assert.doesNotMatch(lines.join('\n'), /PRIVATE|image-worker|Infinity|NaN|-1s/);
    assert.match(lines.join('\n'), /remote 1 shard sum 2s/);
    assert.match(lines.join('\n'), /step times sum 5s over wall unknown/);
    assert.ok(lines.every(line => line.length < 400 && !line.includes('\n')));
  }
});

test('unit:tests/v3-candidate-timings — a child without timing hooks still reports the slot holder and resumes its step', async () => {
  const steps: string[] = [];
  const waiting = 'waiting for a trial container: the machine-wide cap of 1 trial containers is reached (held by sweep of an earlier commit)';
  const run: ChildRun = async (_command, _args, options) => {
    options?.onStderr?.('mainworks trial container: wait');
    options?.onStderr?.('ing: the machine-wide cap of 1 trial containers is reached (held by sweep of an earlier commit)\n');
    assert.deepEqual(steps, [waiting], 'the holder is visible while the child is queued');
    options?.onStderr?.('mainworks trial container: start');
    options?.onStderr?.('ing\n');
    return 'ok';
  };
  const attempt = {
    input: { onStep: (step: string) => steps.push(step) }, run,
    cpu: { sample: () => null, finish: () => {} },
    worktree: '.', env: {}, remaining: () => 1000, now: () => 0,
    deadline: 1000, isTimedOut: () => false, stepLabel: 'tests', log: [] as string[],
  };
  const result = await trialAttemptLog(attempt as unknown as TrialAttempt).child('tests', 'fixture', []);
  assert.equal(result.ok, true);
  assert.equal(result.status, 0);
  assert.equal(result.out, 'ok');
  assert.deepEqual(steps, [waiting, 'tests']);
});

test('unit:tests/v3-candidate-timings — independent launcher streams close only their own waits', () => {
  let tick = 0;
  const durations: number[] = [];
  const waits = trialWaitReporter((_, ms) => durations.push(ms), () => tick);
  const first = waits.launcher(undefined, () => 'tests'), second = waits.launcher(undefined, () => 'tests');
  first('mainworks trial container: waiting: slots busy\n');
  tick = 10;
  second('mainworks trial container: waiting: slots busy\n');
  tick = 20;
  first('mainworks trial container: waiting: pressure\n');
  second('mainworks trial container: starting\n');
  assert.deepEqual(durations, [10]);
  tick = 70;
  first.finish();
  waits.flush();
  assert.deepEqual(durations, [10, 70]);
});

test('unit:tests/v3-candidate-timings \u2014 concurrent lanes never close each other\u2019s waits, and a wait pending at the end is reported', () => {
  const waits: { step: string; durationMs: number }[] = [];
  let tick = 0;
  const reporter = trialWaitReporter((step, durationMs) => waits.push({ step, durationMs }), () => tick);
  const onStep = reporter.wrap(undefined)!;
  // The e2e lane names its step and then waits for a trial container; the wait's resume is the e2e lane's step.
  onStep('tests: e2e');
  tick += 10;
  onStep('waiting for a trial container: mw-a holds the last free slot');
  tick += 90;
  // The test lane's shard progress and its next step must not close the e2e lane's container wait.
  onStep('tests: shard 1', { tests: { passed: 1, failed: 0, files: 1 } });
  tick += 5;
  onStep('tests: check selection');
  tick += 5;
  assert.deepEqual(waits, [], 'a concurrent lane\u2019s progress leaves the container wait open');
  // The container starts and the launcher's own `starting` line puts the e2e lane's step back marked `started`:
  // only now does the wait close, with its true length.
  onStep('tests: e2e', { started: true });
  assert.deepEqual(waits, [{ step: 'waiting for a trial container: mw-a holds the last free slot', durationMs: 100 }]);
  // A sequential wait still closes at the next step.
  tick += 10;
  onStep('waiting for base build');
  tick += 40;
  onStep('build');
  assert.deepEqual(waits, [waits[0]!, { step: 'waiting for base build', durationMs: 40 }]);
  // A container wait still pending when the attempt ends is flushed, not dropped.
  tick += 10;
  onStep('waiting for a trial container: slots busy');
  tick += 30;
  reporter.flush();
  assert.deepEqual(waits, [waits[0]!, waits[1]!, { step: 'waiting for a trial container: slots busy', durationMs: 30 }]);
  const reported: { step: string; durationMs: number }[] = waits;
  assert.ok(reported.every(entry => entry.step.startsWith('waiting for') && entry.durationMs >= 0));
});

test('unit:tests/v3-candidate-timings \u2014 a bare re-label of the e2e step never closes a container wait, and a changed reason keeps one start time', () => {
  const waits: { step: string; durationMs: number }[] = [];
  let tick = 0;
  const reporter = trialWaitReporter((step, durationMs) => waits.push({ step, durationMs }), () => tick);
  const onStep = reporter.wrap(undefined)!;
  // The e2e lane opens a container wait; the launcher re-prints it twice with changed reasons (holders, pressure).
  onStep('tests: e2e');
  tick += 10;
  onStep('waiting for a trial container: mw-a holds the last free slot');
  tick += 100;
  onStep('waiting for a trial container: mw-b holds the last free slot');
  tick += 100;
  onStep('waiting for a trial container: memory pressure');
  tick += 100;
  // The test lane finishes first: finish() re-labels the step to the e2e lane with no report (GY-5144).
  // That is not the launcher's resume, so the wait must stay open and keep its original start time.
  onStep('tests: e2e');
  tick += 485;
  onStep('tests: shard 1', { tests: { passed: 1, failed: 0, files: 1 } });
  assert.deepEqual(waits, [], 'neither the re-label nor shard progress closes the container wait');
  // The container really starts: one wait, the full 785s, named with the reason it last showed.
  onStep('tests: e2e', { started: true });
  assert.deepEqual(waits, [{ step: 'waiting for a trial container: memory pressure', durationMs: 785 }]);
  // A non-container wait with a changed reason also stays one measurement.
  tick += 10;
  onStep('waiting for a free build machine: merge trials go first');
  tick += 30;
  onStep('waiting for a free build machine: capacity full');
  tick += 30;
  onStep('build');
  assert.deepEqual(waits, [waits[0]!, { step: 'waiting for a free build machine: capacity full', durationMs: 60 }]);
});

test('unit:tests/v3-candidate-timings \u2014 the trial measures queue/wait through onWait while execution steps keep onTiming', async () => {
  // A repository whose check passes once src/fixed exists; a kept base build that stalls lets a second pass wait for it.
  const root = await temporaryDirectory('candidate-wait-repo');
  await git(root, 'init', '-q', '-b', 'main');
  await git(root, 'config', 'user.name', 't');
  await git(root, 'config', 'user.email', 't@t');
  await git(root, 'config', 'commit.gpgsign', 'false');
  mkdirSync(join(root, 'src'), { recursive: true });
  writeFileSync(join(root, 'package.json'), JSON.stringify({ name: 'fixture', scripts: { build: 'true', test: 'node test.js' } }));
  writeFileSync(join(root, 'mainworks.json'), JSON.stringify({ delivery: { mode: 'local', mergeGate: { preMerge: [{ check: 'test', command: 'npm run test', source: 'script', reason: 'fixture' }], perCandidate: [] }, candidateSchedule: null, deploy: { adapter: 'command', project: null, uat: null, production: null } } }));
  writeFileSync(join(root, 'test.js'), `const { existsSync } = require('node:fs');\nconst ok = existsSync('src/fixed');\nconsole.log((ok ? 'ok' : 'not ok') + ' 1 - candidate-wait the fix holds');\nprocess.exit(ok ? 0 : 1);\n`);
  await git(root, 'add', '-A');
  await git(root, 'commit', '-q', '--allow-empty', '-m', 'base');
  const base = await git(root, 'rev-parse', 'HEAD');
  writeFileSync(join(root, 'src/fixed'), '');
  await git(root, 'add', '-A');
  await git(root, 'commit', '-q', '-m', 'fix');
  const sha = await git(root, 'rev-parse', 'HEAD');

  const localRun: ChildRun = async (command, args, options) => {
    options = { ...options, wrapper: undefined };
    if (command === 'git') return defaultChildRun(command, args, { ...options, env: { ...process.env, ...gitIdentity, ...options?.env } });
    if (command === 'npm' && args[0] === 'run' && args[1] === 'build') return '';
    if (command === 'npm' && (args[0] === 'test' || (args[0] === 'run' && args[1] === 'test'))) return 'ok 1 - candidate-wait the fix holds\n';
    return '';
  };
  const concBase = await temporaryDirectory('candidate-wait-base');
  let builds = 0, resumeConcBuild!: () => void;
  const firstEntered = new Promise<void>(resolve => { resumeConcBuild = resolve; });
  let concBuildGate!: () => void;
  const concRun: ChildRun = async (command, args, options) => {
    if (command === 'npm' && args[0] === 'run' && args[1] === 'build' && ++builds === 1) { resumeConcBuild(); await new Promise<void>(done => { concBuildGate = done; }); return ''; }
    return localRun(command, args, options);
  };
  const attempt = (run: ChildRun, onStep?: (step: string) => void, onTiming?: (step: string, durationMs: number) => void, onWait?: (step: string, durationMs: number) => void) =>
    runTrialAttempt({ root, base: concBase, mergeSha: sha, baseTip: base, changedFiles: ['src/fixed'], timeoutMs: 60_000, caches: true, secretScan: false,
      run, environment: { PATH: process.env.PATH! }, remote: { hosts: [] }, ...(onStep ? { onStep } : {}), ...(onTiming ? { onTiming } : {}), ...(onWait ? { onWait } : {}) });
  const first = attempt(concRun);
  await firstEntered;
  const waits: { step: string; durationMs: number }[] = [], timings: string[] = [];
  let waiting = false;
  const second = attempt(localRun, step => { if (step === 'waiting for base build') waiting = true; }, step => timings.push(step),
    (step, durationMs) => waits.push({ step, durationMs }));
  // Once the second pass is waiting for the stalled build, let the build finish.
  await new Promise<void>(done => { const poll = () => waiting ? done() : setTimeout(poll, 20); poll(); });
  concBuildGate();
  const [firstRun, secondRun] = await Promise.all([first, second]);
  assert.equal(firstRun.build, 'pass');
  assert.equal(secondRun.build, 'pass');
  assert.equal(builds, 1, 'the tip was built once for both passes');
  assert.ok(waits.length >= 1 && waits.every(entry => entry.step.startsWith('waiting for') && entry.durationMs >= 0), 'the wait was measured through onWait');
  assert.ok(timings.every(step => !step.startsWith('waiting for')), 'execution timing stays free of wait steps');
  // The same measurements read through the gate's collector: the wait is named, never folded into a step.
  const report = timingReport({ steps: waits.map(entry => ({ ...entry })), wallMs: 10_000 });
  assert.match(report.join('\n'), /queue\/wait local: waiting for base build [0-9.]+s/);
});

test('unit:tests/v3-candidate-timings \u2014 a disposable trial fixture makes a deliberately slow shard identifiable', async () => {
  // A real runTrialAttempt over a disposable repo whose check selects two test files, one per shard (groupSize 1);
  // the run fixture delays the first shard's runner, so the trial's own shard timings must name it as the slow one.
  const root = await temporaryDirectory('candidate-slow-shard-repo');
  await git(root, 'init', '-q', '-b', 'main');
  await git(root, 'config', 'user.name', 't');
  await git(root, 'config', 'user.email', 't@t');
  await git(root, 'config', 'commit.gpgsign', 'false');
  mkdirSync(join(root, 'tests'), { recursive: true });
  writeFileSync(join(root, 'package.json'), JSON.stringify({ name: 'fixture', scripts: { build: 'true', test: 'node tests/one.js' } }));
  writeFileSync(join(root, 'mainworks.json'), mergeGateConfigFixture(
    [{ check: 'test', command: 'npm run test', selection: { command: 'node select.js', pattern: '^tests/[^/]+\\.js$' } }]));
  writeFileSync(join(root, 'select.js'), '');
  writeFileSync(join(root, 'tests/one.js'), "console.log('ok 1 - slow-shard one holds');\n");
  writeFileSync(join(root, 'tests/two.js'), "console.log('ok 1 - slow-shard two holds');\n");
  await git(root, 'add', '-A');
  await git(root, 'commit', '-q', '-m', 'base');
  const base = await git(root, 'rev-parse', 'HEAD');
  const baseDirectory = await temporaryDirectory('candidate-slow-shard-base');

  let tick = Date.now();
  const run: ChildRun = async (command, args, options) => {
    options = { ...options, wrapper: undefined };
    if (command === 'git') return defaultChildRun(command, args, { ...options, env: { ...process.env, ...gitIdentity, ...options?.env } });
    if (command === 'node' && args[0] === 'select.js') return 'tests/one.js\ntests/two.js\n';
    if (command === 'npm' && args[0] === 'run' && args[1] === 'build') return '';
    if (command === 'npm' && args[0] === 'run' && args[1] === 'test') {
      // One fixture lane advances a synthetic clock, independent of host scheduling.
      if (args.some(arg => arg.endsWith('tests-1.txt'))) tick += 500;
      else if (args.some(arg => arg.endsWith('tests-2.txt'))) tick += 100;
      return 'ok 1 - slow-shard the shard holds\n';
    }
    return '';
  };
  const timing = gateTimingCollector();
  const result = await runTrialAttempt({ root, base: baseDirectory, mergeSha: await git(root, 'rev-parse', 'HEAD'), baseTip: base,
    changedFiles: ['tests/one.js'], timeoutMs: 60_000, caches: true, secretScan: false, groupSize: 1, run,
    now: () => tick, memory: async () => ({ totalBytes: 1024, availableBytes: 0 }),
    environment: { PATH: process.env.PATH! }, remote: { hosts: [] }, onTiming: timing.onTiming, onWait: timing.onTiming });
  assert.equal(result.build, 'pass');
  assert.deepEqual(result.tests.failed, []);
  const shards = timing.steps.filter(entry => /^tests: shard \d+/.test(entry.step));
  assert.equal(shards.length, 2);
  const slowest = shards.reduce((a, b) => b.durationMs > a.durationMs ? b : a);
  assert.equal(slowest.step, 'tests: shard 1');
  assert.equal(slowest.durationMs, 500);
  const report = timingReport({ steps: timing.steps, wallMs: result.durationMs });
  // The shards line itself names the slow shard, so the deliberate delay is identifiable in the report.
  assert.match(report.join('\n'), /shards local 2 shards sum 0\.6s, slowest tests: shard 1 0\.5s/);
  // The enclosing tests step spans both sequential shards.
  const longest = report.find(line => line.startsWith('timings: longest step'))!;
  assert.match(longest, /^timings: longest step tests 0\.6s$/);
  assert.ok(!report.join('\n').includes(' on '), 'no host or path detail in the report');
});

test('integration:v3-candidate-timings \u2014 two overlapping remote E2E lanes on the real dispatch path keep slow preparation apart from slow execution, with missing and failed records and cleanup', { timeout: 60_000 }, async t => {
  // Offline: the real remote session and dispatch over a fixture transport and child runner; a synthetic clock and hold points order the lanes.
  patchEnv({ HOME: await temporaryDirectory('remote-e2e-home'), MAINWORKS_CLUSTER_HOME: await temporaryDirectory('remote-e2e-cluster') }, t);
  const image = 'mainworks-warm:123456789abc-none', root = await temporaryDirectory('remote-e2e-root');
  // A helper without run-shard:3 returns its records through fetch-records.
  const verbs = ['probe:2', 'prepare-run:2', 'receive-image:2', 'run-shard:2', 'run-e2e:1', 'fetch-records:1', 'clean:1'];
  const readings: HostReading[] = ['west', 'east'].map(name => ({ name, cores: name === 'west' ? 16 : 8, busy: 0, steal: 0, celsius: null, limit: 90, away: false, verbs }));
  const transport: ShardSshSession = { async session(target, use) { return use([`mw@${target}`]); }, async close() {} };
  const held = new Map<string, () => void>(), cleaned: string[] = [];
  let tick = 0, gated = true, failing: Record<string, 'prepare' | 'run'> = {};
  const record = (id: string) => `${JSON.stringify({ proof: `e2e:${id}`, case: id, executed: 1, failed: 0, durationMs: 5 })}\n`;
  const records: Record<string, string> = { west: record('alpha'), east: record('beta') };
  const hold = (key: string) => gated ? new Promise<void>(resolve => held.set(key, resolve)) : Promise.resolve();
  const release = (key: string) => { const resume = held.get(key); assert.ok(resume, key); held.delete(key); resume(); };
  const until = async (ready: () => boolean, what: string) => { const stop = Date.now() + 20_000; while (!ready()) { assert.ok(Date.now() < stop, what); await new Promise(resolve => setTimeout(resolve, 1)); } };
  const run: ChildRun = async (command, args) => {
    const script = String(args.at(-1) ?? '');
    if (command === 'ssh') {
      const host = String(args[0]).replace(/^mw@/, '');
      if (script.startsWith('prepare-run ')) { await hold(`${host} prepare`); if (failing[host] === 'prepare') throw Object.assign(new Error('refused'), { status: 1 }); return `run run-${host}\n`; }
      if (script.startsWith('fetch-records ')) return records[host] ?? '';
      if (script.startsWith('clean ')) { cleaned.push(host); return ''; }
    }
    const host = command === 'sh' && script.includes('run-e2e run-') ? /mw@(east|west)/.exec(script)?.[1] : undefined;
    if (host) { await hold(`${host} run`); if (failing[host] === 'run') throw Object.assign(new Error('closed'), { status: 255, stdout: '', stderr: '' }); return 'ok\n'; }
    throw new Error(`the fixture runs no ${command}`);
  };
  const timing = gateTimingCollector();
  const open: NonNullable<Parameters<typeof trialE2eOnHosts>[1]> = async input => {
    const session = remoteShardSession({ withHostStep: input.withHostStep, root: input.root, sha: input.commit, image, run: input.run, deadline: input.deadline, transport, hosts: readings, warm: async () => image, silenceMs: 0 });
    return {
      hosts: readings,
      run: async (host: string, index: number, cases: readonly string[]): Promise<TrialE2eCase[]> => {
        const ended = await session.run(host, index, cases.map(proof => `e2e/cases/${proof.slice(4)}.json`), (list, out) => ['fixture', list, out], 4, 'run-e2e');
        return ended.records.split('\n').filter(line => line.trim()).map(line => JSON.parse(line) as TrialE2eCase);
      },
      close: () => session.close(),
    };
  };
  const proofs = ['e2e:alpha', 'e2e:beta', 'e2e:gamma'];
  const dispatch = () => trialE2eOnHosts({ root, commit: 'a'.repeat(40), proofs, run, deadline: Date.now() + 60_000, hosts: ['west', 'east'], onTiming: timing.onTiming, now: () => tick }, open);
  // Lane 1 prepares in 100 ms and runs 800 ms; lane 2 prepares in 400 ms and runs 100 ms, ending while lane 1 still runs.
  const first = dispatch();
  await until(() => held.has('west prepare') && held.has('east prepare'), 'both lanes prepare');
  tick = 100; release('west prepare');
  await until(() => held.has('west run'), 'lane 1 runs');
  tick = 400; release('east prepare');
  await until(() => held.has('east run'), 'lane 2 runs');
  tick = 500; release('east run');
  await until(() => timing.steps.some(entry => entry.step === 'tests: e2e remote lane 2 execution'), 'lane 2 ends');
  assert.ok(held.has('west run'), 'the lanes overlap');
  tick = 900; release('west run');
  const placed = await first;
  assert.deepEqual(placed.cases.map(entry => entry.proof).sort(), ['e2e:alpha', 'e2e:beta']);
  assert.deepEqual(placed.here, ['e2e:gamma']);
  assert.equal(placed.faults.length, 1);
  assert.deepEqual(timing.steps, [
    { step: 'tests: e2e remote groups', durationMs: 0 },
    { step: 'tests: e2e remote lane 2 preparation', durationMs: 400 },
    { step: 'tests: e2e remote lane 2 execution', durationMs: 100 },
    { step: 'tests: e2e remote lane 1 preparation', durationMs: 100 },
    { step: 'tests: e2e remote lane 1 execution', durationMs: 800 },
    { step: 'tests: e2e remote lane 1 missing 1', durationMs: 0 },
    { step: 'tests: e2e remote wall', durationMs: 900 },
    { step: 'tests: e2e remote cleanup', durationMs: 0 },
  ]);
  assert.deepEqual(cleaned.sort(), ['east', 'west']);
  const text = timingReport({ steps: timing.steps, wallMs: 1_000 }).join('\n');
  assert.ok(text.includes('timings: remote e2e selection unknown, groups 0s; 2 lanes wall 0.9s over lane sum 1.4s (lanes overlap; the sum is not elapsed time); preparation sum 0.5s, slowest lane 2 0.4s; execution sum 0.9s, slowest lane 1 0.8s; missing or failed records 1; remote wait unknown; cleanup 0s'), text);
  assert.match(text, /timings: longest step unknown/);
  // Whole words only: `slowest` contains `west`, which is the report's own wording, not a host.
  assert.doesNotMatch(text, /\b(?:east|west|alpha|beta|gamma)\b|mw@|run-/);
  // Failed preparation on one lane and failed execution on the other are counted apart; the prepared lane is still cleaned up.
  timing.steps.length = 0; cleaned.length = 0; gated = false; tick = 0; failing = { east: 'prepare', west: 'run' };
  const faulted = await dispatch();
  assert.deepEqual(faulted.cases, []);
  assert.deepEqual([...faulted.here].sort(), proofs);
  assert.equal(faulted.faults.length, 2);
  assert.deepEqual(timing.steps.map(entry => entry.step).sort(), ['tests: e2e remote cleanup', 'tests: e2e remote groups', 'tests: e2e remote lane 1 execution failed', 'tests: e2e remote lane 1 preparation', 'tests: e2e remote lane 2 preparation failed', 'tests: e2e remote wall']);
  assert.deepEqual(cleaned, ['west']);
  assert.match(timingReport({ steps: timing.steps }).join('\n'), /preparation sum 0s, slowest lane 1 0s, 1 failed; execution sum 0s, slowest lane 1 0s, 1 failed; missing or failed records 0; remote wait unknown/);
});
