import { test } from 'node:test';
import assert from 'node:assert/strict';
import { mkdirSync, realpathSync, writeFileSync } from 'node:fs';
import { join, resolve } from 'node:path';
import { defaultChildRun, type ChildRun } from '../src/child-runner.js';
import { dataDirectory, sharedBuildCaches } from '../src/install/worktree-root.js';
import { coordinatorConfinement } from '../src/master/confinement.js';
import { runTrial } from '../src/merge-writer/trial.js';
import { temporaryDirectory } from './helpers/temp-dirs.js';
import { gitRepo } from './helpers/git-repo.js';

// Go, pip and uv keep content-addressed caches that are safe to share between concurrent builds: every trial, reviewer
// build and confined session of this user points at one per-user directory beside the heavy-jobs lock directory.

const caches = sharedBuildCaches();

test('unit:shared-build-caches — the Go, pip and uv caches live in one directory under the data directory', () => {
  assert.equal(caches.directory, resolve(dataDirectory(), 'build-caches'));
  assert.deepEqual(caches.variables, { GOCACHE: join(caches.directory, 'go-build'), GOMODCACHE: join(caches.directory, 'go-mod'), PIP_CACHE_DIR: join(caches.directory, 'pip'), UV_CACHE_DIR: join(caches.directory, 'uv') });
  assert.equal(realpathSync(caches.directory), caches.directory, 'the directory exists');
});

test('unit:shared-build-caches — a trial builds with the shared caches in its environment and its container mounts them writable', async () => {
  const root = await temporaryDirectory('shared-caches-trial');
  writeFileSync(join(root, 'package.json'), JSON.stringify({ scripts: { build: 'node -e 0', test: 'node -e "console.log(1)"' } }));
  const { head } = await gitRepo({ root, files: {}, message: 'fixture' });
  const builds: { env: Record<string, string>; wrapper: readonly string[] }[] = [];
  const run: ChildRun = (command, args, options = {}) => {
    const { wrapper, ...rest } = options;
    if (args.includes('build')) builds.push({ env: rest.env as Record<string, string>, wrapper: wrapper ?? [] });
    return defaultChildRun(command, args, rest);
  };
  const result = await runTrial({ root, base: await temporaryDirectory('shared-caches-trials'), mergeSha: head, changedFiles: ['package.json'], timeoutMs: 60_000,
    temporaryRoots: [], checkoutRoots: [], environment: { PATH: process.env.PATH!, HOME: process.env.HOME! }, run });
  assert.equal(result.build, 'pass', result.logTail);
  const [build] = builds;
  assert.ok(build, result.logTail);
  for (const [name, value] of Object.entries(caches.variables)) assert.equal(build.env[name], value, name);
  assert.ok(build.wrapper.some(word => word.includes(`"${caches.directory}","${caches.directory}",false`) || word === caches.directory),
    `the trial boundary binds ${caches.directory} writable: ${build.wrapper.join(' ')}`);
});

test('unit:shared-build-caches — a confined session gets the shared caches in its environment and bound writable', async () => {
  const parent = resolve('.mainworks');
  mkdirSync(parent, { recursive: true });
  const base = realpathSync(await temporaryDirectory('shared-caches-session', parent));
  const { root } = await gitRepo({ root: join(base, 'repo'), files: { tracked: 'x' } });
  const session = join(base, 'session'); mkdirSync(session);
  const { wrapper } = (await coordinatorConfinement({ kind: 'claude', args: [], coordinatorRoot: root, sessionDirectory: session, mountNamespaceWorks: true, secretsBus: null }))!;
  const words = wrapper.slice(0, wrapper.indexOf('--'));
  for (const [name, value] of Object.entries(caches.variables)) assert.ok(words.some((word, i) => word === '--setenv' && words[i + 1] === name && words[i + 2] === value), name);
  assert.ok(words.some((word, i) => word === '--bind' && words[i + 1] === caches.directory && words[i + 2] === caches.directory), 'the cache directory is bound writable');
});
