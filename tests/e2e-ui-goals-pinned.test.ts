import { test } from 'node:test';
import assert from 'node:assert/strict';
import { runTests } from './helpers/run-tests.js';

// GY-5569: the batch gate on b46dfc3bb3e3 failed e2e:ui-goals at 390 px: opening "Faster trials", the
// Milestone region was not found within expect's 5000 ms. The region renders once the goal's done items
// are read (work-snapshot?view=closed&goal=), which the spec answers after 1.5 s and a loaded host later
// still, so that one 5 s window covered the read as well as the render. The spec now waits for that read
// to be answered before it checks, so the window covers only the render. No assertion or timeout changed.
// Holding every opened goal's read 5.5 s (BROWSER_BURST_LATE_LOAD_MS) pins it at both widths.
test('unit:e2e-ui-goals-pinned — crowded goals show their facts when each goal\'s done items answer after 5 s', { timeout: 420_000 }, async () => {
  const late = 5500;
  const result = await runTests({
    browser: true,
    args: ['browser-tests/ui-goals.spec.ts', '--grep', 'crowded goals with failed and stale states', '--reporter=line', '--retries=0'],
    environment: { ...process.env, BROWSER_BURST_LATE_LOAD_MS: String(late) },
    stdio: 'pipe',
  });
  const output = `${result.stdout}\n${result.stderr}`;
  const held = output.split(`ui-goals: late goal read ${late} ms`).length - 1;
  assert.ok(held >= 12, `each width holds the read of every goal it opens (six each):\n${output}`);
  assert.equal(result.code, 0, output);
  assert.match(result.stdout, /\b2 passed\b/, output);
});

// GY-5593: the batch gate on 7fb54dc55bc2 failed e2e:ui-goals twice on a loaded host. A test opened a goal and checked its
// Milestone regions within expect's 5000 ms while the real plane's reads were still on their way: the goal's done items, then
// its anchor item, whose why is the Target and decides the Outcome check. GY-5430 also reloaded right after its sign-in link,
// before the link's code was exchanged (the code leaves the address bar at once), so the page reopened on the sign-in form.
// Every goal the spec opens now goes through openGoal, which waits for both reads to be answered, and GY-5430 waits for the
// dashboard before it reloads. No assertion or timeout changed. The spec's seam holds each page load, sign-in exchange, goal
// read and item read 5.5 s (BROWSER_BURST_LATE_LOAD_MS), so every race happens on every run.
test('unit:e2e-ui-goals-pinned — an opened goal\'s facts and review, and a reload after a sign-in link, hold when the plane answers after 5 s', { timeout: 600_000 }, async () => {
  const late = 5500;
  const result = await runTests({
    browser: true,
    args: ['browser-tests/ui-goals.spec.ts', '--grep', 'AC-1/2/3|GY-5220|GY-5243|GY-5430|GY-5455', '--reporter=line', '--retries=0'],
    environment: { ...process.env, BROWSER_BURST_LATE_LOAD_MS: String(late) },
    stdio: 'pipe',
  });
  const output = `${result.stdout}\n${result.stderr}`;
  const held = (kind: string) => output.split(`ui-goals: late ${kind} ${late} ms`).length - 1;
  assert.ok(held('page load') >= 10, `each test's page loads and reloads are held:\n${output}`);
  assert.ok(held('sign-in exchange') >= 4, `each test's sign-in link has its exchange held:\n${output}`);
  assert.ok(held('goal read') >= 12, `the goals each test opens have their reads held:\n${output}`);
  assert.ok(held('item read') >= 10, `each opened goal's anchor read is held:\n${output}`);
  assert.equal(result.code, 0, output);
  assert.match(result.stdout, /\b5 passed\b/, output);
});
