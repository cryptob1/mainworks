import assert from 'node:assert/strict';
import { execFileSync, spawnSync } from 'node:child_process';
import { mkdirSync, writeFileSync } from 'node:fs';
import { join } from 'node:path';
import test from 'node:test';
import { candidateGate } from '../src/daemon/v3-candidate-gate.js';
import { temporaryDirectory } from './helpers/temp-dirs.js';

async function fixture() {
  const root = await temporaryDirectory('v3-gate');
  const git = (...args: string[]) => execFileSync('git', ['-c', 'user.name=Test', '-c', 'user.email=test@example.invalid', ...args], { cwd: root, encoding: 'utf8' }).trim();
  const write = (name: string, value: unknown) => writeFileSync(join(root, name), JSON.stringify(value));
  git('init', '-q');
  mkdirSync(join(root, 'e2e/cases'), { recursive: true });
  for (const id of ['smoke', 'upgrade', 'page-guard', 'billing'])
    write('e2e/cases/' + id + '.json', { id, title: id, target: 'any', steps: [{ kind: 'command', name: 'Verify', run: 'node --version' }] });
  write('e2e/cases/protected.json', { id: 'protected', secrets: ['AUTH'] });
  write('mainworks.json', { gate: { core: ['smoke'] }, featureMap: {} });
  git('add', '.');
  git('commit', '-qm', 'verified');
  const base = git('rev-parse', 'HEAD');
  mkdirSync(join(root, 'web'));
  write('web/app.json', {});
  write('mainworks.json', { gate: { core: ['upgrade'] } });
  git('add', '.');
  git('commit', '-qm', 'proposal');
  const env = { MW_SCENARIO_TREE: root, MW_REVISION: git('rev-parse', 'HEAD'), MW_ENVIRONMENT: 'candidate',
    MW_PROOFS: JSON.stringify(['e2e:billing', 'e2e:billing@sha256:' + 'a'.repeat(64), 'dashboard-http']) };
  return { env, base };
}

test('e2e:v3-candidate-gate — use the verified and proposed release cases, bound cases and web guard in one trial', async () => {
  const { env, base } = await fixture();
  // The outer E2E runner is already confined. Inspect the exact request at the Docker trial boundary.
  const code = await candidateGate(base, env, async input => {
    assert.equal(input.key, 'batch-gate');
    assert.equal(input.baseTip, base);
    assert.equal(input.mergeSha, env.MW_REVISION);
    assert.equal(execFileSync('git', ['rev-parse', 'HEAD'], { cwd: input.root, encoding: 'utf8' }).trim(), input.mergeSha);
    assert.deepEqual(input.e2eProofs, ['e2e:mainworks-feature-map', 'e2e:smoke', 'e2e:upgrade', 'e2e:billing', 'e2e:page-guard']);
    const e2e = input.e2eProofs.map(proof => ({ proof, case: proof.slice(4), executed: 1, failed: 0 }));
    return { build: 'pass', tests: { files: 0, failed: [], passed: 0 }, e2e, files: [], proofs: {}, durationMs: 1, logTail: '' };
  });
  assert.equal(code, 0);
});

test('unit:tests/v3-candidate-gate.test.ts — reject failed, missing and unexecuted cases, live requests and wrong revisions', async () => {
  const { env, base } = await fixture();
  for (const outcome of ['missing', 'failed', 'unexecuted', 'build', 'test']) {
    assert.equal(await candidateGate(base, env, async input => {
      const e2e = input.e2eProofs!.map(proof => ({ proof, case: proof.slice(4), executed: 1, failed: 0 }));
      if (outcome === 'missing') e2e.pop();
      if (outcome === 'failed') e2e[0].failed = 1;
      if (outcome === 'unexecuted') e2e[0].executed = 0;
      return { build: outcome === 'build' ? 'fail' : 'pass', tests: { files: 0, failed: outcome === 'test' ? ['test.ts'] : [], passed: 0 }, e2e, files: [], proofs: {}, durationMs: 1, logTail: '' };
    }), 1);
  }
  await assert.rejects(candidateGate(base, { ...env, MW_ENVIRONMENT: 'live' }), /Expected a V3 candidate/);
  await assert.rejects(candidateGate(base, { ...env, MW_REVISION: base }), /HEAD differs/);
});

test('integration:v3-candidate-gate — the installed command refuses cases needing secrets before launching a trial', async () => {
  const { env, base } = await fixture();
  const result = spawnSync(process.execPath, ['--import', 'tsx', 'src/daemon/v3-candidate-gate.ts', base], {
    env: { PATH: process.env.PATH, ...env, MW_PROOFS: '["e2e:protected"]' }, encoding: 'utf8',
  });
  assert.equal(result.status, 75, result.stderr);
  assert.match(result.stderr, /Requires separate protected environment for e2e:protected/);
});
