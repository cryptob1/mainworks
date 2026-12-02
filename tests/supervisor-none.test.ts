import { test } from 'node:test';
import assert from 'node:assert/strict';
import { supervisorSupport, unsupervisedInstruction } from '../src/install/loop-unit.js';

// MAINWORKS_SUPERVISOR=none: no systemd unit or LaunchAgent; the loop and the server run as plain processes, and setup says how to keep them alive.
test('unit:tests/supervisor-none.test.ts — MAINWORKS_SUPERVISOR=none installs no background service on any platform', () => {
  for (const platform of ['linux', 'darwin'] as NodeJS.Platform[]) {
    const support = supervisorSupport({ platform, env: { MAINWORKS_SUPERVISOR: 'none' }, run: () => '' });
    assert.equal(support.supported, false, platform);
    assert.match(support.reason!, /chose no background service/);
  }
  assert.equal(supervisorSupport({ platform: 'linux', env: {}, run: () => '' }).supported, true, 'unset, the host supervisor is used as before');
  assert.match(unsupervisedInstruction({ root: '/srv/app', cliPath: '/opt/mainworks/bin/mainworks.mjs', execPath: '/usr/bin/node' }), /\/usr\/bin\/node \/opt\/mainworks\/bin\/mainworks\.mjs master run/);
});
