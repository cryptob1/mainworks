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

// GY-5593: the batch gate on 7fb54dc55bc2 failed e2e:ui-goals twice on a loaded host. GY-5220 opened a goal and checked its
// Milestone region within expect's 5000 ms while the real plane's read of its done items was still on its way; GY-5430
// reloaded right after its sign-in link, before the link's code was exchanged (the code leaves the address bar at once),
// so the page reopened on the sign-in form. GY-5220 now waits for the goal's read to be answered, and GY-5430 for the
// dashboard to open before it reloads. No assertion or timeout changed. The spec's seam holds each page load, sign-in
// exchange and goal read 5.5 s (BROWSER_BURST_LATE_LOAD_MS), so both races happen on every run.
test('unit:e2e-ui-goals-pinned — a goal\'s facts and a reload after a sign-in link both hold when the plane answers after 5 s', { timeout: 420_000 }, async () => {
  const late = 5500;
  const result = await runTests({
    browser: true,
    args: ['browser-tests/ui-goals.spec.ts', '--grep', 'GY-5220|GY-5430', '--reporter=line', '--retries=0'],
    environment: { ...process.env, BROWSER_BURST_LATE_LOAD_MS: String(late) },
    stdio: 'pipe',
  });
  const output = `${result.stdout}\n${result.stderr}`;
  const held = (kind: string) => output.split(`ui-goals: late ${kind} ${late} ms`).length - 1;
  assert.ok(held('page load') >= 6, `each test's page loads and reloads are held:\n${output}`);
  assert.ok(held('sign-in exchange') >= 2, `each test's sign-in link has its exchange held:\n${output}`);
  assert.ok(held('goal read') >= 6, `the goals each test opens have their reads held:\n${output}`);
  assert.equal(result.code, 0, output);
  assert.match(result.stdout, /\b2 passed\b/, output);
});
