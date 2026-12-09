import { test } from 'node:test';
import assert from 'node:assert/strict';
import { execFileSync } from 'node:child_process';
import { cp, readFile } from 'node:fs/promises';
import { join } from 'node:path';
import { fileURLToPath } from 'node:url';
import { temporaryDirectory } from './helpers/temp-dirs.js';

// GY-5575: a checkout with no origin remote, run without MAINWORKS_UPSTREAM_REPOSITORY (the old loop's
// release check), still knows the repository it ships from: package.json's homepage, which every checkout has.

const proof = 'unit:repository-falls-back-to-package-homepage';
const root = fileURLToPath(new URL('..', import.meta.url));
const unstamped = Object.fromEntries(Object.entries(process.env).filter(([name]) => !/_UPSTREAM_REPOSITORY$/.test(name)));
const read = (checkout: string, environment: NodeJS.ProcessEnv) => execFileSync(process.execPath, ['--import', import.meta.resolve('tsx'), '--input-type=module', '-e',
  `const m = await import('./src/release.ts'); console.log(m.mainworksRepository, m.mainworksUpstreamUrl);`], { cwd: checkout, encoding: 'utf8', env: environment }).trim();

test(`${proof} — with no origin remote and no MAINWORKS_UPSTREAM_REPOSITORY the repository is package.json's homepage owner/name, lower-cased; either source present keeps its value`, { timeout: 60_000 }, async () => {
  const homepage = JSON.parse(await readFile(join(root, 'package.json'), 'utf8')).homepage as string;
  const expected = /github\.com\/([\w.-]+\/[\w.-]+?)(?:\.git)?(?:[/#?]|$)/.exec(homepage)![1]!.toLowerCase();
  const checkout = await temporaryDirectory('repository-homepage', process.cwd());
  for (const name of ['src', 'bin', 'package.json']) await cp(join(root, name), join(checkout, name), { recursive: true, verbatimSymlinks: true });
  execFileSync('git', ['init', '-q', checkout]);
  assert.throws(() => execFileSync('git', ['-C', checkout, 'config', '--get', 'remote.origin.url'], { stdio: 'ignore' }), 'the checkout has no origin remote');

  assert.equal(read(checkout, unstamped), `${expected} https://github.com/${expected}`);
  assert.equal(read(checkout, { ...unstamped, MAINWORKS_UPSTREAM_REPOSITORY: 'Owner/Stamped' }), 'owner/stamped https://github.com/owner/stamped');
  execFileSync('git', ['-C', checkout, 'remote', 'add', 'origin', 'git@github.com:Some-Owner/Some.Repo.git']);
  assert.equal(read(checkout, unstamped), 'some-owner/some.repo https://github.com/some-owner/some.repo');
});
