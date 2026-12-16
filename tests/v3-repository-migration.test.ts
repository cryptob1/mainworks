import assert from 'node:assert/strict';
import { execFileSync } from 'node:child_process';
import { readFile } from 'node:fs/promises';
import { join } from 'node:path';
import test from 'node:test';
import { temporaryDirectory } from './helpers/temp-dirs.js';

test('e2e:v3-repository-migration builds V3 and rehearses a legacy backup without changing it', async () => {
  const scratch = await temporaryDirectory('v3-rehearsal');
  const cli = join(scratch, 'mw');
  const fixture = 'v3/internal/migrate/testdata/schema1.json';
  const original = await readFile(fixture);
  const destination = join(scratch, 'inventory');
  const go = (...args: string[]) => execFileSync('go', args, {
    cwd: 'v3', env: { ...process.env, GOTOOLCHAIN: 'go1.27.5' }, encoding: 'utf8',
    stdio: ['ignore', 'pipe', 'inherit'],
  });
  assert.equal(go('env', 'GOVERSION').trim(), 'go1.27.5');
  go('build', '-mod=readonly', '-o', cli, './cmd/mw');
  go('test', '-mod=readonly', '-count=1', './...');
  const report = JSON.parse(execFileSync(cli, ['migrate', fixture, destination], { encoding: 'utf8' }));
  assert.equal(report.mode, 'quarantine');
  assert.equal(report.work_items, 2);
  const inventory = JSON.parse(await readFile(join(destination, 'inventory.json'), 'utf8'));
  assert.equal(inventory.digest, JSON.parse(original.toString()).digest);
  assert.equal(inventory.work.length, 2);
  assert.deepEqual(await readFile(fixture), original);
});
