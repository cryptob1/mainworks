import { test } from 'node:test';
import assert from 'node:assert/strict';
import { mkdir } from 'node:fs/promises';
import { join } from 'node:path';
import { dispatchWork, droppedContextNote, resumeContextLimit } from '../src/master/dispatch.js';
import { lastTurnContext } from '../src/model/token-costs.js';
import { builderFixture } from './helpers/builder-fixture.js';
import { workFixture } from './helpers/work-fixture.js';

// A rework resumes its Builder's session only while that session's last turn read at most
// resumeContextLimit tokens of context; a larger one starts fresh in the same worktree, whose
// branch and commits, with the rework brief, carry the work, so each resumed turn stops re-reading it all.

const proof = 'unit:rework-drops-an-oversized-session';
const reason = 'trial failed: tests/widget.test.ts expected 2 widgets, got 1';

test(`${proof} — the last turn's context is the final main-session assistant message's input, cache read and cache creation`, () => {
  const turn = (input: number, read: number, write: number, parent: string | null = null) => JSON.stringify({ type: 'assistant', parent_tool_use_id: parent, message: { usage: { input_tokens: input, cache_read_input_tokens: read, cache_creation_input_tokens: write, output_tokens: 900 } } });
  assert.equal(lastTurnContext([turn(1, 10, 0), turn(3, 200_000, 5_000), turn(1, 7, 0, 'tool-1'), '{"type":"result","usage":{"input_tokens":5}}'].join('\n')), 205_003);
  assert.equal(lastTurnContext('{"type":"result","session_id":"s"}'), null, 'no assistant usage: unknown');
});

async function scenario(label: string) {
  const yard = await builderFixture(label);
  const path = join(yard.root, '.mainworks', 'worktrees', 'GY-1-1');
  await mkdir(path, { recursive: true });
  let claims = 0;
  const prepare = async () => ({ epoch: ++claims, path, base: 'c'.repeat(40) });
  const item = workFixture({ id: 'work-1', key: 'GY-1', title: 'Widgets', priority: 1, lane: 'low', pipeline: { reworkRounds: 0, attempts: [] },
    criteria: [{ id: 'AC-1', text: 'Two widgets', proofs: [proof] }], createdAt: '', updatedAt: '', stageEnteredAt: '' } as never) as any;
  const dispatch = (work: any) => dispatchWork(yard.root, work, yard.profile, { allWork: [work], prepare, release: async () => {}, headless: yard.exec, probe: yard.probe(), startupMs: 2_000 });
  const sentBack = () => ({ ...item, epoch: claims, stage: 'build', reworkRequested: true, submission: { epoch: claims, head: 'a'.repeat(40) }, candidate: { sha: 'a'.repeat(40), branch: 'mainworks/gy-1-1' },
    pipeline: { reworkRounds: 1, attempts: [], submittedAt: new Date(Date.now() - 60_000).toISOString() }, lastRework: { reason, binding: null, at: new Date().toISOString() } });
  return { yard, path, item, dispatch, sentBack };
}

test(`${proof} — a large last session starts fresh in the same worktree with the full brief; a small one or one with no usage resumes as before`, { timeout: 120_000 }, async () => {
  const { yard, path, item, dispatch, sentBack } = await scenario('builder-oversized');
  yard.printContext(n => n === 1 ? resumeContextLimit + 1 : n === 2 ? resumeContextLimit : null);
  await dispatch(item);

  // Run 1's last turn read over the limit: fresh, with the rework brief and the note that its context was dropped.
  const large = await dispatch(sentBack());
  const fresh = yard.runs.at(-1)!;
  assert.ok(!fresh.runtime.includes('--resume'), 'no continue form');
  assert.equal(fresh.cwd, path, 'the same worktree');
  assert.match(fresh.request, /Implement GY-1/);
  assert.ok(fresh.request.includes(reason), 'the rework reason is in the fresh brief');
  assert.ok(fresh.request.includes(droppedContextNote), 'the brief says the context was dropped');
  assert.equal(large.continued, null);
  assert.match(large.fresh ?? '', new RegExp(`read ${resumeContextLimit + 1} tokens of context, over ${resumeContextLimit}`));

  // Run 2's last turn read exactly the limit: resumed.
  const small = await dispatch(sentBack());
  assert.deepEqual(yard.runs.at(-1)!.runtime.slice(-2), ['--resume', 'session-2']);
  assert.ok(!yard.runs.at(-1)!.request.includes(droppedContextNote));
  assert.equal(small.fresh, null);

  // Run 3 printed no usage: resumed as before.
  const unknown = await dispatch(sentBack());
  assert.deepEqual(yard.runs.at(-1)!.runtime.slice(-2), ['--resume', 'session-3']);
  assert.equal(unknown.fresh, null);
});
