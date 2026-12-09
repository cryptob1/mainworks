import { test } from 'node:test';
import assert from 'node:assert/strict';
import { execFileSync } from 'node:child_process';
import { mkdir, readFile, writeFile } from 'node:fs/promises';
import { createServer } from 'node:http';
import { join } from 'node:path';
import { hostShimDigest, hostShimVerbs } from '../src/host-shim.js';
import { dispatchWork } from '../src/master/dispatch.js';
import { loadRefusal, loadWaitDetailOf, loadWaitPhrase } from '../src/remote-session.js';
import { temporaryDirectory } from './helpers/temp-dirs.js';
import { gitRepo } from './helpers/git-repo.js';
import { withEnv } from './helpers/env.js';
import { workFixture } from './helpers/work-fixture.js';
import { daemonActionFixture, loopConfig, loopConfigWithToken, loopEffects } from './helpers/loop-fixture.js';
import { useTestStore } from './helpers/test-store.js';
import { api as callApi } from './helpers/api.js';
import { encodeLoopCheckoutTrust, loopBuildersWaitHeader, loopPresenceHeader } from '../src/model/loop-presence.js';
import { latestLoadWait } from '../src/daemon/cycle-dispatch.js';
import { Launcher, runCycle } from '../src/daemon/cycle.js';
import { dispatchKey } from '../src/daemon/reconcile.js';
import { emptyDaemonState, writeDaemonState } from '../src/daemon/state.js';
import { masterStatusReport } from '../src/cli/master-status.js';

// GY-5434: on 12-08 lead status said '(agy runs on Lead only)' for both build machines while the real cause was the
// login home refusing every Claude login (in use on vishrog outside a lease), so the Lead chased the wrong fix. When a
// dispatch ends in a load wait, the Builders line now lists each account's own refusal, the ones the dispatch already
// collected — the registry's skipped reasons, the login home's 409s and the Lead-only runtime — grouped by reason, each
// account once, in one attention entry of at most 300 characters. Runs the real dispatchWork with a stub ssh answering
// each build machine's probe and a stub login home answering 409 as the real one does for a live session outside the
// lease; the Lead's own reading is the one the loop passes in. No new probe: the ssh log shows probes only. The loop's
// poll then carries the wait's refusals to /api/status over a live control plane, for the Overview.

const proof = 'unit:builders-line-names-login-lending-refusals';
const busy = 'gy-compute@busy-host', idle = 'gy-compute@idle-host', lead = 'vishrog';
const added = '2026-12-01T00:00:00.000Z';
const probeLines = (cores: number, load: number, launchChecks = ['launch-check claude pass']) => [`shim ${hostShimDigest}`, `verbs ${hostShimVerbs.join(' ')}`, 'user 1001 gy-compute', `cores ${cores}`, `load ${load.toFixed(2)}`, 'temp-median 50', 'cpu 100 0 100 800 0 0 0 0 0 0', 'runs 0', ...launchChecks].join('\n');
const inUse = (account: string) => `${account} has a live session outside the lease on ${lead} (pid 4242); its login is not lent to another host until that session ends`;
const exhausted = "quota is exhausted until 2030-01-01T05:00:00.000Z (You've hit your usage limit)";

async function fixture(claude: string[], registrySkipped: { account: string; reason: string }[] = [], hosts: { launchChecks?: string[]; lent?: string[] } = {}) {
  const root = await temporaryDirectory('builders-line-refusals');
  const machine = join(root, 'config', 'graphyard', 'machine'), file = join(machine, 'hosts.json');
  await mkdir(machine, { recursive: true });
  await writeFile(file, JSON.stringify([busy, idle].map(target => ({ target, sessions: 3, addedAt: added }))));
  const bin = join(root, 'bin'), log = join(root, 'ssh.log'), loads = join(root, 'loads');
  await mkdir(bin, { recursive: true }); await mkdir(loads, { recursive: true });
  for (const target of [busy, idle]) await writeFile(join(loads, target), probeLines(8, 1, hosts.launchChecks));
  await writeFile(join(bin, 'ssh'), `#!/bin/sh
echo "$*" >> ${JSON.stringify(log)}
for arg; do case "$arg" in gy-compute@*) target="$arg";; esac; done
[ -f ${JSON.stringify(loads)}/"$target" ] && cat ${JSON.stringify(loads)}/"$target" && exit 0
exit 1
`, { mode: 0o755 });
  await writeFile(join(bin, 'claude'), '#!/bin/sh\nexit 0\n', { mode: 0o755 });
  await writeFile(join(bin, 'agy'), '#!/bin/sh\nexit 0\n', { mode: 0o755 });
  // The login home, as the real service answers a build machine's ask for an account a session reads outside the lease.
  const refused = new Set(claude.filter(name => !hosts.lent?.includes(name)));
  const loginHome = createServer((request, response) => {
    let body = '';
    request.on('data', chunk => { body += chunk; });
    request.on('end', () => {
      const account = String(JSON.parse(body || '{}').account ?? '');
      response.writeHead(refused.has(account) ? 409 : 200, { 'content-type': 'application/json' });
      response.end(JSON.stringify(refused.has(account) ? { error: inUse(account) } : { ok: true }));
    });
  });
  await new Promise<void>(resolve => loginHome.listen(0, '127.0.0.1', resolve));
  const port = (loginHome.address() as { port: number }).port;
  const tokenFile = join(root, 'login-home.token');
  await writeFile(tokenFile, `${'k'.repeat(64)}\n`, { mode: 0o600 });
  const homes: Record<string, string> = {};
  for (const name of [...claude, ...registrySkipped.map(entry => entry.account)]) {
    homes[name] = join(root, `${name}-home`);
    await mkdir(homes[name], { recursive: true });
    await writeFile(join(homes[name], '.credentials.json'), JSON.stringify({ claudeAiOauth: { accessToken: 'tok' } }), { mode: 0o600 });
  }
  const repo = await gitRepo({ root: join(root, 'repo'), files: { 'README.md': '# repo\n' } });
  const base = execFileSync('git', ['-C', repo.root, 'rev-parse', 'HEAD'], { encoding: 'utf8' }).trim();
  const workerToken = join(root, 'worker.token'), cli = join(root, 'graphyard.mjs');
  await writeFile(workerToken, `${'a'.repeat(40)}\n`, { mode: 0o600 });
  await writeFile(cli, '#!/usr/bin/env node\n', { mode: 0o755 });
  const path = `${bin}:${process.env.PATH}`;
  const profile = { name: 'worker-claude', mode: 'launch' as const, agentName: 'worker-claude', principal: 'worker-claude', credentialFile: workerToken, kind: 'claude' as const, args: ['claude', '-p', '{prompt}'], environment: { PATH: path } };
  await mkdir(join(repo.root, '.graphyard'), { recursive: true });
  await writeFile(join(repo.root, '.graphyard', 'master.json'), JSON.stringify({ version: 1, url: 'http://127.0.0.1:1', hostId: lead, masterAgentName: 'lead', repository: 'owner/project', baseBranch: 'main',
    credentialFile: workerToken, cliPath: cli, workers: [profile], reviewers: [], producers: [], run: { intervalSeconds: 20, producerTimeoutMinutes: 120 }, loginHome: { url: `http://127.0.0.1:${port}`, tokenFile } }), { mode: 0o600 });
  const model = { name: 'opus', id: 'claude-opus', tier: 'strong' as const };
  const quota = { loggedIn: true, state: 'available' as const, usage: [], resetsAt: null, reason: null, since: added }, smoke = { result: 'pass' as const, reason: null };
  const runtimes = [
    { name: 'claude', launch: { kind: 'claude', command: join(bin, 'claude'), args: ['-p', '{prompt}'], headlessArgs: ['-p', '{request}'], homeVariable: 'CLAUDE_CONFIG_DIR', environment: { PATH: path } } },
    { name: 'agy', launch: { kind: 'agy', command: join(bin, 'agy'), args: ['--dangerously-skip-permissions'], headlessArgs: ['--print', '{request}'], environment: { PATH: path } } },
  ];
  const accounts: { name: string; runtime: string; model: string; enabled: boolean; credential: { host: string; home: string | null }; quota: typeof quota; smoke: typeof smoke }[] = [...claude, ...registrySkipped.map(entry => entry.account)].map(name => ({ name, runtime: 'claude', model: 'opus', enabled: true, credential: { host: lead, home: homes[name]! }, quota, smoke }));
  accounts.push({ name: 'agy-a', runtime: 'agy', model: 'opus', enabled: true, credential: { host: lead, home: null }, quota, smoke });
  const asked: string[] = [];
  const probe = { cacheMs: 0, registry: {
    document: async () => ({ version: 1, revision: 1, runtimes, accounts, models: [model], sessions: [], roles: [{ name: 'worker', accounts: accounts.map(entry => entry.name), runtimes: ['claude', 'agy'] }] }),
    select: async (request: { exclude?: string[] }) => {
      const name = [...claude, 'agy-a'].find(name => !request.exclude?.includes(name));
      const skipped = registrySkipped.map(entry => ({ account: entry.account, reason: `${entry.account} ${entry.reason}` }));
      if (!name) return { selected: false, account: null, runtime: null, model: null, session: null, reason: 'No healthy agent account for the worker role', skipped, revision: 1 };
      asked.push(name);
      // The registry's choice as the control plane answers it: the account on this host, whose login the login home (master.json) lends.
      return { selected: true, account: accounts.find(entry => entry.name === name)!, runtime: runtimes.find(entry => entry.name === accounts.find(entry => entry.name === name)!.runtime), model, session: { id: `sess-${name}`, role: 'worker', account: name, host: lead, startedAt: added }, reason: `selected ${name}`, skipped, revision: 1 };
    },
    end: async () => {},
  } as any };

  /** One launch through dispatchWork, with the Lead machine's load as the loop passes it; `session` stands in for the runtime only where a session would start. */
  async function launch(load: { load: number; cores: number }, options: { session?: boolean } = {}) {
    const work = workFixture({ id: 'w-gy-5434', key: 'GY-5434', title: 'Name each refusal', stage: 'build', criteria: [{ id: 'AC-1', text: 'names each refusal', proofs: [] }] });
    let claims = 0, launched: string[] | null = null;
    const error = await withEnv({ MAINWORKS_CLUSTER_HOME: machine, PATH: path }, () => dispatchWork(repo.root, work, profile as any, {
      probe, allWork: [work], observedAt: new Date().toISOString(), verificationMaps: async () => [], startupMs: 0,
      leadLoad: () => ({ host: lead, ...load }),
      prepare: async () => { claims++; return { epoch: 1, path: repo.root, branch: 'graphyard/gy-5434-1', base }; },
      release: async () => { assert.fail('no claim is made before a refusal, so none is released'); },
      // As the loop's own dispatch: no stand-in, so the login home's answer is final before any claim.
      ...(options.session ? { headless: async (_command: string, args: string[]) => { launched = args; return 'done'; } } : {}),
    })).then(() => null, (error: unknown) => error);
    const args: string[] = launched ?? [];
    const at = args.indexOf('session');
    return { error, claims, launched: launched !== null, host: at > 0 && args[at - 1] === 'host' ? args[at + 1] : launched ? lead : null };
  }
  const sshCalls = async () => (await readFile(log, 'utf8').catch(() => '')).trim().split('\n').filter(Boolean);
  return { launch, asked, sshCalls, lendAgain: () => refused.clear(), close: () => new Promise<void>(resolve => loginHome.close(() => resolve())) };
}

/** The loop's own record of the dispatch, then lead status over it: the Builders line, the item's waiting line and every attention entry. */
async function throughLoop(error: unknown) {
  const at = Date.parse('2030-01-01T12:00:00Z');
  const { directory, credentialFile } = await loopConfigWithToken('builders-line-refusals-loop');
  const credential = join(directory, 'worker.token');
  await writeFile(credential, 'worker-token-'.padEnd(40, 'x'), { mode: 0o600 });
  const master = loopConfig({ credentialFile, workers: [{ name: 'worker-1', principal: 'worker-1-principal', agentName: 'agent-worker-1', mode: 'launch', kind: 'codex', credentialFile: credential, agentArgs: [], approvals: 'auto', environment: {} }] });
  const item = workFixture({ key: 'GY-1', title: 'Item', createdAt: new Date(at - 3_600_000).toISOString(), updatedAt: new Date(at).toISOString(), stageEnteredAt: new Date(at - 2 * 3_600_000 - 35 * 60_000).toISOString() });
  const effects = loopEffects({ credentials: async list => Object.fromEntries(list.map(entry => [entry.name, { available: true, reason: null }])), snapshot: async () => ({ work: [item], now: new Date(at).toISOString() }), dispatch: async () => { throw error; } });
  const state = emptyDaemonState(master), launcher = new Launcher();
  await runCycle(master, state, effects, () => at, launcher); await launcher.idle();
  const action = state.actions[dispatchKey(item)];
  await writeDaemonState(master, state);
  const status = await masterStatusReport((await gitRepo({ root: await temporaryDirectory('builders-line-refusals-root'), files: { 'README.md': '# repo\n' } })).root, master, async () => ({ work: [item], now: new Date(at).toISOString() }), async () => { throw new Error('no git in the fixture'); });
  const builders = (status.attention as { subject: string; text: string; next: string }[]).filter(entry => entry.subject === 'Builders');
  return { action, builders, line: builders[0], row: (status.items as { key: string; waiting?: string }[]).find(entry => entry.key === 'GY-1') };
}

test(`${proof} — the Lead over its cores, both build machines with room, every Claude login in use on the Lead and a Lead-only account tried last: the Builders line names each account's refusal`, async () => {
  const yard = await fixture(['claude-a', 'claude-b'], [{ account: 'claude-c', reason: exhausted }]);
  try {
    const run = await yard.launch({ load: 24, cores: 24 });
    const wait = loadRefusal(run.error);
    assert.ok(wait, `the refusal is a load wait the loop retries next cycle: ${String(run.error)}`);
    assert.deepEqual(yard.asked, ['claude-a', 'claude-b', 'agy-a'], 'each account is tried in turn: the Claude accounts on a build machine, the Lead-only one last');
    assert.equal(run.claims, 0, 'no account reaches the claim: the skip costs the item nothing');
    assert.equal(run.launched, false, 'no session starts');
    const calls = await yard.sshCalls();
    assert.ok(calls.length > 0 && calls.every(call => call.endsWith(' probe')), `the build machines are only probed, never asked anything new: ${calls.join(' | ')}`);

    // AC-1: the Claude accounts' real refusal leads, the registry's skip and the Lead-only account follow, each once.
    const refusals = `claude-a, claude-b: login in use on ${lead}, not lent to build machines; claude-c: exhausted until 2030-01-01T05:00:00.000Z (You've hit your usage limit); agy-a (agy runs on Lead only)`;
    assert.equal(wait, `${refusals}; ${lead} load 24 on 24 cores`, 'the wait lists every account\'s refusal before the Lead\'s own load');
    assert.doesNotMatch(wait, /gy-compute@/, 'a Lead-only runtime names the account once, not each build machine it cannot run on');

    const { action, builders, line, row } = await throughLoop(run.error);
    assert.equal(action?.state, 'waiting', action?.detail);
    assert.equal(action.detail, `Dispatch of GY-1 waits for machine load headroom, retried next cycle: ${wait}`);
    const text = `No machine has load headroom for a new Builder: ${wait}`;
    assert.equal(line?.text, text, 'the Builders attention line carries every refusal');
    assert.equal(row?.waiting, `waits for machine load headroom, retried next cycle: ${wait}`, 'the item\'s own line carries the same refusals');

    // AC-2: one entry, at most 300 characters, each account named once.
    assert.equal(builders.length, 1);
    assert.ok(text.length <= 300, `the line stays within 300 characters: ${text.length}`);
    for (const account of ['claude-a', 'claude-b', 'claude-c', 'agy-a']) assert.equal(text.split(account).length - 1, 1, `${account} is named once: ${text}`);

    // Inverse: once the Lead has room, the Lead-only account starts there and the wait ends.
    const under = await yard.launch({ load: 23.5, cores: 24 }, { session: true });
    assert.equal(under.error, null, String(under.error));
    assert.equal(under.host, lead, 'the Lead under its core count takes the Lead-only Builder');
    assert.equal(under.claims, 1);
    // The logins lent again, the Claude accounts are still passed over for a build machine while their 409 is
    // remembered (GY-5462), so the line keeps naming why until it ages out.
    yard.lendAgain();
    const remembered = await yard.launch({ load: 24, cores: 24 });
    assert.equal(loadRefusal(remembered.error), wait, String(remembered.error));
  } finally { await yard.close(); }
});

test(`${proof} — many distinct refusals stay one entry of at most 300 characters, cut at a refusal boundary with no account twice`, async () => {
  const yard = await fixture(['claude-a', 'claude-b'], [
    { account: 'claude-c', reason: exhausted },
    { account: 'claude-d', reason: 'is at its session limit (2 of 2 live)' },
    { account: 'claude-e', reason: 'is not logged in: Not logged in · Please run /login; checked again within 30 minutes' },
    { account: 'claude-f', reason: 'is placed on build-9; this executor is vishrog' },
    { account: 'claude-g', reason: 'failed its smoke test: the model answered 429; it is tested again after 30 minutes' },
  ]);
  try {
    const run = await yard.launch({ load: 24, cores: 24 });
    const wait = loadRefusal(run.error);
    const uncapped = `claude-a, claude-b: login in use on ${lead}, not lent to build machines; claude-c: exhausted until 2030-01-01T05:00:00.000Z (You've hit your usage limit); claude-d: at its session limit (2 of 2 live); claude-e: not logged in: Not logged in · Please run /login; checked again within 30 minutes; claude-f: placed on build-9; this executor is vishrog; claude-g: failed its smoke test: the model answered 429; it is tested again after 30 minutes; agy-a (agy runs on Lead only); ${lead} load 24 on 24 cores`;
    assert.ok(uncapped.length > 250, `the refusals alone run past the bound: ${uncapped.length}`);
    const { builders, line } = await throughLoop(run.error);
    assert.equal(builders.length, 1);
    assert.equal(line.text, `No machine has load headroom for a new Builder: ${wait}`);
    assert.ok(line.text.length <= 300, `${line.text.length}: ${line.text}`);
    assert.ok(wait!.endsWith('…') && uncapped.startsWith(`${wait!.slice(0, -1)}; `), `the line keeps whole refusals in the dispatch's order until the bound, then an ellipsis: ${wait}`);
    assert.equal(wait, `claude-a, claude-b: login in use on ${lead}, not lent to build machines; claude-c: exhausted until 2030-01-01T05:00:00.000Z (You've hit your usage limit); claude-d: at its session limit (2 of 2 live)…`);
    for (const account of ['claude-a', 'claude-b', 'claude-c', 'claude-d']) assert.equal(line.text.split(account).length - 1, 1, `${account} is named once: ${line.text}`);
    for (const account of ['claude-e', 'claude-f', 'claude-g', 'agy-a']) assert.equal(line.text.includes(account), false, `${account} is cut whole, never named in half: ${line.text}`);
  } finally { await yard.close(); }
});

test(`${proof} — a Claude runtime refused on load alone, after the login home passed an earlier account over, names that account with it`, async () => {
  // claude-b is unready on both build machines, so the Claude runtime itself ends in a load wait; claude-a's 409 was collected before it.
  const yard = await fixture(['claude-a', 'claude-b'], [], { launchChecks: ['launch-check claude-a pass', 'launch-check claude-b fail its home is not writable'], lent: ['claude-b'] });
  try {
    const run = await yard.launch({ load: 24, cores: 24 });
    assert.equal(run.claims, 0, 'no account reaches the claim');
    assert.equal(loadRefusal(run.error), `claude-a: login in use on ${lead}, not lent to build machines; ${busy} unready (claude-b); ${idle} unready (claude-b); ${lead} load 24 on 24 cores`, String(run.error));
    const { line } = await throughLoop(run.error);
    assert.equal(line?.text, `No machine has load headroom for a new Builder: ${loadRefusal(run.error)}`);
  } finally { await yard.close(); }
});

// A live control plane, as the loop's coordination poll and the owner's status read reach it.
let planeUrl = '';
useTestStore('builders-line-refusals', { credentials: [{ id: 'admin-1', role: 'admin', token: 'admin-1-token' }, { id: 'loop', role: 'coordinator', token: 'loop-token' }] }, ctx => { planeUrl = ctx.url; });

test(`${proof} — the loop's poll carries the newest load wait to /api/status for the Overview, and it clears once no launch waits`, async () => {
  const detail = `claude-a, claude-b: login in use on ${lead}, not lent to build machines; agy-a (agy runs on Lead only); ${lead} load 24 on 24 cores`;
  // The loop's own records: the newest dispatch waiting for load headroom is the one its poll names, never a slot wait or a newer failure.
  const actions = {
    older: daemonActionFixture({ kind: 'dispatch', work: 'GY-7', state: 'waiting', detail: `Dispatch of GY-7 ${loadWaitPhrase}: busy load 8 on 8 cores; ${lead} load 24 on 24 cores`, at: '2030-01-01T11:00:00.000Z' }),
    newer: daemonActionFixture({ kind: 'dispatch', work: 'GY-1', state: 'waiting', detail: `Dispatch of GY-1 ${loadWaitPhrase}: ${detail}`, at: '2030-01-01T12:00:00.000Z' }),
    slot: daemonActionFixture({ kind: 'dispatch', work: 'GY-2', state: 'waiting', detail: 'Dispatch of GY-2 waits for a worker slot (claude-c at its session limit), retried on the first cycle one frees: claude-c is at its session limit (2 of 2 live)', at: '2030-01-01T13:00:00.000Z' }),
    failed: daemonActionFixture({ kind: 'dispatch', work: 'GY-3', state: 'failed', detail: `Dispatch of GY-3 ${loadWaitPhrase}: ${lead} load 24 on 24 cores`, at: '2030-01-01T14:00:00.000Z' }),
  };
  assert.equal(loadWaitDetailOf(latestLoadWait(actions)!.detail), detail);
  assert.equal(latestLoadWait({ slot: actions.slot, failed: actions.failed }), undefined, 'a slot wait or a failed launch is no Builders line');
  // The loop's poll, with the header loop.ts sends, then the owner's status read.
  const poll = async (buildersWait: string) => {
    const response = await fetch(`${planeUrl}/api/work-snapshot?view=coordination`, { headers: { Authorization: 'Bearer loop-token', [loopPresenceHeader]: '20', [loopBuildersWaitHeader]: buildersWait } });
    assert.equal(response.status, 200, `the loop's poll answered ${response.status}`);
  };
  await poll(encodeLoopCheckoutTrust(detail));
  assert.equal((await callApi(planeUrl, 'admin-1-token', 'status')).body.buildersWait, detail, '/api/status serves the Builders line\'s refusals from the loop\'s poll');
  await poll('off');
  assert.equal((await callApi(planeUrl, 'admin-1-token', 'status')).body.buildersWait, null, 'once no launch waits, the Overview has no Builders wait to show');
});
