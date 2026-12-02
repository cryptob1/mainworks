import { test } from 'node:test';
import assert from 'node:assert/strict';
import { confinementOff } from '../src/master/confinement.js';
import { sessionConfinement } from '../src/master/launch.js';
import { runConfinement } from '../src/runner/roles.js';
import { loopUnitText } from '../src/install/loop-unit.js';
import { temporaryDirectory } from './helpers/temp-dirs.js';

// MAINWORKS_SANDBOX=off: the operator's choice to run sessions without the OS sandbox, kept by the loop's unit.
test('unit:tests/sandbox-off.test.ts — MAINWORKS_SANDBOX=off starts sessions and runs unconfined, and the loop unit keeps it', async () => {
  const root = await temporaryDirectory('sandbox-off');
  process.env.MAINWORKS_SANDBOX = 'off';
  try {
    assert.equal(confinementOff(), true);
    assert.equal(await sessionConfinement('claude', [], { directory: root }, root), null);
    assert.equal(runConfinement({ coordinatorRoot: root }), undefined);
    assert.match(loopUnitText({ root, cliPath: '/opt/mainworks/bin/mainworks.mjs', repository: 'acme/app', intervalSeconds: 30, execPath: '/usr/bin/node' }), /^Environment=MAINWORKS_SANDBOX=off$/m);
  } finally { delete process.env.MAINWORKS_SANDBOX; }
  assert.equal(confinementOff(), false);
  assert.doesNotMatch(loopUnitText({ root, cliPath: '/opt/mainworks/bin/mainworks.mjs', repository: 'acme/app', intervalSeconds: 30, execPath: '/usr/bin/node' }), /MAINWORKS_SANDBOX/);
});
