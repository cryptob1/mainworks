// V3 validators run proofs from v3/. This runs the repository suite tests/v3-candidate-gate.test.ts with its own loader from the repository root.
import assert from 'node:assert/strict';
import { spawnSync } from 'node:child_process';
import test from 'node:test';
import { fileURLToPath } from 'node:url';

const root = fileURLToPath(new URL('../..', import.meta.url));

// An outer `node --test` sets NODE_TEST_CONTEXT in this process. A child that inherits it prints "run() is being
// called recursively within a test file. skipping running files." and exits 0 without running a test, so the
// child gets this environment without any NODE_TEST_* variable and starts its own test runner.
function childEnv(): NodeJS.ProcessEnv {
  const env = { ...process.env };
  for (const key of Object.keys(env)) if (key.startsWith('NODE_TEST_')) delete env[key];
  return env;
}

test('integration:v3-candidate-gate — the repository candidate gate suite passes when started from v3', { timeout: 900_000 }, (t) => {
  // --disable-sigusr1 first: process.execPath alone forwards no flag, and the test runner passes it to its file child.
  const run = spawnSync(process.execPath, ['--disable-sigusr1', '--import', 'tsx', '--test', '--test-reporter=tap', 'tests/v3-candidate-gate.test.ts'],
    { cwd: root, encoding: 'utf8', env: childEnv(), maxBuffer: 64 * 1024 * 1024, timeout: 880_000 });
  const output = `${run.stdout}${run.stderr}`;
  assert.equal(run.status, 0, output);
  assert.doesNotMatch(output, /skipping running files/, output);
  const count = (name: string) => Number(new RegExp(`^# ${name} (\\d+)$`, 'm').exec(run.stdout ?? '')?.[1] ?? 0);
  assert.ok(count('pass') > 0 && count('fail') === 0, `the repository suite ran no passing test or had failures:\n${output}`);
  t.diagnostic(`repository candidate gate suite: pass ${count('pass')} fail ${count('fail')}`);
});

test('integration:v3-candidate-gate — the installed gate names a synthetic #6104 secret-scan block offline, on fresh and upgraded trials, without its value', { timeout: 300_000 }, () => {
  for (const [mode, status, line] of [['finding', 1, /^  build: secret-scan finding v3\/tests\/review-bridge\.py:1844:generic-api-key$/m], ['upgraded', 1, /^  build: secret-scan finding location not reported$/m],
    ['unavailable', 75, /^Candidate gate stopped: build: secret-scan scanner unavailable/m]] as const) {
    const run = spawnSync(process.execPath, ['--disable-sigusr1', '--import', 'tsx', 'tests/helpers/v3-candidate-gate-scan.ts', mode], { cwd: root, encoding: 'utf8', timeout: 90_000 });
    assert.equal(run.status, status, `${run.stdout}${run.stderr}`);
    assert.match(run.stderr, line, mode);
    assert.ok(!run.stderr.includes('mwsyn' + 'Zq4'.repeat(8)) && !run.stderr.includes('api' + '_key'), mode);
  }
});
