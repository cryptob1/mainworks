import { test } from 'node:test';
import assert from 'node:assert/strict';
import { runTests } from './helpers/run-tests.js';

// GY-5807: GY-5729 renamed the goal review's refusal to 'the milestone reviewer named no reading of the outcome on the live
// pages' (the dashboard says Milestone since GY-5356), but e2e:ui-goals GY-5430 still expected 'the goal reviewer …', so the
// batch gate failed on every run. The spec now expects the reason the review gives; this runs that test through the real route.
test('unit:test-ui-goals-pinned — a milestone review naming no reading refuses with the reason the review gives', { timeout: 300_000 }, async () => {
  const result = await runTests({
    browser: true,
    args: ['browser-tests/ui-goals.spec.ts', '--grep', 'GY-5430', '--reporter=line', '--retries=0'],
    stdio: 'pipe',
  });
  const output = `${result.stdout}\n${result.stderr}`;
  assert.equal(result.code, 0, output);
  assert.match(result.stdout, /\b1 passed\b/, output);
});
