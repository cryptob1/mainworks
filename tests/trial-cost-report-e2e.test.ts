import { test } from 'node:test';
import assert from 'node:assert/strict';
import { randomUUID } from 'node:crypto';
import { existsSync, readFileSync } from 'node:fs';
import { join } from 'node:path';
import { useTestStore } from './helpers/test-store.js';
import { temporaryDirectory } from './helpers/temp-dirs.js';
import { gitRepo } from './helpers/git-repo.js';
import { loopConfigWithToken } from './helpers/loop-fixture.js';
import { apiOk } from './helpers/api.js';
import { until } from './helpers/until.js';
import { lifecycle } from './helpers/work-lifecycle.js';
import { itemObservation } from './helpers/observation-fixture.js';
import { deliverThroughLedger } from './helpers/ledger-delivery.js';
import { herdrSubcommand, isHerdrCommand } from '../src/master/herdr.js';
import { masterStatusReport } from '../src/cli/master-status.js';
import { launchTrialRun, trialRunsDirectory, type TrialRunSpec } from '../src/merge-writer/trial-run.js';
import { caseSeconds, trialCostSummary } from '../src/merge-writer/trial-cost.js';
import { gateTrialKey } from '../src/merge-writer/trial-load.js';
import { repositoryPolicy, setRepositoryPolicy } from '../src/model-boundary/repository-policy.js';
import type { Engine } from '../src/engine.js';
import type { Principal, Work } from '../src/model.js';

// GY-5752 AC-1: every trial's result.json lists each case with the reason it was selected, whether the
// run ran it or not, and its seconds; lead status shows the last 24 h of trial compute — core-hours per
// merged item, cases per trial at the median and p90, and the five costliest cases with how many trials
// selected each and why.

// The fixtures fire items, and every item owes an e2e proof; they declare the serve one needs.
setRepositoryPolicy({ ...repositoryPolicy(), e2e: { pendingOutcomes: 'non-blocking', serve: { command: 'true', url: 'http://127.0.0.1:9', readySeconds: 1 } } });

const operator: Principal = { id: 'operator', role: 'admin' };
const worker: Principal = { id: 'implementer', role: 'worker' };
const ci: Principal = { id: 'ci', role: 'producer', proofs: ['integration:claim-safety'] };
const coordinator: Principal = { id: 'coordinator', role: 'coordinator' };
const token = (actor: Principal) => `${actor.id}-token-${'x'.repeat(32)}`;
let engine: Engine, url: string;
useTestStore('trial-cost-report', { repository: 'test/repository', credentials: [operator, worker, ci, coordinator].map(actor => ({ ...actor, token: token(actor) })) }, ctx => { ({ engine, url } = ctx); });

type Reported = { ok: boolean; cores: number; wallMs: number; error?: { name: string; message: string };
  run?: { e2e?: { proof: string; case: string; executed: number; failed: number; missing?: boolean; durationMs?: number }[]; cases?: { case: string; reason: string; ran: string; seconds: number }[] } };

const servePort = 20000 + (process.pid % 20_000);
/** A repository that serves itself and holds one case: a trial of it runs its case in the trial container, as every trial with a case does. */
async function repository(label: string) {
  const fixture = await gitRepo({ label, files: {
    'package.json': JSON.stringify({ name: 'fixture', scripts: { test: 'node --eval 0' } }),
    'mainworks.json': JSON.stringify({ e2e: { pendingOutcomes: 'non-blocking', serve: { command: 'node serve.js', url: `http://127.0.0.1:${servePort}`, readySeconds: 20 } } }),
    'serve.js': `require('node:http').createServer((request, response) => { response.writeHead(200, {'Content-Type':'application/json'}); response.end(JSON.stringify({ message: 'served' })); }).listen(${servePort}, '127.0.0.1');\n`,
    'e2e/cases/shown.json': JSON.stringify({ id: 'shown', title: 'The served head answers', target: 'any', required: false,
      steps: [{ kind: 'http', method: 'GET', path: '/', status: 200, expect: [{ path: 'message', equals: 'served' }] }] }),
  } });
  return { root: fixture.root, head: fixture.head, base: await temporaryDirectory(`${label}-base`) };
}

/** One detached trial run, launched as the batch gate launches one; answers once the run wrote result.json. */
async function trialRun(repo: Awaited<ReturnType<typeof repository>>, spec: Pick<TrialRunSpec, 'reason' | 'e2eProofs'> & Partial<TrialRunSpec>) {
  const handle = launchTrialRun({ runsRoot: trialRunsDirectory(repo.root), pollMs: 100, spec: {
    version: 1, key: gateTrialKey, head: repo.head, mergeSha: repo.head, baseTip: null, changedFiles: [], proofs: [], reproduce: false, cores: 2, boundOnly: true,
    timeoutMs: 300_000, root: repo.root, base: repo.base, hidden: [], startedAt: new Date().toISOString(), ...spec,
  } });
  await until(() => existsSync(join(handle.directory, 'result.json')), `the trial run writes result.json (${spec.reason}: ${spec.e2eProofs.join(', ')})`, 300_000, 200);
  const result = JSON.parse(readFileSync(join(handle.directory, 'result.json'), 'utf8')) as Reported;
  return result;
}

/** An item delivered the way production delivers it: authorized, verified, independently observed, then the merge writer's ledger. */
async function delivered(mergedAt = new Date().toISOString()) {
  const head = 'a'.repeat(40), base = 'b'.repeat(40);
  let item = await lifecycle(engine, operator, { type: 'chore', title: 'Delivered change', criteria: [{ id: 'AC-1', text: 'Behaves', proofs: ['integration:claim-safety', 'e2e:fixture'] }] },
    { claim: worker, workspace: { host: 'test', path: `/tmp/trial-cost-${randomUUID()}`, branch: `mainworks/trial-cost-${randomUUID()}` }, submit: { pr: 1 } });
  item = await engine.observe(item.id, item.revision, itemObservation(item, head, base, { reviews: [{ reviewer: 'reviewer', sha: head, state: 'APPROVED' }], files: [] }));
  item = await engine.execute(ci, 'evidence', item.id, { proof: 'integration:claim-safety', sha: head, baseSha: base, policyRevision: 1, result: 'pass', executed: 5, skipped: 0, exercise: { behaviour: 'the change under test', result: 'fail', executed: 1 } }, randomUUID());
  item = await engine.observe(item.id, (await engine.store.workItem(item.id))!.revision, itemObservation(item, head, base, { reviews: [{ reviewer: 'reviewer', sha: head, state: 'APPROVED' }], files: [] }));
  const done: Work = await deliverThroughLedger(engine, item.id, 'e'.repeat(40), mergedAt);
  assert.equal(done.stage, 'done');
  return done;
}

const round1 = (value: number) => Math.round(value * 10) / 10;

test('e2e:trial-cost-report — every trial\'s result.json lists each case with why it was selected, whether it ran and its seconds, and lead status sums the last 24 h per merged item', { timeout: 900_000 }, async () => {
  const repo = await repository('trial-cost-report');

  // One batch gate check of a head that holds one case and names one it lacks: the case runs for its seconds, the other does not.
  const check = await trialRun(repo, { reason: 'batch gate check', e2eProofs: ['e2e:shown', 'e2e:absent'] });
  assert.equal(check.ok, true, `the check trial reached a verdict; a trial that runs a case needs the trial container: ${JSON.stringify(check.error)}`);
  const entries = new Map(check.run!.e2e!.map(entry => [entry.case, entry]));
  assert.deepEqual([...entries].map(([name, entry]) => [name, entry.executed, entry.failed]).sort(), [['absent', 0, 1], ['shown', 1, 0]], 'the head served and ran its case; the case it does not hold failed as missing');
  const shownSeconds = caseSeconds(entries.get('shown')!.durationMs);
  assert.ok(shownSeconds > 0, 'the case the run executed took its own seconds');
  assert.deepEqual(check.run?.cases, [
    { case: 'shown', reason: 'batch gate check', ran: 'run', seconds: shownSeconds },
    { case: 'absent', reason: 'batch gate check', ran: 'not run', seconds: 0 },
  ], 'each case is listed with why it was selected, whether the run ran it and its seconds');
  assert.equal(check.cores, 2, 'the run records the cores it was bound to');
  assert.ok(check.wallMs > 0, 'the run records how long it ran');

  // The catalog's sweep of the same case, under its own reason, and a rerun of a case the head lacks.
  const [sweep, rerun] = await Promise.all([
    trialRun(repo, { reason: 'catalog sweep', e2eProofs: ['e2e:shown'] }),
    trialRun(repo, { reason: 'batch gate rerun', e2eProofs: ['e2e:absent'] }),
  ]);
  assert.equal(sweep.ok, true, `the sweep trial reached a verdict: ${JSON.stringify(sweep.error)}`);
  assert.deepEqual(sweep.run?.cases?.map(entry => [entry.case, entry.reason, entry.ran]), [['shown', 'catalog sweep', 'run']]);
  assert.ok(sweep.run!.cases![0]!.seconds > 0);
  assert.equal(rerun.ok, true, `the rerun reached a verdict: ${JSON.stringify(rerun.error)}`);
  assert.deepEqual(rerun.run?.cases, [{ case: 'absent', reason: 'batch gate rerun', ran: 'not run', seconds: 0 }]);

  // A run that reaches no verdict still records what it spent.
  const noVerdict = await trialRun(repo, { reason: 'batch gate check', e2eProofs: ['e2e:absent'], root: join(repo.root, 'no-such-repository') });
  assert.equal(noVerdict.ok, false, 'a trial of a repository that does not exist reaches no verdict');
  assert.ok(noVerdict.wallMs > 0 && noVerdict.cores === 2, 'a run with no verdict records its time and cores');

  // One item merged in the last 24 h, and one a day before that.
  await delivered();
  await delivered(new Date(Date.now() - 25 * 3_600_000).toISOString());

  const runs = [check, sweep, rerun, noVerdict], coreHours = round1(runs.reduce((sum, run) => sum + run.cores * run.wallMs, 0) / 3_600_000);
  const summary = trialCostSummary(trialRunsDirectory(repo.root), [new Date().toISOString()], Date.now());
  assert.ok(summary, 'the runs in the last 24 h are summed');
  assert.deepEqual({ ...summary!, costliest: summary!.costliest.map(entry => entry.case), line: undefined }, {
    trials: 4, withoutVerdict: 1, coreHours, merges: 1, coreHoursPerMergedItem: coreHours, casesPerTrial: { median: 1, p90: 2 }, costliest: ['shown', 'absent'], line: undefined,
  }, 'every run is counted, the merge a day ago is left out, and the cases are at the median and p90');
  assert.deepEqual(summary!.costliest[0], { case: 'shown', seconds: round1(shownSeconds + sweep.run!.cases![0]!.seconds), selected: 2, reasons: { 'batch gate check': 1, 'catalog sweep': 1 } });
  assert.deepEqual(summary!.costliest[1], { case: 'absent', seconds: 0, selected: 2, reasons: { 'batch gate check': 1, 'batch gate rerun': 1 } });

  // Lead status carries the same figure and one line naming it.
  const { config } = await loopConfigWithToken('trial-cost-report-lead', { url, repository: 'test/repository', cliPath: '/bin/mainworks', hostId: 'test-host', masterAgentName: 'master', run: { masterHeartbeatMinutes: 240 } }, token(coordinator));
  const masterApi = (path: string) => path === 'flow' ? Promise.resolve({ measured: false }) : apiOk(url, token(coordinator), path, { signal: AbortSignal.timeout(30_000) });
  const status = await masterStatusReport(repo.root, config, masterApi, async (command, args) => isHerdrCommand(command) ? (herdrSubcommand(args)[1] === 'list' ? JSON.stringify({ agents: [] }) : '') : `${'b'.repeat(40)}\n`);
  const trialCost = (status as unknown as { trialCost: NonNullable<ReturnType<typeof trialCostSummary>> }).trialCost;
  assert.deepEqual({ ...trialCost, costliest: trialCost.costliest.map(entry => entry.case), line: undefined }, { ...summary!, costliest: ['shown', 'absent'], line: undefined }, 'lead status shows the last 24 h of trial compute');
  assert.match(trialCost.line, /^[\d.]+ core-hours per merged item over 1 merged item \(4 trials spent [\d.]+ core-hours, 1 without a verdict\); 1 case per trial at the median, 2 at p90; costliest: shown [\d.]+ s over 2 selections, absent 0 s over 2 selections$/, trialCost.line);

  // A day later none of it is in the window: nothing is summed.
  assert.equal(trialCostSummary(trialRunsDirectory(repo.root), [new Date().toISOString()], Date.now() + 25 * 3_600_000), null, 'runs and merges outside the last 24 h sum to nothing');
});
