import { test } from 'node:test';
import assert from 'node:assert/strict';
import { execFileSync } from 'node:child_process';
import { existsSync, mkdirSync, readFileSync, realpathSync, writeFileSync } from 'node:fs';
import { join } from 'node:path';
import { temporaryDirectory } from './helpers/temp-dirs.js';
import { seatbeltPlan } from '../bin/seatbelt.mjs';
import { socketConfinementWords } from '../src/master/socket-confinement.js';
import { bwrapOnPath, coordinatorConfinementRefusal, macosBwrap } from '../src/master/confinement.js';
import { launchdSystemctl, launchdUnit, unitPlist } from '../src/install/launchd.js';
import { psRows } from '../src/session-watch.js';
import { reservedCpuPrefix } from '../src/reserved-cpus.js';
import { setupFromZeroChecks, setupLine } from '../src/setup-from-zero.js';

// macOS hosts: the bwrap words every launcher builds run under Seatbelt (bin/seatbelt.mjs), and the
// systemd user units every install writes run as launchd LaunchAgents (install/launchd.ts).

test('unit:tests/macos-host.test.ts — Seatbelt keeps bwrap order: host read-only, masks hidden, own paths writable, scratch moved', async () => {
  const root = realpathSync(await temporaryDirectory('seatbelt-plan'));
  const scratch = join(root, 'scratch'), mask = join(root, 'config'), own = join(root, 'config', 'own'), work = join(root, 'work');
  for (const path of [scratch, own, work]) mkdirSync(path, { recursive: true });
  const plan = seatbeltPlan(['--unshare-pid', '--ro-bind', '/', '/', '--dev', '/dev', '--proc', '/proc', '--bind', scratch, '/tmp', '--dir', '/tmp/home', '--setenv', 'HOME', '/tmp/home',
    '--perms', '0111', '--tmpfs', mask, '--bind', own, own, '--bind', work, work, '--chdir', work, '--', ...socketConfinementWords([work]), 'claude', '--print'], { PATH: '/usr/bin' });
  assert.deepEqual(plan.command, ['claude', '--print'], 'the Landlock words are consumed, the command kept');
  assert.equal(plan.environment.HOME, join(scratch, 'home'), 'HOME moves into the scratch bound at /tmp');
  assert.ok(existsSync(join(scratch, 'home')), '--dir is created where it lands');
  assert.equal(plan.cwd, work);
  const order = (rule: string) => { const at = plan.profile.lastIndexOf(rule); assert.ok(at >= 0, `profile holds ${rule}`); return at; };
  assert.ok(order('(deny file-write* (subpath "/"))') < order('(allow file-write* (literal "/dev/null")'), '/dev stays writable after the read-only root');
  assert.ok(order(`(deny file-read* file-write* (subpath "${mask}"))`) < order(`(allow file-read* file-write* (subpath "${own}"))`), 'the own path is re-exposed after its mask');
  assert.match(plan.profile, /\(deny job-creation\)/);
  assert.match(plan.profile, /\(deny mach-lookup \(global-name "com.apple.SecurityServer"\)/, 'sessions never reach the login Keychain');
  assert.equal(plan.environment.CLAUDE_CODE_TMPDIR, scratch, 'Claude Code keeps its temp folder in the scratch bound at /tmp');
  assert.match(plan.profile, /\(allow signal \(target same-sandbox\)\)/);
  assert.match(plan.profile, new RegExp(`require-not \\(require-any \\(remote unix-socket \\(path-literal "/private/var/run/mDNSResponder"\\)\\).*subpath "${work}"`));
  assert.throws(() => seatbeltPlan(['--no-such-option', 'x']), /Unknown option --no-such-option/);
});

test('unit:tests/macos-host.test.ts — on macOS the Seatbelt front end confines a real command', { skip: process.platform !== 'darwin' }, async () => {
  const root = realpathSync(await temporaryDirectory('seatbelt-run'));
  const checkout = join(root, 'checkout'), work = join(root, 'work'), secret = join(root, 'secret');
  for (const path of [checkout, work, secret]) mkdirSync(path, { recursive: true });
  writeFileSync(join(secret, 'token'), 'x');
  assert.equal(bwrapOnPath(), macosBwrap);
  assert.equal(await coordinatorConfinementRefusal({ kind: 'claude', args: [], coordinatorRoot: process.cwd(), sessionDirectory: process.cwd() }), null, 'macOS can confine sessions');
  const out = execFileSync(macosBwrap, ['--ro-bind', '/', '/', '--dev', '/dev', '--perms', '0111', '--tmpfs', secret, '--ro-bind', checkout, checkout, '--bind', work, work, '--',
    '/bin/sh', '-c', `touch ${work}/ok && echo wrote; touch ${checkout}/no 2>/dev/null || echo refused; test -r ${secret}/token || echo masked`], { encoding: 'utf8' });
  assert.deepEqual(out.trim().split('\n'), ['wrote', 'refused', 'masked']);
});

test('unit:tests/macos-host.test.ts — a systemd unit becomes a KeepAlive LaunchAgent, and systemctl verbs map onto launchctl', async () => {
  const home = await temporaryDirectory('launchd-home');
  const unit = 'mainworks-master-acme-app.service', env = { HOME: home, PATH: '/usr/bin:/bin' };
  const text = `[Service]\nWorkingDirectory=%h/app\nEnvironment="PATH=/opt/bin:/usr/bin"\nExecStart=/usr/bin/node "%h/cli dir/mainworks.mjs" master run\nRestart=always\nRestartSec=10\n`;
  const plist = unitPlist(text, unit, env);
  assert.match(plist, /<key>Label<\/key><string>com\.mainworks\.mainworks-master-acme-app<\/string>/);
  assert.match(plist, new RegExp(`<array><string>/usr/bin/node</string><string>${home}/cli dir/mainworks.mjs</string><string>master</string><string>run</string></array>`));
  assert.match(plist, new RegExp(`<key>WorkingDirectory</key><string>${home}/app</string>`));
  assert.match(plist, /<key>PATH<\/key><string>\/opt\/bin:\/usr\/bin<\/string>/);
  assert.match(plist, /<key>KeepAlive<\/key><true\/>/);
  assert.match(plist, /<key>RunAtLoad<\/key><true\/>/);
  mkdirSync(join(home, '.config', 'systemd', 'user'), { recursive: true });
  writeFileSync(join(home, '.config', 'systemd', 'user', unit), text);
  const calls: string[][] = [];
  let running = false;
  const run = (args: string[]) => { calls.push(args); if (args[0] === 'print') { if (!running) throw new Error('not loaded'); return 'state = running\npid = 42\n'; } if (args[0] === 'bootstrap') running = true; return ''; };
  launchdSystemctl(['--user', 'enable', '--now', unit], env, run);
  assert.equal(readFileSync(join(home, 'Library', 'LaunchAgents', 'com.mainworks.mainworks-master-acme-app.plist'), 'utf8'), plist);
  assert.deepEqual(calls.find(args => args[0] === 'bootstrap')?.slice(2), [join(home, 'Library', 'LaunchAgents', 'com.mainworks.mainworks-master-acme-app.plist')]);
  assert.equal(launchdSystemctl(['--user', 'is-active', unit], env, run).trim(), 'active');
  assert.match(launchdSystemctl(['--user', 'show', '--property=MainPID', '--property=ExecStart', unit], env, run), /^MainPID=42\nExecStart=\{ path=\/usr\/bin\/node ; argv\[\]=\/usr\/bin\/node .* master run ; \}$/);
  launchdSystemctl(['--user', 'restart', unit], env, run);
  assert.deepEqual(calls.at(-1)?.slice(0, 2), ['kickstart', '-k'], 'an unchanged job restarts in place');
  assert.equal(launchdUnit({ XPC_SERVICE_NAME: 'com.mainworks.mainworks-master-acme-app' }), unit);
});

test('unit:tests/macos-host.test.ts — macOS reads processes through ps, lowers priority for reserved CPUs, and doctor says what Seatbelt leaves open', async () => {
  assert.deepEqual([...psRows('  7   1   0:01.50 Mon Nov 30 10:00:00 2026\n')], [[7, { ppid: 1, identity: 'Mon Nov 30 10:00:00 2026', cpuMs: 1500 }]]);
  process.env.MAINWORKS_RESERVED_CPUS = '0-1';
  try { assert.deepEqual(reservedCpuPrefix('darwin'), ['/usr/bin/nice', '-n', '10']); } finally { delete process.env.MAINWORKS_RESERVED_CPUS; }
  const root = await temporaryDirectory('doctor-seatbelt');
  const checks = await setupFromZeroChecks({ root, status: null, environments: root, sandbox: () => null, loopCode: null, systemctl: () => '', platform: 'darwin', seatbelt: () => null });
  const lines = checks.filter(check => check.id === 'seatbelt' || check.id === 'cpu-limits').map(setupLine);
  assert.equal(lines.length, 2);
  assert.match(lines[0]!, /^PASS seatbelt: .*arguments and environment of your other processes/);
  assert.match(lines[1]!, /^PASS cpu-limits: macOS has no cgroups/);
});

test('unit:tests/macos-host.test.ts — a managed Mac\'s host name is no credential, while random keys still are', async () => {
  const { looksLikeSecret } = await import('../src/model/registry-keys.js');
  assert.equal(looksLikeSecret('INH-CWMYHT4LDV-Gangavarapu.Raviteja'), false, 'the registry accepts accounts proposed from this host');
  assert.equal(looksLikeSecret('a1B2c3D4e5F6g7H8i9J0k1L2m3N4o5P6q7R8'), true);
  assert.equal(looksLikeSecret('Ab3dE9fGh2Xy-Qw7eRt5Yu1Io-Zx8cVb4Nm6Lk-Pz'), true, 'several random chunks are still a key');
});
