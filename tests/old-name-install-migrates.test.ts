import { test } from 'node:test';
import assert from 'node:assert/strict';
import { mkdir, readlink, stat, writeFile } from 'node:fs/promises';
import { join } from 'node:path';
import { pathToFileURL } from 'node:url';
import { cliCheckout } from './helpers/cli-checkout.js';
import { temporaryDirectory } from './helpers/temp-dirs.js';
import { cliReleasePath, publishCliRelease } from '../src/install/cli-release.js';
import { legacyName } from '../src/install/legacy-names.js';

// The release publisher is also the watch upgrader's checkout port. The old release
// stays loadable while the installed launcher switches to the new command.
test('unit:old-name-install-migrates — publishing a release replaces the installed command without changing credentials', async () => {
  const install = await temporaryDirectory('old-name-install');
  const source = await temporaryDirectory('old-name-source');
  const pinned = await cliCheckout('bf767934126052b8d8e0258d4d3ce992e54a4036', 'before-name-migration');
  const previous = await import(pathToFileURL(join(pinned.root, 'src/install/cli-release.ts')).href);
  const old = previous.cliReleasePath(install, 'a'.repeat(40));
  await mkdir(join(old, 'bin'), { recursive: true });
  await writeFile(join(old, 'bin', `${legacyName}.mjs`), '#!/usr/bin/env node\nconsole.log("old");\n');
  await previous.publishCliRelease(install, source, 'a'.repeat(40));
  assert.ok(await readlink(join(install, 'bin', `${legacyName}.mjs`)), 'the old publisher wrote the installed launcher');
  const credential = join(install, 'worker.token');
  await writeFile(credential, 'fixture-worker-token', { mode: 0o600 });
  const next = cliReleasePath(install, 'b'.repeat(40));
  await mkdir(join(next, 'bin'), { recursive: true });
  await writeFile(join(next, 'bin', 'mainworks.mjs'), '#!/usr/bin/env node\nconsole.log("new");\n');
  await publishCliRelease(install, source, 'b'.repeat(40));
  assert.match(await readlink(join(install, 'bin', 'mainworks.mjs')), /mainworks\.mjs$/);
  assert.equal((await stat(credential)).mode & 0o777, 0o600);
});
