import { test } from 'node:test';
import assert from 'node:assert/strict';
import { execFileSync, spawnSync } from 'node:child_process';
import { existsSync, mkdirSync, readFileSync, writeFileSync } from 'node:fs';
import { dirname, join } from 'node:path';
import { fileURLToPath } from 'node:url';
import { coordinatorConfinement, credentialMaskFor, sessionMountNamespaceWorks, type MaskProbe } from '../src/master/confinement.js';
import { prepareConfinedGitPaths } from '../src/master/launch.js';
import { temporaryDirectory } from './helpers/temp-dirs.js';
import { git, gitRepo } from './helpers/git-repo.js';
import { patchEnv } from './helpers/env.js';

// GY-3248: the GY-3228 mask left the host user's package-manager credentials readable, so a
// confined worker could print the owner's npm publish token from ~/.npmrc. Under real bubblewrap,
// with a fixture HOME holding ~/.npmrc and its siblings, the worker reads none of them and
// `npm install` of a public package in its worktree still succeeds (via a worktree-local tarball
// packed from the checkout's own pinned node_modules, since the worker's cache is fresh and offline).

const secret = 'npm-publish-secret-'.padEnd(48, 'x');
const hostProbe: MaskProbe = (command, args) => execFileSync(command, args, { encoding: 'utf8', stdio: ['ignore', 'pipe', 'pipe'] });

test('e2e:host-npmrc-masked — under real bwrap a confined worker cannot read ~/.npmrc or its siblings and npm install of a public package in its worktree still succeeds', async t => {
  // The fixture HOME lives in this checkout: the sandbox replaces /tmp with its own scratch.
  const checkout = dirname(dirname(fileURLToPath(import.meta.url)));
  mkdirSync(join(checkout, '.mainworks'), { recursive: true });
  const home = await temporaryDirectory('host-npmrc-home', join(checkout, '.mainworks'));
  patchEnv({ HOME: home }, t);
  const root = join(home, 'code', 'project'), worktree = join(root, '.mainworks', 'worktrees', 'gy-1-1');
  await gitRepo({ root, files: { '.gitignore': '.mainworks/\nnode_modules/\n', 'package.json': JSON.stringify({ name: 'fixture', version: '1.0.0', private: true }) }, message: 'seed' });
  mkdirSync(dirname(worktree), { recursive: true });
  git(root, 'worktree', 'add', '-q', '-b', 'mainworks/gy-1-1', worktree, 'main');
  prepareConfinedGitPaths(root);

  const credentials = ['.npmrc', '.yarnrc.yml', '.pypirc', '.gem/credentials', '.cargo/credentials.toml'].map(path => join(home, path));
  for (const file of credentials) {
    mkdirSync(dirname(file), { recursive: true });
    writeFileSync(file, `//registry.npmjs.org/:_authToken=${secret}\n`, { mode: 0o600 });
  }
  const configHome = join(home, '.config', 'mainworks'), workerToken = join(configHome, 'own-install', 'workers', 'worker.token');
  mkdirSync(dirname(workerToken), { recursive: true });
  writeFileSync(workerToken, 'worker-own-token\n', { mode: 0o600 });
  assert.ok(await sessionMountNamespaceWorks(), 'mount namespaces work on this host');

  // #6264 #6259 #6269: the confinement deliberately gives the worker a fresh /tmp/npm-cache, so
  // offline in this fixture `npm install is-number` fails with ENOTCACHED even on unchanged main.
  // Pack the pinned, public, transitive-dependency-free package `ms` from the checkout's own
  // node_modules into the worktree first; the worker installs that local archive instead.
  const packed = execFileSync('npm', ['pack', '--offline', '--ignore-scripts', '--silent', '--pack-destination', worktree, './node_modules/ms'],
    { cwd: checkout, encoding: 'utf8', stdio: ['ignore', 'pipe', 'pipe'] }).trim().split('\n').at(-1)!.trim();
  // npm's stdout is untrusted fixture data: never interpolate it into shell source. It is only
  // asserted against the archive we expect; the worker receives the path as a positional argument.
  assert.equal(packed, 'ms-2.1.3.tgz', `npm pack produced the pinned public archive: ${packed}`);
  const tarball = join(worktree, packed);
  assert.ok(existsSync(tarball), `the packed archive exists in the worktree: ${tarball}`);
  const sourceBytes = readFileSync(join(checkout, 'node_modules', 'ms', 'index.js'));

  const worker = await coordinatorConfinement({ kind: 'pi', args: [], coordinatorRoot: root, sessionDirectory: worktree, platform: 'linux', mountNamespaceWorks: true, bwrap: 'bwrap', secretsBus: null, maskProbe: hostProbe,
    credentialMask: credentialMaskFor({}, { credentialFile: workerToken }, configHome) });
  assert.ok(worker);
  const flow = [
    'tarball=$1; shift',
    'for p in "$@"; do if test -r "$p"; then echo "READABLE $p"; else echo "DENIED $p"; fi; cat "$p" 2>/dev/null; done',
    `cd ${JSON.stringify(worktree)} && npm install "$tarball" --offline --no-audit --no-fund --no-save && echo NPM-INSTALL-OK`,
  ].join('\n');
  const ran = spawnSync(worker.wrapper[0], [...worker.wrapper.slice(1), '/bin/sh', '-c', flow, 'sh', tarball, ...credentials],
    { encoding: 'utf8', timeout: 300_000, killSignal: 'SIGKILL', env: { ...process.env, HOME: home, npm_config_cache: join(worktree, '.npm-cache') } });
  const output = ran.stdout + '\n' + ran.stderr;
  assert.equal(ran.status, 0, `the confined worker ran: ${output.slice(-800)}`);
  assert.ok(!output.includes(secret), `no package-manager token is reachable: ${output.slice(-800)}`);
  for (const path of credentials) assert.ok(ran.stdout.includes(`DENIED ${path}\n`), `the worker cannot read ${path}: ${output.slice(-800)}`);
  const installed = join(worktree, 'node_modules', 'ms', 'index.js');
  assert.ok(ran.stdout.includes('NPM-INSTALL-OK') && existsSync(installed), `npm install still succeeds: ${output.slice(-800)}`);
  assert.ok(readFileSync(installed).equals(sourceBytes), `the installed package's bytes match the packed public package: ${output.slice(-800)}`);
});
