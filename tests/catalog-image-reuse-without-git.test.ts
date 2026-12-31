import assert from 'node:assert/strict';
import test from 'node:test';
import { randomBytes } from 'node:crypto';
import { chmod, cp, mkdir, rm, symlink, utimes, writeFile } from 'node:fs/promises';
import { dirname, join } from 'node:path';
import type { ChildRun } from '../src/child-runner.js';
import { catalogImage, catalogRelease, installedHarnessIdentity } from '../src/merge-writer/remote-shard-images.js';
import { temporaryDirectory } from './helpers/temp-dirs.js';

// GY-5382: an installed harness without Git metadata (an npm or copied release) used to get a random identity, so every
// catalog run built a fresh Docker image. Its identity is now what the image packages: the same inputs reuse one image
// wherever they are installed, changed harness or dependency content builds a new one, and missing inputs build nothing.

const base = 'mainworks-trial:local', baseId = `sha256:${'ab'.repeat(32)}`, commit = 'c'.repeat(40);
const npmManifest = (version: string) => `${JSON.stringify({ name: 'mainworks', lockfileVersion: 3, requires: true, packages: { 'node_modules/tsx': { version } } })}\n`;

/** Docker and Git as the catalog build calls them: images live in a map, and each catalog build is the `sh` pipe that would start it. */
function fakeHost() {
  const images = new Map<string, string>(), builds: string[] = [], calls: string[] = [];
  const missing = (what: string) => Object.assign(new Error(what), { stderr: what });
  const run = (async (command: string, args: string[]) => {
    calls.push([command, ...args].join(' '));
    if (command === 'sh') { builds.push(args.at(-1)!); return ''; }
    if (command === 'git') throw missing('fatal: not a git repository');
    if (command !== 'docker') throw new Error(`unexpected ${command}`);
    if (args[0] === 'image' && args[1] === 'inspect') {
      const name = args.at(-1)!;
      if (name === base) return baseId;
      if (images.has(name)) return images.get(name)!;
      throw missing(`Error: No such image: ${name}`);
    }
    if (args[0] === 'images') return [...images.keys()].filter(tag => tag.startsWith(`${args[1]}:`)).join('\n');
    if (args[0] === 'tag') { images.set(args[2]!, images.get(args[1]!) ?? baseId); return ''; }
    if (args[0] === 'commit') { images.set(args.at(-1)!, `sha256:${randomBytes(32).toString('hex')}`); return ''; }
    if (args[0] === 'image' && args[1] === 'rm') { images.delete(args[2]!); return ''; }
    if (args[0] === 'rm') return '';
    throw new Error(`unexpected docker ${args.join(' ')}`);
  }) as unknown as ChildRun;
  return { run, images, builds, calls };
}

/** An installed harness with no .git: source, launcher, shard script, manifest and a module tree with npm's manifest, an executable and a link. */
async function installedHarness(label: string) {
  const source = await temporaryDirectory(label), modules = join(source, 'node_modules');
  const files: Record<string, string> = {
    'src/cli.ts': "export const cli = 'harness';\n",
    'bin/mainworks.mjs': '#!/usr/bin/env node\n',
    'scripts/e2e-shard.mjs': "console.log('shard');\n",
    'package.json': '{"name":"mainworks","type":"module"}\n',
    'node_modules/.package-lock.json': npmManifest('4.0.0'),
    'node_modules/tsx/package.json': '{"name":"tsx","version":"4.0.0"}\n',
    'node_modules/tsx/dist/loader.mjs': 'export {};\n',
  };
  for (const [name, text] of Object.entries(files)) { await mkdir(dirname(join(source, name)), { recursive: true }); await writeFile(join(source, name), text); }
  await chmod(join(source, 'bin', 'mainworks.mjs'), 0o755);
  await mkdir(join(modules, '.bin'), { recursive: true });
  await symlink('../tsx/dist/loader.mjs', join(modules, '.bin', 'tsx'));
  return { source, modules };
}

const copyOf = async (harness: { source: string; modules: string }, label: string) => {
  const source = await temporaryDirectory(label);
  await cp(harness.source, source, { recursive: true, verbatimSymlinks: true });
  return { source, modules: join(source, 'node_modules') };
};

test('integration:catalog-image-reuse-without-git — identical installed harnesses reuse one catalog image; changed harness or dependency content builds anew; missing inputs build nothing', async t => {
  const saved = { HOME: process.env.HOME, MAINWORKS_LOCK_ROOT: process.env.MAINWORKS_LOCK_ROOT, MAINWORKS_HELD_LOCKS: process.env.MAINWORKS_HELD_LOCKS };
  t.after(() => { for (const [name, value] of Object.entries(saved)) if (value === undefined) delete process.env[name]; else process.env[name] = value; });
  process.env.HOME = await temporaryDirectory('catalog-reuse-home');
  process.env.MAINWORKS_LOCK_ROOT = await temporaryDirectory('catalog-reuse-locks');
  delete process.env.MAINWORKS_HELD_LOCKS;
  const host = fakeHost();
  const catalog = (harness: { source: string; modules: string }) => catalogImage({ root: '/nonexistent/candidate', commit, image: base, run: host.run, deadline: Date.now() + 60_000, version: 'v2', harness });
  const catalogBuilds = () => host.builds.filter(script => script.includes('mainworks-catalog')).length;
  const identity = (harness: { source: string; modules: string }) => installedHarnessIdentity(harness.source, harness.modules);

  const first = await installedHarness('catalog-reuse-first');
  const tag = await catalog(first);
  assert.match(tag, /^mainworks-warm:[0-9a-f]{12}-none-c{12}$/, tag);
  assert.equal(catalogBuilds(), 1, 'the first invocation builds the catalog image');
  assert.ok(host.images.has(tag));

  // The same content installed at another path, with other timestamps, is the same identity and reuses the image.
  const second = await copyOf(first, 'catalog-reuse-second');
  await utimes(join(second.source, 'src', 'cli.ts'), new Date('2020-01-01T00:00:00Z'), new Date('2020-01-01T00:00:00Z'));
  assert.equal(await identity(second), await identity(first));
  assert.equal(await catalog(second), tag, 'an identical installed harness reuses the catalog image');
  assert.equal(await catalog(first), tag);
  assert.equal(catalogBuilds(), 1, 'no second build for identical inputs');
  assert.ok(!host.calls.some(call => call.includes('rev-parse')), 'a harness without .git is never named by a Git revision');

  // Changed harness source is a new identity and a new image.
  await writeFile(join(second.source, 'src', 'cli.ts'), "export const cli = 'harness, changed';\n");
  const changedSource = await catalog(second);
  assert.notEqual(changedSource, tag);
  assert.equal(catalogBuilds(), 2);

  // Regression: a dependency's packaged bytes change while npm's manifest still matches it by name and version —
  // the identity must come from the packaged bytes, so this is a new identity and a new image.
  const bytes = await copyOf(first, 'catalog-reuse-bytes');
  await writeFile(join(bytes.modules, 'tsx', 'dist', 'loader.mjs'), 'export default 4;\n');
  const changedBytes = await catalog(bytes);
  assert.notEqual(await identity(bytes), await identity(first), 'changed loader bytes invalidate image reuse even with unchanged npm version and lock');
  assert.ok(![tag, changedSource].includes(changedBytes));
  assert.equal(catalogBuilds(), 3);
  const sameSize = await copyOf(first, 'catalog-reuse-same-size');
  await identity(sameSize);
  await writeFile(join(sameSize.modules, 'tsx', 'dist', 'loader.mjs'), 'export {}\n\n');
  assert.notEqual(await identity(sameSize), await identity(first), 'a same-size rewrite of dependency bytes, read straight after, changes the identity');

  // A new dependency version, installed and recorded in npm's manifest of the module tree, is a new identity and a new image.
  const third = await copyOf(first, 'catalog-reuse-third');
  await writeFile(join(third.modules, 'tsx', 'package.json'), '{"name":"tsx","version":"4.1.0"}\n');
  await writeFile(join(third.modules, '.package-lock.json'), npmManifest('4.1.0'));
  const changedModules = await catalog(third);
  assert.ok(![tag, changedSource, changedBytes].includes(changedModules));
  assert.equal(catalogBuilds(), 4);

  // Changed dependency content without a manifest entry, and a changed link target, are new identities too.
  const unlisted = await copyOf(first, 'catalog-reuse-unlisted');
  await rm(join(unlisted.modules, '.package-lock.json'));
  const unlistedBefore = await identity(unlisted);
  await writeFile(join(unlisted.modules, 'tsx', 'dist', 'loader.mjs'), 'export const changed = true;\n');
  assert.notEqual(await identity(unlisted), unlistedBefore);
  assert.ok(![tag, changedSource, changedBytes, changedModules].includes(await catalog(unlisted)));
  assert.equal(catalogBuilds(), 5);
  const relinked = await copyOf(first, 'catalog-reuse-relinked');
  await rm(join(relinked.modules, '.bin', 'tsx'));
  await symlink('../../tsx/dist/loader.mjs', join(relinked.modules, '.bin', 'tsx'));
  assert.notEqual(await identity(relinked), await identity(first), 'an altered symlink target changes the identity');
  const fourth = await copyOf(first, 'catalog-reuse-fourth');
  await chmod(join(fourth.source, 'bin', 'mainworks.mjs'), 0o644);
  assert.notEqual(await identity(fourth), await identity(first), 'a lost executable bit changes the identity');

  // Missing inputs fail before anything is built or tagged.
  const images = [...host.images.keys()].sort();
  const noShard = await copyOf(first, 'catalog-reuse-no-shard');
  await rm(join(noShard.source, 'scripts', 'e2e-shard.mjs'));
  await assert.rejects(catalog(noShard), /scripts\/e2e-shard\.mjs/);
  const noModules = await copyOf(first, 'catalog-reuse-no-modules');
  await rm(noModules.modules, { recursive: true });
  await assert.rejects(catalog(noModules), /node_modules/);
  await assert.rejects(identity(noModules), /no node_modules directory/);
  assert.equal(catalogBuilds(), 5, 'no build for missing inputs');
  assert.deepEqual([...host.images.keys()].sort(), images, 'no image tagged for missing inputs');

  // Without archive metadata or .git the release is the packaged content, never a Git lookup.
  assert.equal(await catalogRelease(first.source, async () => assert.fail('no git without .git'), first.modules), `content:${await identity(first)}`);

  // An archive install's REVISION must match a verified ../worker.json: broken release metadata fails and never falls back to the content key.
  const archived = await copyOf(first, 'catalog-reuse-archived');
  await writeFile(join(archived.source, 'REVISION'), `${'a'.repeat(40)}\n`);
  await assert.rejects(catalog(archived), /does not match the worker release/);
  await assert.rejects(catalogRelease(archived.source, async () => assert.fail('no git'), archived.modules), /does not match the worker release/);
  assert.equal(catalogBuilds(), 5, 'no build for broken release metadata');
  assert.deepEqual([...host.images.keys()].sort(), images, 'no image tagged for broken release metadata');
});
