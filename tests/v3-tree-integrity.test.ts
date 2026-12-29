import assert from 'node:assert/strict';
import { execFileSync } from 'node:child_process';
import test from 'node:test';

test('unit:v3-tree-integrity — the merged GY-5895 V3 tree matches the verified sanitized 1ea3072 source tree', () => {
  const git = (...args: string[]) => execFileSync('git', args, { encoding: 'utf8' }).trim();
  // The tree ID covers every tracked path, file mode and byte, including unexpected additions.
  const imported = '1ea30723fd958a74d903e931eb9f4a31b591ec2c';
  git('merge-base', '--is-ancestor', imported, 'HEAD');
  assert.equal(git('rev-parse', imported + ':v3'), 'dd782c26202d480db832ac5a910c1f0e462e3699');
});

test('unit:v3-demo-imports — validate the extracted benchmark and reject missing files', async () => {
  const { checkRelativeImports } = await import('../src/cli/relative-imports.js');
  const file = 'v3/demo/math/validate.mts';
  let missing = '';
  const git = async (args: string[]) => {
    if (args[0] === 'diff') return file;
    const output = execFileSync('git', args, { encoding: 'utf8', maxBuffer: 16 << 20 });
    return args[0] === 'show' ? output + missing : output;
  };
  await checkRelativeImports(git, 'HEAD', 'HEAD');
  missing = "\nimport './benchmarks/hard-math/missing.ts';";
  await assert.rejects(checkRelativeImports(git, 'HEAD', 'HEAD'), /missing\.ts.*does not resolve/);
  assert.equal(
    execFileSync('git', ['rev-parse', '20ce030b2a83d37d86d2f841aea171d3a2a63ab4:benchmarks/hard-math'], { encoding: 'utf8' }).trim(),
    '483e029703984e8a1d8e8e4e0f2af6debc86bd41',
  );
});
