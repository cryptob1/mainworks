import assert from 'node:assert/strict';
import { execFileSync } from 'node:child_process';
import { createHash } from 'node:crypto';
import { existsSync } from 'node:fs';
import { readFile } from 'node:fs/promises';
import { join } from 'node:path';
import test from 'node:test';
import { temporaryDirectory } from './helpers/temp-dirs.js';

// The rehearsal is a new, independent Go build and gate. These controls belong to the
// outer node --test run (NODE_TEST_CONTEXT), the outer gate (MW_GATE_NESTED) and the
// outer split worker's shard assignment (MW_GATE_SPLIT). They are dropped from the
// child copy only, so inner mw-gate fixtures run as a fresh gate and resolve their own
// selection. process.env and the real outer gate keep their values.
// See v3/docs/migration-checks.md.
const outerControls = ['NODE_TEST_CONTEXT', 'MW_GATE_NESTED', 'MW_GATE_SPLIT'] as const;

function rehearsalEnv(parent: NodeJS.ProcessEnv, extra: NodeJS.ProcessEnv): NodeJS.ProcessEnv {
  const env: NodeJS.ProcessEnv = { ...parent, ...extra };
  for (const name of outerControls) delete env[name];
  return env;
}

const controls = (env: NodeJS.ProcessEnv) => Object.fromEntries(outerControls.map((name) => [name, env[name]]));

test('e2e:v3-repository-migration builds V3 and rehearses a legacy backup without changing it', async () => {
  const scratch = await temporaryDirectory('v3-rehearsal');
  const cli = join(scratch, 'mw');
  const fixture = 'v3/internal/migrate/testdata/schema1.json';
  const original = await readFile(fixture);
  const destination = join(scratch, 'inventory');
  // A network-isolated trial can resolve the pinned modules from its image.
  const proxy = '/opt/mw-v3/modules/cache/download';
  const outer = controls(process.env);
  const env = rehearsalEnv(process.env, {
    GOTOOLCHAIN: 'go1.27.5', GOCACHE: join(scratch, 'build'),
    ...(existsSync(proxy) ? { GOFLAGS: '-modcacherw', GOPROXY: 'file://' + proxy, GOMODCACHE: join(scratch, 'modules') } : {}),
  });
  assert.notEqual(env, process.env);
  for (const name of outerControls) assert.equal(env[name], undefined, name);
  const tool = existsSync(proxy) ? '/usr/local/go/bin/go' : 'go';
  const go = (...args: string[]) => execFileSync(tool, args, {
    cwd: 'v3', env, encoding: 'utf8',
    stdio: ['ignore', 'pipe', 'pipe'],
  });
  let version: string;
  try {
    version = go('env', 'GOVERSION').trim();
  } catch (cause) {
    throw new Error(`V3 requires Go 1.27.5 and offline modules from the repository trial image. ${String(cause)}`, { cause });
  }
  assert.equal(version, 'go1.27.5');
  go('build', '-mod=readonly', '-o', cli, './cmd/mw');
  go('test', '-mod=readonly', '-count=1', './...');
  const report = JSON.parse(execFileSync(cli, ['migrate', fixture, destination], { encoding: 'utf8' }));
  assert.equal(report.mode, 'quarantine');
  assert.equal(report.work_items, 2);
  const inventory = JSON.parse(await readFile(join(destination, 'inventory.json'), 'utf8'));
  assert.equal(inventory.digest, JSON.parse(original.toString()).digest);
  assert.equal(inventory.work.length, 2);
  assert.deepEqual(await readFile(fixture), original);
  assert.deepEqual(controls(process.env), outer);
});

test('the V3 rehearsal keeps a real outer split assignment out of its nested gate', () => {
  const sha = (text: string) => createHash('sha256').update(text).digest('hex');
  // A real, valid shard assignment for a different (2057-file) inventory.
  const inventory = Array.from({ length: 2057 }, (_, i) => `tests/outer-${String(i).padStart(4, '0')}.test.ts`);
  const spec = JSON.stringify({
    nonce: 'ab'.repeat(16), check: 'test', command: sha('node --test'), shards: 2, index: 1,
    files: inventory.length, digest: sha(inventory.join('\0')),
  });
  const base = 'a'.repeat(40);
  const revision = 'b'.repeat(40);
  const parent: NodeJS.ProcessEnv = {
    PATH: '/usr/bin', MW_BASE: base, MW_REVISION: revision,
    NODE_TEST_CONTEXT: 'child-v8', MW_GATE_NESTED: '1', MW_GATE_SPLIT: spec,
  };
  const before = { ...parent };
  const env = rehearsalEnv(parent, { GOCACHE: '/scratch/build' });
  for (const name of outerControls) assert.equal(name in env, false, name);
  assert.deepEqual(env, { PATH: '/usr/bin', MW_BASE: base, MW_REVISION: revision, GOCACHE: '/scratch/build' });
  assert.deepEqual(parent, before);
  assert.equal(rehearsalEnv(parent, { MW_GATE_SPLIT: spec }).MW_GATE_SPLIT, undefined);
});
