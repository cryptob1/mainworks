import { test } from 'node:test';
import assert from 'node:assert/strict';
import { execFileSync } from 'node:child_process';
import { fileURLToPath } from 'node:url';
import { mainworksRepository, mainworksUpstreamUrl } from '../src/release.js';
import { shippedScenarioRevisions } from '../src/scenarios.js';

const root = fileURLToPath(new URL('..', import.meta.url));
const origin = (() => { try { return execFileSync('git', ['-C', root, 'config', '--get', 'remote.origin.url'], { encoding: 'utf8' }).trim(); } catch { return ''; } })();

// GY-5025: Mainworks's own repository is read from where the code came from, never a written-down
// slug, so an install whose stored repository is the checkout's origin keeps every self-install check.
test('unit:own-repository-from-origin — the repository this code ships from is its checkout origin, and an install managing it is Mainworks\'s own', { skip: origin ? false : 'this checkout has no origin remote' }, () => {
  const fromOrigin = /[:/]([\w.-]+\/[\w.-]+?)(?:\.git)?\/?$/.exec(origin)?.[1]?.toLowerCase();
  assert.equal(mainworksRepository, fromOrigin, `origin ${origin}`);
  assert.equal(mainworksUpstreamUrl, `https://github.com/${fromOrigin}`);
  assert.ok(shippedScenarioRevisions(fromOrigin!.toUpperCase()).length > 0, 'the install managing the origin repository seeds the shipped scenarios');
  assert.deepEqual(shippedScenarioRevisions('owner/other'), [], 'another repository seeds none');
});

test('unit:own-repository-from-origin — an image without a checkout reads the repository its build stamped', () => {
  const read = (env: NodeJS.ProcessEnv) => execFileSync(process.execPath, ['--import', 'tsx', '--input-type=module', '-e', "const m = await import('./src/release.ts'); console.log(m.mainworksRepository, m.mainworksUpstreamUrl)"], { cwd: root, encoding: 'utf8', env: { ...process.env, ...env } }).trim();
  assert.equal(read({ MAINWORKS_UPSTREAM_REPOSITORY: 'Owner/Stamped' }), 'owner/stamped https://github.com/owner/stamped');
});

