import { test, after } from 'node:test';
import assert from 'node:assert/strict';
import { spawn } from 'node:child_process';
import { existsSync } from 'node:fs';
import { chmod, mkdir, readFile, readdir, writeFile } from 'node:fs/promises';
import { createRequire } from 'node:module';
import { dirname, join } from 'node:path';
import { fileURLToPath, pathToFileURL } from 'node:url';
import { freePort } from '../src/cli/test-isolation.js';
import { schemaAt } from '../src/cli/upgrade.js';
import { installIdFor } from '../src/install/types.js';
import { git, gitRepo } from './helpers/git-repo.js';
import { temporaryDirectory } from './helpers/temp-dirs.js';

// GY-5663: the release check upgrades a scratch install from the live release to the candidate tip with the old
// release's own CLI, before the tip is trusted. The install is real: the release's publisher clones its first
// CLI release under the install directory, the old release's `install --apply` creates the install's own Postgres
// cluster and serves on it, and its own `mainworks upgrade` then backs up, moves the CLI checkout, reinstalls,
// redeploys, restarts the loop, refreshes and checks /healthz. An upgrade that would break real installs fails
// here on its own tip: run to a tip without GY-5612's handover fix (UPGRADE_TO=<a commit before 012dd6675546>),
// it stops at redeploy naming MODULE_NOT_FOUND.
//
// UPGRADE_FROM names another release to start from (default: the one the owner's install served when this check
// was written); UPGRADE_TO names another tip (default: HEAD of this checkout).
const source = fileURLToPath(new URL('..', import.meta.url));
const liveRelease = '65a4cc1f52eeead8acf4fb3e1798d0b1988b57b4';
const repository = 'acme/app';
const skipReason = 'the release check verifies this tip itself';
const short = (commit: string) => commit.slice(0, 12);

/** A child as the install's operator runs it: its output and its exit code. */
function run(command: string, args: string[], options: { cwd: string; env: NodeJS.ProcessEnv }) {
  return new Promise<{ code: number; stdout: string; stderr: string }>(accept => {
    const child = spawn(command, args, { ...options, stdio: ['ignore', 'pipe', 'pipe'] });
    let stdout = '', stderr = '';
    child.stdout.on('data', chunk => { stdout += chunk; }); child.stderr.on('data', chunk => { stderr += chunk; });
    child.on('close', code => accept({ code: code ?? 1, stdout, stderr }));
  });
}

const alive = (pid: number) => { try { process.kill(pid, 0); return true; } catch { return false; } };
/** SIGTERM a process the upgrade left running, and wait for it to exit. */
async function stop(pid: number | null) {
  if (pid === null || !alive(pid)) return;
  process.kill(pid, 'SIGTERM');
  for (const deadline = Date.now() + 60_000; alive(pid) && Date.now() < deadline;) await new Promise(resolve => setTimeout(resolve, 100));
}

/**
 * npm, Docker, gh, systemctl, Herdr and tailscale as a trial has them: no registry, daemon, GitHub, user
 * manager or tailnet. `npm ci` links this checkout's installed dependencies and runs the release's own
 * postinstall, which is the handover an old CLI's upgrade depends on; the rest answer what the installer asks.
 */
async function standIns(directory: string, modules: string) {
  const node = dirname(process.execPath), npm = existsSync(join(node, 'npm')) ? join(node, 'npm') : 'npm';
  const log = (name: string) => `echo "${name} $*" >> ${JSON.stringify(join(directory, `${name}.log`))}`;
  await writeFile(join(directory, 'npm'), `#!/bin/sh
if [ "$1" = "ci" ]; then
  prefix=""
  while [ $# -gt 0 ]; do if [ "$1" = "--prefix" ]; then prefix="$2"; break; fi; shift; done
  mkdir -p "$prefix/node_modules"
  [ -e "$prefix/node_modules" ] || ln -s ${JSON.stringify(modules)} "$prefix/node_modules"
  cd "$prefix" && grep -q '"postinstall"' package.json && exec ${JSON.stringify(npm)} run --silent postinstall
  exit 0
fi
${log('npm')}
exec ${JSON.stringify(npm)} "$@"
`);
  // The installer pulls the published trial image; a scratch host builds none.
  await writeFile(join(directory, 'docker'), `#!/bin/sh
${log('docker')}
[ "$1" = "version" ] && echo 27.0.0
exit 0
`);
  await writeFile(join(directory, 'gh'), `#!/bin/sh
${log('gh')}
case "$*" in
  "auth status"*) echo "Logged in to github.com account scratch";;
  "repo view"*) echo '{"name":"app"}';;
  "api orgs/"*) echo '{"plan":{"name":"team"}}';;
  "repo deploy-key list"*) echo '[]';;
esac
exit 0
`);
  for (const [name, answer] of [['systemctl', 'no systemd user manager on this host'], ['herdr', 'no Herdr server on this host'], ['tailscale', 'no tailscaled on this host']] as const)
    await writeFile(join(directory, name), `#!/bin/sh\n[ "$1" = "--version" ] && echo "${name} 0.0.0" && exit 0\necho "${answer}" >&2; exit 1\n`);
  for (const name of await readdir(directory)) await chmod(join(directory, name), 0o755);
}

test('e2e:upgrade-from-live-release — a scratch install on the live release runs its own mainworks upgrade to the candidate tip and serves it', { timeout: 280_000 }, async () => {
  const from = process.env.UPGRADE_FROM ?? liveRelease, to = process.env.UPGRADE_TO ?? git(source, 'rev-parse', 'HEAD');
  for (const commit of [from, to]) assert.match(commit, /^[0-9a-f]{40}$/, 'UPGRADE_FROM and UPGRADE_TO name commits in full');
  // Beside the checkout, not under the temporary directory: the installer refuses a repository checked out where a reboot removes it.
  const base = await temporaryDirectory('.upgrade-from-live-release', source);
  const home = join(base, 'home'), install = join(home, '.config', 'mainworks', installIdFor(repository)), upstream = join(base, 'upstream.git');
  const launcher = join(install, 'bin', 'mainworks.mjs'), runtimePidFile = join(install, 'local-server.pid');
  let loopPid: number | null = null;
  after(async () => {
    const runtime = Number(await readFile(runtimePidFile, 'utf8').catch(() => ''));
    await Promise.all([stop(runtime || null), stop(loopPid)]);
  });
  for (const directory of [join(home, 'run'), join(base, 'bin'), join(base, 'locks')]) await mkdir(directory, { recursive: true });
  await standIns(join(base, 'bin'), join(source, 'node_modules'));

  // Mainworks's upstream as a scratch clone of it: the two commits, with no history a clone would copy.
  git(base, 'init', '-q', '--bare', upstream);
  await writeFile(join(upstream, 'objects', 'info', 'alternates'), `${join(git(source, 'rev-parse', '--path-format=absolute', '--git-common-dir'), 'objects')}\n`);
  git(upstream, 'update-ref', 'refs/heads/main', to);
  git(upstream, 'update-ref', 'refs/heads/live', from);
  await writeFile(join(upstream, 'shallow'), `${to}\n${from}\n`);
  // The managed repository: on GitHub as far as the install is concerned, a scratch bare repository as far as Git is.
  const project = join(home, 'code', 'project'), appOrigin = join(base, 'app-origin.git');
  git(base, 'init', '-q', '--bare', appOrigin);
  await gitRepo({ root: project, label: 'upgrade-from-live-release', files: { 'README.md': '# App\n' }, message: 'first' });
  git(project, 'push', '-q', appOrigin, 'main');
  git(project, 'remote', 'add', 'origin', `git@github.com:${repository}.git`);
  for (const remote of [`git@github.com:${repository}.git`, `https://github.com/${repository}.git`]) git(project, 'config', `url.${appOrigin}.insteadOf`, remote);

  // Every Mainworks command runs as the install's operator runs it, in a home of its own with no supervisor to reach.
  const env = (extra: Record<string, string> = {}): NodeJS.ProcessEnv => ({ HOME: home, XDG_RUNTIME_DIR: join(home, 'run'), PATH: `${join(base, 'bin')}:${dirname(process.execPath)}:${process.env.PATH ?? ''}`,
    LANG: 'C.UTF-8', GIT_CONFIG_NOSYSTEM: '1', GIT_CONFIG_GLOBAL: '/dev/null', MAINWORKS_LOCK_ROOT: join(base, 'locks'),
    // A remote shard's checkout belongs to another user; its git settings travel with the step.
    ...Object.fromEntries(['GIT_CONFIG_COUNT', 'GIT_CONFIG_KEY_0', 'GIT_CONFIG_VALUE_0'].flatMap(name => process.env[name] === undefined ? [] : [[name, process.env[name]!]])),
    ...extra });
  const port = await freePort(), url = `http://127.0.0.1:${port}`;
  const cli = (args: string[], extra: Record<string, string> = {}) => run(process.execPath, [launcher, ...args], { cwd: project, env: env({ MAINWORKS_URL: url, ...extra }) });
  const health = async () => (await fetch(`${url}/healthz`, { signal: AbortSignal.timeout(10_000) })).json() as Promise<{ ok: unknown; version: string; schema: number }>;

  // The release's publisher clones the install's first CLI release at the live release, as a fresh install's does.
  const publisher = [
    `import { prepareCliRelease, publishCliRelease } from ${JSON.stringify(pathToFileURL(join(source, 'src', 'install', 'cli-release.ts')).href)};`,
    `import { defaultChildRun } from ${JSON.stringify(pathToFileURL(join(source, 'src', 'child-runner.ts')).href)};`,
    `const target = await prepareCliRelease(${JSON.stringify(install)}, ${JSON.stringify(`file://${upstream}`)}, ${JSON.stringify(from)}, defaultChildRun);`,
    `await publishCliRelease(${JSON.stringify(install)}, target, ${JSON.stringify(from)});`,
  ].join('\n');
  const published = await run(process.execPath, ['--import', createRequire(join(source, 'package.json')).resolve('tsx'), '--input-type=module', '-e', publisher], { cwd: source, env: env() });
  assert.equal(published.code, 0, `the first CLI release was not published:\n${published.stderr.split('\n').slice(-20).join('\n')}`);
  assert.equal(git(join(install, 'deploy', 'build', '.mainworks', 'cli-releases', from), 'rev-parse', 'HEAD'), from, 'the install serves a checkout of the live release');

  // The old release's own installer creates the install: its cluster, its server and its credentials.
  const installed = await cli(['install', '--provider', 'local', '--repo', repository, '--port', String(port), '--apply']);
  assert.equal(installed.code, 0, `install --apply on ${short(from)} failed:\n${(installed.stderr || installed.stdout).split('\n').slice(-20).join('\n')}`);
  const before = await health();
  assert.equal(before.version, `unreleased ${short(from)}`, 'the scratch install serves the live release');
  const operator = (await readFile(join(install, 'tokens', `${installIdFor(repository)}-operator.token`), 'utf8')).trim();
  const created = await fetch(`${url}/api/work`, { method: 'POST', headers: { Authorization: `Bearer ${operator}`, 'Content-Type': 'application/json' },
    body: JSON.stringify({ type: 'chore', title: 'Kept across the upgrade', why: 'Prove the upgrade keeps what the install held.', simplest: 'Read it back after the upgrade.',
      criteria: [{ id: 'AC-1', text: 'The item is still there', proofs: ['e2e:create-work-item'] }] }) });
  assert.equal(created.status, 200, `the old release accepted a real write: ${await created.text()}`);
  const item = (await created.json() as { key: string }).key;

  // The upgrade, run by the old release's own CLI from the install's launcher.
  const upgrade = await cli(['upgrade', '--skip-checks', skipReason]);
  const output = `${upgrade.stdout}\n${upgrade.stderr}`;
  const stopped = output.split('\n').find(line => line.startsWith('upgrade stopped at'));
  const cause = output.split('\n').find(line => /MODULE_NOT_FOUND|did not become healthy|^\w*Error:/.test(line));
  assert.equal(upgrade.code, 0, `upgrade from ${short(from)} to ${short(to)} ${stopped ? `${stopped}${cause ? ` (${cause.trim()})` : ''}` : 'failed'}\n${output.split('\n').slice(-40).join('\n')}`);
  assert.ok(upgrade.stdout.includes(`upgraded to unreleased ${short(to)}`), upgrade.stdout.split('\n').slice(-5).join('\n'));
  loopPid = Number(/"started":\s*(\d+)/.exec(upgrade.stdout)?.[1]) || null;

  // Every step passed: the backup was taken by the old release, the CLI checkout moved, and the new server migrated the database.
  const [backupFile] = await readdir(join(install, 'backups'));
  assert.equal(JSON.parse(await readFile(join(install, 'backups', backupFile), 'utf8')).schemaVersion, before.schema, 'the backup carries the database at its old generation');
  assert.equal(git(join(install, 'deploy', 'build', '.mainworks', 'cli-releases', from), 'rev-parse', 'HEAD'), to, 'the CLI checkout moved to the tip');
  const migrated = await health();
  assert.equal(migrated.version, `unreleased ${short(to)}`, '/healthz answers at the tip');
  assert.equal(migrated.schema, schemaAt(git(source, 'show', `${to}:src/store/schema-lineage.ts`)), 'the new server migrated the database to the tip\'s generation');
  assert.ok(migrated.schema > before.schema, `the database migrated: from generation ${before.schema} to ${migrated.schema}`);
  assert.equal((await fetch(`${url}/api/work/${item}`, { headers: { Authorization: `Bearer ${operator}` } })).status, 200, 'the work created before the upgrade is still there');

  // The new CLI, from the install's launcher, reads the new server: the same commit on each side.
  const status = await cli(['status']), version = await cli(['version', '--json']);
  assert.equal(status.code, 0, status.stderr);
  assert.equal((JSON.parse(status.stdout) as { repository: string; release: { version: string } }).repository, repository, 'status answers for the install');
  const releases = JSON.parse(version.stdout) as { cli: { version: string; commit: string }; server: { version: string | null; commit: string | null } | null };
  assert.deepEqual(releases.cli, { version: `unreleased ${short(to)}`, commit: to }, 'the CLI runs the tip');
  assert.equal(releases.server?.version, releases.cli.version, `the server runs the CLI's release: ${version.stdout}`);
});
