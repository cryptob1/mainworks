import { test } from 'node:test';
import assert from 'node:assert/strict';
import { randomUUID } from 'node:crypto';
import { createElement } from 'react';
import { renderToStaticMarkup } from 'react-dom/server';
import { withDatabase } from './helpers/postgres.js';
import { workFixture } from './helpers/work-fixture.js';
import { observationFixture } from './helpers/observation-fixture.js';
import { Engine } from '../src/engine.js';
import type { Principal, Work } from '../src/model.js';
import { outcomeText } from '../src/model/outcome.js';
import { completionBody } from '../src/cli/complete.js';
import WorkPage from '../web/pages/work.js';
import { doneLine } from '../web/outcome-line.js';
import type { Dashboard } from '../web/pages/dashboard.js';
import { repositoryPolicy, setRepositoryPolicy } from '../src/model-boundary/repository-policy.js';

// A merged change says, in one owner-facing sentence its builder wrote at submit, what is now true:
// bound to the head it describes, shown on the Work board and first on the change page, never a gate.

setRepositoryPolicy({ ...repositoryPolicy(), e2e: { pendingOutcomes: 'non-blocking', serve: { command: 'true', url: 'http://127.0.0.1:9', readySeconds: 1 } } });
const NOW = Date.parse('2030-06-01T12:00:00Z');
const iso = (offsetMs: number) => new Date(NOW + offsetMs).toISOString();
const head = 'a1b2c3d4e5f6a7b8c9d0e1f2a3b4c5d6e7f8a9b0', mergeSha = 'f0e1d2c3b4a5968778695a4b3c2d1e0f1a2b3c4d';
const candidate = { sha: head, baseSha: '0123456789abcdef0123456789abcdef01234567', pr: 12, branch: 'graphyard/gy-31-1', author: 'worker-a' };
const sentence = 'The orders page shows each payoff\'s due date, so late ones stand out.';

function shipped(fields: Partial<Work> = {}): Work {
  return workFixture({ id: 'w-GY-31', key: 'GY-31', title: 'Due dates on orders', type: 'feature', priority: 1, criteria: [{ id: 'AC-1', text: 'Works', proofs: ['unit:x'] }],
    stage: 'done', epoch: 1, submission: { epoch: 1, pr: 12 }, candidate, observation: observationFixture(candidate, { source: 'control-plane', merged: true, mergeSha, files: ['web/orders.tsx'], at: iso(-30 * 60_000) }),
    delivery: { mergedAt: iso(-30 * 60_000), mergeSha, authorizationRevision: 1 } as Work['delivery'],
    pipeline: { attempts: [{ epoch: 1, owner: 'worker-a', claimedAt: iso(-102 * 60_000), endedAt: iso(-40 * 60_000), end: 'submitted' }] } as unknown as Work['pipeline'],
    createdAt: iso(-5 * 3_600_000), updatedAt: iso(-30 * 60_000), stageEnteredAt: iso(-30 * 60_000), ...fields });
}
const nowCell = (work: Work) => {
  const html = renderToStaticMarkup(createElement(WorkPage, { work: [work], board: null, status: { repository: 'owner/app' }, observedAt: NOW, query: work.key, filter: null,
    setFilter: () => {}, setQuery: () => {}, setSelected: () => {}, setCreating: () => {}, setView: () => {} } as unknown as Dashboard));
  const row = html.slice(html.indexOf(`data-row="${work.key}"`)), cell = row.slice(row.indexOf('data-col="now"'));
  return cell.slice(0, cell.indexOf('</td>'));
};

test('unit:tests/merged-outcome-sentence.test.ts — a merged row\'s Now says what is now true; without a sentence for its head it reads as before', () => {
  const outcome = { text: sentence, sha: head, by: 'worker-a', at: iso(-40 * 60_000) };
  const withSentence = nowCell(shipped({ outcome }));
  assert.match(withSentence, /The orders page shows each payoff(&#x27;|')s due date, so late ones stand out\./);
  assert.doesNotMatch(withSentence, /Shipped|Merged|commit/, 'the stage word is not shown twice');
  const before = nowCell(shipped());
  assert.doesNotMatch(before, /orders page/);
  assert.ok(before.replace(/<[^>]*>/g, '').replace(/^[^>]*>/, '').trim().length > 0, 'no empty cell: the stage word stays');
  assert.equal(nowCell(shipped({ outcome: { ...outcome, sha: 'b'.repeat(40) } })), before, 'a sentence for another head never carries over');
  const long = `The orders page shows each payoff's due date, highlights the late ones in red and sorts them first for the closer, so nothing slips past a deadline again.`;
  const capped = nowCell(shipped({ outcome: { ...outcome, text: long } }));
  assert.match(capped, /…/, 'a long sentence is cut on the row');
  assert.match(capped, /title="The orders page[^"]*deadline again\."/, 'with the full text a hover away');
});

test('unit:tests/merged-outcome-sentence.test.ts — the change page\'s first line: Done, the sentence, how long it was worked on and when it merged', () => {
  const line = doneLine(shipped({ outcome: { text: sentence, sha: head, by: 'worker-a', at: iso(-40 * 60_000) } }));
  assert.equal(line?.text, sentence);
  assert.equal(line?.worked, '1h 12m');
  assert.ok(line?.at);
  assert.equal(doneLine(shipped()), null, 'no sentence, no line: the page reads as before');
  assert.equal(doneLine(shipped({ outcome: { text: sentence, sha: head, by: 'w', at: iso(0) }, delivery: undefined, observation: observationFixture(candidate, { source: 'control-plane', merged: false, at: iso(0) }) })), null, 'nothing unmerged says Done');
});

test('unit:tests/merged-outcome-sentence.test.ts — complete --outcome sends one line, and refuses more', () => {
  assert.deepEqual(completionBody(['3', '--head', head, '--outcome', sentence], () => head), { epoch: 3, head, outcome: sentence });
  assert.deepEqual(completionBody(['3', `--outcome=${sentence}`], () => head), { epoch: 3, head, outcome: sentence });
  assert.deepEqual(completionBody(['3'], () => head), { epoch: 3, head });
  assert.throws(() => completionBody(['3', '--outcome', 'line one\nline two'], () => head), /one line/);
});

const operator: Principal = { id: 'human-operator', role: 'admin', sessionKind: 'human' };
const worker: Principal = { id: 'builder-a', role: 'worker', sessionKind: 'ai' };

test('integration:tests/merged-outcome-sentence.test.ts — submit binds the builder\'s sentence to the head it submits, records it, and a new head drops it', async () => {
  const store = await withDatabase('merged-outcome-sentence');
  await store.init();
  try {
    const engine = new Engine(store, 60, 'owner/project');
    engine.principals = [operator, worker];
    let current = 'c'.repeat(40);
    engine.gitRunner = async args => ({ status: 0, stdout: args[0] === 'diff' ? '' : current, stderr: '' });
    const created = await engine.execute(operator, 'create', null, { title: 'Due dates on orders', type: 'bug', criteria: [{ id: 'AC-1', text: 'Works', proofs: ['unit:works', 'e2e:fixture'] }] }, randomUUID());
    await engine.execute(operator, 'ready', created.id, {}, randomUUID());
    const claim = async () => {
      const work = await engine.execute(worker, 'claim', created.id, {}, randomUUID());
      const branch = work.submission ? work.workspaces[0].branch : `graphyard/${work.key.toLowerCase()}-${work.epoch}`;
      return engine.execute(worker, 'workspace', work.id, { epoch: work.epoch, host: 'outcome-host', path: `/tmp/outcome/${work.id}-${work.epoch}`, branch }, randomUUID());
    };
    let work = await claim();
    await assert.rejects(engine.execute(worker, 'submit', work.id, { epoch: work.epoch, head: current, outcome: 'two\nlines' }, randomUUID()), /one line/);
    work = await engine.execute(worker, 'submit', work.id, { epoch: work.epoch, head: current, outcome: sentence }, randomUUID());
    assert.deepEqual({ text: work.outcome?.text, sha: work.outcome?.sha, by: work.outcome?.by }, { text: sentence, sha: current, by: worker.id });
    assert.equal(outcomeText(work), sentence);
    const history = (await store.pool.query(`SELECT count(*)::int AS n FROM events WHERE work_id = $1 AND payload::text LIKE $2`, [work.id, '%payoff%'])).rows[0].n;
    assert.ok(history >= 1, 'the sentence is on the item\'s history');

    // Rework on a new head without a sentence: the old one, written for the old head, does not carry over.
    await engine.execute(operator, 'rework', work.id, { reason: 'Fix the review finding', previousWorkerStopped: true }, randomUUID());
    work = await claim();
    current = 'd'.repeat(40);
    work = await engine.execute(worker, 'submit', work.id, { epoch: work.epoch, head: current }, randomUUID());
    assert.equal(work.candidate?.sha, current);
    assert.equal(work.outcome, null);
    assert.equal(outcomeText(work), null);
  } finally { await store.close?.(); }
});
