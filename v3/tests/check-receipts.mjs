// Second-framework example for the discovery receipt contract
// (docs/premerge.md): v3/tests/suites.json claims every
// v3/tests/*.mjs file for the node framework (no check- prefix requirement,
// so a newly added unprefixed file can never be silently omitted), and
// v3/tests/run-suites.py runs it through `node --disable-sigusr1 --test --test-reporter=tap`,
// which turns every test here into one counted `ok <n>` case. It builds its
// own disposable fixture directory and cleans up in a finally block.
import test from 'node:test';
import assert from 'node:assert/strict';
import { existsSync, mkdtempSync, rmSync, writeFileSync } from 'node:fs';
import { join } from 'node:path';
import { tmpdir } from 'node:os';

test('suite receipts stay plain data', () => {
  // A suite receipt is plain data: one id, a status and the case count.
  const receipt = { id: 'node:v3/tests/check-receipts.mjs', status: 'passed', cases: 2 };
  const parsed = JSON.parse(JSON.stringify(receipt));
  assert.deepEqual(parsed, receipt);
  assert.equal(parsed.status, 'passed');
  assert.ok(Number.isInteger(parsed.cases) && parsed.cases > 0);
});

test('fixtures stay disposable', () => {
  const fixture = mkdtempSync(join(tmpdir(), 'mw-check-'));
  try {
    const scratch = join(fixture, 'suite');
    writeFileSync(scratch, 'disposable');
    rmSync(scratch, { force: true });
    assert.equal(existsSync(scratch), false);
  } finally {
    rmSync(fixture, { recursive: true, force: true });
  }
});
