import { test } from 'node:test';
import assert from 'node:assert/strict';
import { randomUUID } from 'node:crypto';
import { realpath, writeFile } from 'node:fs/promises';
import { join } from 'node:path';
import { useTestStore } from './helpers/test-store.js';
import { temporaryDirectory } from './helpers/temp-dirs.js';
import { git, gitRepo } from './helpers/git-repo.js';
import { api, apiOk } from './helpers/api.js';
import { lifecycle } from './helpers/work-lifecycle.js';
import { gitRunnerFor } from '../src/merge-writer/local-observation.js';
import { workerVerificationPump } from '../src/daemon/worker-verification.js';
import { mergeQueue } from '../src/model/merge-queue.js';
import { plainReason } from '../src/model/plain-status.js';
import { refusalAction } from '../src/model/next-action.js';
import { runBuilderTrial, type BuilderTrialResult } from '../src/merge-writer/worker-check.js';
import { writeMachines } from '../src/master/verification-slots.js';
import type { Engine } from '../src/engine.js';
import type { Work } from '../src/model.js';
import { repositoryPolicy, setRepositoryPolicy } from '../src/model-boundary/repository-policy.js';
setRepositoryPolicy({ ...repositoryPolicy(), e2e: { pendingOutcomes: 'non-blocking', serve: { command: 'true', url: 'http://127.0.0.1:9', readySeconds: 1 } } });

// GY-5609 AC-1: a submitted head enters the merge queue only once a Builder trial check (`mainworks check trial`) passed on
// exactly that head. The control plane keeps a pass for its head; the build gate refuses any other head and status names the check.
// The trial itself is a stub: what the loop's host returns for a run on a build machine.

const operator = { id: 'operator', role: 'admin' as const, sessionKind: 'human' as const }, worker = { id: 'worker', role: 'worker' as const };
const credentials = [{ ...worker, token: 'worker-test-token' }, { id: 'host', role: 'coordinator' as const, token: 'host-test-token' }];
let engine: Engine, url = '', checkout = '';
useTestStore('merge-requires-builder-check', { leaseSeconds: 600, principals: [operator, ...credentials], credentials, builderCheck: 'required' }, async ctx => {
  ({ engine, url } = ctx);
  checkout = join(await realpath(await temporaryDirectory('merge-requires-builder-check')), 'checkout');
  await gitRepo({ root: checkout, origin: true, files: { 'src/app.ts': 'export const app = 1;\n' } });
  engine.gitRunner = gitRunnerFor(checkout); engine.baseBranch = 'main';
});

const mutate = (path: string, body: unknown) => apiOk(url, 'host-test-token', path, { method: 'POST', body });
const read = async (work: Work) => (await engine.store.list()).find(item => item.id === work.id)!;
const buildReasons = (work: Work) => work.gates.find(gate => gate.name === 'build')!.reasons;
/** The queue as the merge writer reads it, with the review gate passed so only the build gate decides. */
const queued = (work: Work) => mergeQueue([{ ...work, gates: work.gates.map(gate => gate.name === 'review' ? { ...gate, passed: true, reasons: [] } : gate) }], {}, Date.now()).queue.map(entry => entry.key);

async function assigned(n: number) {
  const branch = `mainworks/gy-${n}-check`, worktree = join(checkout, '.mainworks', 'worktrees', `GY-${n}`);
  git(checkout, 'worktree', 'add', '-q', '-b', branch, worktree, 'main');
  const work = await lifecycle(engine, operator, { type: 'chore', title: `Checked head ${n}`, criteria: [{ id: 'AC-1', text: 'Behaves', proofs: ['integration:claim-safety', 'e2e:fixture'] }] },
    { claim: worker, workspace: { host: 'test', path: worktree, branch } });
  const commit = async (text: string) => { await writeFile(join(worktree, 'src', 'app.ts'), text); git(worktree, 'commit', '-qam', text); return git(worktree, 'rev-parse', 'HEAD'); };
  return { work, commit };
}

/** The Builder's `check trial` through the real route and the loop's pump, the build machine answering `passed`. */
async function checkTrial(work: Work, head: string, passed: boolean, trial: (request: Parameters<typeof runBuilderTrial>[0]) => Promise<BuilderTrialResult> =
  async request => ({ head: request.head, host: 'build-a', passed, failures: passed ? [] : ['test tests/app.test.ts'], output: '' })) {
  const pump = workerVerificationPump(checkout, () => 'test', mutate, () => checkout, undefined, undefined, trial as never);
  const asking = api(url, 'worker-test-token', `work/${work.id}/worker-verification`, { body: { mode: 'trial', head, epoch: work.epoch } });
  const pumping = setInterval(() => { void pump().catch(() => {}); }, 50);
  try { return await asking; } finally { clearInterval(pumping); }
}

test('unit:merge-requires-builder-check — a submitted head with no passing Builder trial check on it stays out of the merge queue and status names the check; a head whose check passed queues as today', { timeout: 120_000 }, async () => {
  // A check that failed records nothing, and a pass on an earlier head does not carry to the head submitted.
  const { work, commit } = await assigned(1);
  const failed = await commit('export const app = 2;\n');
  assert.equal((await checkTrial(work, failed, false)).body.passed, false);
  assert.equal((await read(work)).passedTrialCheck, undefined, 'a failing check records nothing');
  const earlier = await commit('export const app = 3;\n');
  assert.equal((await checkTrial(work, earlier, true)).body.passed, true);
  assert.equal((await read(work)).passedTrialCheck?.head, earlier, 'a pass is kept for its head');
  const submitted = await commit('export const app = 4;\n');
  await engine.execute(worker, 'submit', work.id, { epoch: work.epoch, head: submitted }, randomUUID());
  const unchecked = await read(work);
  assert.equal(unchecked.candidate?.sha, submitted);
  const refusal = `No passing Builder trial check on ${submitted.slice(0, 12)}: the Builder runs check trial on this head`;
  assert.deepEqual(buildReasons(unchecked), [refusal]);
  assert.deepEqual(queued(unchecked), [], 'the head does not enter the merge queue');
  // Status names the missing check, in the API the CLI reads and in the owner's words, and the head goes back to a Builder.
  const status = await apiOk(url, 'worker-test-token', `work/${work.key}`);
  assert.ok(JSON.stringify(status.gates ?? status.work?.gates).includes(refusal), JSON.stringify(status).slice(0, 400));
  assert.equal(plainReason(refusal, 'build', Date.now()).text, `No passing trial check on ${submitted.slice(0, 12)} yet: the builder runs mainworks check trial`);
  assert.equal(refusalAction(unchecked, 'build', refusal, [unchecked], new Date()), 'request-rework');

  // A head whose check passed before it was submitted passes the build gate and queues.
  const { work: other, commit: commitOther } = await assigned(2);
  const checked = await commitOther('export const app = 5;\n');
  assert.equal((await checkTrial(other, checked, true)).body.passed, true);
  await engine.execute(worker, 'submit', other.id, { epoch: other.epoch, head: checked }, randomUUID());
  const passing = await read(other);
  assert.deepEqual(buildReasons(passing), []);
  assert.deepEqual(queued(passing), [passing.key]);
});

test('unit:merge-requires-builder-check — on an install with no build machine, check trial says the merge trial alone checks the head, and the head queues', { timeout: 120_000 }, async () => {
  // The real check, reading a machines file that lists only the Lead: it runs nothing and keeps its head as checked.
  const slots = await temporaryDirectory('no-build-machine');
  writeMachines(slots, [{ name: 'lead', local: true, away: false, cores: 6, busy: 0, celsius: 40 }]);
  const { work, commit } = await assigned(3);
  const head = await commit('export const app = 6;\n');
  const reply = (await checkTrial(work, head, true, request => runBuilderTrial({ ...request, slots }))).body;
  assert.equal(reply.passed, true);
  assert.equal(reply.output, 'This install has no build machine, so check trial runs nothing: the merge trial alone checks this head.');
  assert.equal((await read(work)).passedTrialCheck?.head, head);
  await engine.execute(worker, 'submit', work.id, { epoch: work.epoch, head }, randomUUID());
  const submitted = await read(work);
  assert.deepEqual(buildReasons(submitted), []);
  assert.deepEqual(queued(submitted), [submitted.key]);
});
