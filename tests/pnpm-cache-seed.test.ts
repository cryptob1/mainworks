import { test } from 'node:test';
import assert from 'node:assert/strict';
import { chmodSync, mkdirSync, symlinkSync, writeFileSync } from 'node:fs';
import { tmpdir } from 'node:os';
import { delimiter, join } from 'node:path';
import { cachedPnpmBinIn, hostPnpm, seedPnpmCache } from '../src/package-manager.js';
import { patchEnv } from './helpers/env.js';
import { temporaryDirectory } from './helpers/temp-dirs.js';

// Work 6066: a pnpm installed on this host seeds the trial's npx cache, so the contained install
// step of a pnpm checkout resolves `npm exec --yes -- pnpm@VERSION` without registry access.
// The fixture makes a fake host install (a bin beside npm's global lib layout), points the
// environment's npm cache and PATH at it through tests/helpers/env.ts, and checks the seed.

const pnpmVersion = '10.34.9';

/** A fake npm-global pnpm install under `root`: `<dir>/pnpm` (a symlink into the package, as npm
 * lays it out) beside `lib/node_modules/pnpm/package.json`. The package's launcher requires a
 * sibling file, so a seeded bin copied as a lone launcher file could not run. */
function fakeHostPnpm(root: string, version: string): string {
  const dir = join(root, 'bin');
  const lib = join(root, 'lib', 'node_modules', 'pnpm');
  mkdirSync(dir, { recursive: true });
  mkdirSync(join(lib, 'bin'), { recursive: true });
  mkdirSync(join(lib, 'dist'), { recursive: true });
  writeFileSync(join(lib, 'bin', 'pnpm.cjs'), `#!/usr/bin/env node\nconst { version } = require('../dist/version.cjs');\nconsole.log(version);\n`);
  chmodSync(join(lib, 'bin', 'pnpm.cjs'), 0o755);
  writeFileSync(join(lib, 'dist', 'version.cjs'), `exports.version = ${JSON.stringify(version)};\n`);
  symlinkSync(join('..', 'lib', 'node_modules', 'pnpm', 'bin', 'pnpm.cjs'), join(dir, 'pnpm'));
  writeFileSync(join(lib, 'package.json'), JSON.stringify({ name: 'pnpm', version }));
  return dir;
}

test('unit:pnpm-cache-seed — hostPnpm finds a global pnpm of the wanted version on a PATH, and no other', async () => {
  const root = await temporaryDirectory('pnpm-cache-seed-host', tmpdir());
  const dir = fakeHostPnpm(root, pnpmVersion);
  assert.deepEqual(hostPnpm(pnpmVersion, [dir, '/nonexistent'].join(delimiter)), { bin: join(dir, 'pnpm'), manifest: join(root, 'lib', 'node_modules', 'pnpm', 'package.json') });
  assert.equal(hostPnpm('9.0.0', [dir, '/nonexistent'].join(delimiter)), null);
  assert.equal(hostPnpm(pnpmVersion, undefined), null);
});

test('unit:pnpm-cache-seed — seedPnpmCache writes the layout cachedPnpmBinIn reads, and refuses a version mismatch', async () => {
  const root = await temporaryDirectory('pnpm-cache-seed-seed', tmpdir());
  const host = fakeHostPnpm(join(root, 'host'), pnpmVersion);
  const bin = join(host, 'pnpm'), manifest = join(root, 'host', 'lib', 'node_modules', 'pnpm', 'package.json');
  const cache = join(root, 'cache');
  assert.equal(cachedPnpmBinIn([cache], pnpmVersion), null, 'nothing is cached before the seed');
  const seeded = seedPnpmCache(pnpmVersion, cache, bin, manifest);
  assert.ok(seeded, 'the seed writes the bin');
  assert.equal(cachedPnpmBinIn([cache, undefined, null], pnpmVersion), seeded, 'the lookup finds the seeded bin, skipping missing caches');
  assert.equal(cachedPnpmBinIn([join(root, 'missing')], pnpmVersion), null, 'a missing cache root reads as no bin');
  assert.equal(seedPnpmCache('9.0.0', cache, bin, manifest), null, 'another version does not seed');
  assert.equal(cachedPnpmBinIn([cache], '9.0.0'), null);
});

test('unit:pnpm-cache-seed — the seeded cache rides the environment: patchEnv sets npm_config_cache and restores it', async () => {
  const root = await temporaryDirectory('pnpm-cache-seed-env', tmpdir());
  const host = fakeHostPnpm(join(root, 'host'), pnpmVersion);
  const cache = join(root, 'cache');
  const seeded = seedPnpmCache(pnpmVersion, cache, join(host, 'pnpm'), join(root, 'host', 'lib', 'node_modules', 'pnpm', 'package.json'));
  assert.ok(seeded);
  const previous = process.env.npm_config_cache;
  assert.notEqual(previous, cache, 'the fixture cache is not already the environment\'s cache');
  const restore = patchEnv({ npm_config_cache: cache });
  try {
    assert.equal(process.env.npm_config_cache, cache, 'patchEnv set npm_config_cache');
    assert.equal(cachedPnpmBinIn([process.env.npm_config_cache], pnpmVersion), seeded, 'the environment names the seeded cache');
  } finally { restore(); }
  assert.equal(process.env.npm_config_cache, previous, 'patchEnv restored npm_config_cache');
});

test('unit:pnpm-cache-seed — seeding the same cache twice, and concurrently, never throws', async () => {
  const root = await temporaryDirectory('pnpm-cache-seed-twice', tmpdir());
  const host = fakeHostPnpm(join(root, 'host'), pnpmVersion);
  const bin = join(host, 'pnpm'), manifest = join(root, 'host', 'lib', 'node_modules', 'pnpm', 'package.json');
  const cache = join(root, 'cache');
  const first = seedPnpmCache(pnpmVersion, cache, bin, manifest);
  assert.ok(first, 'the first seed writes the bin');
  // Two trials sharing this cache can both miss the lookup and both seed: the second must keep the
  // existing package and link instead of throwing EEXIST.
  const second = seedPnpmCache(pnpmVersion, cache, bin, manifest);
  assert.equal(second, first, 'the second seed resolves the same bin, no throw');
  assert.equal(cachedPnpmBinIn([cache], pnpmVersion), first, 'the cache still resolves after both seeds');
  // Concurrent trials: several seeds race on the same directory at once.
  const cacheRaced = join(root, 'cache-raced');
  const results = await Promise.all(Array.from({ length: 8 }, () => Promise.resolve().then(() => seedPnpmCache(pnpmVersion, cacheRaced, bin, manifest))));
  const bins = new Set(results);
  assert.equal(bins.size, 1, 'every concurrent seed resolves the same bin, none throwing');
  assert.ok(results[0], 'the raced seed wrote the bin');
  assert.equal(cachedPnpmBinIn([cacheRaced], pnpmVersion), results[0], 'the raced cache resolves');
  // A seeding error is best-effort, not fatal: an unwritable cache resolves null and leaves the
  // lookup (and the npm exec fallback) reachable.
  const sealed = join(root, 'sealed');
  mkdirSync(sealed, { recursive: true });
  chmodSync(sealed, 0o500);
  try {
    assert.equal(seedPnpmCache(pnpmVersion, sealed, bin, manifest), null, 'an unwritable cache resolves null, no throw');
  } finally { chmodSync(sealed, 0o700); }
});

test('unit:pnpm-cache-seed — the seeded bin runs like the host pnpm it was copied from', async () => {
  const root = await temporaryDirectory('pnpm-cache-seed-run', tmpdir());
  const host = fakeHostPnpm(join(root, 'host'), pnpmVersion);
  const cache = join(root, 'cache');
  const seeded = seedPnpmCache(pnpmVersion, cache, join(host, 'pnpm'), join(root, 'host', 'lib', 'node_modules', 'pnpm', 'package.json'));
  assert.ok(seeded);
  const { execFileSync } = await import('node:child_process');
  assert.equal(execFileSync(seeded, ['--version'], { encoding: 'utf8' }).trim(), pnpmVersion, 'the seeded bin runs, loading its sibling files');
});
