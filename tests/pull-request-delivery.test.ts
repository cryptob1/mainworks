import { test } from 'node:test';
import assert from 'node:assert/strict';
import { execFileSync } from 'node:child_process';
import { writeFileSync } from 'node:fs';
import { join } from 'node:path';
import { temporaryDirectory } from './helpers/temp-dirs.js';
import { deliverPullRequests, pullRequestDeliveryFor, reworkItemTitle, type Runner } from '../src/pull-request-delivery.js';
import { deliveryFlow, deliveryPolicySchema, pullRequestDeliverySchema } from '../src/model-boundary/delivery-policy.js';

// delivery.pullRequests: a verified change on the base becomes a PR against main and lands on staging;
// red staging e2e files a rework item, whose merge updates the same PR and staging, and green asks for the merge.

const sh = (cwd: string, ...args: string[]) => execFileSync('git', ['-c', 'user.name=t', '-c', 'user.email=t@t', ...args], { cwd, encoding: 'utf8' }).trim();

async function repository() {
  const root = await temporaryDirectory('pr-delivery');
  const origin = join(root, 'origin.git'), work = join(root, 'work');
  execFileSync('git', ['init', '-q', '--bare', '-b', 'main', origin]);
  execFileSync('git', ['clone', '-q', origin, work]);
  writeFileSync(join(work, 'a.txt'), 'base\n'); sh(work, 'add', '.'); sh(work, 'commit', '-qm', 'base');
  sh(work, 'push', '-q', 'origin', 'HEAD:main', 'HEAD:staging', 'HEAD:mainworks');
  // staging carries a change of its own, which delivery keeps.
  sh(work, 'checkout', '-q', '-b', 's', 'origin/staging'); writeFileSync(join(work, 's.txt'), 'staging only\n'); sh(work, 'add', '.'); sh(work, 'commit', '-qm', 'staging only'); sh(work, 'push', '-q', 'origin', 'HEAD:staging');
  sh(work, 'checkout', '-q', '-B', 'mainworks', 'origin/mainworks');
  return { root, origin, work };
}
/** Lands `file` on the base as the loop does: a feature commit merged "Merge GY-N: TITLE". */
function land(work: string, key: string, title: string, file: string, text: string) {
  const base = sh(work, 'rev-parse', 'HEAD');
  sh(work, 'checkout', '-q', '-b', `f-${key}`, base); writeFileSync(join(work, file), text); sh(work, 'add', '.'); sh(work, 'commit', '-qm', title);
  sh(work, 'checkout', '-q', 'mainworks'); sh(work, 'merge', '-q', '--no-ff', `f-${key}`, '-m', `Merge ${key}: ${title}`); sh(work, 'push', '-q', 'origin', 'HEAD:mainworks');
  return sh(work, 'rev-parse', 'HEAD');
}

test('unit:tests/pull-request-delivery.test.ts — a change becomes a PR and lands on staging; red e2e is reworked on the same PR until green', async () => {
  const { origin, work } = await repository();
  const gh: string[][] = [];
  const run: Runner = async (command, args, options = {}) => {
    if (command === 'gh') { gh.push(args); return args[0] === 'pr' && args[1] === 'list' ? '12\n' : ''; }
    return execFileSync(command, args, { cwd: options.cwd, env: { ...process.env, ...options.env }, encoding: 'utf8', stdio: ['ignore', 'pipe', 'pipe'] });
  };
  // e2e passes once the fix file exists on staging.
  const config = pullRequestDeliverySchema.parse({ target: 'main', staging: { branch: 'staging', url: 'https://staging.example.test', waitSeconds: 0 }, e2e: 'test -f fix.txt || { echo "orders page: expected 3 rows"; exit 1; }', maxRounds: 2 });
  const filed: { title: string; description: string }[] = [];
  const file = async (item: { title: string; description: string }) => { filed.push(item); return 'GY-9'; };
  const sleep = async () => {};

  const feature = land(work, 'GY-7', 'Show orders', 'f.txt', 'feature\n');
  const first = await deliverPullRequests({ root: work, commit: feature, config, file, run, sleep });
  assert.equal(first.runs[0]!.exitCode, 1);
  assert.match(first.problem ?? '', /GY-7: staging e2e failed; rework GY-9 filed/);
  assert.deepEqual(execFileSync('git', ['--git-dir', origin, 'ls-tree', '--name-only', 'mainworks-pr/GY-7'], { encoding: 'utf8' }).trim().split('\n'), ['a.txt', 'f.txt'], 'the PR branch holds only the change, cut from main');
  assert.deepEqual(execFileSync('git', ['--git-dir', origin, 'ls-tree', '--name-only', 'staging'], { encoding: 'utf8' }).trim().split('\n'), ['a.txt', 'f.txt', 's.txt'], 'staging keeps its own change');
  assert.ok(gh.some(args => args.slice(0, 2).join(' ') === 'pr create' && args.includes('mainworks-pr/GY-7') && args.includes('main')));
  assert.equal(filed[0]!.title, reworkItemTitle('GY-7', 1, 'Show orders'));
  assert.match(filed[0]!.description, /orders page: expected 3 rows/);
  assert.ok(gh.some(args => args[1] === 'comment' && /filed GY-9 \(round 1 of 2\)/.test(args.at(-1)!)));

  // Rerunning the same commit delivers nothing twice.
  const again = await deliverPullRequests({ root: work, commit: feature, config, file, run, sleep });
  assert.equal(again.problem, null); assert.equal(filed.length, 1);

  const fix = land(work, 'GY-9', reworkItemTitle('GY-7', 1, 'Show orders'), 'fix.txt', 'fixed\n');
  const second = await deliverPullRequests({ root: work, commit: fix, config, file, run, sleep });
  assert.equal(second.problem, null, second.runs[0]!.tail.join('\n'));
  assert.equal(second.runs[0]!.exitCode, 0);
  assert.equal(execFileSync('git', ['--git-dir', origin, 'log', '--format=%s', 'mainworks-pr/GY-7'], { encoding: 'utf8' }).trim().split('\n')[0], 'GY-7: fix staging e2e (round 1)', 'the fix updates the same PR');
  assert.equal(gh.filter(args => args.slice(0, 2).join(' ') === 'pr create').length, 1, 'no second PR');
  assert.ok(gh.some(args => args[1] === 'comment' && /Staging e2e passed/.test(args.at(-1)!)));
  assert.equal(filed.length, 1);
});

test('unit:tests/pull-request-delivery.test.ts — rework stops after maxRounds and the PR says why', async () => {
  const { work } = await repository();
  const gh: string[][] = [];
  const run: Runner = async (command, args, options = {}) => {
    if (command === 'gh') { gh.push(args); return args[1] === 'list' ? '5\n' : ''; }
    return execFileSync(command, args, { cwd: options.cwd, env: { ...process.env, ...options.env }, encoding: 'utf8', stdio: ['ignore', 'pipe', 'pipe'] });
  };
  const config = pullRequestDeliverySchema.parse({ staging: { branch: 'staging', url: 'https://staging.example.test', waitSeconds: 0 }, e2e: 'exit 1', maxRounds: 1 });
  const filed: string[] = [];
  const file = async (item: { title: string }) => { filed.push(item.title); return 'GY-3'; };
  land(work, 'GY-2', 'Add export', 'e.txt', 'x\n');
  await deliverPullRequests({ root: work, commit: sh(work, 'rev-parse', 'HEAD'), config, file, run, sleep: async () => {} });
  const fix = land(work, 'GY-3', reworkItemTitle('GY-2', 1, 'Add export'), 'e2.txt', 'y\n');
  const last = await deliverPullRequests({ root: work, commit: fix, config, file, run, sleep: async () => {} });
  assert.equal(filed.length, 1, 'no rework past maxRounds');
  assert.match(last.problem ?? '', /GY-2: staging e2e failed; rework stopped after 1 rounds/);
  assert.ok(gh.some(args => args[1] === 'comment' && /after 1 rework rounds; Mainworks stopped reworking it/.test(args.at(-1)!)));
});

test('unit:tests/pull-request-delivery.test.ts — staging e2e whose secrets are not set yet files no rework and names what to add', async () => {
  const { work } = await repository();
  const run: Runner = async (command, args, options = {}) => command === 'gh' ? (args[1] === 'list' ? '7\n' : '')
    : execFileSync(command, args, { cwd: options.cwd, env: { ...process.env, ...options.env }, encoding: 'utf8', stdio: ['ignore', 'pipe', 'pipe'] });
  const config = pullRequestDeliverySchema.parse({ staging: { branch: 'staging', url: 'https://staging.example.test', waitSeconds: 0 }, e2e: 'echo "declared secret E2E_EMAIL is not set: /home/me/.config/mainworks/acme/e2e-secrets.uat.env does not exist"; exit 1' });
  const filed: string[] = [];
  land(work, 'GY-4', 'Add search', 's2.txt', 'x\n');
  const result = await deliverPullRequests({ root: work, commit: sh(work, 'rev-parse', 'HEAD'), config, file: async item => { filed.push(item.title); return 'GY-5'; }, run, sleep: async () => {} });
  assert.equal(filed.length, 0);
  assert.match(result.problem ?? '', /Staging e2e could not run: declared secret E2E_EMAIL is not set: .*e2e-secrets\.uat\.env does not exist\. Add it/);
});

test('unit:tests/pull-request-delivery.test.ts — the delivery flow flag: merge (the original) by default, pull-request by choice, and merge turns PR delivery off with its settings kept', async () => {
  const pullRequests = { staging: { branch: 'staging', url: 'https://staging.example.test' } };
  assert.equal(deliveryFlow(undefined), 'merge');
  assert.equal(deliveryFlow({}), 'merge');
  assert.equal(deliveryFlow({ pullRequests }), 'pull-request', 'a file from before the flag keeps delivering by PR');
  assert.equal(deliveryFlow({ flow: 'merge', pullRequests }), 'merge');
  const base = { mode: 'local', mergeGate: { preMerge: [], perCandidate: [] }, candidateSchedule: null, deploy: { adapter: 'command' } };
  assert.match(JSON.stringify(deliveryPolicySchema.safeParse({ ...base, flow: 'pull-request' }).error?.issues), /flow \\"pull-request\\" needs delivery.pullRequests/);
  assert.equal(deliveryPolicySchema.safeParse({ ...base, flow: 'sideways' }).success, false);
  const { root } = await repository();
  writeFileSync(join(root, 'graphyard.json'), JSON.stringify({ delivery: { flow: 'merge', pullRequests } }));
  assert.equal(await pullRequestDeliveryFor(root, root, 'HEAD', {}), null, 'flow merge ships no pull request even with the settings present');
});

test('unit:tests/pull-request-delivery.test.ts — a base branch that is the PR target is refused before anything is pushed', async () => {
  const { work } = await repository();
  const gh: string[][] = [];
  const run: Runner = async (command, args, options = {}) => command === 'gh' ? (gh.push(args), '')
    : execFileSync(command, args, { cwd: options.cwd, env: { ...process.env, ...options.env }, encoding: 'utf8', stdio: ['ignore', 'pipe', 'pipe'] });
  const commit = land(work, 'GY-3', 'Add export', 'e.txt', 'x\n');
  sh(work, 'push', '-q', 'origin', 'HEAD:main'); // the merge writer pushed the base, and the base is main
  const config = pullRequestDeliverySchema.parse({ staging: { branch: 'staging', url: 'https://staging.example.test', waitSeconds: 0 }, e2e: 'true' });
  const result = await deliverPullRequests({ root: work, commit, config, run, sleep: async () => {} });
  assert.match(result.problem ?? '', /needs its own integration base branch: .* is already on main/);
  assert.equal(gh.length, 0, 'no pull request is opened');
});

test('unit:tests/pull-request-delivery.test.ts — after a setup failure the same commit is verified again, and a PR whose create failed is created on retry', async () => {
  const { work } = await repository();
  const gh: string[][] = [];
  let createFails = true, prs = 0;
  const run: Runner = async (command, args, options = {}) => {
    if (command === 'gh') {
      gh.push(args);
      if (args[1] === 'create') { if (createFails) { createFails = false; throw new Error('HTTP 502'); } prs++; return ''; }
      return args[1] === 'list' && prs ? '4\n' : '';
    }
    return execFileSync(command, args, { cwd: options.cwd, env: { ...process.env, ...options.env }, encoding: 'utf8', stdio: ['ignore', 'pipe', 'pipe'] });
  };
  const commit = land(work, 'GY-4', 'Add search', 's2.txt', 'x\n');
  const deliver = (e2e: string) => deliverPullRequests({ root: work, commit, run, sleep: async () => {},
    config: pullRequestDeliverySchema.parse({ staging: { branch: 'staging', url: 'https://staging.example.test', waitSeconds: 0 }, e2e }) });
  // 1. The branch is pushed, then the PR create fails.
  assert.match((await deliver('true')).problem ?? '', /failed/);
  // 2. The retry creates the missing PR; staging e2e cannot run yet (a missing secret).
  const missing = await deliver('echo "declared secret E2E_EMAIL is not set"; exit 1');
  assert.equal(prs, 1, 'the PR is created on retry');
  assert.match(missing.problem ?? '', /Staging e2e could not run/);
  // 3. With the secret in place, the same commit is verified and the PR says so.
  const passed = await deliver('true');
  assert.equal(passed.problem, null);
  assert.ok(gh.some(args => args[1] === 'comment' && /Staging e2e passed/.test(args.at(-1)!)));
  // 4. Once its verdict is posted, nothing is left to deliver.
  const comments = gh.filter(args => args[1] === 'comment').length;
  assert.equal((await deliver('true')).problem, null);
  assert.equal(gh.filter(args => args[1] === 'comment').length, comments);
});
