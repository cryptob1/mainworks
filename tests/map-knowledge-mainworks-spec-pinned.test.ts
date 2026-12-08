import { test } from 'node:test';
import assert from 'node:assert/strict';
import { git, gitRepo } from './helpers/git-repo.js';
import { temporaryDirectory } from './helpers/temp-dirs.js';
import { servedClone } from './helpers/served-clone.js';

// GY-5275: browser-tests/map-knowledge-mainworks.spec.ts (and the other Map specs over this repository)
// sat on "Verifying connection…" past the sign-in deadline on a loaded host. Their clone of the checkout
// took its origin/main from the checkout's local main, months behind HEAD, so every /api/status read
// walked thousands of commits between the served revision and that stale main (15-40 s a read). The
// clone's main is now the served revision, as it is on an install that serves main.
test('unit:test-browser-tests-map-knowledge-mainworks-spec-ts-pinned — the Map specs\' clone serves its main: origin/main is the served revision, not the checkout\'s stale main', async () => {
  const checkout = await gitRepo({ label: 'served-clone', files: { 'a.txt': 'a' } });
  const stale = checkout.head;
  checkout.git('checkout', '-q', '-b', 'work');
  for (const n of [1, 2, 3]) checkout.git('commit', '-q', '--allow-empty', '-m', `ahead ${n}`);
  const head = checkout.git('rev-parse', 'HEAD');
  assert.equal(checkout.git('rev-parse', 'main'), stale);

  const { clone, served } = await servedClone(checkout.root, await temporaryDirectory('served-clone-scratch'));
  assert.equal(served, head);
  assert.equal(git(clone, 'rev-parse', 'HEAD'), head);
  assert.equal(git(clone, 'rev-parse', 'refs/remotes/origin/main'), head);
  assert.equal(git(clone, 'rev-list', '--count', `${served}...refs/remotes/origin/main`), '0');

  // A named served revision (knowledge-brief serves the checkout's origin/main) is the clone's main too.
  const named = await servedClone(checkout.root, await temporaryDirectory('served-clone-named'), stale);
  assert.equal(named.served, stale);
  assert.equal(git(named.clone, 'rev-parse', 'refs/remotes/origin/main'), stale);
});
