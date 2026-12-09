import { test } from 'node:test';
import assert from 'node:assert/strict';
import { execFileSync } from 'node:child_process';
import { fileURLToPath } from 'node:url';

const root = fileURLToPath(new URL('..', import.meta.url));
const origin = (() => { try { return execFileSync('git', ['-C', root, 'config', '--get', 'remote.origin.url'], { encoding: 'utf8' }).trim(); } catch { return ''; } })();

/** What a process of this checkout reads the repository it ships from, and how many shipped scenarios each named repository seeds. */
const probe = (environment: NodeJS.ProcessEnv, ...repositories: string[]) => execFileSync(process.execPath, ['--import', 'tsx', '--input-type=module', '-e', `
  const m = await import('./src/release.ts'); const s = await import('./src/scenarios.js');
  console.log(m.mainworksRepository, m.mainworksUpstreamUrl, ...process.argv.slice(1).map(repository => s.shippedScenarioRevisions(repository).length));
`, ...repositories], { cwd: root, encoding: 'utf8', env: environment }).trim();
/** GY-5559: a trial hands the repository it knows down as a build stamp, under either prefix's name; the checkout's own origin is what a process reads where none is set. */
const unstamped = (environment: NodeJS.ProcessEnv) => Object.fromEntries(Object.entries(environment).filter(([name]) => !/_UPSTREAM_REPOSITORY$/.test(name)));

// GY-5025: Mainworks's own repository is read from where the code came from, never a written-down
// slug, so an install whose stored repository is the checkout's origin keeps every self-install check.
test('unit:own-repository-from-origin — the repository this code ships from is its checkout origin, and an install managing it is Mainworks\'s own', { skip: origin ? false : 'this checkout has no origin remote' }, () => {
  const fromOrigin = /[:/]([\w.-]+\/[\w.-]+?)(?:\.git)?\/?$/.exec(origin)?.[1]?.toLowerCase();
  const [repository, upstream, own, other] = probe(unstamped(process.env), fromOrigin!.toUpperCase(), 'owner/other').split(' ');
  assert.equal(repository, fromOrigin, `origin ${origin}`);
  assert.equal(upstream, `https://github.com/${fromOrigin}`);
  assert.ok(Number(own) > 0, 'the install managing the origin repository seeds the shipped scenarios');
  assert.equal(other, '0', 'another repository seeds none');
});

test('unit:own-repository-from-origin — an image without a checkout reads the repository its build stamped', () => {
  assert.equal(probe({ ...process.env, MAINWORKS_UPSTREAM_REPOSITORY: 'Owner/Stamped' }), 'owner/stamped https://github.com/owner/stamped');
});
