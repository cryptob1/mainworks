import { test } from 'node:test';
import assert from 'node:assert/strict';
import { createElement } from 'react';
import { renderToStaticMarkup } from 'react-dom/server';
import { taskFlow, type DeployRecord } from '../web/task-flow.js';
import { PipelineRow } from '../web/components/task-evidence.js';
import { workFixture } from './helpers/work-fixture.js';
import type { Work } from '../src/model/work.js';

// The change page's Flow: the fixed pipeline a task runs (Builder → Review → Checks → PR → Staging →
// Staging e2e → Done) with each step's live state, and the rework loop back to the Builder.

const NOW = Date.parse('2030-06-01T12:00:00Z'), minute = 60_000;
const iso = (offset: number) => new Date(NOW + offset).toISOString();
const head = 'a'.repeat(40);
const candidate = { sha: head, baseSha: 'b'.repeat(40), pr: 1, branch: 'graphyard/gy-7', author: 'w' };
const pipeline = (fields: Record<string, unknown> = {}) => ({ attempts: [{ epoch: 1, owner: 'w', claimedAt: iso(-60 * minute), endedAt: null }], submittedAt: null, resubmittedAt: null, reworkRounds: 0, interventions: { blocked: 0, requirements: 0 }, ...fields }) as unknown as Work['pipeline'];
const item = (fields: Partial<Work> & Record<string, unknown> = {}) => workFixture({ key: 'GY-7', title: 'Due dates', stage: 'build', epoch: 1, policy: { checks: ['test'], review: false }, pipeline: pipeline(), ...fields });
const merged = (fields: Partial<Work> & Record<string, unknown> = {}) => item({ stage: 'done', candidate, submission: { epoch: 1, pr: 1 } as Work['submission'], pipeline: pipeline({ submittedAt: iso(-30 * minute) }),
  delivery: { mergedAt: iso(-10 * minute), mergeSha: 'f'.repeat(40), authorizationRevision: 1 } as Work['delivery'], ...fields });
const states = (work: Work, deploys: DeployRecord | null = null) => Object.fromEntries(taskFlow(work, null, deploys, NOW).steps.map(step => [step.id, step.state]));
const prRun = (lines: string[], problem: string | null = null, items = ['GY-7']): DeployRecord => ({ items, runs: [{ tail: lines }], problem });

test('unit:tests/task-flow.test.ts — a building task runs at the Builder with its clock; nothing after it is reached yet', () => {
  const work = item({ lease: { owner: 'w', epoch: 1 } as unknown as Work['lease'] });
  const flow = taskFlow(work, null, null, NOW);
  assert.deepEqual(flow.steps.map(step => step.id), ['builder', 'review', 'checks', 'done'], 'no pull-request steps where the project does not deliver by pull request');
  assert.deepEqual(flow.steps.map(step => step.state), ['running', 'skipped', 'waiting', 'waiting']);
  assert.equal(flow.steps[0]!.since, NOW - 60 * minute);
  const html = renderToStaticMarkup(createElement(PipelineRow, { item: work, timings: null, median: null, now: NOW }));
  assert.match(html, /aria-label="Flow"/);
  assert.match(html, /data-stage="builder" data-state="running"[^>]*>.*?data-live-timer[^>]*>1:00:00</);
  assert.match(html, /data-rework="not-taken"/);
});

test('unit:tests/task-flow.test.ts — a failed merge trial fails Checks; once sent back the task is the Builder\'s again and the rework arrow reads taken', () => {
  const refused = { key: 'GY-7', state: 'refused', head, refusal: { kind: 'merge', reason: '2 tests failed', cause: 'trial-failed' }, events: 3 } as unknown as Work['mergeLedger'];
  const handedIn = { candidate, submission: { epoch: 1, pr: 1 } as Work['submission'], pipeline: pipeline({ submittedAt: iso(-30 * minute) }), mergeLedger: refused };
  assert.equal(states(item({ stage: 'test', ...handedIn })).checks, 'failed');
  const back = item({ ...handedIn, reworkRequested: true, pipeline: pipeline({ submittedAt: iso(-30 * minute), reworkRounds: 1 }) });
  assert.deepEqual(Object.values(states(back)).slice(0, 3), ['waiting', 'skipped', 'waiting']);
  const html = renderToStaticMarkup(createElement(PipelineRow, { item: back, timings: null, median: null, now: NOW }));
  assert.match(html, /data-rework="taken"/);
  assert.match(html, /changes requested · checks failed → back to Builder · taken 1 time/);
});

test('unit:tests/task-flow.test.ts — a merged task without pull-request delivery is Done, PR and staging are no steps of it', () => {
  assert.deepEqual(states(merged(), { items: ['GY-7'], runs: [{ stage: 'uat', tail: ['deployed to uat'] } as unknown as DeployRecord['runs'][number]], problem: null }),
    { builder: 'done', review: 'skipped', checks: 'done', done: 'done' });
  assert.deepEqual(states(merged()), { builder: 'done', review: 'skipped', checks: 'done', done: 'done' });
});

test('unit:tests/task-flow.test.ts — pull-request delivery: PR and staging done from the run log; e2e green finishes the flow, red reworks it', () => {
  const delivered = ['GY-7: pull request opened against main', 'GY-7: on staging at 0123456789ab'];
  assert.deepEqual(states(merged(), prRun([...delivered, 'Staging e2e passed on 0123456789ab'])),
    { builder: 'done', review: 'skipped', checks: 'done', pr: 'done', staging: 'done', e2e: 'done', done: 'done' });
  const red = taskFlow(merged(), null, prRun([...delivered, 'Staging e2e failed on 0123456789ab'], 'GY-7: staging e2e failed; rework GY-8 filed'), NOW);
  assert.deepEqual(red.steps.slice(3).map(step => step.state), ['done', 'done', 'failed', 'waiting']);
  assert.equal(red.rework.taken, true);
  assert.equal(red.rework.label, 'changes requested · checks failed · staging tests failed → back to Builder');
  assert.deepEqual(states(merged(), prRun(['GY-7: pull request opened against main'], 'GY-7 does not apply cleanly onto staging; its pull request is open, and staging needs the conflict resolved by hand.')).staging, 'failed');
  // Another change's delivery says nothing about this one.
  assert.equal(states(merged(), prRun(['GY-9: pull request opened against main'], null, ['GY-9'])).pr, 'unknown');
});
