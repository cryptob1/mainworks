import { test } from 'node:test';
import assert from 'node:assert/strict';
import { runTests } from './helpers/run-tests.js';

// GY-5706: the post-verify sweep of 57f083cb4ec1 failed e2e:item-before-after-screenshots at host load 110.9:
// no section[aria-label="Screenshots"] in 5 s after the item was opened; the page still read "Item · Loading…".
// MainPage held every opened item at 'Loading…' until /api/status answered (GY-5423), and on a loaded plane that
// is the slow read (GY-5631). An open item's page needs none of it: it draws as soon as its document answers, and
// its request cards wait for the status to name who is signed in. The injected condition, through a seam in the
// spec: every read of /api/status waits at a gate until the screenshots are on the page. No wait bound changes.
test('unit:test-browser-tests-item-before-after-screenshots-spec-ts-pinned — an opened item shows its screenshots while the status read is still on its way', { timeout: 600_000 }, async () => {
  const suite = await runTests({
    browser: true,
    args: ['browser-tests/item-before-after-screenshots.spec.ts', '--reporter=line'],
    environment: { ...process.env, ITEM_SHOTS_STATUS_HELD: '1' },
    stdio: 'pipe',
  });
  const output = `${suite.stdout}\n${suite.stderr}`;
  assert.equal(suite.code, 0, output);
  assert.match(output, /item-before-after-screenshots: the screenshots came with [1-9]\d* status read\(s\) held via ITEM_SHOTS_STATUS_HELD/, `seam must be active:\n${output}`);
  assert.match(suite.stdout, /\b1 passed\b/, output);
});
