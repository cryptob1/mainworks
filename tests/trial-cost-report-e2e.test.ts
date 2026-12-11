import { test } from 'node:test';
import assert from 'node:assert/strict';
import { existsSync, readFileSync } from 'node:fs';
import { mkdir, mkdtemp, rm, writeFile } from 'node:fs/promises';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import { temporaryDirectory } from './helpers/temp-dirs.js';
import { gitRepo } from './helpers/git-repo.js';
import { loopConfigWithToken } from './helpers/loop-fixture.js';
import { workFixture } from './helpers/work-fixture.js';
import { until } from './helpers/until.js';
import { herdrSubcommand, isHerdrCommand } from '../src/master/herdr.js';
import { masterStatusReport } from '../src/cli/master-status.js';
import { launchTrialRun, trialRunsDirectory, type TrialRunSpec } from '../src/merge-writer/trial-run.js';
import { caseSeconds, reportedCases, trialCostSummary } from '../src/merge-writer/trial-cost.js';
import { gateTrialKey } from '../src/merge-writer/trial-load.js';
import { declaredServeFromText, runTrialE2eGroup } from '../src/merge-writer/e2e-trial.js';

// GY-5752 AC-1: every trial's result.json lists each case with the reason it was selected, whether the
// run ran it (or reused an earlier result) and its seconds; lead status shows the last 24 h of trial
// compute — core-hours per merged item, cases per trial at the median and p90, and the five costliest
// cases with how many trials selected each and why.

type Reported = { ok: boolean; cores: number; wallMs: number; error?: { name: string; message: string }; run?: { cases?: { case: string; reason?: string; ran: string; seconds: number }[] } };

/** A repository with no checks: its trial reaches its verdict in its own process, without a container. */
async function repository(label: string) {
  const { root, head } = await gitRepo({ label, files: { file: 'content\n' } });
  return { root, base: await temporaryDirectory(`${label}-base`), mergeSha: head };
}

const specOf = (repo: Awaited<ReturnType<typeof repository>>, overrides: Partial<TrialRunSpec> = {}): TrialRunSpec =>
  ({ version: 1, key: gateTrialKey, head: repo.mergeSha, mergeSha: repo.mergeSha, baseTip: null, changedFiles: ['file'], proofs: [], e2eProofs: [],
    reproduce: false, cores: 2, boundOnly: true, reason: 'batch gate check', timeoutMs: 120_000, root: repo.root, base: repo.base, hidden: [], startedAt: new Date().toISOString(), ...overrides });

/** One detached trial run, launched as the batch gate launches one; answers what its result.json holds. */
async function trialRun(runsRoot: string, spec: TrialRunSpec) {
  const handle = launchTrialRun({ runsRoot, pollMs: 100, spec });
  await until(() => existsSync(join(handle.directory, 'result.json')), `the trial run of ${spec.root} writes result.json (${spec.reason})`, 240_000, 100);
  return JSON.parse(readFileSync(join(handle.directory, 'result.json'), 'utf8')) as Reported;
}

const servePort = 20000 + (process.pid % 20_000);
const shown = { id: 'shown', title: 'The served head answers', target: 'any', required: false, steps: [
  { kind: 'http', method: 'GET', path: '/', status: 200, expect: [{ path: 'message', equals: 'served' }] },
  // A step that takes a second, so the case's own seconds are above zero whatever the machine's speed.
  { kind: 'command', name: 'it settles', run: 'sleep 1' },
] };

/** A checkout that serves itself and holds one case, run on this machine as the daily served run runs its cases: no container. */
async function hostedCase(label: string) {
  const directory = await mkdtemp(join(tmpdir(), `${label}-`)), worktree = join(directory, 'checkout'), home = join(directory, 'home'), temporary = join(directory, 'tmp');
  try {
    await mkdir(join(worktree, 'e2e/cases'), { recursive: true }); await mkdir(home); await mkdir(temporary);
    const files = {
      'package.json': JSON.stringify({ name: 'fixture', scripts: { test: 'node --eval 0' } }),
      'mainworks.json': JSON.stringify({ e2e: { pendingOutcomes: 'non-blocking', serve: { command: 'node serve.js', url: `http://127.0.0.1:${servePort}`, readySeconds: 20 } } }),
      'serve.js': `require('node:http').createServer((request, response) => { response.writeHead(200, {'Content-Type':'application/json'}); response.end(JSON.stringify({ message: 'served' })); }).listen(${servePort}, '127.0.0.1');\n`,
      'e2e/cases/shown.json': JSON.stringify(shown),
    };
    for (const [file, text] of Object.entries(files)) await writeFile(join(worktree, file), text);
    const { serve } = declaredServeFromText(files['mainworks.json']);
    assert.ok(serve, 'the checkout declares the serve its case runs against');
    const [outcome] = await runTrialE2eGroup(serve, ['e2e:shown'], { worktree, mergeSha: 'c'.repeat(40), proofs: ['e2e:shown'],
      env: { PATH: process.env.PATH!, HOME: home, TMPDIR: temporary }, scratch: directory, budgetMs: 120_000,
      holds: async path => existsSync(join(worktree, path)), log: () => {} });
    assert.ok(outcome, 'the case ran');
    return { outcome };
  } finally { await rm(directory, { recursive: true, force: true }).catch(() => {}); }
}

const round1 = (value: number) => Math.round(value * 10) / 10;

test('e2e:trial-cost-report — every trial\'s result.json lists each case with why it was selected, whether it ran and its seconds, and lead status sums the last 24 h per merged item', { timeout: 600_000 }, async () => {
  const repo = await repository('trial-cost-report'), runsRoot = trialRunsDirectory(repo.root);

  // A case the head does not hold, selected by the catalog's sweep: listed with that reason, not run, at no seconds.
  const sweep = await trialRun(runsRoot, specOf(repo, { e2eProofs: ['e2e:absent'], reason: 'catalog sweep' }));
  assert.equal(sweep.ok, true, JSON.stringify(sweep.error));
  assert.deepEqual(sweep.run?.cases, [{ case: 'absent', reason: 'catalog sweep', ran: 'not run', seconds: 0 }], 'each case is listed with why it was selected, whether the run ran it and its seconds');
  assert.equal(sweep.cores, 2, 'the run records the cores it was bound to');
  assert.ok(sweep.wallMs > 0, 'the run records how long it ran');

  // The same case under the rerun's own reason, and a trial that selected no case at all.
  const rerun = await trialRun(runsRoot, specOf(repo, { e2eProofs: ['e2e:absent'], reason: 'batch gate rerun' }));
  assert.deepEqual(rerun.run?.cases, [{ case: 'absent', reason: 'batch gate rerun', ran: 'not run', seconds: 0 }], 'the same case selected by another trial carries that trial\'s reason');
  const nothing = await trialRun(runsRoot, specOf(repo, { e2eProofs: [], reason: 'batch gate check' }));
  assert.deepEqual(nothing.run?.cases, [], 'a trial that selected no case lists none');

  // A trial that reaches no verdict still records what it spent.
  const noVerdict = await trialRun(runsRoot, specOf({ ...repo, root: join(repo.root, 'no-such-repository') }, { e2eProofs: ['e2e:absent'], reason: 'batch gate check' }));
  assert.equal(noVerdict.ok, false, 'a trial of a repository that does not exist reaches no verdict');
  assert.ok(noVerdict.wallMs > 0 && noVerdict.cores === 2, 'a run with no verdict records its time and cores');

  // A case the run ran, on this machine as the daily served run runs its cases, carries its own seconds under its reason.
  const { outcome } = await hostedCase('trial-cost-shown');
  assert.equal(outcome.executed, 1, JSON.stringify(outcome.failingStep ?? ''));
  assert.equal(outcome.failed, 0);
  const shownSeconds = caseSeconds(outcome.durationMs);
  assert.ok(shownSeconds > 0, 'the case took its own seconds');
  assert.deepEqual(reportedCases([], [outcome], ['e2e:shown'], 'merge trial'), [{ case: 'shown', reason: 'merge trial', ran: 'run', seconds: shownSeconds }], 'a case the run ran is listed with its seconds');

  // One item merged in the last 24 h, and one a day before that.
  const mergedAt = [new Date().toISOString(), new Date(Date.now() - 25 * 3_600_000).toISOString()];
  const runs = [sweep, rerun, nothing, noVerdict], coreHours = round1(runs.reduce((sum, run) => sum + run.cores * run.wallMs, 0) / 3_600_000);
  const summary = trialCostSummary(runsRoot, mergedAt, Date.now());
  assert.ok(summary, 'the finished trials in the last 24 h are summed');
  assert.deepEqual({ ...summary!, costliest: summary!.costliest.map(entry => entry.case), line: undefined }, {
    trials: 4, withoutVerdict: 1, coreHours, merges: 1, coreHoursPerMergedItem: coreHours, casesPerTrial: { median: 1, p90: 1 }, costliest: ['absent'], line: undefined,
  }, 'every finished run is counted, the run with no verdict is named, and the merge a day ago is left out');
  assert.deepEqual(summary!.costliest[0], { case: 'absent', seconds: 0, selected: 2, reasons: { 'catalog sweep': 1, 'batch gate rerun': 1 } }, 'each costliest case carries how many trials selected it and why');

  // Lead status carries the same figure and one line naming it, over its snapshot's delivered items.
  const { config } = await loopConfigWithToken('trial-cost-report-lead', { repository: 'test/repository', cliPath: '/bin/mainworks', hostId: 'test-host', masterAgentName: 'master' });
  const delivered = (key: string, at: string) => workFixture({ key, title: 'Delivered change', stage: 'done', delivery: { mergedAt: at, mergeSha: 'e'.repeat(40), authorizationRevision: 1 } });
  const snapshot = { work: [delivered('GY-2', mergedAt[0]!), delivered('GY-3', mergedAt[1]!)], now: new Date().toISOString() };
  const status = await masterStatusReport(repo.root, config, async () => snapshot, async (command, args) => isHerdrCommand(command) ? (herdrSubcommand(args)[1] === 'list' ? JSON.stringify({ agents: [] }) : '') : `${'b'.repeat(40)}\n`);
  const trialCost = (status as unknown as { trialCost: NonNullable<ReturnType<typeof trialCostSummary>> }).trialCost;
  assert.ok(trialCost, 'lead status shows the trial compute it summed');
  assert.deepEqual({ ...trialCost, costliest: trialCost.costliest.map(entry => entry.case), line: undefined }, { ...summary!, costliest: ['absent'], line: undefined });
  assert.match(trialCost.line, /^[\d.]+ core-hours per merged item over 1 merged item \(4 trials spent [\d.]+ core-hours, 1 without a verdict\); 1 case per trial at the median, 1 at p90; costliest: absent 0 s over 2 selections$/, trialCost.line);

  // A day later none of it is in the window: nothing is summed.
  assert.equal(trialCostSummary(runsRoot, [new Date().toISOString()], Date.now() + 25 * 3_600_000), null, 'runs and merges outside the last 24 h sum to nothing');
});
