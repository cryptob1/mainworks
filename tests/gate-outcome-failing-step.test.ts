import { test } from 'node:test';
import assert from 'node:assert/strict';
import { writeFile } from 'node:fs/promises';
import { createElement } from 'react';
import { renderToStaticMarkup } from 'react-dom/server';
import { join } from 'node:path';
import { bootstrapGate, gateSummary, mainRed, mergesPaused, runGate, type GatePorts } from '../src/batch-gate.js';
import { batchGatePorts } from '../src/daemon/cycle-batch-gate.js';
import { deliveryStatus } from '../src/model/delivery-status.js';
import { runTrialE2eGroup } from '../src/merge-writer/e2e-trial.js';
import { commandApplication } from '../src/merge-writer/serve-head.js';
import type { MergeTrialRun } from '../src/merge-writer/executor.js';
import { git, gitRepo } from './helpers/git-repo.js';
import { mergeWriterReadsFixture } from './helpers/merge-writer-cycle.js';
import { observationFixture } from './helpers/observation-fixture.js';
import { temporaryDirectory } from './helpers/temp-dirs.js';
import { workFixture } from './helpers/work-fixture.js';
import DeliveryPage from '../web/pages/delivery.js';
import type { Dashboard } from '../web/pages/dashboard.js';

// GY-5600: on 12-09 create-work-item failed the release check for 12 h and lead status showed only
// `'create-work-item': 'fail'`, so nobody could see which step failed. Each failing case now carries its
// failing step's index and name, its reason and up to 20 last output lines, credentials masked.

const secret = 'ghp_abcdefghijklmnopqrstuvwxyz0123456789';
const red = (lines: number | null) => JSON.stringify({
  id: 'red', title: 'A case that fails at its second step', target: 'any', required: false,
  steps: [
    { kind: 'command', name: 'set up', run: 'true', timeoutSeconds: 60 },
    { kind: 'command', name: 'release the item', run: lines === null ? 'true' : `for i in $(seq 1 ${lines}); do echo "red line $i"; done; echo "token=${secret}"; echo "expected 200, received 500"; exit 1`, timeoutSeconds: 60 },
  ],
});
const green = JSON.stringify({ id: 'green', title: 'A case that passes', target: 'any', required: false, steps: [{ kind: 'command', name: 'pass', run: 'true', timeoutSeconds: 60 }] });

/** A repository whose verified commit passes both cases and whose batch tip (one landing of GY-1) fails red. */
async function world() {
  const repo = await gitRepo({ label: 'gate-outcome-failing-step', files: { 'e2e/cases/red.json': red(null), 'e2e/cases/green.json': green } });
  await writeFile(join(repo.root, 'e2e/cases/red.json'), red(40));
  git(repo.root, 'commit', '-qam', 'GY-1 breaks red');
  const tip = git(repo.root, 'rev-parse', 'HEAD');
  let clock = Date.parse('2026-12-09T12:00:00Z');
  const advance: { ms: number } = { ms: 0 };
  const reads = mergeWriterReadsFixture({
    now: () => clock, fetch: async () => tip, holds: async () => true,
    git: async args => git(repo.root, ...args),
    // The real e2e runner runs each case at the commit the gate asked for.
    trial: async (commit, _files, item) => {
      const worktree = join(await temporaryDirectory('gate-outcome-checkout'), 'checkout');
      git(repo.root, 'worktree', 'add', '-q', '--detach', worktree, commit);
      const proofs = item.criteria.flatMap(criterion => criterion.proofs);
      const e2e = proofs.length ? await runTrialE2eGroup(commandApplication({ command: 'true', url: 'http://127.0.0.1:1', readySeconds: 1 }), proofs,
        { worktree, mergeSha: commit, proofs, env: { PATH: process.env.PATH ?? '' }, scratch: worktree, budgetMs: 60_000, holds: async () => true, log: () => {} }, 'http://127.0.0.1:1') : [];
      clock += advance.ms;
      return { build: 'pass', tests: { passed: 0, failed: [], files: 0 }, durationMs: 1, logTail: '', files: [], proofs: {}, e2e } as unknown as MergeTrialRun;
    },
  });
  const landing = { sha: tip, before: repo.head, subject: 'Merge GY-1: change red', item: workFixture({ key: 'GY-1', criteria: [{ id: 'AC-1', text: 'Done', proofs: ['e2e:red'] }] }) };
  const record = bootstrapGate('owner/project', repo.head);
  const inFlight: unknown[] = [];
  const ports: GatePorts = {
    ...batchGatePorts({ ...reads, git: reads.git! }, []),
    landings: async () => [landing], core: async () => ['green'], files: async () => ['e2e/cases/red.json'],
    revert: async () => ({ held: 'the revert trial could not run here' }),
    checkpoint: async () => { inFlight.push(gateSummary(record)?.inFlight); },
  };
  return { record, ports, tip, advance, inFlight, repoHead: repo.head };
}

const expected = {
  step: { index: 1, name: 'release the item' },
  reason: 'the command exited 1',
};

function assertDetail(verdict: unknown, where: string) {
  assert.ok(verdict && typeof verdict === 'object', `${where}: a failing case carries its detail, not a bare 'fail': ${JSON.stringify(verdict)}`);
  const failure = verdict as { step: unknown; reason: string; output: string[] };
  assert.deepEqual(failure.step, expected.step, `${where}: the failing step's index and name`);
  assert.match(failure.reason, /exited 1/, `${where}: the step's reason`);
  assert.ok(failure.output.length > 0 && failure.output.length <= 20, `${where}: up to 20 output lines, got ${failure.output.length}`);
  assert.equal(failure.output.at(-1), 'expected 200, received 500', `${where}: the last output line`);
  assert.ok(!failure.output.join('\n').includes(secret), `${where}: the credential is masked`);
  assert.ok(failure.output.some(line => line.includes('[redacted]')), `${where}: the masked line stays`);
}

test('unit:gate-outcome-failing-step — a release check case that fails names its failing step, reason and last 20 lines in lead status and on the Releases page; passing cases stay a bare pass', { timeout: 120_000 }, async () => {
  const { record, ports, tip, inFlight, repoHead } = await world();
  const outcome = await runGate(ports, record);
  assert.equal(outcome.outcome, 'held');
  const summary = gateSummary(record)!;
  assert.equal(summary.lastOutcome?.cases?.green, 'pass', 'a passing case stays a bare pass');
  assertDetail(summary.lastOutcome?.cases?.red, 'lead status batchGate.lastOutcome');
  // The batch run, its re-run and the bisect probe each failed red: while the check ran, lead status showed it.
  const running = inFlight.filter(entry => (entry as { cases?: Record<string, unknown> } | null)?.cases?.red);
  assert.ok(running.length, `inFlight carried red's failure while the check ran: ${JSON.stringify(inFlight.at(-1))}`);
  assertDetail((running.at(-1) as { cases: Record<string, unknown> }).cases.red, 'lead status batchGate.inFlight');
  assert.equal((running.at(-1) as { cases: Record<string, unknown> }).cases.green, 'pass');
  // The Releases page reads the same detail, and main reads red.
  const check = deliveryStatus({ main: tip, pending: 1 }, null, record).check;
  assertDetail(check.cases.red, 'Releases page');
  assert.equal(check.red, true);
  const page = renderToStaticMarkup(createElement(DeliveryPage, { status: { deliveryStatus: { check } }, view: 'releases', api: async () => ({}), work: [], observedAt: Date.now(), setView: () => {}, setSelected: () => {}, token: 't' } as unknown as Dashboard));
  assert.match(page, /red · Failed at step 2, release the item: the command exited 1/, 'the Releases page names the failing step and why');
  assert.match(page, /expected 200, received 500<\/pre>/, 'and its last output lines');
  assert.ok(!page.includes(secret), 'with the credential masked');
  assert.match(page, /green · Passed/);
  // A failing case that carries its detail still reads red (GY-5632): the line stops for it as for a bare 'fail'.
  const head = 'c'.repeat(40), observed = observationFixture({ sha: head, baseSha: repoHead }, { source: 'control-plane' });
  const waiting = workFixture({ key: 'GY-2', title: 'Change two', submission: { epoch: 1, pr: observed.candidate.pr }, candidate: observed.candidate, observation: observed,
    gates: [{ name: 'ready', passed: true, reasons: [] }, { name: 'build', passed: true, reasons: [] }, { name: 'review', passed: true, reasons: [] }] });
  assert.equal(mainRed(record), 'red', 'a case failing with its step detail names main red');
  assert.equal(mergesPaused(record, [waiting])?.line, 'Merges paused: main red (red); 1 approved heads wait', 'so approved heads still wait for main to verify');
});

test('unit:gate-outcome-failing-step — a run that times out keeps the failing-step detail of every case that failed before the timeout', { timeout: 120_000 }, async () => {
  const { record, ports, advance } = await world();
  // The batch run fails red in its own time; its re-run then runs past the bound.
  const run = ports.run;
  let runs = 0;
  ports.run = async (...args) => { advance.ms = runs++ ? 3 * 60 * 60_000 : 0; return run(...args); };
  const outcome = await runGate(ports, record);
  assert.equal(outcome.outcome, 'timeout');
  assert.equal(record.lastOutcome?.cases?.green, 'pass');
  assertDetail(gateSummary(record)!.lastOutcome?.cases?.red, 'a timed-out run');
});

test('unit:gate-outcome-failing-step — the next check, which reuses the steps a timed-out run finished, still names the failing step of each case that failed before the timeout', { timeout: 120_000 }, async () => {
  const { record, ports, advance } = await world();
  // The batch run and its re-run fail red in their own time; the verified-commit probe then runs past the bound.
  const run = ports.run;
  let runs = 0;
  ports.run = async (...args) => { advance.ms = runs++ === 2 ? 3 * 60 * 60_000 : 0; return run(...args); };
  assert.equal((await runGate(ports, record)).outcome, 'timeout');
  assertDetail(record.kept?.failures?.red, 'the gate record the timeout leaves for the next check');
  // The next check reads both finished steps instead of running red again, then settles a verdict.
  advance.ms = 0;
  const resumed = await runGate(ports, record);
  assert.match(resumed.resumed ?? '', /the batch run and the re-run/, 'the next check reused the steps the timeout cut after');
  assert.equal(record.lastOutcome?.outcome, 'held');
  assert.equal(record.lastOutcome?.cases?.green, 'pass');
  assertDetail(gateSummary(record)!.lastOutcome?.cases?.red, 'the check that resumed');
});
