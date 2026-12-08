import { test } from 'node:test';
import assert from 'node:assert/strict';
import { runTests } from './helpers/run-tests.js';

// GY-5398: the batch gate's e2e:pages-seeded-review failed on 2dd720817044 at the seeded Map at 1440 px
// (`[data-map-canvas][data-camera]` not found for 15s: the 3D scene never came) and passed on its re-run.
// When the 3D scene reported it could not draw — its WebGL context lost, or its renderer refused, as a GPU
// process under load does — the Map marked 3D failed for good and stayed in 2D until a reload. It now asks the
// browser again each second, as it does when the first ask is refused, and returns to 3D once the browser answers.
// The injected condition, through a seam in the spec: the browser refuses the 3D renderer's first WebGL context; every
// later ask is the browser's own. Neither the host nor any wait bound changes.
test('unit:e2e-pages-seeded-review-pinned — the 3D Map comes once the browser refused its renderer\'s first WebGL context', async () => {
  const suite = await runTests({
    browser: true,
    args: ['browser-tests/pages-seeded-review.spec.ts', '--grep', 'fit and read plainly at 1440 px', '--reporter=line'],
    environment: { ...process.env, PAGES_SEEDED_REVIEW_RENDERER_REFUSED: '1' },
    stdio: 'pipe',
  });
  const output = `${suite.stdout}\n${suite.stderr}`;
  assert.match(output, /the browser refused the 3D Map's first renderer context/, `seam must be active:\n${output}`);
  assert.equal(suite.code, 0, output);
  assert.match(suite.stdout, /\b1 passed\b/, output);
});
