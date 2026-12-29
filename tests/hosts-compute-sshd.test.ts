import assert from 'node:assert/strict';
import { spawnSync } from 'node:child_process';
import { existsSync, mkdirSync, mkdtempSync, readFileSync, rmSync, writeFileSync } from 'node:fs';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import test from 'node:test';
import { buildHostPrepareScript } from '../src/hosts-scripts.js';
import { fakeHosts } from './helpers/fake-hosts.js';

const script = buildHostPrepareScript('ssh-ed25519 fixture', {
  hostUser: 'gy-compute', computePort: 2222, signer: 'ssh-ed25519 fixture',
  shim: { script: '#!/bin/sh\nexit 0\n', digest: 'a'.repeat(64) },
});

// Exercise only the generated isolated daemon branch. Redirect all installation
// paths into the fixture and replace privileged commands with shell functions.
function install(mode: string) {
  const root = mkdtempSync(join(tmpdir(), 'compute-sshd-'));
  try {
    for (const dir of ['etc/ssh', 'etc/systemd/system', 'etc/pam.d', 'run']) mkdirSync(join(root, dir), { recursive: true });
    const config = join(root, 'etc/ssh/sshd_mainworks_config');
    const unit = join(root, 'etc/systemd/system/mainworks-sshd.service');
    if (mode !== 'clean') writeFileSync(config, 'UsePAM no\n');
    if (mode !== 'missing') writeFileSync(join(root, 'etc/pam.d/sshd'), 'fixture\n');
    const start = script.indexOf('if tailscale debug prefs');
    const end = script.indexOf('echo "Ready.', start);
    assert.ok(start > 0 && end > start);
    const branch = script.slice(start, end).replaceAll('/etc/', './etc/').replaceAll('/run/', './run/');
    const mocks = `set -eu
user=gy-compute target=fixture started=no
tailscale() { echo '{"RunSSH": true}'; }
ufw() { echo inactive; }
sleep() { :; }
systemctl() {
  echo "$*" >> calls
  case "$1" in show) echo 123 ;; restart) started=yes ;; esac
}
ss() {
  [ "$3" = 'sport = :2222' ] || exit 2
  if [ "$started" = no ] && [ "$mode" = clean ]; then return 0; fi
  echo 'LISTEN 0 128 0.0.0.0:2222 *:* users:(("sshd",pid=123,fd=3))'
  if [ "$mode" = conflict ]; then echo 'LISTEN 0 128 [::]:2222 *:* users:(("sshd",pid=1234,fd=4))'; fi
}
sshd() {
  echo "$*" >> calls
  [ "$2" = -f ] && [ -s "$3" ] || exit 2
  if [ "$1" = -t ]; then [ "$mode" != invalid ]; return; fi
  [ "$1" = -T ] || exit 2
  awk -v mode="$mode" '
    $1 == "UsePAM" && mode == "ignored" { next }
    $1 == "AllowUsers" && mode == "wrong-user" { $2 = "Gy-Compute" }
    $1 == "PasswordAuthentication" && mode == "password" { $2 = "yes" }
    $1 == "KbdInteractiveAuthentication" && mode == "interactive" { $2 = "yes" }
    mode == "existing" { $1 = tolower($1) }
    { print }' "$3"
}
`;
    // A hyphenated command name cannot be a portable /bin/sh function.
    writeFileSync(join(root, 'ssh-keygen'), '#!/bin/sh\nexit 0\n', { mode: 0o755 });
    const result = spawnSync('/bin/sh', ['-c', mocks + branch], {
      cwd: root, encoding: 'utf8', env: { mode, PATH: `${root}:/usr/bin:/bin` },
    });
    const read = (path: string) => existsSync(path) ? readFileSync(path, 'utf8') : '';
    return { status: result.status, stderr: result.stderr, config: read(config), unit: read(unit), calls: read(join(root, 'calls')) };
  } finally {
    rmSync(root, { recursive: true, force: true });
  }
}

for (const mode of ['clean', 'existing']) {
  const casing = mode === 'clean' ? 'mixed-case' : 'lowercase';
  test(`compute SSH ${mode} install validates ${casing} directives and activates the restricted config`, () => {
    const result = install(mode);
    assert.equal(result.status, 0, result.stderr);
    for (const line of ['Port 2222', 'AllowUsers gy-compute', 'UsePAM yes', 'PubkeyAuthentication yes',
      'AuthenticationMethods publickey', 'PasswordAuthentication no', 'KbdInteractiveAuthentication no',
      'PermitRootLogin no', 'AllowTcpForwarding no', 'AllowAgentForwarding no', 'AllowStreamLocalForwarding no',
      'X11Forwarding no', 'PermitTunnel no', 'PermitTTY no', 'AcceptEnv MAINWORKS_SIGNERS']) {
      assert.ok(result.config.split('\n').includes(line), line);
    }
    assert.match(result.calls, /-t -f .*\n-T -f .*\n[\s\S]*enable mainworks-sshd.service\nrestart mainworks-sshd.service/);
    assert.match(result.unit, /ExecStartPre=.*mkdir -p .*run\/sshd/);
    assert.match(result.unit, /ExecStart=sshd -D -f .*sshd_mainworks_config/);
    assert.match(result.unit, /WantedBy=multi-user.target/);
    assert.match(script, /restrict,command="mainworks-host-shim-a{64}" ssh-ed25519 fixture/);
    assert.doesNotMatch(script, /\b(?:passwd -u|usermod -U|chpasswd|useradd .*--password)\b/);
  });
}

for (const mode of ['conflict', 'missing', 'ignored', 'invalid', 'wrong-user', 'password', 'interactive']) {
  test(`compute SSH refuses ${mode} without replacing the previous config`, () => {
    const result = install(mode);
    assert.notEqual(result.status, 0);
    assert.match(result.stderr, mode === 'conflict' ? /2222 ownership conflict.*mainworks-sshd.service.*legacy/ : /PAM-enabled OpenSSH/);
    assert.equal(result.config, 'UsePAM no\n');
    assert.equal(result.unit, '');
    assert.doesNotMatch(result.calls, /stop|disable|restart|enable|daemon-reload/);
  });
}

test('integration:compute SSH preparation validates a clean host and its existing listener offline', async () => {
  const hosts = await fakeHosts('compute-sshd-prepare', [{ name: 'box', tailscale: true }]);
  const root = hosts.host('box');
  const config = join(root, 'etc/ssh/sshd_mainworks_config');
  assert.match(hosts.prepareOutput('box'), /Ready\..*gy-compute@box:2222/);
  assert.match(readFileSync(config, 'utf8'), /^UsePAM yes$/m);
  assert.ok(existsSync(join(root, 'run/sshd')));
  writeFileSync(config, 'UsePAM no\n');
  assert.match(await hosts.prepare('box'), /Ready\..*gy-compute@box:2222/);
  assert.match(readFileSync(config, 'utf8'), /^UsePAM yes$/m);
  const log = readFileSync(join(root, 'log'), 'utf8');
  assert.equal(log.match(/^sshd -T -f /gm)?.length, 2);
  assert.equal(log.match(/^systemctl restart mainworks-sshd\.service$/gm)?.length, 2);
  assert.match(log, /^systemctl show --property=MainPID --value mainworks-sshd\.service$/m);
});
