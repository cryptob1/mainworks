import { test } from 'node:test';
import assert from 'node:assert/strict';
import { runTests } from './helpers/run-tests.js';

// GY-5379: the batch gate's e2e:map-3d-mainworks failed on 2b171332fb17 at clickBuilding(page, tallest.id)
// (`expect(panel).toHaveAttribute('data-building', tallest.id)` timed out at 5000ms with the previous
// selection still shown) and passed on its re-run. MapScene3D deferred every single-click pick() behind
// window.setTimeout(..., DOUBLE_CLICK_MS) even though single-click and double-click both call pick().
// When that timer is delayed on a loaded host, the panel still holds the previous building while the
// assertion polls. Selecting synchronously on pointerup (and ignoring the second click of a double-click
// within DOUBLE_CLICK_MS) removes the timer race completely.
// The injected condition, through a seam in the spec: any setTimeout scheduled with DOUBLE_CLICK_MS is
// delayed past the 5s assertion window. Neither the host nor any wait bound changes.
test('unit:e2e-map-3d-mainworks-pinned — clicking a building selects it immediately without waiting on a DOUBLE_CLICK_MS timer', async () => {
  const suite = await runTests({
    browser: true,
    args: ['browser-tests/map-3d-mainworks.spec.ts', '--reporter=line'],
    environment: { ...process.env, MAP_3D_CLICK_TIMER_DELAYED: '1' },
    stdio: 'pipe',
  });
  const output = `${suite.stdout}\n${suite.stderr}`;
  assert.match(output, /map-3d-mainworks: click timers delayed via MAP_3D_CLICK_TIMER_DELAYED/, `seam must be active:\n${output}`);
  assert.equal(suite.code, 0, output);
  assert.match(suite.stdout, /\b1 passed\b/, output);
});
