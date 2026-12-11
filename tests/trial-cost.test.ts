import { test } from 'node:test';
import assert from 'node:assert/strict';
import { existsSync, readFileSync } from 'node:fs';
import { join } from 'node:path';
import { gitRepo } from './helpers/git-repo.js';
import { temporaryDirectory } from './helpers/temp-dirs.js';
import { until } from './helpers/until.js';
import { launchTrialRun, trialRunsDirectory, type TrialRunSpec } from '../src/merge-writer/trial-run.js';
import { gateTrialKey } from '../src/merge-writer/trial-load.js';
import { trialCostSummary } from '../src/merge-writer/trial-cost.js';
import { masterStatusReport } from '../src/cli/master-status.js';
import { loopConfigWithToken } from './helpers/loop-fixture.js';
import { workFixture } from './helpers/work-fixture.js';
import { herdrSubcommand, isHerdrCommand } from '../src/master/herdr.js';

// GY-5752: a real detached trial run writes every case it selected — with why it was selected, whether
// the run ran it and its seconds — beside the cores it was bound to and its wall time, into its
// result.json, and lead status sums the last 24 h of that: core-hours per merged item, cases per trial
// and the costliest cases. A run that reaches no verdict still records what it spent.

type Reported = { ok: boolean; cores: number; wallMs: number; error?: { name: string; message: string }; run?: { cases?: { case: string; reason: string; ran: string; seconds: number }[] } };

/** A repository with no checks: its trial reaches its verdict in its own process, without a container. */
async function repository(label: string) {
  const { root, head } = await gitRepo({ label, files: { file: 'content\n' } });
  return { root, base: await temporaryDirectory(`${label}-base`), mergeSha: head };
}

const specOf = (repo: { root: string; base: string; mergeSha: string }, overrides: Partial<TrialRunSpec> = {}): TrialRunSpec =>
  ({ version: 1, key: gateTrialKey, head: repo.mergeSha, mergeSha: repo.mergeSha, baseTip: null, changedFiles: ['file'], proofs: [], e2eProofs: [],
    reproduce: false, cores: 2, boundOnly: true, reason: 'batch gate check', timeoutMs: 120_000, root: repo.root, base: repo.base, hidden: [], startedAt: new Date().toISOString(), ...overrides });

/** Launches one detached trial run and answers the result.json it wrote. */
async function trialRun(runsRoot: string, spec: TrialRunSpec) {
  const handle = launchTrialRun({ runsRoot, pollMs: 100, spec });
  await until(() => existsSync(join(handle.directory, 'result.json')), `the trial run of ${spec.root} writes result.json`, 240_000, 100);
  return JSON.parse(readFileSync(join(handle.directory, 'result.json'), 'utf8')) as Reported;
}

const round1 = (value: number) => Math.round(value * 10) / 10;

test('unit:trial-cost — a detached trial run records its cases with why they were selected and its cores and wall time, and lead status sums the last 24 h per merged item', { timeout: 240_000 }, async () => {
  const repo = await repository('trial-cost'), runsRoot = trialRunsDirectory(repo.root);

  // A case the head does not hold: listed with the reason the trial selected it, not run, at no seconds.
  const sweep = await trialRun(runsRoot, specOf(repo, { e2eProofs: ['e2e:absent'], reason: 'catalog sweep' }));
  assert.equal(sweep.ok, true, JSON.stringify(sweep.error));
  assert.deepEqual(sweep.run?.cases, [{ case: 'absent', reason: 'catalog sweep', ran: 'not run', seconds: 0 }], 'each case is listed with why it was selected, whether it ran and its seconds');
  assert.equal(sweep.cores, 2, 'the run records the cores it was bound to');
  assert.ok(sweep.wallMs > 0, 'the run records how long it ran');
  const rerun = await trialRun(runsRoot, specOf(repo, { e2eProofs: ['e2e:absent'], reason: 'batch gate rerun' }));
  assert.deepEqual(rerun.run?.cases, [{ case: 'absent', reason: 'batch gate rerun', ran: 'not run', seconds: 0 }], 'the same case selected by another run carries that run\'s reason');

  // A trial of a repository that does not exist reaches no verdict, and still records what it spent.
  const noVerdict = await trialRun(runsRoot, specOf({ ...repo, root: join(repo.root, 'no-such-repository') }, { reason: 'batch gate rerun' }));
  assert.equal(noVerdict.ok, false, 'a trial of a repository that does not exist reaches no verdict');
  assert.equal(noVerdict.cores, 2);
  assert.ok(noVerdict.wallMs > 0);

  const now = Date.now(), runs = [sweep, rerun, noVerdict], coreHours = round1(runs.reduce((sum, run) => sum + run.cores * run.wallMs, 0) / 3_600_000);
  const summary = trialCostSummary(runsRoot, [new Date(now - 3_600_000).toISOString(), new Date(now - 25 * 3_600_000).toISOString()], now);
  assert.ok(summary, 'the finished trials in the last 24 h are summed');
  assert.deepEqual({ ...summary, costliest: summary.costliest.map(entry => entry.case), line: undefined }, {
    trials: 3, withoutVerdict: 1, coreHours, merges: 1, coreHoursPerMergedItem: coreHours, casesPerTrial: { median: 1, p90: 1 }, costliest: ['absent'], line: undefined,
  }, 'the merge a day ago is outside the window; the run with no verdict is counted and named');
  assert.deepEqual(summary.costliest[0], { case: 'absent', seconds: 0, selected: 2, reasons: { 'catalog sweep': 1, 'batch gate rerun': 1 } }, 'each costliest case carries how many trials selected it and why');
  assert.match(summary.line, /^[\d.]+ core-hours per merged item over 1 merged item \(3 trials spent [\d.]+ core-hours, 1 without a verdict\); 1 case per trial at the median, 1 at p90; costliest: absent 0 s over 2 selections$/, summary.line);

  // Lead status carries the same figures, with the merge it counts coming from the delivered item.
  const { config } = await loopConfigWithToken('trial-cost-lead', { repository: 'test/repository', cliPath: '/bin/mainworks', hostId: 'test-host', masterAgentName: 'master' });
  const delivered = workFixture({ key: 'GY-2', title: 'Delivered change', stage: 'done', delivery: { mergedAt: new Date(now - 3_600_000).toISOString(), mergeSha: 'e'.repeat(40), authorizationRevision: 1 } });
  const status = await masterStatusReport(repo.root, config, async () => ({ work: [delivered], now: new Date(now).toISOString() }),
    async (command, args) => isHerdrCommand(command) ? (herdrSubcommand(args)[1] === 'list' ? JSON.stringify({ agents: [] }) : '') : `${'b'.repeat(40)}\n`);
  assert.deepEqual({ ...status.trialCost!, costliest: status.trialCost!.costliest.map(entry => entry.case) }, { ...summary, costliest: ['absent'] }, 'lead status shows the last 24 h of trial compute');

  // A day later neither run nor merge is in the window: nothing is summed.
  assert.equal(trialCostSummary(runsRoot, [new Date(now).toISOString()], now + 25 * 3_600_000), null, 'runs and merges outside the last 24 h sum to nothing');
});
