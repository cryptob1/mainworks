import assert from 'node:assert/strict';
import { execFileSync, spawnSync } from 'node:child_process';
import { randomBytes } from 'node:crypto';
import { existsSync, mkdirSync, readFileSync, readdirSync, statSync, writeFileSync } from 'node:fs';
import { readdir } from 'node:fs/promises';
import { dirname, join } from 'node:path';
import test from 'node:test';
import { defaultChildRun, type ChildRun } from '../src/child-runner.js';
import { hostShimDigest, hostShimVerbs } from '../src/host-shim.js';
import { candidateGate } from '../src/daemon/v3-candidate-gate.js';
import { loadCase } from '../src/e2e/case.js';
import { runMergeTrial, type MergeTrialInput } from '../src/merge-writer/executor.js';
import type { TrialE2eCase } from '../src/merge-writer/e2e-trial.js';
import { computeLaneHosts, HostGoneError, mirrorName, remoteShardSession, trialE2eOnHosts, type HostReading, type ShardSshSession } from '../src/merge-writer/remote-shards.js';
import { patchEnv } from './helpers/env.js';
import { shardHosts, shardRepository } from './helpers/shard-hosts.js';
import { temporaryDirectory } from './helpers/temp-dirs.js';
import { scanFixtureGate, scanFixtureValue } from './helpers/v3-candidate-gate-scan.js';

async function fixture() {
  const root = join(await temporaryDirectory('v3-gate'), 'candidate');
  mkdirSync(root);
  const git = (...args: string[]) => execFileSync('git', ['-c', 'user.name=Test', '-c', 'user.email=test@example.invalid', ...args], { cwd: root, encoding: 'utf8' }).trim();
  const write = (name: string, value: unknown) => writeFileSync(join(root, name), JSON.stringify(value));
  git('init', '-q');
  mkdirSync(join(root, 'e2e/cases'), { recursive: true });
  for (const id of ['smoke', 'upgrade', 'page-guard', 'billing'])
    write('e2e/cases/' + id + '.json', { id, title: id, target: 'any', steps: [{ kind: 'command', name: 'Verify', run: 'node --version' }] });
  write('e2e/cases/protected.json', { id: 'protected', secrets: ['AUTH'] });
  write('mainworks.json', { gate: { core: ['smoke'] }, featureMap: {} });
  git('add', '.');
  git('commit', '-qm', 'verified');
  const base = git('rev-parse', 'HEAD');
  mkdirSync(join(root, 'web'));
  write('web/app.json', {});
  write('mainworks.json', { gate: { core: ['upgrade'] } });
  git('add', '.');
  git('commit', '-qm', 'proposal');
  const env = { MW_SCENARIO_TREE: root, MW_REVISION: git('rev-parse', 'HEAD'), MW_ENVIRONMENT: 'candidate',
    MW_PROOFS: JSON.stringify(['e2e:billing', 'e2e:billing@sha256:' + 'a'.repeat(64), 'dashboard-http']) };
  return { env, base };
}

const evidence = (proof: string): TrialE2eCase => ({ proof, case: proof.slice(4), executed: 1, failed: 0, durationMs: 17, target: 'http://fixture' });

/** Exercise the worker's placement and evidence collection with only the remote session replaced. */
async function dispatch(root: string, commit: string, proofs: string[], run: ChildRun = defaultChildRun,
  hosts = ['east', 'west'], answer: (host: string, group: readonly string[]) => TrialE2eCase[] = (_, group) => group.map(evidence)) {
  const batches: { host: string; proofs: string[] }[] = [];
  const deadline = Date.now() + 60_000;
  let closed = false;
  const result = await trialE2eOnHosts({ root, commit, proofs, run, deadline, hosts, keepGoing: true }, async input => {
    assert.equal(input.deadline, deadline);
    assert.equal(input.screenshots, true);
    assert.equal(input.keepGoing, true);
    return {
      hosts: hosts.map(name => ({ name, cores: name === 'large' ? 16 : 8, busy: 0, steal: 0, away: false, celsius: null, limit: 90 })),
      run: async (host, index, group) => {
        assert.equal(index, batches.length + 1);
        batches.push({ host, proofs: [...group] });
        return answer(host, group);
      },
      close: async () => { closed = true; },
    };
  });
  assert.ok(closed);
  assert.deepEqual([...result.cases.map(entry => entry.proof), ...result.here].sort(), [...proofs].sort());
  assert.equal(new Set(batches.map(batch => batch.host)).size, batches.length);
  for (const batch of batches) assert.deepEqual(batch.proofs, proofs.filter(proof => batch.proofs.includes(proof)));
  return { ...result, batches };
}

test('integration:v3-candidate-gate — balance committed fragments and retry only lost evidence', async () => {
  const { env } = await fixture();
  const root = env.MW_SCENARIO_TREE;
  const proofs = ['e2e:smoke', 'e2e:upgrade', 'e2e:billing', 'e2e:page-guard'];
  const fragment = join(root, 'e2e/cases/billing.d/extra.json');
  mkdirSync(dirname(fragment));
  writeFileSync(fragment, JSON.stringify(Array.from({ length: 2 }, () => ({ kind: 'command', run: 'exit 99' }))));
  execFileSync('git', ['-C', root, 'add', '.']);
  execFileSync('git', ['-C', root, '-c', 'user.name=Test', '-c', 'user.email=t@t', 'commit', '-qm', 'drop-ins']);
  const commit = execFileSync('git', ['-C', root, 'rev-parse', 'HEAD'], { encoding: 'utf8' }).trim();
  writeFileSync(fragment, 'invalid uncommitted edit');
  const expected = [{ host: 'large', proofs: ['e2e:billing'] }, { host: 'east', proofs: ['e2e:smoke', 'e2e:upgrade', 'e2e:page-guard'] }];
  const placed = await dispatch(root, commit, proofs, defaultChildRun, ['east', 'large']);
  assert.deepEqual(placed.batches, expected);
  assert.deepEqual(placed.here, []);
  assert.deepEqual(placed.faults, []);
  // Lose the last listing after the heavy case was already measured. An empty
  // directory is a successful Git read, whereas a failed read makes the plan incomplete.
  let lostListing = false;
  const partial: ChildRun = async (command, args, options) => {
    if (args[2] === 'ls-tree' && args.at(-1) === 'e2e/cases/page-guard.d/') {
      lostListing = true;
      throw new Error('cannot list fragments');
    }
    return defaultChildRun(command, args, options);
  };
  const fallback = await dispatch(root, commit, proofs, partial, ['east', 'large']);
  assert.ok(lostListing);
  assert.deepEqual(fallback.batches, [{ host: 'large', proofs: ['e2e:smoke', 'e2e:billing'] }, { host: 'east', proofs: ['e2e:upgrade', 'e2e:page-guard'] }]);
  assert.deepEqual(fallback.here, []);
  const fault = await dispatch(root, commit, proofs, defaultChildRun, ['east', 'large'], (host, group) => {
    if (host === 'large') throw new Error('connection lost');
    return [{ ...evidence(group[0]!), failed: 1, failingStep: 'assertion', output: ['detail'] },
      { ...evidence(group[1]!), hostFailure: true }, evidence('e2e:unexpected')];
  });
  assert.deepEqual(fault.batches, expected);
  assert.deepEqual(fault.here.sort(), ['e2e:billing', 'e2e:page-guard', 'e2e:upgrade']);
  assert.equal(fault.faults.length, 3);
  assert.deepEqual(fault.cases, [{ ...evidence('e2e:smoke'), failed: 1, failingStep: 'assertion', output: ['detail'], host: 'east' }]);
});

test('unit:tests/v3-candidate-gate.test.ts — equal and unavailable estimates keep round robin and only ready hosts receive batches', async () => {
  const { env } = await fixture();
  const proofs = ['e2e:smoke', 'e2e:upgrade', 'e2e:billing', 'e2e:page-guard'];
  const schedule = (hosts: string[], run: ChildRun) => dispatch(env.MW_SCENARIO_TREE, env.MW_REVISION, proofs, run, hosts);
  const unavailable = () => { throw new Error('no declaration'); };
  for (const run of [defaultChildRun, unavailable]) {
    const placed = await schedule(['west', 'east'], run);
    assert.deepEqual(placed.batches, [{ host: 'west', proofs: ['e2e:smoke', 'e2e:billing'] }, { host: 'east', proofs: ['e2e:upgrade', 'e2e:page-guard'] }]);
  }
  assert.deepEqual((await schedule(['east'], unavailable)).batches, [{ host: 'east', proofs }]);
  const none = await schedule([], unavailable);
  assert.deepEqual(none.batches, []);
  assert.deepEqual(none.here, proofs);
});

test('integration:v3-candidate-gate — compare the same Mainworks core inventory on two hosts offline', async t => {
  const root = join(import.meta.dirname, '..');
  const core: string[] = JSON.parse(readFileSync(join(root, 'mainworks.json'), 'utf8')).gate.core;
  const proofs = core.map(id => `e2e:${id}`);
  const costs = new Map<string, number>();
  for (const id of core) costs.set(`e2e:${id}`, (await loadCase(root, `e2e/cases/${id}.json`)).definition.steps.length);
  // Supply the same snapshot to the Git reader even in an exported tree without .git.
  const snapshot: ChildRun = async (command, args) => {
    assert.equal(command, 'git');
    assert.deepEqual(args.slice(0, 2), ['-C', root]);
    if (args[2] === 'show') return readFileSync(join(root, args[3]!.replace(/^snapshot:/, '')), 'utf8');
    assert.deepEqual(args.slice(2, 6), ['ls-tree', '--name-only', 'snapshot', '--']);
    const dir = args[6]!;
    const names = await readdir(join(root, dir)).catch((error: NodeJS.ErrnoException) => {
      if (error.code === 'ENOENT') return [];
      throw error;
    });
    return names.map(name => dir + name).join('\n');
  };
  const placed = await dispatch(root, 'snapshot', proofs, snapshot);
  assert.deepEqual(placed.here, []);
  const total = (group: string[]) => group.reduce((sum, proof) => sum + costs.get(proof)!, 0);
  const before = [0, 1].map(index => total(proofs.filter((_, at) => at % 2 === index)));
  const after = placed.batches.map(batch => total(batch.proofs));
  t.diagnostic(`${proofs.length} core cases, declared steps including fragments: ${before.join('/')} round robin, ${after.join('/')} balanced`);
  assert.equal(after.length, 2);
  assert.equal(before[0]! + before[1]!, total(proofs));
  assert.equal(after[0]! + after[1]!, total(proofs));
  assert.ok(Math.max(...after) < Math.max(...before));
  assert.deepEqual(placed.batches.flatMap(batch => batch.proofs).sort(), [...proofs].sort());
});

test('e2e:v3-candidate-gate — use the verified and proposed release cases, bound cases and web guard in one trial', async () => {
  const { env, base } = await fixture();
  // The outer E2E runner is already confined. Inspect the exact request at the Docker trial boundary.
  let scratch = '';
  const code = await candidateGate(base, env, async input => {
    scratch = dirname(input.root);
    assert.equal(dirname(scratch), dirname(env.MW_SCENARIO_TREE));
    assert.equal(input.key, 'batch-gate');
    assert.equal(input.baseTip, base);
    assert.equal(input.mergeSha, env.MW_REVISION);
    assert.equal(execFileSync('git', ['rev-parse', 'HEAD'], { cwd: input.root, encoding: 'utf8' }).trim(), input.mergeSha);
    assert.deepEqual(input.e2eProofs, ['e2e:mainworks-feature-map', 'e2e:smoke', 'e2e:upgrade', 'e2e:billing', 'e2e:page-guard']);
    const e2e = input.e2eProofs.map(proof => ({ proof, case: proof.slice(4), executed: 1, failed: 0 }));
    return { build: 'pass', tests: { files: 0, failed: [], passed: 0 }, e2e, files: [], proofs: {}, durationMs: 1, logTail: '' };
  });
  assert.equal(code, 0);
  assert.equal(existsSync(scratch), false);
});

test('unit:tests/v3-candidate-gate.test.ts — reject failed, missing and unexecuted cases, live requests and wrong revisions', async () => {
  const { env, base } = await fixture();
  for (const outcome of ['missing', 'failed', 'unexecuted', 'build', 'test']) {
    assert.equal(await candidateGate(base, env, async input => {
      const e2e = input.e2eProofs!.map(proof => ({ proof, case: proof.slice(4), executed: 1, failed: 0 }));
      if (outcome === 'missing') e2e.pop();
      if (outcome === 'failed') e2e[0].failed = 1;
      if (outcome === 'unexecuted') e2e[0].executed = 0;
      return { build: outcome === 'build' ? 'fail' : 'pass', tests: { files: 0, failed: outcome === 'test' ? ['test.ts'] : [], passed: 0 }, e2e, files: [], proofs: {}, durationMs: 1, logTail: '' };
    }), 1);
  }
  await assert.rejects(candidateGate(base, { ...env, MW_ENVIRONMENT: 'live' }), /Expected a V3 candidate/);
  await assert.rejects(candidateGate(base, { ...env, MW_REVISION: base }), /HEAD differs/);
});

test('unit:tests/v3-candidate-gate.test.ts — name each failed case and its step, redacted and bounded, apart from missing, deferred and unrun cases', async t => {
  const { env, base } = await fixture();
  const errors = t.mock.method(console, 'error', () => {});
  const code = await candidateGate(base, env, async input => {
    const e2e: TrialE2eCase[] = input.e2eProofs!.map(proof => ({ proof, case: proof.slice(4), executed: 1, failed: 0 }));
    const at = (proof: string) => e2e.find(entry => entry.proof === proof)!;
    Object.assign(at('e2e:smoke'), { failed: 1, failingStep: 'step 1 Verify: exit 1 with token=ghp_' + 'a'.repeat(30) + ' ' + 'x'.repeat(2000),
      output: ['first', '\u001b[31mAuthorization: Bearer hunter2secret\u001b[0m', 'last line'] });
    Object.assign(at('e2e:billing'), { executed: 0, deferred: true, failingStep: 'deferred to merge trial' });
    Object.assign(at('e2e:page-guard'), { executed: 0, failed: 1, failingStep: 'the run stopped at required case smoke' });
    e2e.splice(e2e.indexOf(at('e2e:upgrade')), 1);
    return { build: 'pass', tests: { files: 0, failed: [], passed: 0 }, e2e, files: [], proofs: {}, durationMs: 1, logTail: '' };
  });
  assert.equal(code, 1);
  const text = errors.mock.calls.map(call => call.arguments.join(' ')).join('\n');
  assert.match(text, /^Candidate gate failed e2e:smoke e2e:upgrade e2e:billing e2e:page-guard$/m);
  assert.match(text, /e2e:smoke: failed at step 1 Verify: exit 1 with token=\[redacted\]/);
  assert.match(text, /output: first \/ Authorization: Bearer \[redacted\] \/ last line/);
  assert.match(text, /e2e:upgrade: missing evidence/);
  assert.match(text, /e2e:billing: deferred evidence/);
  assert.match(text, /e2e:page-guard: not run: the run stopped at required case smoke/);
  assert.doesNotMatch(text, /e2e:(billing|upgrade|page-guard): failed/);
  assert.doesNotMatch(text, /ghp_|hunter2secret|\u001b/);
  assert.ok(text.split('\n').every(line => line.length < 1000), 'every diagnostic line is bounded');
  assert.ok(!text.includes('x'.repeat(400)), 'the failing step is cut');
});

test('unit:tests/v3-candidate-gate.test.ts — a blocked secret scan names its earliest prerequisite, its validated finding and the cases it kept from running, on fresh and upgraded trials, offline', async t => {
  for (const [mode, code, want, absent] of [
    ['finding', 1, [/^Candidate gate failed build secret-scan e2e:/m, /^  build: failed at secret-scan, the earliest failing prerequisite$/m,
      /^  build: secret-scan finding v3\/tests\/review-bridge\.py:1844:generic-api-key$/m, /^  build: \d+ dependent scenarios? did not run because the build stopped first; they are not failures$/m,
      /e2e:refund: not run: the build failed at secret-scan first/], [/missing evidence/, /location not reported/, /unavailable/]],
    ['unsafe', 1, [/^  build: secret-scan finding location not reported$/m, /^  build: secret-scan rule generic-api-key$/m], [/alice/, /\/home/]],
    ['upgraded', 1, [/^  build: failed at secret-scan/m, /^  build: secret-scan finding location not reported$/m, /dependent scenario/], [/generic-api-key/, /review-bridge/]],
    ['unavailable', 75, [/^Candidate gate stopped: build: secret-scan scanner unavailable/m], [/secret-scan finding/, /Candidate gate failed/]],
  ] as const) {
    const errors = t.mock.method(console, 'error', () => {});
    const exit = await scanFixtureGate(mode).catch(() => 75);
    const text = errors.mock.calls.map(call => call.arguments.join(' ')).join('\n');
    errors.mock.restore();
    assert.equal(exit, code, text);
    for (const pattern of want) assert.match(text, pattern, mode);
    for (const pattern of absent) assert.doesNotMatch(text, pattern, mode);
    assert.ok(!text.includes(scanFixtureValue) && !text.includes('api' + '_key'), mode + ': no fixture value leaks');
  }
});

test('unit:tests/v3-candidate-gate.test.ts — an independent case failure beside a blocked build keeps its own line, and an unsafe finding prints no location', async t => {
  const { env, base } = await fixture();
  const errors = t.mock.method(console, 'error', () => {});
  const code = await candidateGate(base, env, async () => ({ build: 'fail', tests: { files: 0, failed: ['secret-scan'], passed: 0 },
    e2e: [{ proof: 'e2e:smoke', case: 'smoke', executed: 1, failed: 1, failingStep: 'step 1 Verify: exit 1' }], files: [], proofs: {}, durationMs: 1, logTail: '',
    secretScan: { finding: { file: '../../etc/passwd', line: 0, rule: 'Generic<key>' } } }));
  assert.equal(code, 1);
  const text = errors.mock.calls.map(call => call.arguments.join(' ')).join('\n');
  assert.match(text, /e2e:smoke: failed at step 1 Verify: exit 1/);
  assert.match(text, /^  build: 4 dependent scenarios did not run/m);
  assert.match(text, /^  build: secret-scan finding location not reported$/m);
  assert.doesNotMatch(text, /passwd|Generic|missing evidence/);
});

test('integration:v3-candidate-gate — the installed command refuses cases needing secrets before launching a trial', async () => {
  const { env, base } = await fixture();
  const result = spawnSync(process.execPath, ['--disable-sigusr1', '--import', 'tsx', 'scripts/v3-candidate-gate.ts', base], {
    env: { PATH: process.env.PATH, ...env, MW_PROOFS: '["e2e:protected"]' }, encoding: 'utf8',
  });
  assert.equal(result.status, 75, result.stderr);
  assert.match(result.stderr, /Requires separate protected environment for e2e:protected/);
});

test('unit:tests/v3-candidate-gate.test.ts — report where the wait went on success, with unmeasured parts unknown and the verdict unchanged', async t => {
  const { env, base } = await fixture();
  const errors = t.mock.method(console, 'error', () => {}), logs = t.mock.method(console, 'log', () => {});
  const code = await candidateGate(base, env, async input => {
    assert.equal(typeof input.onTiming, 'function');
    assert.equal(typeof input.onWait, 'function');
    input.onTiming!('checkout', 12_000);
    input.onTiming!('tests: shard 1', 115_000);
    input.onTiming!('tests: shard 2 on gpu-box', 400_000);
    input.onWait!('waiting for a trial container: slots busy', 90_000);
    const e2e: TrialE2eCase[] = input.e2eProofs!.map(proof => ({ proof, case: proof.slice(4), executed: 1, failed: 0 }));
    e2e[0]!.durationMs = 60_000;
    return { build: 'pass', tests: { files: 0, failed: [], passed: 0 }, e2e, files: [], proofs: {}, durationMs: 640_000, logTail: '' };
  });
  assert.equal(code, 0);
  assert.match(logs.mock.calls.map(call => call.arguments.join(' ')).join('\n'), /^Candidate gate passed/m);
  const text = errors.mock.calls.map(call => call.arguments.join(' ')).join('\n');
  assert.match(text, /timings: total [0-9.]+s(?: = |, )setup [0-9.]+s \+ wall [0-9.]+s \+ cleanup [0-9.]+s, trial 640s/);
  assert.match(text, /timings: shards local 1 shard sum 115s, slowest tests: shard 1 115s; remote 1 shard sum 400s, slowest tests: shard 2 on remote 400s \(remote\)/);
  assert.match(text, /timings: queue\/wait local: waiting for a trial container: slots busy 90s/);
  assert.match(text, /timings: queue\/wait remote: unknown/);
  assert.match(text, /timings: e2e lane unknown; e2e cases 1 of 5 timed, sum 60s, slowest case #1 60s/);
  assert.match(text, /timings: remote e2e none measured; remote wait unknown/);
  assert.match(text, /timings: longest step tests: shard 2 on remote 400s \(remote\)/);
  assert.ok(!text.includes('gpu-box'), 'no host alias reaches the diagnostic');
});

test('unit:tests/v3-candidate-gate.test.ts — report timings beside a failure and after a thrown trial, verdicts unchanged', async t => {
  const { env, base } = await fixture();
  const errors = t.mock.method(console, 'error', () => {});
  // A failed gate with no measurements at all still reports its total time, unknown kept unknown.
  assert.equal(await candidateGate(base, env, async input => ({ build: 'fail', tests: { files: 0, failed: [], passed: 0 }, files: [], proofs: {}, durationMs: 5_000, logTail: '' })), 1);
  const reported = (from = 0) => errors.mock.calls.slice(from).map(call => call.arguments.join(' ')).join('\n');
  let text = reported();
  assert.match(text, /timings: total [0-9.]+s(?: = |, )setup [0-9.]+s \+ wall [0-9.]+s \+ cleanup [0-9.]+s, trial 5s/);
  assert.match(text, /timings: no step measurements; e2e unknown/);
  // A trial that throws keeps its step measurements and cleanup in the report, and the error still propagates.
  const before = errors.mock.calls.length;
  let released = false, scratch = '';
  await assert.rejects(candidateGate(base, env, async input => {
    scratch = dirname(input.root);
    input.candidateImage!.onCleanup(async () => { released = true; });
    input.onTiming?.('install', 45_000);
    throw new Error('host unreachable');
  }), /host unreachable/);
  assert.equal(released, true);
  assert.equal(existsSync(scratch), false);
  text = reported(before);
  assert.match(text, /timings: total [0-9.]+s(?: = |, )setup [0-9.]+s \+ wall [0-9.]+s \+ cleanup [0-9.]+s, trial unknown/);
  assert.match(text, /setup: install 45s/);
  // A gate that fails after its own setup began — before any dispatch — still accounts for the setup time it spent,
  // with setup ending exactly where cleanup begins: on a deterministic clock, setup + cleanup is the whole elapsed
  // time and cleanup is never counted inside setup nor twice.
  const beforeDispatch = errors.mock.calls.length;
  let ticks = 0, firstTick = 0, lastTick = 0;
  const clock = t.mock.method(Date, 'now', () => { const at = 1_700_000_000_000 + (++ticks) * 5_000; if (ticks === 1) firstTick = at; lastTick = at; return at; });
  await assert.rejects(candidateGate('0'.repeat(40), env), /merge-base|Candidate HEAD/);
  clock.mock.restore();
  text = reported(beforeDispatch);
  const parts = /setup ([0-9.]+)s \+ wall unknown \+ cleanup ([0-9.]+)s/.exec(text);
  assert.ok(parts, `setup and cleanup measured: ${text}`);
  const elapsedSeconds = (lastTick - firstTick) / 1000;
  assert.equal(Number(parts[1]) + Number(parts[2]), elapsedSeconds, 'setup ends where cleanup begins: no double count');
  assert.ok(Number(parts[2]) > 0, 'cleanup time is positive');
  assert.ok(text.includes(`timings: total ${elapsedSeconds}s, setup`));
  assert.match(text, /no step measurements/);
  // A gate that fails before any of its own work launches no trial and reports no timings.
  const earlier = errors.mock.calls.length;
  await assert.rejects(candidateGate(base, { ...env, MW_ENVIRONMENT: 'live' }), /Expected a V3 candidate/);
  assert.equal(errors.mock.calls.slice(earlier).filter(call => call.arguments.some(arg => String(arg).startsWith('timings:'))).length, 0);
});

type Trial = NonNullable<Parameters<typeof candidateGate>[2]>;
type Remote = NonNullable<MergeTrialInput['remote']>;
const passing = (check: (input: MergeTrialInput) => unknown): Trial => async input => {
  await check(input);
  const e2e = input.e2eProofs!.map(proof => ({ proof, case: proof.slice(4), executed: 1, failed: 0 }));
  return { build: 'pass', tests: { files: 0, failed: [], passed: 0 }, e2e, files: [], proofs: {}, durationMs: 1, logTail: '' };
};
/** The remote settings the gate hands its trial for this environment. */
async function gateRemote(base: string, env: NodeJS.ProcessEnv): Promise<Remote> {
  const seen: { remote?: Remote } = {};
  assert.equal(await candidateGate(base, env, passing(input => { seen.remote = input.remote; })), 0);
  return seen.remote!;
}

const capable: HostReading = {
  name: 'box', cores: 24, busy: 0, steal: 0, away: false, celsius: 50, limit: 90,
  measuredCapacity: true, shim: hostShimDigest, verbs: hostShimVerbs,
  share: { install: 'owner', shards: 12, shardsTotal: 22, shardsUsed: 0, shardsOthers: 0,
    containers: 6, containersTotal: 12, containersUsed: 0, sessions: 2, sessionsTotal: 4, sessionsUsed: 0, sessionsOthers: 0 },
};

test('unit:tests/v3-candidate-gate.test.ts — only the trusted single-host option permits a second lane with measured spare capacity', async () => {
  const { env, base } = await fixture();
  const settings = { ...env, MW_CANDIDATE_HOSTS: 'box' };
  const enabled = await gateRemote(base, { ...settings, MW_CANDIDATE_E2E_LANES: '2' });
  assert.equal(enabled.candidateE2eLanes, 2);
  assert.deepEqual(enabled.hosts, ['box']);
  for (const value of [undefined, '', '1'])
    assert.equal((await gateRemote(base, { ...settings, MW_CANDIDATE_E2E_LANES: value })).candidateE2eLanes, undefined);
  for (const hosts of ['', 'box peer'])
    assert.equal((await gateRemote(base, { ...env, MW_CANDIDATE_HOSTS: hosts, MW_CANDIDATE_E2E_LANES: '2' })).candidateE2eLanes, undefined);
  await assert.rejects(candidateGate(base, { ...settings, MW_CANDIDATE_E2E_LANES: '3' }), /MW_CANDIDATE_E2E_LANES/);
  const proofs = ['e2e:smoke', 'e2e:upgrade'];
  const place = async (reading: HostReading, lanes?: 2, hosts = ['box']) => {
    const calls: (number | undefined)[] = [];
    await trialE2eOnHosts({ root: env.MW_SCENARIO_TREE, commit: env.MW_REVISION, proofs, hosts,
      candidateE2eLanes: lanes, run: defaultChildRun, deadline: Date.now() + 60_000 }, async () => ({
      hosts: [reading], close: async () => {},
      run: async (_, __, group, ___, cpus) => { calls.push(cpus); return group.map(evidence); },
    }));
    return calls;
  };
  assert.deepEqual(await place(capable), [undefined]);
  assert.deepEqual(await place(capable, 2), [12, 12]);
  assert.deepEqual(await place(capable, 2, ['box', 'peer']), [undefined]);
  for (const change of [{ busy: 17 }, { steal: 0.8 }, { measuredCapacity: false }, { shim: 'old' }, { share: null },
    { share: { ...capable.share!, shardsUsed: 11 } }, { share: { ...capable.share!, containersUsed: 5 } },
    { share: { ...capable.share!, shardsUsed: 21, shardsOthers: 21 } }, { share: { ...capable.share!, containersUsed: NaN } }])
    assert.deepEqual(await place({ ...capable, ...change }, 2), [undefined]);
});

test('integration:v3-candidate-gate — two admitted requests share preparation and settle before cleanup on loss, timeout or cancellation', { timeout: 60_000 }, async t => {
  const { env } = await fixture();
  patchEnv({ HOME: await temporaryDirectory('lane-home'), MAINWORKS_CLUSTER_HOME: await temporaryDirectory('lane-cluster') }, t);
  const root = env.MW_SCENARIO_TREE, commit = env.MW_REVISION, image = 'mainworks-warm:123456789abc-none';
  const proofs = ['e2e:smoke', 'e2e:upgrade', 'e2e:billing', 'e2e:page-guard'];
  for (const mode of ['missing', 'drop', 'timeout', 'gone', 'cancel']) {
    const deadline = Date.now() + 120_000, controller = new AbortController();
    const events: string[] = [], timings: string[] = [], nonces = new Set<string>();
    let release!: () => void;
    const peer = new Promise<void>(resolve => { release = resolve; });
    const transport: ShardSshSession = { async session(target, use) { assert.equal(target, 'box'); return use(['box']); }, async close() { events.push('close'); } };
    const run: ChildRun = async (command, args, options) => {
      if (command === 'git') return defaultChildRun(command, args, options);
      const script = args.at(-1)!;
      if (script.startsWith('prepare-run ')) { assert.ok(script.includes(commit)); events.push('prepare'); return 'run trial-abcdef\n'; }
      if (script === 'clean trial-abcdef') { events.push('clean'); return ''; }
      const id = /run-e2e trial-abcdef (\d+)/.exec(script)?.[1];
      assert.ok(id);
      const request = JSON.parse(script.slice(script.indexOf('{'), script.lastIndexOf('}') + 1));
      assert.equal(request.deadline, deadline);
      assert.equal(request.isolated, true);
      assert.equal(request.cpus, 12);
      nonces.add(request.nonce);
      events.push(`start ${id}`);
      if (id === '3') { await peer; events.push('peer ended'); }
      if (id === '2' && mode === 'drop') throw Object.assign(new Error('dropped'), { status: 255 });
      if (id === '2' && mode === 'timeout') throw Object.assign(new Error('timeout'), { timedOut: true });
      const entry = id === '2' ? { ...evidence(proofs[0]!), failed: 1, failingStep: 'assertion', screenshot: 'shot' } : evidence(proofs[1]!);
      const records = [entry, ...(id === '3' ? [evidence(proofs[3]!)] : [])].map(item => JSON.stringify(item)).join('\n');
      return `mainworks-verdict:${request.nonce} ${JSON.stringify({ status: entry.failed, records })}\n`;
    };
    const result = trialE2eOnHosts({ root, commit, proofs, run, deadline, hosts: ['box'], candidateE2eLanes: 2,
      signal: controller.signal, onTiming: step => timings.push(step) }, async input => {
      assert.equal(input.screenshots, true);
      const session = remoteShardSession({ root, sha: commit, image, run, deadline, transport, hosts: [capable],
        withHostStep: input.withHostStep, warm: async () => image, silenceMs: 0 });
      return { hosts: [capable], close: session.close, run: async (host, index, group, signal, cpus) => {
        assert.deepEqual(group, proofs.filter((_, i) => i % 2 === index - 1));
        const end = await session.run(host, index, group, (list, records) => ['fixture', list, records], cpus!, 'run-e2e', signal, cpus !== undefined);
        if (index === 1 && mode === 'gone') throw new HostGoneError(host);
        return end.records.split('\n').map(line => JSON.parse(line) as TrialE2eCase);
      } };
    });
    const stop = Date.now() + 5_000;
    while (!timings.some(step => step.includes('lane 1 execution')) && Date.now() < stop) await new Promise(resolve => setTimeout(resolve, 5));
    assert.deepEqual(events, ['prepare', 'start 2', 'start 3']);
    assert.equal(nonces.size, 2);
    if (mode === 'cancel') controller.abort();
    release();
    if (mode === 'gone' || mode === 'cancel') await assert.rejects(result, mode === 'gone' ? /went away/ : /abort/i);
    else {
      const placed = await result;
      assert.deepEqual(placed.here, mode === 'missing' ? [proofs[2]] : [proofs[0], proofs[2]]);
      assert.equal(placed.cases.filter(entry => entry.failed && entry.screenshot === 'shot').length, mode === 'missing' ? 1 : 0);
      assert.deepEqual(placed.cases.filter(entry => !entry.failed).map(entry => entry.proof), [proofs[1], proofs[3]]);
    }
    assert.deepEqual(events.slice(-3), ['peer ended', 'clean', 'close']);
    assert.deepEqual(timings.slice(-2), ['tests: e2e remote wall', 'tests: e2e remote cleanup']);
  }
});

test('integration:v3-candidate-gate — fresh jobs reuse only their project mirror and transfer incremental packs', { timeout: 120_000 }, async t => {
  const fleet = await shardHosts('v3-mirror', ['box']);
  const image = 'mainworks-warm:123456789abc-none';
  mkdirSync(fleet.state('box'), { recursive: true });
  writeFileSync(join(fleet.state('box'), 'images.tsv'), `${image}\tsha256:${'a'.repeat(64)}\n`);
  patchEnv({ PATH: `${fleet.bin}:${process.env.PATH}`, MAINWORKS_CLUSTER_HOME: await temporaryDirectory('v3-mirror-cluster') }, t);
  const state = join(fleet.home('box'), '.mainworks'), mirrors = join(state, 'mirrors');
  const retained = () => readdirSync(mirrors).filter(name => name.endsWith('.git')).sort();
  const git = (cwd: string, ...args: string[]) => execFileSync('git', ['-c', 'user.name=Test', '-c', 'user.email=test@example.invalid', ...args], { cwd, encoding: 'utf8' }).trim();
  const advance = (tree: string, file: string, data: string | Buffer) => {
    writeFileSync(join(tree, file), data);
    git(tree, 'add', file);
    git(tree, 'commit', '-qm', file);
    return git(tree, 'rev-parse', 'HEAD');
  };
  const bytes = (mirror: string) => {
    const dir = join(mirror, 'objects', 'pack');
    return readdirSync(dir).filter(name => name.endsWith('.pack')).reduce((sum, name) => sum + statSync(join(dir, name)).size, 0);
  };
  const roots = new Set<string>(), runs = new Set<string>(), packs: string[] = [];
  const run: ChildRun = async (command, args, options) => {
    if (command === 'sh' && args[1]?.includes('pack-objects')) packs.push(args[1]);
    return defaultChildRun(command === 'sh' ? 'bash' : command, args, options);
  };
  const validate = async ({ base, env }: Awaited<ReturnType<typeof fixture>>, repository: string | undefined, revision: string) => {
    const request = { ...env, MW_CANDIDATE_HOSTS: 'box', MW_SCENARIO_REPOSITORY: repository, MW_REVISION: revision };
    assert.equal(await candidateGate(base, request, passing(async input => {
      assert.equal(input.remote?.candidateRepository, repository);
      assert.deepEqual(input.remote?.hosts, ['box']);
      assert.equal(input.caches, undefined);
      assert.ok(!roots.has(input.root));
      roots.add(input.root);
      // Map the approved alias to the fixture's SSH login. The real shim owns all Git operations.
      const transport: ShardSshSession = {
        async session(target, use) { assert.equal(target, 'box'); return use(['gy-compute@box']); },
        async close() {},
      };
      const session = remoteShardSession({ root: input.root, sha: input.mergeSha, candidateRepository: input.remote?.candidateRepository,
        run, image, warm: async () => image, transport, deadline: Date.now() + 60_000 });
      try {
        const id = await session.ready('box'), checkout = join(state, 'runs', id, 'repo');
        assert.ok(!runs.has(id));
        runs.add(id);
        assert.equal(git(checkout, 'rev-parse', 'HEAD'), revision);
        assert.equal(git(checkout, 'rev-parse', 'HEAD^{tree}'), git(input.root, 'rev-parse', `${revision}^{tree}`));
        git(checkout, 'fsck', '--full', '--no-progress');
      } finally { await session.close(); }
      if (!repository) assert.ok(retained().includes(`${mirrorName(input.root)}.git`));
    })), 0);
    assert.deepEqual(readdirSync(join(state, 'runs')), []);
    for (const root of roots) assert.equal(existsSync(root), false);
  };
  const project = await fixture(), tree = project.env.MW_SCENARIO_TREE, identity = '/trusted/one/repo.git';
  const first = advance(tree, 'payload', randomBytes(256 * 1024));
  await validate(project, identity, first);
  assert.equal(retained().length, 1);
  assert.match(retained()[0]!, /^v3-[a-f0-9]{64}\.git$/);
  const mirror = join(mirrors, retained()[0]!), cold = bytes(mirror);
  assert.equal(git(mirror, 'rev-parse', 'refs/mainworks/last'), first);
  const second = advance(tree, 'mainworks.trial.Dockerfile', 'FROM scratch\n');
  await validate(project, identity, second);
  const incremental = bytes(mirror) - cold;
  assert.equal(retained().length, 1);
  assert.equal(packs.length, 2);
  assert.ok(packs[1]!.includes(`^${first}`));
  assert.ok(incremental > 0 && incremental < cold / 10, `${cold} cold, ${incremental} incremental`);
  t.diagnostic(`Git pack bytes cold=${cold} incremental=${incremental}, retained mirrors=${retained().length} across ${roots.size} scratch roots`);
  await validate(project, identity, second);
  assert.equal(packs.length, 2, 'a present commit still gets a fresh run');
  const other = await fixture(), unrelated = advance(other.env.MW_SCENARIO_TREE, 'other', 'another project');
  await validate(other, '/trusted/two/repo.git', unrelated);
  assert.equal(retained().length, 2);
  assert.throws(() => git(mirror, 'cat-file', '-e', unrelated));
  const stale = git(mirror, 'commit-tree', `${first}^{tree}`, '-m', 'remote-only tip');
  git(mirror, 'update-ref', 'refs/mainworks/last', stale);
  const third = advance(tree, 'third', 'next');
  await validate(project, identity, third);
  assert.ok(!packs.at(-1)!.includes('^'), 'unknown prior falls back to the requested history');
  assert.equal(git(mirror, 'rev-parse', 'refs/mainworks/last'), third);
  git(mirror, 'fsck', '--full', '--no-progress');
  await validate(project, undefined, third);
  assert.equal(retained().length, 3);
});

test('unit:tests/v3-candidate-gate.test.ts — stay on this machine by default and pass only the approved SSH aliases', async () => {
  const { env, base } = await fixture();
  const unusedTransport: ShardSshSession = {
    async session(target) { throw new Error(`unexpected session for ${target}`); },
    async close() {},
  };
  for (const value of [undefined, '', '   ']) {
    const remote = await gateRemote(base, { ...env, MW_FLEET: 'worker-east worker-west', ...(value === undefined ? {} : { MW_CANDIDATE_HOSTS: value }) });
    assert.deepEqual(Object.keys(remote).sort(), ['hosts', 'read'], String(value));
    assert.deepEqual(remote.hosts, []);
    assert.deepEqual(await remote.read!(['worker-east', 'worker-west', 'worker-east-compute'], unusedTransport), []);
  }
  const remote = await gateRemote(base, { ...env, MW_CANDIDATE_HOSTS: ' worker-east-compute  worker-west gpu.lan ' });
  assert.deepEqual(remote.hosts, ['worker-east-compute', 'worker-west', 'gpu.lan']);
  assert.equal(typeof remote.read, 'function');
});

test('unit:tests/v3-candidate-gate.test.ts — the configured reader probes only approved aliases, so ambient names reach no machine through computeLaneHosts', async t => {
  patchEnv({ MAINWORKS_PROBE_SAMPLE_SECONDS: '0', MAINWORKS_CLUSTER_HOME: await temporaryDirectory('v3-gate-cluster'), MW_FLEET: 'ambient-host' }, t);
  const { env, base } = await fixture();
  const remote = await gateRemote(base, { ...env, MW_CANDIDATE_HOSTS: 'worker-east-compute' });
  const sessions: string[] = [];
  const transport: ShardSshSession = {
    async session(target) { sessions.push(target); throw Object.assign(new Error('unreachable in tests'), { status: 255 }); },
    async close() {},
  };
  const readings = await remote.read!(['worker-east-compute', 'ambient-host', 'gy-compute@ambient'], transport);
  assert.deepEqual(sessions, ['worker-east-compute']);
  assert.deepEqual(readings.slice(1).map(reading => [reading.name, reading.away]), [['worker-east-compute', true], ['ambient-host', true], ['gy-compute@ambient', true]]);
  assert.match(readings[2]?.reason ?? '', /not an approved candidate host/);
  sessions.length = 0;
  const lanes = await computeLaneHosts({ run: async () => { throw new Error('no child in tests'); }, cores: 2, hosts: ['ambient-host', 'worker-east-compute'], read: remote.read, transport });
  assert.deepEqual(lanes, []);
  assert.deepEqual(sessions, ['worker-east-compute']);
});

test('unit:tests/v3-candidate-gate.test.ts — reject options and malformed host lists before any checkout or dispatch', async () => {
  const { env, base } = await fixture();
  const worktrees = () => execFileSync('git', ['worktree', 'list', '--porcelain'], { cwd: env.MW_SCENARIO_TREE, encoding: 'utf8' });
  const before = worktrees();
  for (const value of ['-oProxyCommand=sh', 'worker-east -J', 'user@worker-east', 'worker-east,worker-west', 'worker-east:22', 'ssh://worker-east',
    '../worker-east', 'a..b', '.hidden', 'worker-east\tworker-west', 'worker-east\nworker-west', 'a;b', '$(id)', 'local', 'worker-east worker-east', 'x'.repeat(64)]) {
    let dispatched = false;
    await assert.rejects(candidateGate(base, { ...env, MW_CANDIDATE_HOSTS: value }, async () => { dispatched = true; throw new Error('dispatched'); }), /MW_CANDIDATE_HOSTS/, value);
    assert.equal(dispatched, false, value);
  }
  assert.equal(worktrees(), before);
});

test('integration:v3-candidate-gate — the installed command exits 75 on a malformed host list before launching a trial', async () => {
  const { env, base } = await fixture();
  const result = spawnSync(process.execPath, ['--disable-sigusr1', '--import', 'tsx', 'scripts/v3-candidate-gate.ts', base], {
    env: { PATH: process.env.PATH, ...env, MW_CANDIDATE_HOSTS: 'worker-east -oProxyCommand=sh' }, encoding: 'utf8',
  });
  assert.equal(result.status, 75, result.stderr);
  assert.match(result.stderr, /MW_CANDIDATE_HOSTS entry 2/);
});

test('unit:tests/v3-candidate-gate.test.ts — keep every failure check with configured hosts', async () => {
  const { env, base } = await fixture();
  const remote = { ...env, MW_CANDIDATE_HOSTS: 'worker-east-compute worker-west' };
  for (const outcome of ['failed', 'deferred', 'missing', 'build', 'test']) {
    assert.equal(await candidateGate(base, remote, async input => {
      const e2e = input.e2eProofs!.map(proof => ({ proof, case: proof.slice(4), executed: 1, failed: 0, ...(outcome === 'deferred' && proof === 'e2e:billing' ? { deferred: true as const } : {}) }));
      if (outcome === 'failed') e2e[1].failed = 1;
      if (outcome === 'missing') e2e.pop();
      return { build: outcome === 'build' ? 'fail' : 'pass', tests: { files: 0, failed: outcome === 'test' ? ['test.ts'] : [], passed: 0 }, e2e, files: [], proofs: {}, durationMs: 1, logTail: '' };
    }), 1, outcome);
  }
  await assert.rejects(candidateGate(base, remote, async () => { throw new Error('host unreachable'); }), /host unreachable/);
  await assert.rejects(candidateGate(base, { ...remote, MW_PROOFS: '["e2e:protected"]' }), /Requires separate protected environment/);
});

test('integration:v3-candidate-gate — the real merge trial, with MW_FLEET and a host registry set, consults and dispatches to no host the gate did not approve', { timeout: 600_000 }, async t => {
  const { env, base } = await fixture();
  const image = 'mainworks-trial:v3-candidate-hosts';
  const fleet = await shardHosts('v3-candidate-hosts', ['loopback'], { [image]: `sha256:${'5a5a'.repeat(16)}` });
  const cluster = await temporaryDirectory('v3-candidate-cluster');
  writeFileSync(join(cluster, 'hosts.json'), JSON.stringify([{ target: 'gy-compute@ambient.invalid', addedAt: '2026-01-01T00:00:00.000Z' }]));
  patchEnv({ MAINWORKS_TRIAL_IMAGE: image, MAINWORKS_CLUSTER_HOME: cluster, MW_FLEET: 'ambient.invalid' }, t);
  const files = [0, 1].map(index => `tests/proof-${index}.test.ts`), proofs = files.map((_, index) => `unit:v3-candidate-proof-${index}`);
  // The runner prints each file's case as TAP when asked for the TAP reporter, as node --test does.
  const runner = `import { readFileSync, appendFileSync } from 'node:fs';
const at = name => process.argv[process.argv.indexOf(name) + 1];
const tap = process.argv.includes('--test-reporter=tap');
let n = 0;
for (const file of readFileSync(at('--files-from'), 'utf8').split('\\n').filter(Boolean)) {
  const index = file.match(/proof-(\\d+)/)[1];
  console.log(tap ? 'ok ' + (++n) + ' - unit:v3-candidate-proof-' + index + ' — passes' : '✔ unit:v3-candidate-proof-' + index);
  appendFileSync(at('--durations'), JSON.stringify({ file, passed: true, durationMs: 1 }) + '\\n');
}
`;
  const repository = await shardRepository('v3-candidate-hosts-repo', [], { 'scripts/tests.mjs': runner, ...Object.fromEntries(files.map((file, index) => [file, `test('${proofs[index]} — passes', () => {})\n`])) });
  for (const value of [undefined, 'box.invalid']) {
    const approved = value ? [value] : [], asked: string[] = [], commands: string[] = [], timings: string[] = [];
    const remote = await gateRemote(base, { ...env, ...(value === undefined ? {} : { MW_CANDIDATE_HOSTS: value }) });
    const run: ChildRun = async (command, args, options) => {
      if (command === 'ssh' || (command === 'sh' && / ssh /.test(` ${args.join(' ')} `))) commands.push([command, ...args].join(' '));
      if (command === 'npm') return '';
      if (command === 'node' && args[0] === 'scripts/select.mjs') return files.join('\n');
      const childEnv = { ...process.env, ...options?.env, PATH: `${fleet.bin}:${process.env.PATH}` };
      if (command === 'node' && args[0] === 'scripts/tests.mjs') return defaultChildRun(command, args, { ...options, env: childEnv, wrapper: undefined });
      return defaultChildRun(command, args, { ...options, env: childEnv });
    };
    const read: Remote['read'] = async (names, transport) => { asked.push(...names); return remote.read!(names, transport); };
    const result = await runMergeTrial({ root: repository.root, base: await temporaryDirectory('v3-candidate-hosts-base'), mergeSha: repository.sha, changedFiles: files, timeoutMs: 240_000, cores: 2, run, retries: 0,
      proofs, proofFiles: files, attribute: false, onTiming: step => timings.push(step), remote: { ...remote, read } });
    assert.equal(result.build, 'pass', result.logTail);
    assert.deepEqual(result.tests.failed, [], result.logTail);
    assert.deepEqual(result.proofs, Object.fromEntries(proofs.map(proof => [proof, { executed: 1, failed: 0 }])), result.logTail);
    assert.deepEqual(asked.filter(name => !approved.includes(name)), [], 'only approved hosts are consulted');
    assert.deepEqual(commands.filter(line => /ambient/.test(line)), [], 'no SSH reaches an ambient host');
    assert.deepEqual(timings.filter(step => / on /.test(step)), [], 'every shard ran on this machine');
    if (!value) assert.deepEqual([...asked, ...commands], [], 'the default trial consults and dispatches to no host');
    else assert.ok([...asked, ...commands].some(entry => entry.includes(value)), 'the trial consulted the approved alias');
  }
});

test('unit:tests/v3-candidate-gate.test.ts — only the configured project can reuse the verified recipe and every gate releases its image', async () => {
  const { base, env } = await fixture();
  const repository = '/trusted/project.git';
  await assert.rejects(candidateGate(base, { ...env, MW_SCENARIO_REPOSITORY: 'relative' }), /MW_SCENARIO_REPOSITORY/);
  assert.equal(await candidateGate(base, env, passing(input => assert.equal(input.candidateImage?.repository, undefined))), 0);
  let released = 0;
  await assert.rejects(candidateGate(base, { ...env, MW_SCENARIO_REPOSITORY: repository }, async input => {
    assert.equal(input.candidateImage?.repository, repository);
    input.candidateImage.onCleanup(async () => { released++; });
    throw Error('trial interrupted');
  }), /trial interrupted/);
  assert.equal(released, 1);
  const tree = env.MW_SCENARIO_TREE;
  writeFileSync(join(tree, 'mainworks.trial.Dockerfile'), 'ARG MAINWORKS_TRIAL_IMAGE\nFROM ${MAINWORKS_TRIAL_IMAGE}\n');
  execFileSync('git', ['-C', tree, 'add', 'mainworks.trial.Dockerfile']);
  execFileSync('git', ['-C', tree, '-c', 'user.name=Test', '-c', 'user.email=t@t', 'commit', '-qm', 'candidate recipe']);
  const edited = execFileSync('git', ['-C', tree, 'rev-parse', 'HEAD'], { encoding: 'utf8' }).trim();
  assert.equal(await candidateGate(base, { ...env, MW_REVISION: edited, MW_SCENARIO_REPOSITORY: repository }, passing(input => {
    assert.ok(input.candidateImage);
    assert.equal(input.candidateImage.repository, undefined);
  })), 0);
});
