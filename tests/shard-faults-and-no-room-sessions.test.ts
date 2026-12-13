import { after, before, test } from 'node:test';
import assert from 'node:assert/strict';
import { existsSync } from 'node:fs';
import { createHash } from 'node:crypto';
import { appendFile, mkdir, readdir, readFile, rm, writeFile } from 'node:fs/promises';
import { join } from 'node:path';
import { defaultChildRun } from '../src/child-runner.js';
import { hostBench, sessionCooldown, type HostRecord } from '../src/hosts.js';
import { hostShimDigest, hostShimVerbs } from '../src/host-shim.js';
import { noRoomEnding, noRoomExit, noRoomReason } from '../src/model/capacity.js';
import { remoteShardSession } from '../src/merge-writer/remote-shards.js';
import { loadRefusal, loadWaitDetailOf, loadWaitPhrase, remoteFallbackExit, remoteSessionHost, runRemoteSession } from '../src/remote-session.js';
import { assertDispatchable, dispatchWork, HeadlessWorkerExit, remoteLaunchFaultOf } from '../src/master/dispatch.js';
import { readAccountStartFailures } from '../src/master/launch-faults.js';
import { dispatchedFile } from '../src/master/dispatch-reservation.js';
import { workerRunsDirectory, type HeadlessExec } from '../src/headless-session.js';
import { loadMasterConfig } from '../src/master/config.js';
import { clearRuns } from '../src/runner/registry.js';
import { supervise } from '../src/session-watch.js';
import { earlyExitKey } from '../src/daemon/repeated-failure.js';
import { latestLoadWait } from '../src/daemon/cycle-dispatch.js';
import { runCycle, type Cycle } from '../src/daemon/cycle.js';
import { emptyDaemonState, writeDaemonState } from '../src/daemon/state.js';
import type { Work } from '../src/model.js';
import { workerLaunchHealth } from '../src/daemon/worker-launch-health.js';
import { daemonEffects } from '../src/daemon/effects-production.js';
import { temporaryDirectory } from './helpers/temp-dirs.js';
import { gitRepo } from './helpers/git-repo.js';
import { withEnv } from './helpers/env.js';
import { headlessWorkers, type HeadlessWorkers } from './helpers/headless-workers.js';
import { loopEffects, loopState } from './helpers/loop-fixture.js';
import { dispatchWorkItem, dispatchWorkerProfile, setupDispatchMaster } from './helpers/dispatch-fixture.js';
import { registryFixture } from './helpers/registry-fixture.js';
import { builderFixture } from './helpers/builder-fixture.js';
import { workFixture } from './helpers/work-fixture.js';
import { stallAlarm } from '../src/daemon/stall-alarm.js';
import { dashboardWork } from '../src/store/dashboard-snapshot.js';
import { coordinationWork } from '../src/server/work-view.js';
import { liveSessions } from '../src/model/registry-sessions.js';
import { masterStatusReport } from '../src/cli/master-status.js';

// GY-5833: a build machine's Builder sessions are paused only when a session's own launch on it fails. A test shard
// that goes silent or whose connection closes says nothing about whether a session can run there. And an attempt that
// cannot start because its machine has no room while the Lead machine is full goes back to the queue as no attempt:
// the real launcher, the real `watch` supervisor and the real `host session` against build machines standing in over ssh.
const proof = 'integration:shard-faults-and-no-room-sessions';
const image = 'mainworks-trial:gy-5833';
const tsx = import.meta.resolve('tsx');
const pauseReason = 'shard 2 silent for 3.0 min with no CPU use or output';

/** Build machines standing in over ssh: the helper's verbs, each answered as the machine's `mode` file says; `root/NAME` is one machine. */
async function machines(root: string, bin: string, names: readonly string[]) {
  await mkdir(bin, { recursive: true });
  await mkdir(root, { recursive: true });
  await writeFile(join(bin, 'ssh'), `#!/bin/sh
for arg; do case "$arg" in -fNM|-O|-G) exit 0;; esac; done
while [ "$#" -gt 0 ] && [ "\${1#*@}" = "$1" ]; do shift; done
target="$1"; shift
set -- $1; verb="$1"
D=${JSON.stringify(root)}/\${target#*@}
echo "$verb" >> "$D/calls"
mode=$(cat "$D/mode" 2>/dev/null)
case "$verb" in
  probe)
    if [ -e "$D/pause-on-probe" ]; then rm -f "$D/pause-on-probe"; node --import ${JSON.stringify(tsx)} "$D/../pause.ts" "$target" "$D/../hosts.json"; fi
    if [ -e "$D/probe-down" ]; then echo "ssh: connect to host $target port 22: Connection refused" >&2; exit 255; fi
    printf 'shim ${hostShimDigest}\\nverbs ${hostShimVerbs.join(' ')}\\nuser 1001 gy-compute\\ncores 32\\nload 1.00\\ntemp-median 50\\ncpu 100 0 100 800 0 0 0 0 0 0\\nruns 0\\nlaunch-check claude pass\\n'
    ;;
  prepare-run)
    if [ "$mode" = prepare-closed ]; then echo "Connection to $target closed by remote host." >&2; exit 255; fi
    if [ "$mode" = old-helper ]; then echo "mainworks-host-shim refuses: unknown verb prepare-run" >&2; exit 1; fi
    if [ "$mode" = image-closed ]; then echo "need-image"; exit 0; fi
    echo "run trial-1" ;;
  receive-image)
    cat >/dev/null
    echo "Connection to $target closed during image transfer." >&2
    exit 255 ;;
  run-session)
    IFS= read -r request
    IFS= read -r handover
    case "$mode" in
      no-slot) echo "mainworks-host-shim: no session slot is free on this host" >&2; exit 75 ;;
      boot-fails) echo "helper Docker launch failed" >&2; exit 42 ;;
    esac
    printf '\\036mainworks-started {}\\n' >&2
    echo "a builder at work on $target"
    exit 0 ;;
  run-shard)
    case "$mode" in
      silent) exec sleep 60 ;;
      closed) echo "Connection to $target closed by remote host." >&2; exit 255 ;;
    esac
    echo "shard done"
    exit 0 ;;
esac
exit 0
`, { mode: 0o755 });
  await writeFile(join(bin, 'docker'), `#!/bin/sh\ncase "$1 $2" in "image inspect") echo "sha256:${'ab12cd34'.repeat(8)}"; exit 0;; esac\nexit 0\n`, { mode: 0o755 });
  await writeFile(join(root, 'pause.ts'), `import { coolSessionHost } from ${JSON.stringify(new URL('../src/hosts.ts', import.meta.url).href)};
await coolSessionHost(process.argv[2]!, ${JSON.stringify(pauseReason)}, process.argv[3]);
`);
  const file = join(root, 'hosts.json');
  const records: HostRecord[] = names.map(name => ({ target: `gy-compute@${name}`, sessions: 2, addedAt: '2026-12-01T00:00:00.000Z' }));
  await writeFile(file, JSON.stringify(records));
  for (const name of names) await mkdir(join(root, name), { recursive: true });
  const at = (name: string, file: string) => join(root, name, file);
  const calls = async (name: string) => existsSync(at(name, 'calls')) ? (await readFile(at(name, 'calls'), 'utf8')).split('\n').filter(Boolean) : [];
  return {
    file, bin,
    target: (name: string) => `gy-compute@${name}`,
    mode: (name: string, mode: string) => writeFile(at(name, 'mode'), mode),
    flag: async (name: string, flag: string, present: boolean) => present ? writeFile(at(name, flag), '') : rm(at(name, flag), { force: true }),
    /** Takes every machine's bench and pause away, as 30 minutes would. */
    clear: () => Promise.all(names.flatMap(name => ['host-bench', 'session-cooldown'].map(prefix => rm(join(root, `${prefix}-${createHash('sha256').update(`gy-compute@${name}`).digest('hex')}.json`), { force: true })))),
    calls,
    /** The machine's calls from `from` on that launched a session. */
    sessionsSince: async (name: string, from: number) => (await calls(name)).slice(from).filter(call => call.startsWith('run-session')),
  };
}

type Machines = Awaited<ReturnType<typeof machines>>;
const sink = () => { let text = ''; const stream = { write: (chunk: string) => { text += chunk; return true; } } as unknown as NodeJS.WritableStream; return { stream, text: () => text }; };
const lastLine = (text: string) => text.trimEnd().split('\n').at(-1) ?? '';

/** One Builder session sent to the machine; `room` is whether the Lead machine has room for it. */
async function sessionTest() {
  // The SSH stand-in must be executable even when the sandbox mounts /tmp noexec.
  const scratch = join(process.cwd(), '.mainworks');
  await mkdir(scratch, { recursive: true });
  const root = await temporaryDirectory('gy-5833-sessions', scratch);
  const hosts = await machines(root, join(root, 'bin'), ['omarchypc']);
  const target = hosts.target('omarchypc'), file = hosts.file;
  const { root: repo, head } = await gitRepo({ root: join(root, 'repo'), files: { 'README.md': '# repo\n' } });
  const attempt = (room: boolean) => withEnv({ PATH: `${hosts.bin}:${process.env.PATH}`, MAINWORKS_CLUSTER_HOME: root }, async () => {
    const out = sink(), localRan = join(root, 'local-ran');
    await rm(localRan, { force: true });
    const code = await runRemoteSession({ target, hostsFile: file, worktree: repo, cli: join(root, 'cli.mjs'), image, env: {}, leadRoom: () => room,
      argv: [process.execPath, '-e', 'process.exit(7)'], localArgv: [process.execPath, '-e', `require('node:fs').writeFileSync(${JSON.stringify(localRan)}, 'local'); process.exit(0)`],
      output: out.stream, errors: out.stream });
    return { code, printed: out.text(), last: lastLine(out.text()), local: existsSync(localRan) };
  });
  /** One real trial shard on the machine, watched for silence as a trial watches it. */
  const shard = async (mode: string, probeDown: boolean) => {
    await hosts.mode('omarchypc', mode);
    await hosts.flag('omarchypc', 'probe-down', probeDown);
    const session = remoteShardSession({ root: repo, sha: head, image, run: defaultChildRun, deadline: Date.now() + 60_000, hostsFile: file, silenceMs: 400, silencePollMs: 100 });
    const ended = await withEnv({ PATH: `${hosts.bin}:${process.env.PATH}` }, () => session.run(target, 0, ['tests/a.test.ts'], () => ['sh', '-c', 'exec sleep 60'], 2).then(() => null, (error: Error) => error.message));
    await session.close();
    await hosts.flag('omarchypc', 'probe-down', false);
    await hosts.mode('omarchypc', 'ok');
    return ended;
  };

  test(`${proof} — AC-1: a test shard that goes silent while the machine's probe fails benches it for shards only; its Builder sessions are not paused and the next Builder attempt starts there`, { timeout: 60_000 }, async () => {
    await hosts.clear();
    // GY-4198, GY-5238: a silent shard whose host cannot be probed benches the host for trial shards.
    assert.match((await shard('silent', true)) ?? '', /dropped a shard: shard 1 silent for .* with no CPU use or output/);
    assert.match((await hostBench(target, file))?.reason ?? '', /shard 1 silent for/, 'the trial benched the machine for shards');
    const run = await attempt(true);
    assert.equal(run.code, 0, run.printed);
    assert.equal(run.local, false, `the Builder attempt ran on the machine: ${run.printed}`);
    assert.match(run.printed, /a builder at work on gy-compute@omarchypc/);
    assert.equal(await sessionCooldown(target, file), null, 'a silent test shard does not pause the machine\'s Builder sessions');
    assert.equal((await hosts.calls('omarchypc')).at(-1), 'clean', 'the session that ran there was closed');
  });

  test(`${proof} — AC-1: a test shard whose connection closes, and a session whose own preparation connection closes, pause nothing; the next Builder attempt starts there, while an old helper still pauses it`, { timeout: 60_000 }, async () => {
    await hosts.clear();
    assert.match((await shard('closed', false)) ?? '', /dropped a shard: Connection to gy-compute@omarchypc closed by remote host/);
    assert.equal(await hostBench(target, file), null, 'a dropped connection benches nothing');
    assert.equal(await sessionCooldown(target, file), null, 'a test shard\'s closed connection pauses no Builder session');
    await hosts.mode('omarchypc', 'prepare-closed');
    const fell = await attempt(true);
    assert.equal(fell.code, 0, fell.printed);
    assert.ok(fell.local && fell.printed.includes('gy-compute@omarchypc could not be prepared for this session: host gy-compute@omarchypc dropped a shard: Connection to gy-compute@omarchypc closed by remote host. Starting this attempt on this machine.'), `that attempt starts here: ${fell.printed}`);
    assert.equal(await sessionCooldown(target, file), null, 'a closed connection on the way to one session does not pause the machine\'s Builder sessions');
    await hosts.mode('omarchypc', 'ok');
    const next = await attempt(true);
    assert.equal(next.code, 0, next.printed);
    assert.equal(next.local, false, `the next Builder attempt starts on the machine: ${next.printed}`);
    // The inverse: an old helper is a real launch failure, so the machine's sessions are still paused for it.
    await hosts.mode('omarchypc', 'old-helper');
    const refused = await attempt(true);
    assert.ok(refused.local && refused.printed.includes('Sessions paused on gy-compute@omarchypc: gy-compute@omarchypc could not be prepared for this session: host gy-compute@omarchypc dropped a shard: mainworks-host-shim refuses: unknown verb prepare-run. Starting this attempt on this machine.'), refused.printed);
    assert.match((await sessionCooldown(target, file))?.reason ?? '', /unknown verb prepare-run/, 'a machine whose helper cannot prepare a session is paused for sessions');
    await hosts.clear();
  });

  test(`${proof} — AC-2: a machine with no free session slot ends the attempt as not started when the Lead machine is full, and pauses nothing`, { timeout: 60_000 }, async () => {
    await hosts.clear();
    await hosts.mode('omarchypc', 'no-slot');
    const full = await attempt(false);
    assert.equal(full.code, remoteFallbackExit);
    assert.equal(full.local, false, 'nothing ran on the Lead machine');
    assert.equal(noRoomReason(full.last), 'gy-compute@omarchypc has no free session slot', full.printed);
    assert.equal(await sessionCooldown(target, file), null, 'a full machine is not paused');
    const room = await attempt(true);
    assert.equal(room.code, 0, room.printed);
    assert.ok(room.local && room.printed.includes('gy-compute@omarchypc has no free session slot. Starting this attempt on this machine.'), `with room on the Lead machine the attempt starts here: ${room.printed}`);
  });
  test(`${proof} — AC-1: a session whose own launch fails on the machine still pauses its Builder sessions there`, { timeout: 60_000 }, async () => {
    await hosts.clear();
    await hosts.mode('omarchypc', 'boot-fails');
    const run = await attempt(true);
    assert.equal(run.code, 0, run.printed);
    assert.ok(run.local && run.printed.includes('Sessions paused on gy-compute@omarchypc: helper Docker launch failed. Starting this attempt on this machine.'), run.printed);
    const pause = await sessionCooldown(target, file);
    assert.match(pause?.reason ?? '', /helper Docker launch failed/);
    // GY-5875: only the helper's own no-slot refusal is capacity; a fault is hidden by no other text that mentions a slot, nor by a line that merely carries the refusal after other words.
    assert.equal(remoteLaunchFaultOf(run.printed)?.step, 'container-boot', 'a container that fails to start is still a fault of the machine');
    assert.equal(remoteLaunchFaultOf(`${run.printed}\nno free slot in the session pool`)?.step, 'container-boot');
    assert.equal(remoteLaunchFaultOf(`mainworks relay: mainworks-host-shim: no session slot is free on this host\n${run.printed}`)?.step, 'container-boot');
    await hosts.mode('omarchypc', 'ok');
    // The pause stands: the next Builder attempt sent there is not started while the Lead machine is full, and says why.
    const paused = await attempt(false);
    assert.equal(paused.code, remoteFallbackExit);
    assert.equal(paused.local, false, 'nothing ran on the Lead machine');
    assert.equal(noRoomReason(paused.last), `Sessions on gy-compute@omarchypc are paused until ${pause!.until}: helper Docker launch failed`);
    assert.deepEqual(await sessionCooldown(target, file), pause, 'a pause that stands is not written again');
  });

  test(`${proof} — AC-1: a failed transfer of the image the session needs still pauses its Builder sessions`, { timeout: 60_000 }, async () => {
    await hosts.clear();
    await hosts.mode('omarchypc', 'image-closed');
    const run = await attempt(true);
    assert.ok(run.local, run.printed);
    assert.match((await sessionCooldown(target, file))?.reason ?? '', /closed during image transfer/, run.printed);
    // GY-5875: a failed transfer of the image the session needs is still a fault of the machine.
    assert.equal(remoteLaunchFaultOf(run.printed)?.step, 'transfer');
    assert.equal(remoteLaunchFaultOf('ssh: connect to host gy-compute@omarchypc port 22: Connection refused')?.step, 'ssh');
  });

}
await sessionTest();

test(`${proof} — AC-2: the watch supervisor releases a session that ended with noRoomExit as no attempt, naming why; any other exit still ends its attempt`, { timeout: 30_000 }, async () => {
  const releases: { cause: string; notStarted?: boolean }[] = [];
  for (const [line, code] of [[`gy-compute@omarchypc has no free session slot${noRoomEnding}`, noRoomExit], ['the runtime could not start', 1]] as const) {
    const log = join(await temporaryDirectory('gy-5833-watch'), 'log.jsonl');
    const renew = async () => ({ lease: { epoch: 1, expiresAt: new Date(Date.now() + 120_000).toISOString() }, updatedAt: new Date().toISOString() });
    assert.equal(await supervise(process.execPath, ['-e', `console.error(${JSON.stringify(line)}); process.exit(${code})`], 1, renew as any, { log, session: { surrender: async (cause, notStarted) => { releases.push(notStarted ? { cause, notStarted } : { cause }); } } }), code);
  }
  assert.deepEqual(releases, [
    { cause: 'gy-compute@omarchypc has no free session slot. The attempt did not start', notStarted: true },
    { cause: 'the agent process exited (code 1) while its lease was live: the runtime could not start' },
  ]);
});

const roomLine = `gy-compute@host-a has no free session slot${noRoomEnding}`;

test(`${proof} — AC-2: the Lead loop records a wait for room, and nothing else, for an attempt whose session did not start; its launcher releases the claim as no attempt`, async t => {
  t.after(() => { clearRuns(); });
  const hostA = 'gy-compute@host-a';
  const scratch = await temporaryDirectory('gy-5833-loop');
  const root = await temporaryDirectory('repo', scratch), credentials = await temporaryDirectory('credentials', scratch), clusterHome = await temporaryDirectory('cluster', scratch);
  const { git } = await gitRepo({ root, files: { 'README.md': 'Fixture.\n' } });
  git('remote', 'add', 'origin', 'https://github.com/owner/project.git');
  const base = git('rev-parse', 'HEAD');
  const workerCredential = await setupDispatchMaster(root, credentials);
  const config = await loadMasterConfig(root);
  const profile = dispatchWorkerProfile('w1', { principal: 'worker-1', agentName: 'agent-no-room', kind: 'codex', credentialFile: workerCredential });
  const master = { ...config, workers: [profile] };
  const hostsFile = join(clusterHome, 'hosts.json');
  await writeFile(hostsFile, JSON.stringify([{ target: hostA, sessions: 2, addedAt: '2026-12-01T00:00:00.000Z' }]));
  const { probe } = registryFixture(config.hostId!, ['codex']);
  const readyProbe = async () => `shim ${hostShimDigest}\nverbs ${hostShimVerbs.join(' ')}\nuser 1001 gy-compute\ncores 8\nload 0\ncpu 100 0 100 800 0 0 0 0 0 0\nruns 0`;
  await withEnv({ MAINWORKS_CLUSTER_HOME: clusterHome }, async () => {
    const work = dispatchWorkItem('GY-5833', { title: 'No room' });
    const state = emptyDaemonState(master);
    const released: { epoch: number; blocker?: string; cause?: string; notStarted?: boolean }[] = [];
    let nextEpoch = 0;
    // What the run printed when its session found the machine full and the Lead host full too, then ended.
    const headless: HeadlessExec = async (_command, _argv, options) => {
      if (options.env.MAINWORKS_RUN_LOG) for (const line of [roomLine]) await appendFile(options.env.MAINWORKS_RUN_LOG, `${JSON.stringify({ at: new Date().toISOString(), stream: 'stderr', text: line })}\n`);
      throw Object.assign(new Error('the session command exited 76'), { exitCode: noRoomExit });
    };
    const effects = loopEffects({
      snapshot: async () => ({ work: [work], now: new Date().toISOString() }),
      agents: () => [], persist: async () => {},
      dispatch: (item, worker, _agents, read, launch) => dispatchWork(root, item, worker, {
        allWork: read.work, observedAt: read.now,
        prepare: async () => ({ epoch: ++nextEpoch, path: root, base }),
        release: async (_root, _key, epoch, _profileName, blocker, _run, cause, notStarted) => { released.push({ epoch, blocker, cause, notStarted }); },
        headless, startupMs: 30, verificationMaps: async () => [], probe,
        remoteHost: kind => remoteSessionHost(kind, () => [], readyProbe, hostsFile),
        ...launch,
      }),
    });
    await runCycle(master, state, effects, () => Date.now(), undefined, () => {});
    assert.equal(state.actions[`dispatch:${work.id}:${work.epoch}`]?.state, 'waiting', 'the item waits for room, as when the lead host is full before a claim (GY-5749)');
    assert.match(latestLoadWait(state.actions)?.detail ?? '', new RegExp(`^Dispatch of GY-5833 ${loadWaitPhrase}: gy-compute@host-a has no free session slot$`));
    assert.deepEqual(released, [{ epoch: 1, blocker: undefined, cause: 'Worker launch failed: waits for machine load headroom, retried next cycle: gy-compute@host-a has no free session slot', notStarted: true }], 'the claim is released as no attempt');
    assert.equal(state.actions[earlyExitKey(work)], undefined, 'no launch failure is recorded for the item');
    assert.deepEqual([Object.keys(state.launchBackoff), Object.keys(state.launchCooldowns), Object.keys(state.failureRuns)], [[], [], []], 'no account, runtime or item is charged');
    assert.equal(await sessionCooldown(hostA, hostsFile), null, 'a machine with no room is not paused');
  });
});

// ---- The real launcher, `watch` and `host session` -----------------------------------------------------------------------------

let workers: HeadlessWorkers, hosts: Machines, machine: string;
/** Each dispatch runs with the build machines recorded where its `host session` reads them too: the account's home is the session's. */
const placed = <T>(run: () => T) => withEnv({ MAINWORKS_CLUSTER_HOME: machine }, run);
const attemptsOf = (item: Work) => (item.pipeline?.attempts ?? []).map(({ epoch, end }: { epoch: number; end: string | null }) => ({ epoch, end }));
const releases = async (id: string) => (await workers.store.pool.query("SELECT payload->'details'->>'notStarted' AS not_started, payload->'details'->>'cause' AS cause FROM events WHERE work_id=$1 AND kind='release' ORDER BY seq", [id])).rows;

before(async () => {
  workers = await headlessWorkers('gy-5833-no-room', 120, 'eng-5833', false);
  await workers.configure([{ name: 'claude', kind: 'claude' }]);
  // The Lead machine takes no Builder while the build machines are tried, and they are the account's own recorded hosts:
  // its home is the session's, so the launcher here and `host session` under `watch` read the same hosts.json.
  const file = join(workers.root, '.mainworks', 'master.json'), saved = JSON.parse(await readFile(file, 'utf8'));
  await writeFile(file, JSON.stringify({ ...saved, run: { ...saved.run, leadSessions: 0 } }), { mode: 0o600 });
  machine = join(workers.homes.get('claude')!, '.config', 'mainworks', 'machine');
  hosts = await machines(machine, workers.bin, ['omarchypc', 'msi']);
  await hosts.flag('msi', 'probe-down', true);
});
after(async () => { await workers.stop(); });

/** The loop's judgement of one ended session of `item`, read as late as a busy cycle might and even without its run log: nothing, for a session that never started. */
async function judgedLate(item: Work, outcome: string, runLog = true) {
  const config = await loadMasterConfig(workers.root), state = loopState(config);
  const recorded = item.sessions!.find(entry => entry.id.endsWith(`:${item.epoch}`))!;
  assert.ok(recorded, 'the loop holds the launch\'s session');
  const session = { ...recorded, state: 'finished' as const, outcome, startedAt: new Date(Date.now() - 10 * 60_000).toISOString() };
  const production = daemonEffects(workers.root, config, { snapshot: async () => ({ work: [item], now: new Date().toISOString() }), mutate: async () => { throw new Error('unexpected mutation'); } });
  const effects = runLog ? production : { ...production, sessionScreen: async () => null };
  const failure = await workerLaunchHealth({ config, state, effects, clock: Date.now() } as Cycle, item, session);
  return { failure, actions: Object.keys(state.actions), failures: Object.keys(state.failureRuns), cooldowns: Object.keys(state.launchCooldowns) };
}

test(`${proof} — AC-2: an attempt whose machine has no free session slot while the Lead machine is full goes back to the queue without counting as an attempt`, { timeout: 180_000 }, async () => {
  const work = await workers.readyItem('GY-5833');
  await hosts.mode('omarchypc', 'no-slot');
  const error = await placed(() => workers.dispatch(work, 30_000, { remoteHost: undefined })).then(() => null, (error: unknown) => error);
  assert.ok(error instanceof Error, 'the dispatch does not report a launched Builder');
  assert.match(loadRefusal(error) ?? '', /^gy-compute@omarchypc has no free session slot$/, String(error));
  const item = await workers.stored(work.id);
  assert.equal(item.lease, null, 'the claim is released');
  assert.deepEqual(attemptsOf(item), [], 'the attempt counts as none');
  assert.equal(item.epoch, 1, 'its epoch is spent all the same');
  assert.doesNotThrow(() => assertDispatchable(item, [item], new Date().toISOString()), 'the item is back in the queue');
  assert.equal(existsSync(dispatchedFile(workers.root, work.key)), false, 'no launch of it was recorded');
  assert.equal(await sessionCooldown(hosts.target('omarchypc'), hosts.file), null, 'a full machine is not paused');
  // History keeps the release its watch supervisor made for the attempt that never started.
  assert.deepEqual(await releases(work.id), [{ not_started: 'true', cause: 'Watch supervisor ended attempt 1: gy-compute@omarchypc has no free session slot. The attempt did not start' }]);
  assert.deepEqual(await judgedLate(item, 'waits for machine load headroom, retried next cycle: gy-compute@omarchypc has no free session slot'), { failure: null, actions: [], failures: [], cooldowns: [] }, 'the loop charges no launch failure and no lease loss');

  // The next pass finds the machine with a slot: the attempt starts there under the next epoch, and the first is not counted.
  await hosts.mode('omarchypc', 'ok');
  const launched = await placed(() => workers.dispatch(work, 30_000, { remoteHost: undefined }));
  assert.equal(launched.epoch, 2, 'the epoch of the attempt that never started is not reused');
  const after = await workers.stored(work.id);
  assert.deepEqual(attemptsOf(after).map(attempt => attempt.epoch), [2], 'only the attempt that started is counted');
  assert.ok((await hosts.sessionsSince('omarchypc', 0)).length > 0, 'the Builder session was launched on the machine');
});

test(`${proof} — AC-2: a machine paused for sessions after dispatch chose it takes no attempt: the claim goes back to the queue as none, and the pause is not extended`, { timeout: 180_000 }, async () => {
  const work = await workers.readyItem('GY-15833');
  // Another session's failure pauses the machine between its placement probe and its launch.
  await hosts.flag('omarchypc', 'pause-on-probe', true);
  const before = (await hosts.calls('omarchypc')).length;
  const error = await placed(() => workers.dispatch(work, 30_000, { remoteHost: undefined })).then(() => null, (error: unknown) => error);
  const pause = await sessionCooldown(hosts.target('omarchypc'), hosts.file);
  assert.ok(pause, 'the machine was paused after placement');
  assert.match(loadRefusal(error) ?? '', /^Sessions on gy-compute@omarchypc are paused until .*: shard 2 silent for 3\.0 min with no CPU use or output$/, String(error));
  const item = await workers.stored(work.id);
  assert.equal(item.lease, null, 'the claim is released');
  assert.deepEqual(attemptsOf(item), [], 'the attempt counts as none');
  assert.equal(existsSync(dispatchedFile(workers.root, work.key)), false, 'no launch of it was recorded');
  assert.deepEqual(await sessionCooldown(hosts.target('omarchypc'), hosts.file), pause, 'a selected command does not extend the pause');
  assert.deepEqual(await hosts.sessionsSince('omarchypc', before), [], 'no session was launched on the paused machine');
  assert.match((await releases(work.id))[0]?.cause ?? '', /^Watch supervisor ended attempt 1: Sessions on gy-compute@omarchypc are paused until .*: shard 2 silent for 3\.0 min with no CPU use or output\. The attempt did not start$/);
});

test(`${proof} — AC-2: dispatch places no attempt on a paused machine while another build machine is open`, { timeout: 180_000 }, async () => {
  const work = await workers.readyItem('GY-25833');
  await hosts.flag('msi', 'probe-down', false);
  const before = (await hosts.calls('omarchypc')).length;
  const launched = await placed(() => workers.dispatch(work, 30_000, { remoteHost: undefined }));
  assert.equal(launched.epoch, 1);
  const record = join(workerRunsDirectory(workers.root), launched.run, 'session.json');
  assert.equal(JSON.parse(await readFile(record, 'utf8')).host, hosts.target('msi'), 'the open machine took the attempt');
  assert.ok((await hosts.sessionsSince('msi', 0)).length > 0, 'its Builder session was launched there');
  assert.deepEqual(await hosts.sessionsSince('omarchypc', before), [], 'the paused machine took no session');
});

test(`${proof} — AC-2: a session that finds no room after its launch outlived the dispatcher's start watch is released by its own supervisor as no attempt, and the loop that reads it late judges nothing`, { timeout: 180_000 }, async () => {
  const work = await workers.readyItem('GY-35833');
  await hosts.mode('msi', 'no-slot');
  const launched = await placed(() => workers.dispatch(work, 0, { remoteHost: undefined }));
  assert.equal(launched.epoch, 1, 'the launch was listed as live');
  let item = await workers.stored(work.id);
  assert.equal(attemptsOf(item).length, 1, 'its attempt stood while the session was starting');
  for (let tries = 0; tries < 2000 && item.lease; tries++) { await new Promise(resolve => setTimeout(resolve, 25)); item = await workers.stored(work.id); }
  assert.equal(item.lease, null, 'the supervisor released the claim');
  assert.deepEqual(attemptsOf(item), [], 'the attempt counts as none');
  assert.equal(await sessionCooldown(hosts.target('msi'), hosts.file), null, 'a full machine is not paused');
  assert.deepEqual(await releases(work.id), [{ not_started: 'true', cause: 'Watch supervisor ended attempt 1: gy-compute@msi has no free session slot. The attempt did not start' }]);
  const outcome = 'claude exited with code 76: gy-compute@msi has no free session slot. The lead host is full, so this attempt waits for room on a compute host.';
  const nothing = { failure: null, actions: [], failures: [], cooldowns: [] };
  assert.deepEqual(await judgedLate(item, outcome), nothing, 'read late, the ended session is no lease loss and no launch failure');
  assert.deepEqual(await judgedLate(item, outcome, false), nothing, 'nor with its run log gone, as after a loop restart');
});

test(`${proof} — AC-2: three attempts that never started for want of room are no attempts to the P0 stall alarm, through the full item and the loop's summary of it`, { timeout: 180_000 }, async () => {
  const work = await workers.readyItem('GY-45833');
  await hosts.mode('omarchypc', 'no-slot');
  await hosts.mode('msi', 'no-slot');
  for (let n = 0; n < 3; n++) await placed(() => workers.dispatch(work, 30_000, { remoteHost: undefined })).then(() => assert.fail('no Builder may start'), () => {});
  const item = await workers.stored(work.id);
  assert.equal(item.epoch, 3, 'three epochs were spent');
  assert.deepEqual(attemptsOf(item), [], 'none of them counts as an attempt');
  const readings = (open: Work) => ({ now: Date.now(), open: [open], ready: [open], freeSlots: 0, state: { actions: {}, lock: null } });
  // The Lead loop reads the coordination view (store.coordinationSnapshot, its SQL form), which drops the timeline; its TS form must agree.
  const coordinated = (await workers.store.coordinationSnapshot()).work.find(entry => entry.id === work.id)!;
  assert.equal((coordinated as Work & { notStarted?: number }).notStarted, 3, 'the Lead loop reads how many epochs never started');
  for (const shape of [item, dashboardWork(item), coordinated, coordinationWork(item, { evidence: 0, dispatchHistory: 0, queueHistory: 0, actionHistory: 0, sessions: 0 })]) assert.equal(stallAlarm(readings({ ...shape, priority: 0 })), null, 'no P0 loop is reported for attempts that never started');
  // One attempt that did start after them is the item's first.
  await hosts.mode('omarchypc', 'ok');
  await hosts.mode('msi', 'ok');
  assert.equal((await placed(() => workers.dispatch(work, 30_000, { remoteHost: undefined }))).epoch, 4);
  assert.equal(stallAlarm(readings({ ...await workers.stored(work.id), priority: 0 })), null);
});

test(`${proof} — AC-2: a rework's continue launch that finds no room on its build machine is not retried fresh: the claim goes back to the queue as no attempt`, { timeout: 120_000 }, async t => {
  t.after(() => { clearRuns(); });
  const yard = await builderFixture('gy-5833-continue');
  const clusterHome = await temporaryDirectory('cluster'), hostsFile = join(clusterHome, 'hosts.json');
  await writeFile(hostsFile, JSON.stringify([{ target: 'gy-compute@host-a', sessions: 2, addedAt: '2026-12-01T00:00:00.000Z' }]));
  const readyProbe = async () => `shim ${hostShimDigest}\nverbs ${hostShimVerbs.join(' ')}\nuser 1001 gy-compute\ncores 8\nload 0\ncpu 100 0 100 800 0 0 0 0 0 0\nruns 0`;
  const path = join(yard.root, 'worktree');
  await mkdir(path);
  // A continued session sent to the build machine finds no free slot while the Lead machine is full: its last line says so and it exits noRoomExit.
  const resumed: string[][] = [];
  const headless: HeadlessExec = async (command, args, options) => {
    if (!args.includes('--resume')) return yard.exec(command, args, options);
    resumed.push(args);
    await appendFile(join(options.run, 'log.jsonl'), `${JSON.stringify({ at: new Date().toISOString(), stream: 'stderr', text: roomLine })}\n`);
    throw Object.assign(new Error(`exited with code ${noRoomExit}`), { exitCode: noRoomExit });
  };
  let claims = 0;
  const released: { epoch: number; notStarted?: boolean }[] = [];
  const item = workFixture({ id: 'work-1', key: 'GY-1', title: 'Widgets', priority: 1, lane: 'low', pipeline: { reworkRounds: 0, attempts: [] },
    criteria: [{ id: 'AC-1', text: 'Two widgets', proofs: [proof] }], createdAt: '', updatedAt: '', stageEnteredAt: '' } as never) as any;
  await withEnv({ MAINWORKS_CLUSTER_HOME: clusterHome }, async () => {
    const dispatch = (work: any) => dispatchWork(yard.root, work, yard.profile, { allWork: [work], prepare: async () => ({ epoch: ++claims, path, base: 'c'.repeat(40) }),
      release: async (_root, _key, epoch, _profile, _blocker, _run, _cause, notStarted) => { released.push({ epoch, notStarted }); },
      headless, probe: yard.probe(), startupMs: 2_000, remoteHost: kind => remoteSessionHost(kind, () => [], readyProbe, hostsFile) });
    await dispatch(item);
    const runs = yard.runs.length;
    const sentBack = { ...item, epoch: claims, stage: 'build', reworkRequested: true, submission: { epoch: claims, head: 'a'.repeat(40) }, candidate: { sha: 'a'.repeat(40), branch: 'mainworks/gy-1-1' },
      pipeline: { reworkRounds: 1, attempts: [], submittedAt: new Date(Date.now() - 60_000).toISOString() }, lastRework: { reason: 'Fix the widgets.', binding: null, at: new Date().toISOString() } };
    const error = await dispatch(sentBack).then(() => null, (failure: unknown) => failure);
    assert.equal(resumed.length, 1, 'the continue launch was tried on the build machine');
    assert.equal(yard.runs.length, runs, 'no fresh launch followed it');
    assert.match(loadRefusal(error) ?? '', /^gy-compute@host-a has no free session slot$/, String(error));
    assert.deepEqual(released, [{ epoch: 2, notStarted: true }], 'the claim goes back as no attempt');
  });
});

test(`${proof} — GY-5875: a rework's continue launch that a full machine's helper refused, with room on the Lead machine, is retried fresh as any continue launch that failed here is, and pauses nothing`, { timeout: 120_000 }, async t => {
  t.after(() => { clearRuns(); });
  const yard = await builderFixture('gy-5875-continue');
  const clusterHome = await temporaryDirectory('cluster'), hostsFile = join(clusterHome, 'hosts.json');
  await writeFile(hostsFile, JSON.stringify([{ target: 'gy-compute@host-a', sessions: 2, addedAt: '2026-12-01T00:00:00.000Z' }]));
  const readyProbe = async () => `shim ${hostShimDigest}\nverbs ${hostShimVerbs.join(' ')}\nuser 1001 gy-compute\ncores 8\nload 0\ncpu 100 0 100 800 0 0 0 0 0 0\nruns 0`;
  const path = join(yard.root, 'worktree');
  await mkdir(path);
  // A continued session sent to the machine is refused for a full slot and starts here, where its run fails at once, saying what reads like a launch fault.
  const resumed: string[][] = [];
  const headless: HeadlessExec = async (command, args, options) => {
    if (!args.includes('--resume')) return yard.exec(command, args, options);
    resumed.push(args);
    for (const line of ['mainworks-host-shim: no session slot is free on this host', 'gy-compute@host-a has no free session slot. Starting this attempt on this machine.', 'docker: Error response from daemon: the lead host container did not start']) {
      await appendFile(join(options.run, 'log.jsonl'), `${JSON.stringify({ at: new Date().toISOString(), stream: 'stderr', text: line })}\n`);
    }
    throw Object.assign(new Error('exited with code 1'), { exitCode: 1 });
  };
  let claims = 0;
  const item = workFixture({ id: 'work-1', key: 'GY-1', title: 'Widgets', priority: 1, lane: 'low', pipeline: { reworkRounds: 0, attempts: [] },
    criteria: [{ id: 'AC-1', text: 'Two widgets', proofs: [proof] }], createdAt: '', updatedAt: '', stageEnteredAt: '' } as never) as any;
  await withEnv({ MAINWORKS_CLUSTER_HOME: clusterHome }, async () => {
    const dispatch = (work: any) => dispatchWork(yard.root, work, yard.profile, { allWork: [work], prepare: async () => ({ epoch: ++claims, path, base: 'c'.repeat(40) }),
      release: async () => {}, headless, probe: yard.probe(), startupMs: 2_000, remoteHost: kind => remoteSessionHost(kind, () => [], readyProbe, hostsFile) });
    await dispatch(item);
    const runs = yard.runs.length;
    const sentBack = { ...item, epoch: claims, stage: 'build', reworkRequested: true, submission: { epoch: claims, head: 'a'.repeat(40) }, candidate: { sha: 'a'.repeat(40), branch: 'mainworks/gy-1-1' },
      pipeline: { reworkRounds: 1, attempts: [], submittedAt: new Date(Date.now() - 60_000).toISOString() }, lastRework: { reason: 'Fix the widgets.', binding: null, at: new Date().toISOString() } };
    const error = await dispatch(sentBack).then(() => null, (failure: unknown) => failure);
    assert.equal(await sessionCooldown('gy-compute@host-a', hostsFile), null, 'the machine whose slots are full is not paused');
    assert.equal(resumed.length, 1, 'the continue launch was tried on the machine once');
    assert.equal(yard.runs.length, runs + 1, 'one fresh launch followed it, as after any continue launch that failed here');
    assert.equal(error, null, `the fresh launch took the item: ${String(error)}`);
  });
});

// ---- GY-5875: a machine whose helper refuses the session for a full slot is capacity, never a fault ------------------------

const coordinator = { id: 'mainworks-master', role: 'coordinator' as const };
/** The Lead machine's cap for builders, as this fixture's master.json states it; what comes back puts the saved file back. */
async function leadCap(limit: number) {
  const file = join(workers.root, '.mainworks', 'master.json'), saved = JSON.parse(await readFile(file, 'utf8'));
  await writeFile(file, JSON.stringify({ ...saved, run: { ...saved.run, leadSessions: limit } }), { mode: 0o600 });
  return () => writeFile(file, JSON.stringify(saved), { mode: 0o600 });
}
/** The records that keep an account off a machine, as a failed launch there writes one (a passing check writes its own record for a shorter while). */
async function accountsHeldOff() {
  const names = (await readdir(machine)).filter(name => name.startsWith('account-readiness-'));
  return (await Promise.all(names.map(name => readFile(join(machine, name), 'utf8').then(JSON.parse)))).filter((record: { ok: boolean }) => !record.ok);
}
/** omarchypc as the one machine a launch may go to: no pause, no bench and no account held off it, and msi away. */
async function machineAlone() {
  await hosts.clear();
  for (const name of (await readdir(machine)).filter(name => name.startsWith('account-readiness-'))) await rm(join(machine, name), { force: true });
  await hosts.flag('msi', 'probe-down', true);
  return () => hosts.flag('msi', 'probe-down', false);
}
/** The registry sessions of the worker role still open: a launch's reservation, given back once its run is settled. */
const openWorkerSessions = async () => liveSessions(await workers.registry.document(coordinator)).filter(session => session.role === 'worker');
/** What the runs of one item printed, the real `host session` and `watch` lines included. */
async function printedRuns(key: string) {
  const directory = workerRunsDirectory(workers.root);
  const logs = await Promise.all((await readdir(directory)).map(async run => {
    const record = join(directory, run, 'session.json'), log = join(directory, run, 'log.jsonl');
    if (!existsSync(record) || !existsSync(log) || JSON.parse(await readFile(record, 'utf8')).work !== key) return '';
    return (await readFile(log, 'utf8')).split('\n').filter(Boolean).map(line => JSON.parse(line).text as string).join('\n');
  }));
  return logs.filter(Boolean);
}
const coordinatorRead = async (path: string) => { const { status, body } = await workers.api(coordinator, 'GET', path); assert.equal(status, 200, `GET ${path}: ${JSON.stringify(body)}`); return body; };
const leadStatus = () => placed(async () => masterStatusReport(workers.root, await loadMasterConfig(workers.root), coordinatorRead));

test(`${proof} — GY-5875: with room on the Lead machine, the attempt a full machine's helper refused starts here, and its own failure there pauses nothing on that machine, on both launch paths`, { timeout: 180_000 }, async t => {
  const restoreCap = await leadCap(2), restoreMsi = await machineAlone();
  t.after(async () => { await restoreCap(); await restoreMsi(); await workers.configure([{ name: 'claude', kind: 'claude' }]); });
  // The account's runtime on this machine fails at once, saying what reads like a launch fault.
  await workers.configure([{ name: 'lead-fault', kind: 'claude', failure: "docker: Error response from daemon: this machine's container did not start" }]);
  await hosts.mode('omarchypc', 'no-slot');
  const config = await loadMasterConfig(workers.root);
  const refused = 'mainworks-host-shim: no session slot is free on this host\ngy-compute@omarchypc has no free session slot. Starting this attempt on this machine.';
  const settled = async () => { for (let tries = 0; tries < 2000 && (await openWorkerSessions()).length; tries++) await new Promise(resolve => setTimeout(resolve, 25)); assert.deepEqual(await openWorkerSessions(), [], 'the launch gave its reservation back'); };
  const unfaulted = async (work: Work, printed: string) => {
    assert.equal(await sessionCooldown(hosts.target('omarchypc'), hosts.file), null, 'the machine whose slots are full is not paused');
    assert.deepEqual(await accountsHeldOff(), [], 'no account is held off the machine');
    assert.deepEqual(await readAccountStartFailures(config), {}, 'no account failed to start');
    assert.equal((await workers.stored(work.id)).epoch, 1, 'nothing was retried off the machine');
    assert.ok(printed.includes(refused), `the helper refused the session and the attempt started here:\n${printed}`);
  };

  // Early: the run ends inside the dispatcher's start watch.
  const early = await workers.readyItem('GY-15875');
  const error = await placed(() => workers.dispatch(early, 30_000, { remoteHost: undefined, accounts: ['lead-fault'] })).then(() => null, (error: unknown) => error);
  await settled();
  await unfaulted(early, (await printedRuns(early.key)).join('\n'));
  assert.ok(error instanceof HeadlessWorkerExit && loadRefusal(error) === null, `the failure is the attempt's own, on this machine: ${String(error)}`);
  assert.equal((await workers.stored(early.id)).lease, null, 'the claim is released');

  // Late: the launch outlives the start watch, and its run is settled once it has ended.
  const late = await workers.readyItem('GY-25875');
  assert.equal((await placed(() => workers.dispatch(late, 0, { remoteHost: undefined, accounts: ['lead-fault'] }))).epoch, 1, 'the launch was listed as live');
  await settled();
  await unfaulted(late, (await printedRuns(late.key)).join('\n'));
  const item = await workers.stored(late.id);
  assert.equal(item.lease, null, 'the supervisor released the claim');
  assert.deepEqual(attemptsOf(item), [{ epoch: 1, end: 'released' }], 'the attempt that ran here counts as one');
});

test(`${proof} — GY-5875: through the Lead loop and lead status, the helper's no-slot refusal is a wait for room that names the machine and invents nothing, and the next pass launches there once it has a slot`, { timeout: 180_000 }, async t => {
  t.after(await machineAlone());
  await hosts.mode('omarchypc', 'no-slot');
  const work = await workers.readyItem('GY-35875');
  const master = await loadMasterConfig(workers.root), state = loopState(master);
  const effects = loopEffects({
    snapshot: async () => ({ work: [await workers.stored(work.id)], now: new Date().toISOString() }),
    persist: async () => {},
    dispatch: (item: Work) => placed(() => workers.dispatch(item, 30_000, { remoteHost: undefined })),
  });
  const pass = async () => { await placed(() => runCycle(master, state, effects, () => Date.now(), undefined, () => {})); await writeDaemonState(master, state); return leadStatus(); };
  const status = await pass();
  const wait = 'gy-compute@omarchypc has no free session slot';
  assert.equal(state.actions[`dispatch:${work.id}:${work.epoch}`]?.state, 'waiting', 'the item waits for room');
  assert.equal(loadWaitDetailOf(latestLoadWait(state.actions)!.detail), wait);
  assert.deepEqual([Object.keys(state.launchBackoff), Object.keys(state.launchCooldowns), Object.keys(state.failureRuns)], [[], [], []], 'no account, runtime or item is charged');
  assert.equal(await sessionCooldown(hosts.target('omarchypc'), hosts.file), null, 'a full machine is not paused');
  assert.deepEqual(await accountsHeldOff(), [], 'no account is held off the machine');
  assert.equal(status.attention.find(entry => entry.subject === 'Builders')?.text, `New Builders wait: ${wait}`, 'lead status names the machine and why, and nothing else');
  assert.equal(status.builderSessions.hosts.find(host => host.host === hosts.target('omarchypc'))?.sessionCooldown, undefined, 'lead status lists the machine as open, not paused');
  // Room returns: the next pass launches the attempt there as a normal launch.
  await hosts.mode('omarchypc', 'ok');
  const before = (await hosts.calls('omarchypc')).length;
  await pass();
  assert.match(state.actions[`dispatch:${work.id}:1`]?.detail ?? '', /^Dispatched GY-35875 to claude \(claude\)/, 'the item launched on the machine');
  assert.deepEqual(await hosts.sessionsSince('omarchypc', before), ['run-session'], 'the machine took the session this time');
  assert.equal((await workers.stored(work.id)).epoch, 2, 'the epoch that never started is not reused');
  assert.equal(await sessionCooldown(hosts.target('omarchypc'), hosts.file), null, 'the machine was never paused');
});
