import { test } from 'node:test';
import assert from 'node:assert/strict';
import { createElement } from 'react';
import { renderToStaticMarkup } from 'react-dom/server';
import { awaySummary, clock, finishedSince, glance, notices } from '../web/attention.js';
import { AwaySummary, LiveTimer } from '../web/components/away-summary.js';
import { workFixture } from './helpers/work-fixture.js';
import type { Work } from '../src/model/work.js';
import type { Board } from '../web/groups.js';

// What the owner reads on return (Morphy's finished/working/needs-you): the activity line's clock,
// the "while you were away" line with a dot on what finished since, and the desktop notifications.

const NOW = Date.parse('2030-06-01T12:00:00Z'), minute = 60_000;
const iso = (offset: number) => new Date(NOW + offset).toISOString();
const item = (key: string, fields: Partial<Work> = {}) => workFixture({ id: `w-${key}`, key, title: `Task ${key}`, type: 'feature', priority: 1, criteria: [], stage: 'build', epoch: 1,
  createdAt: iso(-60 * minute), updatedAt: iso(-minute), stageEnteredAt: iso(-10 * minute), ...fields });
const merged = (key: string, at: number) => item(key, { stage: 'done', delivery: { mergedAt: iso(at), mergeSha: 'f'.repeat(40), authorizationRevision: 1 } as Work['delivery'], outcome: { text: `${key} now works.`, sha: 'a'.repeat(40), by: 'w', at: iso(at) },
  candidate: { sha: 'a'.repeat(40), baseSha: 'b'.repeat(40), pr: 1, branch: 'graphyard/x', author: 'w' } });
const board = (groups: Record<string, string[]>) => ({ now: iso(0), overdueAfterMs: 3_600_000, groups: Object.fromEntries(Object.entries(groups).map(([group, ids]) => [group, ids.map(id => ({ id, key: id.slice(2), group, since: iso(-minute) }))])) }) as unknown as Board;

test('unit:tests/away-summary-notifications.test.ts — the activity line\'s clock reads like a stopwatch from the board\'s own reading', () => {
  assert.equal(clock(42_000), '0:42');
  assert.equal(clock(12 * minute + 4_000), '12:04');
  assert.equal(clock(62 * minute + 9_000), '1:02:09');
  assert.match(renderToStaticMarkup(createElement(LiveTimer, { since: NOW - 3 * minute - 42_000, now: NOW })), /3:42/);
});

test('unit:tests/away-summary-notifications.test.ts — while you were away: what needs you, what is working, and what finished since the last look, with a dot on each', () => {
  const work = [item('GY-1'), item('GY-2'), merged('GY-3', -5 * minute), merged('GY-4', -90 * minute)];
  const looked = NOW - 30 * minute, current = board({ 'needs-you': ['w-GY-1'], moving: ['w-GY-2'] });
  assert.equal(awaySummary(work, current, looked).line, '1 needs you · 1 working · 1 finished');
  assert.equal(awaySummary(work, current, null).line, '1 needs you · 1 working', 'a first visit counts nothing as finished since');
  assert.deepEqual(work.filter(entry => finishedSince(entry, looked)).map(entry => entry.key), ['GY-3']);
  assert.match(renderToStaticMarkup(createElement(AwaySummary, { work, board: current, since: looked })), /1 needs you · 1 working · 1 finished.*since you last looked/);
  assert.equal(renderToStaticMarkup(createElement(AwaySummary, { work: [], board: board({}), since: looked })), '', 'nothing to say, nothing shown');
});

test('unit:tests/away-summary-notifications.test.ts — a notification for each task that came to need you, finished (with what is now true) or got stuck, and none twice', () => {
  const before = [item('GY-1'), item('GY-2'), item('GY-3')];
  const after = [item('GY-1'), merged('GY-2', -minute), item('GY-3')];
  const first = glance(before, board({ moving: ['w-GY-1', 'w-GY-2', 'w-GY-3'] }));
  const second = glance(after, board({ 'needs-you': ['w-GY-1'], blocked: ['w-GY-3'] }));
  assert.deepEqual(notices(first, second, after).map(notice => `${notice.title}: ${notice.body}`), ['Needs you: Task GY-1', 'Finished: GY-2 now works.', 'Stuck: Task GY-3']);
  assert.deepEqual(notices(second, second, after), [], 'nothing new, nothing sent');
});
