import { test } from 'node:test';
import assert from 'node:assert/strict';
import { runTests } from './helpers/run-tests.js';

// GY-5525: GY-5118 defined the Map preference schema in src/model/map-preferences.ts — a runtime
// `import { z } from 'zod'`, where every other schema a model module derives its type from lives in
// src/model-boundary/ — and the scheduled full run on main 00b23de4 failed tests/model-purity.test.ts:
// "map-preferences.ts: unexpected runtime dependency zod". An item's trial skips that test for a file in
// src/model/ it reaches only by listing the directory (GY-3541), so the schema moved to the boundary and
// this file runs the real rule through the suite's own runner to pin the fix.
const proof = 'unit:model-purity-pinned';

test(`${proof} — tests/model-purity.test.ts passes on this tree: the model's Map preference module keeps no runtime library`, async () => {
  const result = await runTests({ args: ['tests/model-purity.test.ts'], stdio: 'pipe' });
  const output = `${result.stdout}\n${result.stderr}`;
  assert.equal(result.code, 0, output);
  assert.match(output, /unit:model-purity — model runtime dependencies stay inside the model and clocks are explicit/, output);
  // No fixed count of cases: a test added to the rule's file later must not fail this pin.
  assert.match(output, /\bfail 0\b/, output);
  assert.match(output, /\bskipped 0\b/, output);
});
