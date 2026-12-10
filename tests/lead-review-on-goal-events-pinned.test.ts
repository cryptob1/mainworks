import { test } from 'node:test';
import assert from 'node:assert/strict';
import { runTests } from './helpers/run-tests.js';

// GY-5694: the scheduled full run on main 9d442be8 failed tests/lead-review-on-goal-events.test.ts with "one reactive-spike
// review: 0 !== 1". GY-5597 made the plan review count a fault or a repair (a hotfix, priority 0, a base or gate repair) and
// no longer every item of type bug, and the test still delivered its spike as a plain bug, so its merge raised no reactive wake.
// The spike is a hotfix now; this runs the real test, the one both failing checks run, under the proof bound to that fix.
const proof = 'unit:test-lead-review-on-goal-events-pinned';

test(`${proof} — tests/lead-review-on-goal-events.test.ts passes on this tree: its reactive-fix spike is one the plan review counts`, async () => {
  const result = await runTests({ args: ['tests/lead-review-on-goal-events.test.ts'], stdio: 'pipe' });
  const output = `${result.stdout}\n${result.stderr}`;
  assert.equal(result.code, 0, output);
  assert.match(output, /e2e:lead-review-on-goal-events — a goal done, a stalled goal and a reactive-fix spike each wake the Lead once/, output);
  assert.match(output, /\bfail 0\b/, output);
  assert.match(output, /\bskipped 0\b/, output);
});
