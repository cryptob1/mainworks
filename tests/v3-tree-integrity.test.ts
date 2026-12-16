import assert from 'node:assert/strict';
import { execFileSync } from 'node:child_process';
import test from 'node:test';

test('unit:v3-tree-integrity — the initial V3 import matches the verified 7f22fa4 source tree', () => {
  const git = (...args: string[]) => execFileSync('git', args, { encoding: 'utf8' }).trim();
  const imported = git('log', '-1', '--format=%H', '--diff-filter=A', '--', 'v3/go.mod');
  assert.ok(imported, 'missing V3 module import');
  // The tree ID covers every tracked path, file mode and byte, including unexpected additions.
  assert.equal(git('rev-parse', imported + ':v3'), '0c8bf11ae8bf77a0fc93a6b4d2759738cc96a47e');
});
