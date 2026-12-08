import { test } from 'node:test';
import assert from 'node:assert/strict';
import { toneLabel, workTone, workTones } from '../web/work-tone.js';

// Each Work status takes one colour tone; stuck (the Lead must act) outranks blocked, blocked outranks an overdue clock, and both outrank a hold.
test('unit:work-tone — each status label takes its tone, with stuck, blocked and held in that precedence', () => {
  const byLabel: [string, string][] = [
    ['Starting', 'building'], ['Building', 'building'], ['In review', 'review'],
    ['Waiting for review', 'queued'], ['Queued for testing', 'queued'], ['Waiting', 'queued'],
    ['Testing', 'merging'], ['Proving', 'merging'], ['Merging', 'merging'],
    ['Shipped', 'shipped'], ['Merged', 'shipped'], ['Blocked', 'blocked'], ['Needs you', 'stuck'],
    ['Held', 'held'], ['Held until 16:30', 'held'], ['Waiting for GY-12', 'held'], ['Waiting for deploy', 'held'],
    ['Up next', 'backlog'], ['Backlog', 'backlog'], ['Closed', 'held'],
  ];
  for (const [label, tone] of byLabel) assert.equal(workTone(label), tone, label);
  assert.equal(workTone('Blocked', { blocked: true, reworkCap: true }), 'stuck', 'held at the rework cap after three failures is stuck, not merely blocked');
  assert.equal(workTone('Blocked', { blocked: true, overdue: true }), 'blocked', 'a recorded blocker outranks an overdue clock');
  assert.equal(workTone('Building', { overdue: true }), 'stuck', 'an overdue step is stuck');
  assert.equal(workTone('Building', { overdue: true, held: true }), 'stuck', 'stuck outranks held');
  assert.equal(workTone('Held', { blocked: true }), 'blocked', 'blocked outranks held');
  assert.equal(workTone('In review', { held: true }), 'held');
  assert.deepEqual(Object.keys(toneLabel).sort(), [...workTones].sort(), 'every tone has a legend label');
});
