import { test } from 'node:test';
import assert from 'node:assert/strict';
import { spawnSync } from 'node:child_process';
import { readFileSync } from 'node:fs';
import { join } from 'node:path';

// GY-5126: browser-tests/ui-overview.spec.ts added tests that open the Lead page (#lead, #product,
// and "Ask the Lead") without calling serveXterm(context), breaking
// tests/test-browser-tests-master-worker-terminology-spec-ts-pinned.test.ts on main.
test('unit:test-browser-tests-master-worker-terminology-spec-ts-pinned-pinned — ui-overview serves xterm.js locally after openLivePlane in every test that opens the Lead page', () => {
  const { NODE_TEST_CONTEXT: _ignored, ...env } = process.env;
  const run = spawnSync(
    process.execPath,
    ['--import', 'tsx', '--test', 'tests/test-browser-tests-master-worker-terminology-spec-ts-pinned.test.ts'],
    { cwd: process.cwd(), env, encoding: 'utf8', timeout: 30_000 },
  );
  assert.equal(run.status, 0, `${run.stdout}\n${run.stderr}`);
  assert.match(run.stdout, /pass 1/);
  assert.match(run.stdout, /fail 0/);

  const spec = readFileSync(join(process.cwd(), 'browser-tests', 'ui-overview.spec.ts'), 'utf8');
  const tests = spec.split(/\ntest\(/).slice(1);
  const leadTests = tests.filter(body => body.includes("'#lead'") || body.includes("'Ask the Lead'"));
  assert.equal(leadTests.length, 2, 'expected two ui-overview tests that open the Lead page');
  for (const body of leadTests) {
    const planeIndex = body.indexOf('openLivePlane(');
    const xtermIndex = body.indexOf('serveXterm(context)');
    assert.ok(planeIndex >= 0, 'test starts a live plane');
    assert.ok(xtermIndex > planeIndex, 'serveXterm(context) is registered after openLivePlane so it handles CDN requests before the catch-all route');
  }
});
