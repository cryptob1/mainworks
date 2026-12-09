import { after, test } from 'node:test';
import assert from 'node:assert/strict';
import { execFileSync } from 'node:child_process';
import { cp, writeFile } from 'node:fs/promises';
import { join } from 'node:path';
import { fileURLToPath } from 'node:url';
import { defaultChildRun } from '../src/child-runner.js';
import { isolatedTestEnvironment } from '../src/cli/test-isolation.js';
import { stepEnvironment } from '../src/e2e/steps.js';
import { mainworksRepository } from '../src/release.js';
import { trialContainerDependencies, trialContainerWords, trialHarness } from '../src/merge-writer/trial-container.js';
import { trialEnvironment, trialHomeVariables } from '../src/merge-writer/trial-environment.js';
import { remoteShardSession } from '../src/merge-writer/remote-shards.js';
import { patchEnv } from './helpers/env.js';
import { shardHosts, shardRepository, type ShardHostsFixture } from './helpers/shard-hosts.js';
import { temporaryDirectory } from './helpers/temp-dirs.js';

// GY-5559: a trial container knows the repository this code ships from. Its checkout can have no
// origin remote — a build machine's clone, a verification's tree — so the trial hands the host's
// own mainworksRepository in under MAINWORKS_UPSTREAM_REPOSITORY, and the checkout's code reads it there.

const proof = 'unit:trial-container-knows-mainworks-repository';
const root = fileURLToPath(new URL('../', import.meta.url));
const containerLoader = `${trialHarness}/node_modules/tsx/dist/loader.mjs`;

test(`${proof} — in a trial container over a checkout with no origin remote, mainworksRepository is the host's own, read from MAINWORKS_UPSTREAM_REPOSITORY the trial run passes in`, { timeout: 120_000 }, async () => {
  // The host: a process of this checkout that knows its repository as a host does, here from its build stamp.
  const host = JSON.parse(await defaultChildRun(process.execPath, ['--import', import.meta.resolve('tsx'), '--input-type=module', '-e', `
    import { mainworksRepository } from './src/release.ts';
    import { trialEnvironment } from './src/merge-writer/trial-environment.ts';
    console.log(JSON.stringify({ repository: mainworksRepository, environment: trialEnvironment() }));
  `], { cwd: root, env: { ...process.env, MAINWORKS_UPSTREAM_REPOSITORY: 'owner/stamped' } })) as { repository: string; environment: Record<string, string> };
  assert.equal(host.repository, 'owner/stamped');
  assert.equal(host.environment.MAINWORKS_UPSTREAM_REPOSITORY, host.repository, "the trial run's environment carries the host's repository");
  // A checkout with no origin remote: this tree's source in a repository of its own, with no remote.
  // On a host with Docker the words below start the trial image; inside a trial container they nest a bubblewrap root.
  const allocation = await temporaryDirectory('trial-knows-repository', process.cwd());
  const checkout = await temporaryDirectory('checkout', allocation);
  for (const name of ['src', 'bin']) await cp(join(root, name), join(checkout, name), { recursive: true, verbatimSymlinks: true });
  execFileSync('git', ['init', '-q', checkout]);
  assert.throws(() => execFileSync('git', ['-C', checkout, 'config', '--get', 'remote.origin.url']), 'the checkout has no origin remote');
  // The checkout's code reads its repository twice in the same container: as the trial handed it, and with the variable taken out.
  await writeFile(join(checkout, 'read.mjs'), `
    import { execFileSync, spawnSync } from 'node:child_process';
    import { mainworksRepository } from './src/release.ts';
    if (process.argv[2] === 'bare') process.stdout.write(JSON.stringify(mainworksRepository));
    else {
      const environment = { ...process.env };
      delete environment.MAINWORKS_UPSTREAM_REPOSITORY;
      const bare = spawnSync(process.execPath, [...process.execArgv, import.meta.filename, 'bare'], { encoding: 'utf8', env: environment });
      const origin = (() => { try { return execFileSync('git', ['config', '--get', 'remote.origin.url'], { encoding: 'utf8', stdio: ['ignore', 'pipe', 'ignore'] }).trim(); } catch { return ''; } })();
      console.log(JSON.stringify({ repository: mainworksRepository, origin, bare: JSON.parse(bare.stdout) }));
    }
  `);
  const environment = { ...host.environment, ...trialHomeVariables(allocation, process.env, true), PATH: '/usr/local/bin:/usr/bin:/bin' };
  const output = await defaultChildRun('node', ['--import', containerLoader, join(checkout, 'read.mjs')], {
    cwd: checkout, env: environment, wrapper: trialContainerWords([allocation, checkout], trialContainerDependencies(root)), timeoutMs: 90_000,
  });
  const read = JSON.parse(output.trim().split('\n').at(-1)!) as { repository: string; origin: string; bare: string };
  assert.equal(read.origin, '', 'the container finds no origin remote in the checkout');
  assert.equal(read.repository, host.repository, "the checkout reads the host's repository in the trial container");
  assert.equal(read.bare, '', 'which it knows only from MAINWORKS_UPSTREAM_REPOSITORY: without it a checkout with no origin reads none');
});

let hosts: ShardHostsFixture, restorePath: (() => void) | undefined;
after(() => restorePath?.());

test(`${proof} — a build machine's container is handed the host's repository ahead of its command, and the code it runs reads it`, { timeout: 120_000 }, async () => {
  const image = 'mainworks-trial:knows-repository', box = 'gy-compute@box';
  hosts = await shardHosts('trial-knows-repository-host', ['box'], { [image]: `sha256:${'5559'.repeat(16)}` });
  restorePath = patchEnv({ PATH: `${hosts.bin}:${process.env.PATH}` });
  const { root: repository, sha } = await shardRepository('trial-knows-repository-repo', ['tests/reads.test.ts'], {
    'scripts/tests.mjs': `import { readFileSync, appendFileSync } from 'node:fs';
const at = name => process.argv[process.argv.indexOf(name) + 1];
console.log('upstream ' + (process.env.MAINWORKS_UPSTREAM_REPOSITORY ?? 'none'));
for (const file of readFileSync(at('--files-from'), 'utf8').split('\\n').filter(Boolean)) appendFileSync(at('--durations'), JSON.stringify({ file, passed: true, durationMs: 1 }) + '\\n');
`,
  });
  const session = remoteShardSession({ root: repository, sha, image, run: defaultChildRun, deadline: Date.now() + 60_000 });
  try {
    const ended = await session.run(box, 0, ['tests/reads.test.ts'], (list, records) => ['node', 'scripts/tests.mjs', '--files-from', list, '--durations', records], 1);
    assert.equal(ended.ok, true, ended.out);
    assert.deepEqual(ended.out.split('\n').filter(line => line.startsWith('upstream ')), [`upstream ${mainworksRepository}`], "the build machine's checkout, which has no origin, reads the host's repository");
  } finally { await session.close(); }
});

test(`${proof} — the trial environment, the test runner and an E2E step each hand the repository down and nothing else of Mainworks`, () => {
  const planted = { PATH: '/usr/bin', MAINWORKS_UPSTREAM_REPOSITORY: 'another/install', MAINWORKS_TOKEN: 'secret' };
  const trial = trialEnvironment(planted);
  assert.equal(trial.MAINWORKS_UPSTREAM_REPOSITORY, mainworksRepository, "the host's own repository, never an inherited one");
  assert.ok(!('MAINWORKS_TOKEN' in trial), 'a credential stays out of the trial');
  const tests = isolatedTestEnvironment(planted);
  assert.equal(tests.MAINWORKS_UPSTREAM_REPOSITORY, 'another/install', 'the repository reaches the code under test');
  assert.ok(!('MAINWORKS_TOKEN' in tests), 'a credential does not');
  assert.deepEqual(stepEnvironment('http://target', {}, { PATH: '/bin', MAINWORKS_UPSTREAM_REPOSITORY: 'owner/handed', MAINWORKS_TOKEN: 'secret' }),
    { PATH: '/bin', MAINWORKS_UPSTREAM_REPOSITORY: 'owner/handed', TARGET_URL: 'http://target' }, 'an E2E command step keeps the repository beside the host basics');
});
