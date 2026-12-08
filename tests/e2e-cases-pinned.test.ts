import { test } from 'node:test';
import assert from 'node:assert/strict';
import { runTests } from './helpers/run-tests.js';

// GY-5307: GY-5173 added a command step (tests/goal-review-signs-in.test.ts) to e2e/cases/sign-in.json,
// breaking unit:e2e-command-and-agent-steps in tests/e2e-cases.test.ts because 'sign-in' was still in
// contractIds (which asserts http|browser-only steps), and causing unit:e2e-runner-results's mocked
// browser-steps test to execute that real command step for ~105 s.
// Run both real tests in tests/e2e-cases.test.ts to pin the fix.
test('unit:e2e-cases-pinned — tests/e2e-cases.test.ts allows sign-in command step and mocks it in the browser-steps unit test', async () => {
  const result = await runTests({
    args: ['--test-name-pattern=unit:e2e-command-and-agent-steps|browser steps open, fill, click and expect text on one page', 'tests/e2e-cases.test.ts'],
    stdio: 'pipe',
  });
  const output = `${result.stdout}\n${result.stderr}`;
  assert.equal(result.code, 0, output);
  assert.match(output, /unit:e2e-command-and-agent-steps/, output);
  assert.match(output, /browser steps open, fill, click and expect text on one page/, output);
  assert.match(output, /\bpass 2\b/, output);
  assert.match(output, /\bfail 0\b/, output);
});
