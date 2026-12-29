// Temporary login copies: removed on every ending, recovered after an abrupt one, and nothing else touched.
// Synthetic accounts, a login home in a temporary directory and a memory root of its own; no real credentials.
import { test } from 'node:test';
import assert from 'node:assert/strict';
import { spawn } from 'node:child_process';
import { once } from 'node:events';
import { existsSync, readdirSync, realpathSync, statSync } from 'node:fs';
import { mkdir, readFile, symlink, writeFile } from 'node:fs/promises';
import { join } from 'node:path';
import { fileURLToPath } from 'node:url';
import { createLoginHomeClient, ensureLoginHomeTokenFile, recoverBorrowedLogins, withBorrowedLogin } from '../src/login-home.js';
import { startLoginHomeServer } from '../src/login-home-service.js';
import { processPidNamespace, processStartTicks } from '../src/tmp-reclaim.js';
import { temporaryDirectory } from './helpers/temp-dirs.js';

const proof = 'unit:login-home-temporary-copies';
const realCli = fileURLToPath(new URL('../bin/mainworks.mjs', import.meta.url));
const synthetic = JSON.stringify({ claudeAiOauth: { accessToken: 'synthetic-access', refreshToken: 'synthetic-refresh' } });
const poll = async (check: () => boolean | Promise<boolean>, what: string) => {
  const end = Date.now() + 30_000;
  while (!await check()) { if (Date.now() > end) throw new Error(`timed out waiting for ${what}`); await new Promise(resolve => setTimeout(resolve, 50)); }
};
/** An owner marker as a session writes it, for a session that has ended: this pid, but another start time. */
const endedMarker = (pending: boolean, extra: Record<string, unknown> = {}) => JSON.stringify({ pid: process.pid, startedAt: (processStartTicks(process.pid) ?? 0) + 1, pidNamespace: processPidNamespace(), at: new Date().toISOString(), kind: 'mainworks-login-copy', pending, ...extra });

async function world(label: string) {
  const dir = realpathSync(await temporaryDirectory(label)), home = join(dir, 'home'), root = join(dir, 'memory');
  await mkdir(home, { recursive: true, mode: 0o700 });
  await mkdir(root, { mode: 0o700 });
  await writeFile(join(home, '.credentials.json'), synthetic, { mode: 0o600 });
  const tokenFile = join(dir, 'login-home.token'), { token } = ensureLoginHomeTokenFile(tokenFile);
  const server = await startLoginHomeServer({ host: 'lead-a', token, allowedHomes: [home], home: dir, leaseTtlMs: 60_000 });
  const client = createLoginHomeClient({ url: server.url, host: 'lead-a', token });
  const copies = () => readdirSync(root).filter(name => name.includes('mainworks-login-'));
  const homeIntact = async () => assert.equal(await readFile(join(home, '.credentials.json'), 'utf8'), synthetic, 'the account home is never touched');
  return { dir, home, root, tokenFile, server, client, copies, homeIntact };
}
const request = (home: string, sessionId: string) => ({ account: 'acct-a', home, sessionId, holder: 'lead-a' });

test(`${proof} — a copy is private while it runs and goes with its marker on a normal end, a thrown error and a failed preparation`, async () => {
  const w = await world('borrowed-copies-end'), logs: string[] = [], log = (line: string) => { logs.push(line); };
  try {
    const used = await withBorrowedLogin(w.client, request(w.home, 'normal'), async ({ memoryHome }) => {
      assert.equal(statSync(memoryHome).mode & 0o777, 0o700, 'the copy is private to this user');
      assert.ok(existsSync(`${memoryHome}.owner`), 'its owner marker sits beside it');
      assert.equal(await readFile(join(memoryHome, '.credentials.json'), 'utf8'), synthetic);
      return memoryHome;
    }, { memoryRoot: w.root, log });
    assert.equal(existsSync(used), false, 'a normal end removes the copy');
    assert.deepEqual(w.copies(), [], 'and its marker');
    await assert.rejects(withBorrowedLogin(w.client, request(w.home, 'thrown'), async () => { throw new Error('synthetic failure'); }, { memoryRoot: w.root, log }), /synthetic failure/);
    assert.deepEqual(w.copies(), [], 'a thrown error removes the copy');
    assert.equal(w.server.activeLease('acct-a'), null, 'and hands the lease back');
    await assert.rejects(withBorrowedLogin(w.client, request(w.home, 'unprepared'), async () => 0, { memoryRoot: join(w.root, 'missing'), log }), (error: NodeJS.ErrnoException) => error.code === 'ENOENT');
    assert.equal(w.server.activeLease('acct-a'), null, 'a copy that could not be made hands the lease back');
    assert.deepEqual(logs, [], 'nothing went wrong to report');
    await w.homeIntact();
  } finally { await w.server.close(); }
});

/** The real `host login-home run`, around a runtime stand-in that records its pid and the home it was given, then waits. */
function runner(w: Awaited<ReturnType<typeof world>>, report: string, session: string) {
  // `ppid` is the session process the launcher spawned: the one that owns the copy and holds the lease.
  const runtime = "require('fs').writeFileSync(process.env.REPORT, JSON.stringify({ pid: process.pid, ppid: process.ppid, home: process.env.CLAUDE_CONFIG_DIR })); setInterval(() => {}, 1000);";
  const child = spawn(process.execPath, [realCli, 'host', 'login-home', 'run', '--url', w.server.url, '--host', 'lead-a', '--account', 'acct-a', '--home', w.home, '--token-file', w.tokenFile,
    '--session-id', session, '--holder', 'lead-a', '--home-var', 'CLAUDE_CONFIG_DIR', '--memory-root', w.root, '--', process.execPath, '-e', runtime], { cwd: w.dir, env: { ...process.env, REPORT: report }, stdio: ['ignore', 'ignore', 'pipe'] });
  let said = '';
  child.stderr!.on('data', chunk => { said += String(chunk); });
  return { child, said: () => said };
}
const started = async (report: string) => { await poll(() => existsSync(report), 'the runtime to start'); return JSON.parse(await readFile(report, 'utf8')) as { pid: number; ppid: number; home: string }; };
const exited = (child: ReturnType<typeof spawn>) => child.exitCode !== null || child.signalCode !== null ? Promise.resolve() : once(child, 'exit').then(() => {});

test(`${proof} — a stopped session removes its copy, and a killed one's copy stays while its runtime lives and goes once it has ended`, { timeout: 120_000 }, async t => {
  const w = await world('borrowed-copies-killed');
  const live: ReturnType<typeof spawn>[] = [], sessionPids: number[] = [], runtimePids: number[] = [];
  // Every stray process goes, so a failure cannot keep the file's event loop alive to its timeout.
  t.after(async () => {
    for (const pid of sessionPids) { try { process.kill(pid, 'SIGKILL'); } catch {} }
    for (const pid of runtimePids) { try { process.kill(pid, 'SIGKILL'); } catch {} }
    for (const child of live) { try { child.kill('SIGKILL'); } catch {} }
  });
  try {
    const stopped = runner(w, join(w.dir, 'stopped.json'), 'stopped');
    live.push(stopped.child);
    const first = await started(join(w.dir, 'stopped.json'));
    assert.ok(first.home.startsWith(`${w.root}/mainworks-login-`), `the runtime reads a copy under the memory root: ${first.home}`);
    stopped.child.kill('SIGTERM');
    await exited(stopped.child);
    assert.deepEqual(w.copies(), [], `a stopped session removes its copy and marker: ${stopped.said()}`);

    const killed = runner(w, join(w.dir, 'killed.json'), 'killed');
    live.push(killed.child);
    const second = await started(join(w.dir, 'killed.json'));
    sessionPids.push(second.ppid);
    runtimePids.push(second.pid);
    // SIGKILL cannot be forwarded, so the session process itself — the copy's owner — is the one killed.
    process.kill(second.ppid, 'SIGKILL');
    await exited(killed.child);
    assert.ok(existsSync(second.home), 'a killed session leaves its copy');
    await poll(async () => (await recoverBorrowedLogins({ root: w.root })).some(entry => entry.path === second.home), 'the copy to be judged once the owner is gone');
    const whileRunning = await recoverBorrowedLogins({ root: w.root });
    assert.deepEqual(whileRunning.map(entry => [entry.path, entry.action, entry.reason]), [[second.home, 'kept', 'a live process still uses it']], 'its runtime still reads it');
    process.kill(second.pid, 'SIGKILL');
    await poll(async () => (await recoverBorrowedLogins({ root: w.root })).some(entry => entry.path === second.home && entry.action === 'removed'), 'the copy to be recovered');
    assert.deepEqual(w.copies(), [], 'the copy and its marker are gone');
    await w.homeIntact();
  } finally { await w.server.close(); }
});

test(`${proof} — recovery removes only ended Mainworks copies: concurrent active sessions, links, unmarked, uncheckable and unsynced copies stay`, { timeout: 120_000 }, async () => {
  const w = await world('borrowed-copies-recover');
  const orphan = async (name: string, marker: string | null) => {
    const path = join(w.root, name);
    await mkdir(join(path, 'projects', 'synthetic'), { recursive: true, mode: 0o700 });
    await writeFile(join(path, 'projects', 'synthetic', 'conversation.jsonl'), '{"type":"user"}\n');
    await writeFile(join(path, '.credentials.json'), synthetic, { mode: 0o600 });
    await mkdir(join(path, 'statsig'));
    await writeFile(join(path, 'statsig', 'cache'), 'synthetic cache');
    if (marker) await writeFile(`${path}.owner`, marker);
    return path;
  };
  let release!: () => void;
  const gate = new Promise<void>(resolve => { release = resolve; }), active: string[] = [];
  const session = (id: string) => withBorrowedLogin(w.client, request(w.home, id), async ({ memoryHome }) => { active.push(memoryHome); await gate; return existsSync(memoryHome); }, { memoryRoot: w.root, log: () => {} });
  const sessions = Promise.all([session('active-1'), session('active-2')]);
  try {
    await poll(() => active.length === 2, 'two concurrent sessions');
    const ended = await orphan('mainworks-login-Ended1', endedMarker(false));
    const unsynced = await orphan('mainworks-login-Convo1', endedMarker(true));
    const uncheckable = await orphan('mainworks-login-Other1', endedMarker(false, { pidNamespace: 'pid:[1]' }));
    const unmarked = await orphan('mainworks-login-Plain1', null);
    const elsewhere = await orphan(join('..', 'elsewhere'), null);
    const link = join(w.root, 'mainworks-login-Link01');
    await symlink(elsewhere, link);
    await writeFile(`${link}.owner`, endedMarker(false));
    const actionOf = (results: Awaited<ReturnType<typeof recoverBorrowedLogins>>, path: string) => results.find(entry => entry.path === path)?.action;
    const dry = await recoverBorrowedLogins({ root: w.root, dryRun: true });
    assert.deepEqual([ended, unsynced, uncheckable, unmarked, link, ...active].map(path => actionOf(dry, path)), ['would-remove', 'would-trim', 'kept', 'kept', 'kept', 'kept', 'kept'], JSON.stringify(dry));
    assert.ok(existsSync(join(ended, '.credentials.json')) && existsSync(join(unsynced, '.credentials.json')), 'a dry run changes nothing');
    const done = await recoverBorrowedLogins({ root: w.root });
    assert.deepEqual([ended, unsynced, uncheckable, unmarked, link, ...active].map(path => actionOf(done, path)), ['removed', 'trimmed', 'kept', 'kept', 'kept', 'kept', 'kept'], JSON.stringify(done));
    assert.equal(existsSync(ended) || existsSync(`${ended}.owner`), false, 'an ended copy goes with its marker');
    assert.ok(existsSync(join(unsynced, 'projects', 'synthetic', 'conversation.jsonl')), 'unsynced conversation files stay');
    assert.equal(existsSync(join(unsynced, '.credentials.json')) || existsSync(join(unsynced, 'statsig')), false, 'its login and cache files go');
    assert.ok(existsSync(join(elsewhere, '.credentials.json')) && existsSync(link), 'a link and what it points to are never touched');
    assert.ok(existsSync(join(uncheckable, '.credentials.json')) && existsSync(join(unmarked, '.credentials.json')), 'uncheckable and unmarked copies stay whole');
    assert.equal(actionOf(await recoverBorrowedLogins({ root: w.root }), unsynced), 'kept', 'a trimmed copy is kept quietly after');
    release();
    assert.deepEqual(await sessions, [true, true], 'both active sessions kept their copies to the end');
    assert.deepEqual(active.filter(path => existsSync(path)), [], 'and removed them when they ended');
    assert.equal(actionOf(await recoverBorrowedLogins({ root: w.root, unmarked: true }), unmarked), 'kept', 'an unmarked copy written in the last six hours stays');
    assert.equal(actionOf(await recoverBorrowedLogins({ root: w.root, unmarked: true, now: Date.now() + 7 * 3_600_000 }), unmarked), 'trimmed', 'an older one loses its login and cache files');
    assert.equal(actionOf(await recoverBorrowedLogins({ root: w.root, discardUnsynced: true }), unsynced), 'removed', 'discarding removes an unsynced copy');
    assert.deepEqual(w.copies().sort(), ['mainworks-login-Link01', 'mainworks-login-Link01.owner', 'mainworks-login-Other1', 'mainworks-login-Other1.owner', 'mainworks-login-Plain1'].sort());
    await w.homeIntact();
  } finally { release(); await sessions.catch(() => {}); await w.server.close(); }
});
