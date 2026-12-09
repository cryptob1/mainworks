import { test } from 'node:test';
import assert from 'node:assert/strict';
import { execFileSync } from 'node:child_process';
import { mkdir, writeFile } from 'node:fs/promises';
import { dirname, join } from 'node:path';
import { hostShimDigest, hostShimVerbs } from '../src/host-shim.js';
import { coolSessionHost, type HostRecord } from '../src/hosts.js';
import { dispatchWork } from '../src/master/dispatch.js';
import { loadRefusal } from '../src/remote-session.js';
import { temporaryDirectory } from './helpers/temp-dirs.js';
import { gitRepo } from './helpers/git-repo.js';
import { withEnv } from './helpers/env.js';
import { workFixture } from './helpers/work-fixture.js';

// GY-5188: When the Lead machine has no load headroom, a Builder launches on a ready,
// non-cooldown compute host serving this factory that has a free slot. When no host can
// take it, the refusal lists every host considered with its reason (load, slots, cooldown, away).

const proofPlaced = 'integration:builder-placed-on-idle-compute-host-when-lead-saturated';
const proofRefusal = 'integration:builder-refusal-names-every-host';
const added = '2026-12-01T00:00:00.000Z';

interface ProbeSeed {
  cores: number;
  load: number;
  runs?: number;
  celsius?: number;
  away?: boolean;
}

const probeLines = ({ cores, load, runs = 0, celsius = 50 }: ProbeSeed) => [
  `shim ${hostShimDigest}`,
  `verbs ${hostShimVerbs.join(' ')}`,
  'user 1001 gy-compute',
  `cores ${cores}`,
  `load ${load.toFixed(2)}`,
  `temp-median ${celsius}`,
  'cpu 100 0 100 800 0 0 0 0 0 0',
  `runs ${runs}`,
  'launch-check claude-b pass',
].join('\n');

async function fixture(
  hosts: (HostRecord & { probe: ProbeSeed; cooldown?: string })[],
  options: { withAgyFirst?: boolean; repository?: string } = {},
) {
  const root = await temporaryDirectory('gy-5188-placement');
  const machine = join(root, 'config', 'mainworks', 'machine');
  await mkdir(machine, { recursive: true });
  const file = join(machine, 'hosts.json');
  await writeFile(
    file,
    JSON.stringify(hosts.map(({ probe: _p, cooldown: _c, ...record }) => record)),
  );
  for (const host of hosts) {
    if (host.cooldown) await coolSessionHost(host.target, host.cooldown, file);
  }
  const bin = join(root, 'bin');
  const probes = join(root, 'probes');
  await mkdir(bin, { recursive: true });
  await mkdir(probes, { recursive: true });

  const setProbe = async (target: string, seed: ProbeSeed) => {
    const path = join(probes, target);
    if (seed.away) await writeFile(path, '__AWAY__');
    else await writeFile(path, probeLines(seed));
  };
  for (const host of hosts) await setProbe(host.target, host.probe);

  await writeFile(
    join(bin, 'ssh'),
    `#!/bin/sh
for arg; do case "$arg" in gy-compute@*) target="$arg";; esac; done
file=${JSON.stringify(probes)}/"$target"
if [ -f "$file" ]; then
  if [ "$(cat "$file")" = "__AWAY__" ]; then
    echo "ssh: connect to host $target: Connection refused" >&2
    exit 255
  fi
  cat "$file"
  exit 0
fi
exit 255
`,
    { mode: 0o755 },
  );
  await writeFile(join(bin, 'claude'), '#!/bin/sh\nexit 0\n', { mode: 0o755 });
  await writeFile(join(bin, 'agy'), '#!/bin/sh\nexit 0\n', { mode: 0o755 });

  const repo = await gitRepo({ root: join(root, 'repo'), files: { 'README.md': '# repo\n' } });
  const base = execFileSync('git', ['-C', repo.root, 'rev-parse', 'HEAD'], { encoding: 'utf8' }).trim();
  const claudeHome = join(root, 'claude-b-home');
  const agyHome = join(root, 'agy-home');
  await mkdir(claudeHome, { recursive: true });
  await mkdir(agyHome, { recursive: true });
  await writeFile(join(claudeHome, '.credentials.json'), JSON.stringify({ claudeAiOauth: { accessToken: 'tok' } }), { mode: 0o600 });
  const tokenFile = join(root, 'worker.token');
  const cli = join(root, 'mainworks.mjs');
  await writeFile(tokenFile, `${'a'.repeat(40)}\n`, { mode: 0o600 });
  await writeFile(cli, '#!/usr/bin/env node\n', { mode: 0o755 });

  const profile = {
    name: 'worker-claude',
    mode: 'launch' as const,
    agentName: 'worker-claude',
    principal: 'worker-claude',
    credentialFile: tokenFile,
    kind: 'claude' as const,
    args: ['claude', '-p', '{prompt}'],
    environment: { CLAUDE_CONFIG_DIR: claudeHome, PATH: `${bin}:${process.env.PATH}` },
  };
  await mkdir(join(repo.root, '.mainworks'), { recursive: true });
  await writeFile(
    join(repo.root, '.mainworks', 'master.json'),
    JSON.stringify({
      version: 1,
      url: 'http://127.0.0.1:1',
      hostId: 'vishrog',
      masterAgentName: 'lead',
      repository: options.repository ?? 'cryptob1/mainworks',
      baseBranch: 'main',
      credentialFile: tokenFile,
      cliPath: cli,
      workers: [profile],
      reviewers: [],
      producers: [],
      run: { intervalSeconds: 20, producerTimeoutMinutes: 120 },
    }),
    { mode: 0o600 },
  );

  const claudeModel = { name: 'claude-sonnet', id: 'claude-sonnet', tier: 'strong' as const };
  const agyModel = { name: 'agy-pro', id: 'agy-pro', tier: 'strong' as const };
  const claudeAccount = {
    name: 'claude-b',
    runtime: 'claude',
    model: 'claude-sonnet',
    enabled: true,
    credential: { host: 'vishrog', home: claudeHome },
    quota: { loggedIn: true, state: 'available' as const, usage: [], resetsAt: null, reason: null, since: added },
    smoke: { result: 'pass' as const, reason: null },
  };
  const agyAccount = {
    name: 'agy',
    runtime: 'agy',
    model: 'agy-pro',
    enabled: true,
    credential: { host: 'vishrog', home: agyHome },
    quota: { loggedIn: true, state: 'available' as const, usage: [], resetsAt: null, reason: null, since: added },
    smoke: { result: 'pass' as const, reason: null },
  };
  const claudeRuntime = {
    name: 'claude',
    launch: { kind: 'claude', command: join(bin, 'claude'), args: ['-p', '{prompt}'], headlessArgs: ['-p', '{request}'], homeVariable: 'CLAUDE_CONFIG_DIR', environment: { PATH: `${bin}:${process.env.PATH}` } },
  };
  const agyRuntime = {
    name: 'agy',
    launch: { kind: 'agy', command: join(bin, 'agy'), args: ['-p', '{prompt}'], headlessArgs: ['-p', '{request}'], homeVariable: 'AGY_HOME', environment: { PATH: `${bin}:${process.env.PATH}` } },
  };

  const accounts = options.withAgyFirst ? [agyAccount, claudeAccount] : [claudeAccount];
  const runtimes = options.withAgyFirst ? [agyRuntime, claudeRuntime] : [claudeRuntime];
  const models = options.withAgyFirst ? [agyModel, claudeModel] : [claudeModel];
  const releases: string[] = [];

  const probe = {
    cacheMs: 0,
    registry: {
      document: async () => ({
        version: 1,
        revision: 1,
        runtimes,
        accounts,
        models,
        sessions: [],
        roles: [{ name: 'worker', accounts: accounts.map(a => a.name), runtimes: runtimes.map(r => r.name) }],
      }),
      select: async (input: { exclude?: string[] }) => {
        const excluded = new Set(input.exclude ?? []);
        const picked = accounts.find(a => !excluded.has(a.name));
        if (!picked) return { selected: false, reason: 'no eligible accounts', skipped: [], revision: 1 };
        const runtime = runtimes.find(r => r.name === picked.runtime)!;
        const model = models.find(m => m.name === picked.model)!;
        return {
          selected: true,
          account: picked,
          runtime,
          model,
          session: { id: `sess-${picked.name}`, role: 'worker', account: picked.name, host: 'vishrog', startedAt: added },
          reason: `selected ${picked.name}`,
          skipped: [],
          revision: 1,
        };
      },
      end: async (_session: string, reason?: string) => { if (reason) releases.push(reason); },
    } as any,
  };

  async function launch(lead: { load: number; cores: number }) {
    const work = workFixture({
      id: 'w-5188',
      key: 'GY-5188',
      title: 'Placement on idle compute host',
      stage: 'build',
      criteria: [{ id: 'AC-1', text: 'places on idle compute host', proofs: [] }],
    });
    let claims = 0;
    let launched: string[] | null = null;
    const error = await withEnv(
      { MAINWORKS_CLUSTER_HOME: dirname(file), PATH: `${bin}:${process.env.PATH}` },
      () =>
        dispatchWork(repo.root, work, profile as any, {
          probe,
          allWork: [work],
          observedAt: new Date().toISOString(),
          verificationMaps: async () => [],
          startupMs: 0,
          leadLoad: () => ({ host: 'vishrog', ...lead }),
          prepare: async () => { claims++; return { epoch: 1, path: repo.root, branch: 'mainworks/gy-5188-1', base }; },
          release: async () => {},
          headless: async (_command, args) => { launched = args; return 'done'; },
        }),
    ).then(() => null, (err: unknown) => err);
    const args: string[] = launched ?? [];
    const at = args.indexOf('session');
    const host = at > 0 && args[at - 1] === 'host' ? args[at + 1] : launched ? 'vishrog' : null;
    return { error, claims, launched: launched !== null, host, releases: [...releases] };
  }

  return { launch, setProbe };
}

test(`${proofPlaced} — when the Lead machine is over its core count, the Builder launches on a ready, non-cooldown compute host serving the factory with a free slot`, async () => {
  const omarchy = 'gy-compute@omarchypc-compute';
  const otherFactory = 'gy-compute@other-factory';
  const msi = 'gy-compute@vish-msi-compute';

  const yard = await fixture([
    { target: omarchy, addedAt: added, sessions: 4, factories: ['cryptob1/mainworks'], cooldown: 'image stream short read', probe: { cores: 24, load: 1, runs: 0 } },
    { target: otherFactory, addedAt: added, factories: ['other/repo'], probe: { cores: 24, load: 1, runs: 0 } },
    // Idle compute host serving cryptob1/mainworks with 4 heavy-job slots (24 cores), 0 runs, no explicit sessions count.
    { target: msi, addedAt: added, factories: ['cryptob1/mainworks'], probe: { cores: 24, load: 1.6, runs: 0 } },
  ]);

  const saturated = await yard.launch({ load: 61, cores: 24 });
  assert.equal(saturated.error, null, String(saturated.error));
  assert.equal(saturated.host, msi, 'Builder launches on the idle compute host serving this factory');
  assert.equal(saturated.claims, 1);

  // Inverse: when the Lead has headroom, a host without explicit sessions stays shards-only and the Lead runs it.
  const headroom = await yard.launch({ load: 4, cores: 24 });
  assert.equal(headroom.error, null, String(headroom.error));
  assert.equal(headroom.host, 'vishrog', 'with Lead load under cores, a shards-only host stays unused');

  // Inverse: when all 4 slots on the idle compute host are full, it is no longer chosen while Lead is saturated.
  await yard.setProbe(msi, { cores: 24, load: 1.6, runs: 4 });
  const full = await yard.launch({ load: 61, cores: 24 });
  assert.ok(loadRefusal(full.error), `expected load refusal when all slots are full: ${String(full.error)}`);
  assert.equal(full.claims, 0);
  assert.equal(full.launched, false);
});

test(`${proofPlaced} — when Lead is saturated and the first account (agy) is not ready on any compute host, dispatch falls back to an account that is ready on the idle compute host`, async () => {
  const msi = 'gy-compute@vish-msi-compute';
  const yard = await fixture(
    [{ target: msi, addedAt: added, factories: ['cryptob1/mainworks'], probe: { cores: 24, load: 1.6, runs: 0 } }],
    { withAgyFirst: true },
  );

  const run = await yard.launch({ load: 61, cores: 24 });
  assert.equal(run.error, null, String(run.error));
  assert.equal(run.host, msi, 'dispatch moves past agy, unready on the host, and launches claude-b on the idle compute host');
  assert.equal(run.claims, 1);
});

test(`${proofRefusal} — when no host can take a Builder, the refusal lists every host considered with its reason (load, slots, cooldown, away) alongside the Lead`, async () => {
  const loaded = 'gy-compute@loaded-host';
  const fullSlots = 'gy-compute@full-slots-host';
  const cooled = 'gy-compute@omarchypc-compute';
  const away = 'gy-compute@away-host';

  const yard = await fixture([
    { target: loaded, addedAt: added, sessions: 4, factories: ['cryptob1/mainworks'], probe: { cores: 24, load: 25, runs: 0 } },
    { target: fullSlots, addedAt: added, factories: ['cryptob1/mainworks'], probe: { cores: 24, load: 1, runs: 4 } },
    { target: cooled, addedAt: added, sessions: 4, factories: ['cryptob1/mainworks'], cooldown: 'image stream short read', probe: { cores: 24, load: 1, runs: 0 } },
    { target: away, addedAt: added, sessions: 4, factories: ['cryptob1/mainworks'], probe: { cores: 24, load: 0, runs: 0, away: true } },
  ]);

  const run = await yard.launch({ load: 61, cores: 24 });
  const refusal = loadRefusal(run.error);
  assert.ok(refusal, `expected load refusal, got: ${String(run.error)}`);
  assert.equal(run.claims, 0);
  assert.equal(run.launched, false);

  assert.match(refusal, new RegExp(`${loaded}[^;]*load`), `refusal names loaded host with load reason: ${refusal}`);
  assert.match(refusal, new RegExp(`${fullSlots}[^;]*slots`), `refusal names full-slots host with slots reason: ${refusal}`);
  assert.match(refusal, new RegExp(`${cooled}[^;]*cooldown`), `refusal names cooled host with cooldown reason: ${refusal}`);
  assert.match(refusal, new RegExp(`${away}[^;]*away`), `refusal names away host with away reason: ${refusal}`);
  assert.match(refusal, /vishrog load 61 on 24 cores/, `refusal also names Lead machine: ${refusal}`);

  // Inverse: once one host recovers (load drops below headroom), the next dispatch succeeds on it.
  await yard.setProbe(loaded, { cores: 24, load: 1, runs: 0 });
  const recovered = await yard.launch({ load: 61, cores: 24 });
  assert.equal(recovered.error, null, String(recovered.error));
  assert.equal(recovered.host, loaded);
  assert.equal(recovered.claims, 1);
});
