import { test, type TestContext } from 'node:test';
import assert from 'node:assert/strict';
import { randomUUID } from 'node:crypto';
import { existsSync, mkdirSync, readdirSync, readFileSync, writeFileSync } from 'node:fs';
import { chmod, writeFile } from 'node:fs/promises';
import { join } from 'node:path';
import { setTimeout as delay } from 'node:timers/promises';
import { temporaryDirectory } from './helpers/temp-dirs.js';
import { git, gitRepo } from './helpers/git-repo.js';
import { withDatabase } from './helpers/postgres.js';
import { listen } from './helpers/http-server.js';
import { lifecycle } from './helpers/work-lifecycle.js';
import { until } from './helpers/until.js';
import { api, apiOk } from './helpers/api.js';
import { loopConfig } from './helpers/loop-fixture.js';
import { mergeGateConfigFixture } from './helpers/merge-writer-cycle.js';
import { defaultChildRun, type ChildRun } from '../src/child-runner.js';
import { Engine } from '../src/engine.js';
import { server } from '../src/server.js';
import { workerVerificationPump } from '../src/daemon/worker-verification.js';
import { runBuilderTrial } from '../src/merge-writer/worker-check.js';
import { runMergeTrial, type MergeTrialInput } from '../src/merge-writer/executor.js';
import { trialContainerLaunch, trialHarness } from '../src/merge-writer/trial-container.js';
import { gitRunnerFor } from '../src/merge-writer/local-observation.js';
import { heldSlots, writeMachines } from '../src/master/verification-slots.js';
import { dispatchWorkerVerification, finishWorkerVerification, pendingWorkerVerifications, restartWorkerVerifications, takeWorkerVerifications, verificationQueue } from '../src/server/worker-verification-queue.js';
import type { Services } from '../src/server/routes.js';
import { masterStatusReport } from '../src/cli/master-status.js';
import { completeCommand } from '../src/cli/complete.js';
import type { CliContext } from '../src/cli/context.js';
import { repositoryPolicy, setRepositoryPolicy } from '../src/model-boundary/repository-policy.js';
import type { Work } from '../src/model.js';

setRepositoryPolicy({ ...repositoryPolicy(), e2e: { pendingOutcomes: 'non-blocking', serve: { command: 'true', url: 'http://127.0.0.1:9', readySeconds: 1 } } });

const buildHost = 'gy-compute@build-a';

/** Stand-in docker CLI for trialContainerLaunch: creates, runs in a new session, tracks live containers, and kills on rm. */
const containerStandIn = (stateDir: string) => `#!/usr/bin/python3
import json, os, signal, subprocess, sys, time
STATE = ${JSON.stringify(stateDir)}
os.makedirs(STATE, exist_ok=True)
args = sys.argv[1:]
if args[:1] == ['--host']:
    args = args[2:]
cmd = args[0] if args else ''
def log(line):
    with open(os.path.join(STATE, 'docker.log'), 'a') as f:
        f.write(line + '\\n')
if cmd == 'create':
    name = args[args.index('--name') + 1]
    workdir = args[args.index('--workdir') + 1]
    env = {}
    for flag, value in zip(args, args[1:]):
        if flag == '--env' and '=' in value:
            k, v = value.split('=', 1)
            env[k] = v
    ep = args.index('--entrypoint')
    command = args[ep + 3:]
    while len(command) >= 3 and command[0] in ('nice', 'ionice') and command[1] in ('-n', '-c'):
        command = command[3:]
    with open(os.path.join(STATE, name + '.json'), 'w') as f:
        json.dump({'name': name, 'workdir': workdir, 'env': env, 'command': command}, f)
    log('create ' + name)
    sys.exit(0)
if cmd == 'start':
    name = args[-1]
    meta_path = os.path.join(STATE, name + '.json')
    if not os.path.exists(meta_path):
        sys.exit(1)
    meta = json.load(open(meta_path))
    pid_path = os.path.join(STATE, name + '.pid')
    proc = subprocess.Popen(meta['command'], cwd=meta['workdir'], env=meta['env'], start_new_session=True)
    tmp = pid_path + '.tmp'
    with open(tmp, 'w') as f:
        f.write(str(proc.pid))
    os.replace(tmp, pid_path)
    log('start ' + name)
    try:
        code = proc.wait()
    finally:
        try: os.unlink(pid_path)
        except OSError: pass
    sys.exit(code if code >= 0 else 128 - code)
if cmd == 'rm':
    name = args[-1]
    log(' '.join(args))
    pid_path = os.path.join(STATE, name + '.pid')
    if os.path.exists(pid_path):
        try: pid = int(open(pid_path).read().strip())
        except (OSError, ValueError): pid = 0
        if pid > 0:
            for sig in (signal.SIGTERM, signal.SIGKILL):
                try: os.killpg(pid, sig)
                except OSError: pass
                try: os.kill(pid, sig)
                except OSError: pass
                for _ in range(20):
                    try: os.kill(pid, 0)
                    except OSError: break
                    time.sleep(0.01)
    for suffix in ('.pid', '.json'):
        try: os.unlink(os.path.join(STATE, name + suffix))
        except OSError: pass
    sys.exit(0)
sys.exit(0)
`;

const pidAlive = (pid: number) => {
  try { process.kill(pid, 0); return true; } catch { return false; }
};

/** A check script that writes its PID to `startedFile` and exits 0 once `releaseFile` exists (or waits until stopped when absent). */
const gatedCheckScript = (startedFile: string, releaseFile?: string) => [
  "import { existsSync, writeFileSync } from 'node:fs';",
  `writeFileSync(${JSON.stringify(startedFile)}, String(process.pid));`,
  releaseFile
    ? `const check = () => { if (existsSync(${JSON.stringify(releaseFile)})) process.exit(0); setTimeout(check, 20); }; check();`
    : 'setTimeout(() => {}, 600_000);',
].join('\n') + '\n';

async function liveContainers(stateDir: string): Promise<{ name: string; pid: number; workdir: string }[]> {
  const entries = readdirSync(stateDir).filter(name => name.endsWith('.pid'));
  const running: { name: string; pid: number; workdir: string }[] = [];
  for (const file of entries) {
    const name = file.slice(0, -4);
    try {
      const pid = Number(readFileSync(join(stateDir, file), 'utf8').trim());
      if (!pid || !pidAlive(pid)) continue;
      const meta = JSON.parse(readFileSync(join(stateDir, `${name}.json`), 'utf8')) as { workdir: string };
      running.push({ name, pid, workdir: meta.workdir });
    } catch { /* removed concurrently */ }
  }
  return running;
}

const dockerLog = (stateDir: string) =>
  existsSync(join(stateDir, 'docker.log')) ? readFileSync(join(stateDir, 'docker.log'), 'utf8').split('\n').filter(Boolean) : [];

test('e2e:worker-verification-request-reuse — GY-5835: a newer head stops the older head trial, frees its container and slot, lets B pass and complete succeed, while same-head repeats join and an old epoch never stops a new epoch', { timeout: 240_000 }, async (t: TestContext) => {
  const root = await temporaryDirectory('verification-supersede', process.cwd());
  const slots = await temporaryDirectory('slots', root);
  const trialsBase = await temporaryDirectory('trials', root);
  const dockerState = await temporaryDirectory('docker-state', root);
  const dockerBin = await temporaryDirectory('docker-bin', root);
  const gates = await temporaryDirectory('gates', root);
  await writeFile(join(dockerBin, 'docker'), containerStandIn(dockerState));
  await chmod(join(dockerBin, 'docker'), 0o755);

  // One build machine with 1 trial slot (6 cores): A must stop and free that slot for B to run.
  writeMachines(slots, [
    { name: 'lead', local: true, away: false, cores: 6, busy: 0, celsius: 40 },
    { name: buildHost, away: false, cores: 6, busy: 0, celsius: 40 },
  ]);

  const coordinator = await temporaryDirectory('coordinator', root);
  await gitRepo({ root: coordinator, origin: true, files: { '.gitignore': '.mainworks/\n' } });

  const store = await withDatabase('verification-supersede');
  await store.init();

  const engine = new Engine(store, 600, 'owner/project');
  engine.gitRunner = gitRunnerFor(coordinator);
  engine.baseBranch = 'main';
  const operator = { id: 'operator', role: 'admin' as const, sessionKind: 'human' as const };
  const worker = { id: 'worker', role: 'worker' as const, token: 'worker-test-token' };
  const host = { id: 'host', role: 'coordinator' as const, token: 'host-test-token' };
  const master = { id: 'master', role: 'operator-agent' as const, token: 'master-test-token', scope: { workItems: ['*'], repositories: ['owner/project'] } };
  engine.principals = [operator, worker, host, master];

  const { url, close } = await listen(server(engine, [worker, host, master]));
  const waitMs = verificationQueue.waitMs;
  verificationQueue.waitMs = 30_000;
  const stopRequests = new AbortController();
  const hostMutate = (path: string, body?: unknown) => apiOk(url, host.token, path, body === undefined ? {} : { method: 'POST', body });
  const requestTrial = (work: Pick<Work, 'id'>, head: string, epoch: number) =>
    api(url, worker.token, `work/${work.id}/worker-verification`, { body: { mode: 'trial', head, epoch }, signal: stopRequests.signal });
  const readWork = async (id: string) => (await store.list()).find(item => item.id === id)!;
  const snapshotWork = () => store.list();

  const masterConfig = loopConfig({ url, hostId: 'test', repository: 'owner/project' });
  const leadStatus = () => masterStatusReport(coordinator, masterConfig, path => apiOk(url, master.token, path), async () => { throw new Error('no git needed'); });

  const placed: { key?: string; head: string; host?: string }[] = [];
  // Every trial check runs through the real trialContainerLaunch guardian against the stand-in Docker host,
  // so aborting a trial stops its container through the real SIGTERM -> guardian -> docker rm --force path.
  const run: ChildRun = async (command, args, options = {}) => {
    if (command === 'git') return defaultChildRun(command, args, options);
    const script = args.find(arg => arg.endsWith('.mjs') && !arg.includes('loader'));
    if (script?.includes('/e2e-')) writeFileSync(script, readFileSync(script, 'utf8').replaceAll(trialHarness, process.cwd()));
    const rewrittenArgs = args.map(arg => arg.replaceAll(trialHarness, process.cwd()));
    const wrapper = options.wrapper
      ? trialContainerLaunch({ image: 'mainworks-trial:local', mounts: [], network: 'none' })
      : undefined;
    return defaultChildRun(command, rewrittenArgs, {
      ...options,
      wrapper,
      env: { ...options.env, PATH: `${dockerBin}:${process.env.PATH}` },
    });
  };
  const onBuildMachine = (input: MergeTrialInput) => {
    placed.push({ key: input.key, head: input.mergeSha, host: input.trialHost });
    return runMergeTrial({
      ...input,
      trialHost: undefined,
      run,
      environment: { PATH: process.env.PATH! },
      remote: { hosts: [] },
      e2eOrigins: { flow: 'http://127.0.0.1:1' },
    });
  };

  const pump = workerVerificationPump(
    coordinator,
    () => 'test',
    hostMutate,
    () => trialsBase,
    undefined,
    undefined,
    request => runBuilderTrial({ ...request, slots, pollMs: 20, trial: onBuildMachine }),
  );
  t.after(async () => {
    stopRequests.abort();
    await pump([]).catch(() => {});
    for (const container of await liveContainers(dockerState)) {
      await defaultChildRun(join(dockerBin, 'docker'), ['rm', '--force', '--volumes', container.name]).catch(() => {});
    }
    const leftover = await api(url, host.token, 'worker-verifications/take', { body: { host: 'test' } }).then(r => Array.isArray(r.body) ? r.body : [], () => []);
    for (const entry of leftover) await api(url, host.token, 'worker-verifications/finish', { body: { id: entry.id, error: 'cleanup' } }).catch(() => {});
    await api(url, host.token, 'worker-verifications/restart', { body: { host: 'test' } }).catch(() => {});
    await delay(100);
    await close();
    await store.close();
    verificationQueue.waitMs = waitMs;
  });

  // --- AC-1: Head A runs; head B under same lease epoch stops A within one loop cycle ---
  const work1 = await lifecycle(engine, operator, {
    type: 'bug',
    title: 'Supersede older Builder trial check',
    criteria: [{ id: 'AC-1', text: 'New head passes check trial', proofs: ['e2e:flow'] }],
  }, { claim: worker });
  const branch1 = `mainworks/${work1.key.toLowerCase()}-1`;
  const repo1 = join(root, 'worktree-1');
  git(coordinator, 'worktree', 'add', '-qb', branch1, repo1);
  writeFileSync(join(repo1, '.gitignore'), '.mainworks/\n');
  writeFileSync(join(repo1, 'mainworks.json'), mergeGateConfigFixture([{ check: 'trial', command: 'node check.mjs' }]));
  mkdirSync(join(repo1, 'e2e', 'cases'), { recursive: true });
  writeFileSync(join(repo1, 'e2e', 'cases', 'flow.json'), JSON.stringify({
    id: 'flow', title: 'Flow', tags: ['api'], target: 'any', required: false,
    steps: [{ kind: 'command', name: 'ok', run: 'node -e "0"', timeoutSeconds: 30 }],
  }));

  const aStarted = join(gates, 'a.started');
  writeFileSync(join(repo1, 'check.mjs'), gatedCheckScript(aStarted));
  git(repo1, 'add', '-A');
  git(repo1, 'commit', '-qm', 'head A\n\nAC-1 — met: head A');
  const headA = git(repo1, 'rev-parse', 'HEAD');
  await engine.execute(worker, 'workspace', work1.id, { epoch: 1, host: 'test', path: repo1, branch: branch1 }, randomUUID());

  // Start check trial on head A and pump until A's container is running on the host.
  const reqA = requestTrial(work1, headA, 1);
  await until(async () => (await leadStatus()).workerVerifications.length === 1, 'head A queued', 5_000, 20);
  await pump(await snapshotWork());
  await until(async () => existsSync(aStarted) && (await liveContainers(dockerState)).length === 1, 'head A trial container running', 20_000, 25);
  const pidA = Number(readFileSync(aStarted, 'utf8'));
  const containerA = (await liveContainers(dockerState))[0]!.name;
  assert.ok(pidAlive(pidA), 'head A check process is alive');
  assert.ok(heldSlots(slots).some(slot => slot.owner?.label === `builder trial check ${work1.key}` && slot.owner?.host === buildHost), 'head A holds the build machine slot');
  assert.deepEqual((await leadStatus()).workerVerifications.map(({ key, head, epoch, state }) => ({ key, head, epoch, state })),
    [{ key: work1.key, head: headA, epoch: 1, state: 'running' }]);

  // While A's trial runs, commit head B and request check trial on head B under the same lease epoch.
  const bStarted = join(gates, 'b.started'), bRelease = join(gates, 'b.release');
  writeFileSync(join(repo1, 'check.mjs'), gatedCheckScript(bStarted, bRelease));
  git(repo1, 'add', 'check.mjs');
  git(repo1, 'commit', '-qm', 'head B\n\nAC-1 — met: head B passes');
  const headB = git(repo1, 'rev-parse', 'HEAD');
  assert.notEqual(headA, headB);

  const reqB = requestTrial(work1, headB, 1);

  // A's caller gets a refusal naming B right away (bounded so the base tip fails promptly instead of hanging).
  const replyA = await Promise.race([
    reqA,
    delay(5_000).then(() => { throw new Error('timed out waiting for head A caller to be refused when head B arrived'); }),
  ]);
  assert.equal(replyA.status, 409, `expected 409 refusal for head A, got ${replyA.status}: ${JSON.stringify(replyA.body)}`);
  assert.match(String(replyA.body?.error ?? ''), new RegExp(`superseded by.*${headB}`, 'i'), `refusal must name head B: ${JSON.stringify(replyA.body)}`);

  // One loop cycle stops A's trial, frees its container and slot, and starts B's trial.
  await pump(await snapshotWork());
  await until(() => !pidAlive(pidA), 'head A trial process stops within one loop cycle', 10_000, 25);
  await until(async () => existsSync(bStarted) && (await liveContainers(dockerState)).length === 1, 'head B trial starts in its container on the freed slot', 20_000, 25);

  const containersWhileB = await liveContainers(dockerState);
  assert.equal(containersWhileB.length, 1, `only B's trial container remains on the host: ${JSON.stringify(containersWhileB)}`);
  assert.notEqual(containersWhileB[0]!.name, containerA, 'A\'s container is gone and replaced by B\'s');
  const containerB = containersWhileB[0]!.name;
  assert.ok(dockerLog(dockerState).some(line => line.startsWith('rm ') && line.endsWith(containerA)), `A's container ${containerA} was removed via docker rm`);

  const statusWhileB = await leadStatus();
  assert.deepEqual(statusWhileB.workerVerifications.map(({ key, head, epoch, state }) => ({ key, head, epoch, state })),
    [{ key: work1.key, head: headB, epoch: 1, state: 'running' }],
    'only B remains in lead status workerVerifications');
  assert.equal(heldSlots(slots).length, 1, 'only one trial slot is held');

  // --- AC-2 (part 1): A repeated request for the same head B and epoch 1 still joins the running check (GY-3525) ---
  const reqBRepeat = requestTrial(work1, headB, 1);
  await delay(150);
  await pump(await snapshotWork());
  const statusAfterRepeat = await leadStatus();
  assert.deepEqual(statusAfterRepeat.workerVerifications.map(({ key, head, epoch, state }) => ({ key, head, epoch, state })),
    [{ key: work1.key, head: headB, epoch: 1, state: 'running' }],
    'a repeat for the same head and epoch joins the running check');
  assert.deepEqual((await liveContainers(dockerState)).map(entry => entry.name), [containerB],
    'the repeat starts no second container and keeps B running');
  assert.equal(placed.filter(entry => entry.head === headB).length, 1, 'only one trial executes for head B');

  // Release B -> B passes, both callers receive the passing result, and complete on B succeeds.
  writeFileSync(bRelease, 'go');
  const [replyB, replyBRepeat] = await Promise.all([reqB, reqBRepeat]);
  assert.equal(replyB.status, 200, JSON.stringify(replyB.body));
  assert.equal(replyB.body.passed, true, JSON.stringify(replyB.body));
  assert.equal(replyB.body.head, headB);
  assert.equal(replyBRepeat.status, 200, JSON.stringify(replyBRepeat.body));
  assert.deepEqual(replyBRepeat.body, replyB.body, 'the repeated caller receives the exact same passing result');
  assert.deepEqual((await leadStatus()).workerVerifications, []);
  await until(async () => (await liveContainers(dockerState)).length === 0 && heldSlots(slots).length === 0, 'B cleans up container and slot', 5_000, 20);

  const freshWork1 = await readWork(work1.id);
  assert.equal(freshWork1.passedTrialCheck?.head, headB, 'control plane recorded B passing trial check');
  const printed: any[] = [];
  const workerContext = {
    args: ['1', '--head', headB],
    repositoryRoot: () => repo1,
    api: (path: string, body?: unknown, key?: string) => apiOk(url, worker.token, path, { body, key }),
    print: (value: any) => printed.push(value),
  } as unknown as CliContext;
  await completeCommand.run(workerContext, freshWork1);
  const submitted = await readWork(work1.id);
  assert.equal(submitted.candidate?.sha, headB, 'complete submitted head B');
  assert.equal(submitted.submission?.epoch, 1);
  assert.equal(submitted.lease, null);
  assert.deepEqual(submitted.gates.find(gate => gate.name === 'build')!.reasons.filter(reason => /trial check/.test(reason)), [], 'build gate accepts B\'s trial check');

  // --- AC-2 (part 2): A request under a new lease epoch is not stopped by one under the old epoch ---
  let work2 = await lifecycle(engine, operator, {
    type: 'bug',
    title: 'New lease epoch survives old epoch request',
    criteria: [{ id: 'AC-1', text: 'Epoch 2 passes', proofs: ['e2e:flow'] }],
  }, { claim: worker });
  const branch2Epoch1 = `mainworks/${work2.key.toLowerCase()}-1`;
  const repo2Epoch1 = join(root, 'worktree-2-1');
  git(coordinator, 'worktree', 'add', '-qb', branch2Epoch1, repo2Epoch1);
  writeFileSync(join(repo2Epoch1, '.gitignore'), '.mainworks/\n');
  writeFileSync(join(repo2Epoch1, 'mainworks.json'), mergeGateConfigFixture([{ check: 'trial', command: 'node check.mjs' }]));
  writeFileSync(join(repo2Epoch1, 'check.mjs'), 'process.exit(0);\n');
  git(repo2Epoch1, 'add', '-A');
  git(repo2Epoch1, 'commit', '-qm', 'epoch 1 head');
  const headOld = git(repo2Epoch1, 'rev-parse', 'HEAD');
  await engine.execute(worker, 'workspace', work2.id, { epoch: 1, host: 'test', path: repo2Epoch1, branch: branch2Epoch1 }, randomUUID());

  // Release epoch 1 and claim epoch 2 on a fresh worktree.
  await engine.execute(worker, 'release', work2.id, { epoch: 1 }, randomUUID());
  work2 = await engine.execute(worker, 'claim', work2.id, {}, randomUUID());
  assert.equal(work2.lease?.epoch, 2);
  const branch2Epoch2 = `mainworks/${work2.key.toLowerCase()}-2`;
  const repo2Epoch2 = join(root, 'worktree-2-2');
  git(coordinator, 'worktree', 'add', '-qb', branch2Epoch2, repo2Epoch2);
  writeFileSync(join(repo2Epoch2, '.gitignore'), '.mainworks/\n');
  writeFileSync(join(repo2Epoch2, 'mainworks.json'), mergeGateConfigFixture([{ check: 'trial', command: 'node check.mjs' }]));
  mkdirSync(join(repo2Epoch2, 'e2e', 'cases'), { recursive: true });
  writeFileSync(join(repo2Epoch2, 'e2e', 'cases', 'flow.json'), JSON.stringify({
    id: 'flow', title: 'Flow', tags: ['api'], target: 'any', required: false,
    steps: [{ kind: 'command', name: 'ok', run: 'node -e "0"', timeoutSeconds: 30 }],
  }));
  const cStarted = join(gates, 'c.started'), cRelease = join(gates, 'c.release');
  writeFileSync(join(repo2Epoch2, 'check.mjs'), gatedCheckScript(cStarted, cRelease));
  git(repo2Epoch2, 'add', '-A');
  git(repo2Epoch2, 'commit', '-qm', 'epoch 2 head\n\nAC-1 — met: epoch 2');
  const headC = git(repo2Epoch2, 'rev-parse', 'HEAD');
  await engine.execute(worker, 'workspace', work2.id, { epoch: 2, host: 'test', path: repo2Epoch2, branch: branch2Epoch2 }, randomUUID());

  const reqC = requestTrial(work2, headC, 2);
  await until(async () => (await leadStatus()).workerVerifications.length === 1, 'epoch 2 head C queued', 5_000, 20);
  await pump(await snapshotWork());
  await until(async () => existsSync(cStarted) && (await liveContainers(dockerState)).length === 1, 'epoch 2 head C container running', 20_000, 25);
  const pidC = Number(readFileSync(cStarted, 'utf8'));
  const containerC = (await liveContainers(dockerState))[0]!.name;

  // A request under the old lease epoch 1 arrives while epoch 2 runs: it is refused and does not stop epoch 2.
  const staleOldEpoch = await requestTrial(work2, headOld, 1);
  assert.equal(staleOldEpoch.status, 409);
  assert.match(String(staleOldEpoch.body?.error ?? ''), /lease epoch 1 has ended/);
  await pump(await snapshotWork());
  await delay(150);
  assert.ok(pidAlive(pidC), 'epoch 2 trial process is still alive after old-epoch request');
  assert.deepEqual((await liveContainers(dockerState)).map(entry => entry.name), [containerC], 'epoch 2 trial container is untouched');
  assert.deepEqual((await leadStatus()).workerVerifications.map(({ key, head, epoch, state }) => ({ key, head, epoch, state })),
    [{ key: work2.key, head: headC, epoch: 2, state: 'running' }]);

  writeFileSync(cRelease, 'go');
  const replyC = await reqC;
  assert.equal(replyC.status, 200, JSON.stringify(replyC.body));
  assert.equal(replyC.body.passed, true, JSON.stringify(replyC.body));
  assert.equal(replyC.body.head, headC);
  assert.deepEqual((await leadStatus()).workerVerifications, []);
  await until(async () => (await liveContainers(dockerState)).length === 0 && heldSlots(slots).length === 0, 'epoch 2 cleans up container and slot', 5_000, 20);
});

test('integration:worker-verification-supersede — queue drops pending and running requests for same item+epoch+different head, rejects all joined callers, and never touches another epoch or item', async t => {
  const services = {} as Services;
  const hostActor = { id: 'host', role: 'coordinator' as const };
  t.after(() => {
    for (const entry of takeWorkerVerifications(services, hostActor, { host: 'test' })) {
      finishWorkerVerification(services, hostActor, { id: entry.id, error: 'cleanup' });
    }
    restartWorkerVerifications(services, hostActor, { host: 'test' });
  });
  const workA = { id: 'work-1', key: 'GY-101', criteria: [{ id: 'AC-1', text: 'Works', proofs: [] }] } as unknown as Work;
  const workB = { id: 'work-2', key: 'GY-102', criteria: [{ id: 'AC-1', text: 'Other', proofs: [] }] } as unknown as Work;
  const head1 = '1'.repeat(40), head2 = '2'.repeat(40), head3 = '3'.repeat(40);
  const job = (work: Work, head: string, epoch: number) => ({
    host: 'test', branch: `mainworks/${work.key.toLowerCase()}-${epoch}`, work, baseBranch: 'main',
    input: { mode: 'trial' as const, head, epoch },
  });
  const pass = (head: string) => ({ head, host: buildHost, passed: true, failures: [], output: 'ok' });

  // 1. Queued supersede: head1 (with two joined callers) dropped before take when head2 arrives.
  const queued1 = dispatchWorkerVerification(services, job(workA, head1, 1)).then(v => ({ ok: true as const, v }), e => ({ ok: false as const, e }));
  const queued1Repeat = dispatchWorkerVerification(services, job(workA, head1, 1)).then(v => ({ ok: true as const, v }), e => ({ ok: false as const, e }));
  const queuedOtherItem = dispatchWorkerVerification(services, job(workB, head1, 1)).then(v => ({ ok: true as const, v }), e => ({ ok: false as const, e }));
  assert.equal(pendingWorkerVerifications(services, hostActor, [workA, workB]).length, 2);

  const queued2 = dispatchWorkerVerification(services, job(workA, head2, 1)).then(v => ({ ok: true as const, v }), e => ({ ok: false as const, e }));
  const [r1, r1Repeat] = await Promise.race([
    Promise.all([queued1, queued1Repeat]),
    delay(2_000).then(() => { throw new Error('timed out waiting for superseded queued callers to reject'); }),
  ]);
  assert.equal(r1.ok, false);
  assert.equal(r1Repeat.ok, false);
  assert.match(String(r1.e), new RegExp(`superseded by ${head2}`));
  assert.match(String(r1Repeat.e), new RegExp(`superseded by ${head2}`));

  // Only head2 for workA and head1 for workB are taken (head1 for workA is gone).
  const taken = takeWorkerVerifications(services, hostActor, { host: 'test' });
  assert.deepEqual(taken.map(entry => [entry.work.key, entry.input.head]), [['GY-102', head1], ['GY-101', head2]]);

  // 2. Direct epoch isolation: even if an old-epoch (epoch 1) request enters dispatchWorkerVerification
  // while a new-epoch (epoch 2) request is running, epoch 2 is NOT stopped.
  const epoch2Req = dispatchWorkerVerification(services, job(workA, head3, 2)).then(v => ({ ok: true as const, v }), e => ({ ok: false as const, e }));
  const [epoch2Job] = takeWorkerVerifications(services, hostActor, { host: 'test' });
  assert.equal(epoch2Job!.input.epoch, 2);
  assert.equal(epoch2Job!.input.head, head3);

  // Now an old-epoch (epoch 1) request for head3 arrives: it supersedes workA epoch 1 (head2), NEVER epoch 2 (head3) or workB!
  const epoch1New = dispatchWorkerVerification(services, job(workA, head3, 1)).then(v => ({ ok: true as const, v }), e => ({ ok: false as const, e }));
  const r2 = await queued2;
  assert.equal(r2.ok, false);
  assert.match(String(r2.e), new RegExp(`superseded by ${head3}`));
  // Finishing the superseded epoch-1 head2 job is refused with 409.
  assert.throws(() => finishWorkerVerification(services, hostActor, { id: taken[1]!.id, result: pass(head2) }), /No verification assigned/);

  // Epoch 2 and workB are still active and settle cleanly.
  const [epoch1NewJob] = takeWorkerVerifications(services, hostActor, { host: 'test' });
  assert.equal(epoch1NewJob!.input.epoch, 1);
  finishWorkerVerification(services, hostActor, { id: epoch2Job!.id, result: pass(head3) });
  finishWorkerVerification(services, hostActor, { id: taken[0]!.id, result: pass(head1) });
  finishWorkerVerification(services, hostActor, { id: epoch1NewJob!.id, result: pass(head3) });
  assert.deepEqual(await epoch2Req, { ok: true, v: pass(head3) });
  assert.deepEqual(await queuedOtherItem, { ok: true, v: pass(head1) });
  assert.deepEqual(await epoch1New, { ok: true, v: pass(head3) });
  assert.deepEqual(pendingWorkerVerifications(services, hostActor, [workA, workB]), []);

  // 3. A failed take poll does not wedge the next cycle, and superseding while waiting for a slot aborts promptly.
  let failOnce = true;
  const takenHeads: string[] = [];
  const root = await temporaryDirectory('pump-recovery', process.cwd());
  const { git: gitIn } = await gitRepo({ root, files: { 'a.txt': '1\n' } });
  const bHead1 = gitIn('rev-parse', 'HEAD');
  const pumpWork = { id: 'work-3', key: 'GY-103', criteria: [] } as unknown as Work;
  let abortedFirst = false;
  const pump = workerVerificationPump(
    root,
    () => 'test',
    async (path, body) => {
      if (path === 'worker-verifications/restart') return { interrupted: 0 };
      if (path === 'worker-verifications/take') {
        if (failOnce) { failOnce = false; throw new Error('transient control-plane error'); }
        return takeWorkerVerifications(services, hostActor, body);
      }
      if (path === 'worker-verifications/finish') return finishWorkerVerification(services, hostActor, body);
      return { accepted: true };
    },
    () => root,
    undefined,
    undefined,
    async request => {
      takenHeads.push(request.head);
      if (request.head === bHead1) {
        await new Promise<void>((_, reject) => request.signal?.addEventListener('abort', () => { abortedFirst = true; reject(request.signal!.reason); }, { once: true }));
      }
      return pass(request.head);
    },
  );
  const req1 = dispatchWorkerVerification(services, { host: 'test', branch: 'main', work: pumpWork, baseBranch: 'main', input: { mode: 'trial', head: bHead1, epoch: 1 } }).then(v => ({ ok: true as const, v }), e => ({ ok: false as const, e }));
  await assert.rejects(pump(), /transient control-plane error/);
  await pump();
  await until(() => takenHeads.includes(bHead1), 'second cycle takes after first cycle failed', 2_000, 10);
  writeFileSync(join(root, 'a.txt'), '2\n'); gitIn('commit', '-qam', 'second');
  const bHead2 = gitIn('rev-parse', 'HEAD');
  const req2 = dispatchWorkerVerification(services, { host: 'test', branch: 'main', work: pumpWork, baseBranch: 'main', input: { mode: 'trial', head: bHead2, epoch: 1 } }).then(v => ({ ok: true as const, v }), e => ({ ok: false as const, e }));
  const res1 = await req1;
  assert.equal(res1.ok, false);
  assert.match(String(res1.e), new RegExp(`superseded by ${bHead2}`));
  await pump();
  assert.deepEqual(await req2, { ok: true, v: pass(bHead2) });
  assert.equal(abortedFirst, true, 'the running trial was aborted before the newer head ran');
});
