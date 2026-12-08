import assert from 'node:assert/strict';
import { spawnSync } from 'node:child_process';
import { readFileSync } from 'node:fs';
import { test } from 'node:test';
import { fileURLToPath } from 'node:url';

// GY-5305: the scheduled full run failed test:tests/browser-burst-cause-pinned.test.ts on main. Its
// wall-clock audit named browser-tests/ui-lead.spec.ts: the spec asserts the Caretaker pill's
// "0 min ago" (GY-5223) while reading the test process's clock, for database labels that are already
// unique, for the Lead state's since, and for the release check's start (GY-5250), which the status
// route then judges by the plane's own clock. The spec reads no clock of its own now, so the audit
// passes; the relative assertions it guards are still asserted.
const root = fileURLToPath(new URL('..', import.meta.url));
const spec = fileURLToPath(new URL('../browser-tests/ui-lead.spec.ts', import.meta.url));
const audit = fileURLToPath(new URL('./browser-burst-cause-pinned.test.ts', import.meta.url));

test('unit:browser-burst-cause-pinned-pinned — ui-lead.spec.ts keeps its relative assertions and the wall-clock audit passes', { timeout: 60_000 }, () => {
  const text = readFileSync(spec, 'utf8');
  // The audit passes because the spec stopped reading a clock, not because it stopped asserting.
  for (const assertion of ["toHaveText('Caretaker: 5 faults · 0 min ago')", '43 min of 4[78]; builder checks hold them']) assert.ok(text.includes(assertion), `ui-lead.spec.ts no longer asserts ${assertion}`);
  // The file's other test runs five browser specs; the audit alone names the cause.
  const { NODE_TEST_CONTEXT: _ignored, ...env } = process.env;
  const run = spawnSync(process.execPath, ['--import', import.meta.resolve('tsx'), '--test', '--test-reporter=tap', '--test-name-pattern=wall-clock-relative text', audit], { cwd: root, env, encoding: 'utf8', timeout: 50_000 });
  assert.equal(run.status, 0, `the wall-clock audit fails:\n${run.stdout}${run.stderr}`);
  assert.match(run.stdout, /^# pass 1$/m, `the wall-clock audit did not run:\n${run.stdout}${run.stderr}`);
});
