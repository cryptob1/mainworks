import assert from 'node:assert/strict';
import { spawnSync } from 'node:child_process';
import { test } from 'node:test';
import { fileURLToPath } from 'node:url';

// GY-5306: GY-5117 added `await withoutWebGL(context)` before `await context.route('**/*', ...)`
// inside proxyApi (browser-tests/architecture-world.ts), while architectureWorld still called
// proxyApi(context, world.url) without awaiting it. Callers that registered a route immediately
// after architectureWorld resolved (such as architecture-agent-overlay-handoff's
// `**/api/architecture/overlays` delay route) registered before proxyApi's catch-all `**/*`
// route, which Playwright evaluates LIFO — so `**/*` fulfilled `/api/architecture/overlays`
// first and the delay route never ran, failing e2e-architecture-agent-overlay-handoff-pinned
// with `0 !== 1`.
const pinned = fileURLToPath(new URL('./e2e-architecture-agent-overlay-handoff-pinned.test.ts', import.meta.url));

test('unit:e2e-architecture-agent-overlay-handoff-pinned-pinned — architectureWorld awaits proxyApi so the overlays delay route intercepts the first read and the pin passes', { timeout: 300_000 }, () => {
  const { NODE_TEST_CONTEXT: _ignored, ...env } = process.env;
  const run = spawnSync(process.execPath, ['--import', import.meta.resolve('tsx'), '--test', '--test-reporter=tap', pinned], {
    cwd: fileURLToPath(new URL('..', import.meta.url)),
    env,
    encoding: 'utf8',
    timeout: 280_000,
  });
  assert.equal(run.status, 0, `${pinned} fails:\n${run.stdout}\n${run.stderr}`);
  assert.match(run.stdout, /^# pass 1$/m, run.stdout);
  assert.match(run.stdout, /^# fail 0$/m, run.stdout);
});
