import { test } from 'node:test';
import assert from 'node:assert/strict';
import { spawnSync } from 'node:child_process';
import { chmod, mkdir, readFile, rm, writeFile } from 'node:fs/promises';
import { join } from 'node:path';
import { hostShimScript } from '../src/host-shim.js';
import { parseHostProbe } from '../src/hosts.js';
import { temporaryDirectory } from './helpers/temp-dirs.js';

// GY-5007: e2e:verification-uses-remote-hosts failed on a82c7c5d908d (GY-4884) and d69d49305619.
// 1. host-shim's `probe)` ran `timeout 4 docker compose version --short` BEFORE `hostProbeScript`
//    (`dockerProbeLine` / `docker ps`), stacking two sequential Docker timeouts (4s + 5s = 9s on
//    hung `info`, 4s + 4s = 8s on hung `ps`, plus 2s temp sampling) toward the 15s SSH probe timeout
//    and tests/hung-docker-host-skipped.test.ts's `< 15_000` assertion.
// 2. tests/hung-docker-host-skipped.test.ts read `/proc/${pid}/cmdline` inside `until()` without
//    catching ENOENT when a short-lived helper subprocess exited between scanning `/proc/*/environ`
//    and reading its `cmdline`.

const proof = 'unit:e2e-verification-uses-remote-hosts-pinned';

async function runProbeWithInjectedHang(hangOn: 'info' | 'ps' | 'ps-marked' | null) {
  const dir = await temporaryDirectory('probe-hang-order');
  const bin = join(dir, 'bin'), home = join(dir, 'home'), shim = join(dir, 'shim'), log = join(dir, 'calls.log');
  await mkdir(bin, { recursive: true });
  await mkdir(join(home, '.mainworks'), { recursive: true });
  if (hangOn === 'ps-marked') await writeFile(join(home, '.mainworks', 'docker-hung'), '');
  await writeFile(shim, hostShimScript, { mode: 0o755 });
  // Test seam: fake `timeout` injects exit 124 immediately for the chosen Docker subcommand, with zero wall-clock wait.
  await writeFile(join(bin, 'timeout'), `#!/bin/sh
shift
cmd="$1"; sub="$2"
if [ "$cmd" = docker ]; then
  printf '%s\\n' "$sub" >> ${JSON.stringify(log)}
  if [ ${JSON.stringify(hangOn ?? '')} = info ] && [ "$sub" = info ]; then exit 124; fi
  if [ ${JSON.stringify(hangOn ?? '')} = ps ] && [ "$sub" = ps ]; then exit 124; fi
  if [ ${JSON.stringify(hangOn ?? '')} = ps-marked ] && [ "$sub" = ps ]; then exit 124; fi
  if [ "$sub" = compose ]; then echo "2.29.0"; exit 0; fi
  if [ "$sub" = info ]; then echo "fixture-id"; exit 0; fi
  exit 0
fi
exec "$@"
`, { mode: 0o755 });
  await chmod(join(bin, 'timeout'), 0o755);
  const result = spawnSync('sh', [shim], {
    encoding: 'utf8',
    env: {
      ...process.env,
      HOME: home,
      PATH: `${bin}:/usr/bin:/bin`,
      SSH_ORIGINAL_COMMAND: 'probe',
      MAINWORKS_PROBE_SAMPLE_SECONDS: '0',
    },
    timeout: 10_000,
  });
  const calls = (await readFile(log, 'utf8').catch(() => '')).trim().split('\n').filter(Boolean);
  await rm(dir, { recursive: true, force: true });
  return { result, calls };
}

test(`${proof} — host-shim probe checks Docker health before running docker compose, so a hung Docker never stacks a compose timeout`, async () => {
  for (const mode of ['info', 'ps', 'ps-marked'] as const) {
    const { result, calls } = await runProbeWithInjectedHang(mode);
    assert.equal(result.status, 0, `${mode}: ${result.stderr}`);
    assert.match(result.stdout, /^docker-hung$/m, `${mode}: probe reports docker-hung`);
    assert.equal(parseHostProbe(result.stdout), null, `${mode}: parseHostProbe treats hung host as no-docker`);
    assert.equal(calls.includes('compose'), false, `${mode}: docker compose must not run before Docker health check (calls: ${JSON.stringify(calls)})`);
  }

  // Healthy Docker still reports compose availability.
  const healthy = await runProbeWithInjectedHang(null);
  assert.equal(healthy.result.status, 0, healthy.result.stderr);
  assert.ok(healthy.calls.includes('compose'), `healthy probe still checks compose: ${JSON.stringify(healthy.calls)}`);
  assert.equal(parseHostProbe(healthy.result.stdout)?.compose, true, 'healthy probe reports compose: true');
});

test(`${proof} — hung-docker-host-skipped tolerates a short-lived process disappearing between /proc environ and cmdline reads`, async () => {
  const source = await readFile(join(process.cwd(), 'tests/hung-docker-host-skipped.test.ts'), 'utf8');
  assert.doesNotMatch(
    source,
    /fixtureProcesses\(tag\)\.some\(pid => readFileSync\(`\/proc\/\$\{pid\}\/cmdline`/,
    'reading /proc/<pid>/cmdline inside until() must catch ENOENT when a short-lived child exits mid-poll',
  );
});
