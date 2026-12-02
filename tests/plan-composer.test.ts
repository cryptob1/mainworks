import { test } from 'node:test';
import assert from 'node:assert/strict';
import { createElement } from 'react';
import { renderToStaticMarkup } from 'react-dom/server';
import { parsePlan, planGoals, planSteps, stageTask } from '../web/plan.js';
import { PlanChain } from '../web/pages/plans.js';
import { workFixture } from './helpers/work-fixture.js';

// Plans: a pasted plan splits into one task per stage, each waiting on the one before it unless it
// says otherwise, and a filed plan reads as one chain in landing order with what each step waits on.

test('unit:plan-composer — a pasted plan becomes one task per stage, chained in order, with its done-when list as the brief', () => {
  const plan = parsePlan(`# Ops Assistant

## Stage 0: Foundations
**Why:** Every later stage reads through this layer.
**Simplest approach:** Reuse the existing helpers.
**Done when:**
- Read-only pool wraps every query
- Schemas exported

## Stage 1: Explainer
**Why:** w
**Simplest approach:** s
**Done when:**
- Blockers endpoint works

## Stage 2: Docs
**Why:** w
**Simplest approach:** s
**Depends on:** none
- not a check

## Stage 3: Widget
**Why:** w
**Simplest approach:** s
**Depends on:** Stage 1, Stage 2
`);
  assert.deepEqual(plan.problems, []);
  assert.equal(plan.goal, 'Ops Assistant');
  assert.deepEqual(plan.stages.map(stage => stage.after), [[], [0], [], [1, 2]]);
  assert.deepEqual(plan.stages[0]!.done, ['Read-only pool wraps every query', 'Schemas exported']);
  assert.deepEqual(plan.stages[2]!.done, [], 'a bullet outside "Done when" is not a check');
  assert.deepEqual(stageTask(plan, plan.stages[0]!, []), {
    title: 'Stage 0: Foundations', goal: 'Ops Assistant', why: 'Every later stage reads through this layer.', simplest: 'Reuse the existing helpers.',
    description: 'Done when:\n- Read-only pool wraps every query\n- Schemas exported', dependencies: [],
  });
  assert.deepEqual(stageTask(plan, plan.stages[1]!, ['id-0']).dependencies, ['id-0']);
});

test('unit:plan-composer — what a plan cannot file says so in one line each', () => {
  assert.deepEqual(parsePlan('').problems, ['Start the plan with a "# Goal" line.', 'Add at least one "## Stage" heading.']);
  assert.match(parsePlan('# G\n## A\n**Depends on:** Stage 9\n').problems.join(), /A: "Depends on" must name an earlier stage \("Stage 9" is not one\)/);
  assert.match(parsePlan(`# G\n## A\n**Why:** ${'x'.repeat(301)}\n`).problems.join(), /"Why" is over 300 characters/);
  assert.match(parsePlan('# G\n## A\n**Why:** w\n').problems.join(), /A: add a "\*\*Simplest approach:\*\*" line/);
});

test('unit:plan-composer — a filed plan reads in landing order, each step naming what it still waits on', () => {
  const goal = 'Ops Assistant';
  const zero = workFixture({ id: 'a', key: 'GY-36', title: 'Stage 0: Foundations', goal, stage: 'build', dependencies: [], createdAt: '2030-01-01T00:00:00Z' });
  const one = workFixture({ id: 'b', key: 'GY-37', title: 'Stage 1: Explainer', goal, stage: 'backlog', dependencies: ['a'], createdAt: '2030-01-01T00:00:01Z' });
  // Filed earlier (a lower key) yet waiting on Stage 1: it still lands after it.
  const two = workFixture({ id: 'c', key: 'GY-10', title: 'Stage 2: Chat backend', goal, stage: 'backlog', dependencies: ['b'], createdAt: '2030-01-01T00:00:02Z' });
  const other = workFixture({ id: 'd', key: 'GY-5', title: 'Unrelated', goal: 'Other', stage: 'build', dependencies: [] });
  const work = [two, other, one, zero];
  assert.deepEqual(planGoals(work), [goal], 'only a goal with chained tasks is a plan');
  const steps = planSteps(work, goal);
  assert.deepEqual(steps.map(({ item, waitsOn }) => [item.key, waitsOn.map(dep => dep.key)]), [['GY-36', []], ['GY-37', ['GY-36']], ['GY-10', ['GY-37']]]);
  const html = renderToStaticMarkup(createElement(PlanChain, { work, goal, now: Date.parse('2030-01-02T00:00:00Z'), open: () => {} }));
  assert.match(html, /0 of 3 merged/);
  assert.match(html, /data-plan-step="GY-37" data-waiting="yes"/);
  assert.match(html, /waits on GY-36/);
  assert.doesNotMatch(html, /Unrelated/);
});
