/** GY-6104: the trial's local-scan branch attaches the earliest validated finding to the verdict, and an unavailable scanner is no verdict — offline. */
import { test } from 'node:test';
import assert from 'node:assert/strict';
import { mkdir, writeFile } from 'node:fs/promises';
import { join } from 'node:path';
import { defaultChildRun } from '../src/child-runner.js';
import { runSecretScan, secretScanCacheDirectory } from '../src/merge-writer/secret-scan.js';
import { trialAttemptLog, type TrialAttempt } from '../src/merge-writer/trial-attempt-log.js';
import { failureTail, TrialRunnerError } from '../src/merge-writer/trial-log.js';
import { gitRepo } from './helpers/git-repo.js';
import { temporaryDirectory } from './helpers/temp-dirs.js';

// Built at run time, so no literal here looks like a credential.
const value = 'mwsyn' + 'Zq4'.repeat(8), key = 'api' + '_key';

// A stand-in gitleaks: `finding` writes gitleaks' JSON report with one finding and exits with the findings status;
// `execution` ends some other way; `unavailable` mode installs no binary at all.
const stub = (mode: 'finding' | 'execution') => `#!/bin/sh
report=
while [ $# -gt 0 ]; do
  if [ "$1" = --report-path ]; then report=$2; shift; fi
  shift
done
if [ -n "$report" ]; then
  cat > "$report" <<'EOF'
${JSON.stringify([{ RuleID: 'generic-api-key', Description: value, StartLine: 1844, Line: `${key} = ${value}`, Secret: value, File: 'v3/tests/review-bridge.py' }])}
EOF
fi
echo "WRN leaks found: 1"
exit ${mode === 'finding' ? 1 : 2}
`;

/** A minimal local (non-remote) TrialAttempt whose scan runs the real runSecretScan. */
async function attempt(mode: 'finding' | 'execution' | 'unavailable') {
  const { root } = await gitRepo({ label: 'local-scan', files: { 'v3/tests/review-bridge.py': 'ok\n' }, message: 'ok' });
  const base = await temporaryDirectory('local-scan-base');
  const cache = secretScanCacheDirectory(base);
  await mkdir(cache, { recursive: true });
  if (mode !== 'unavailable') await writeFile(join(cache, 'gitleaks'), stub(mode), { mode: 0o700 });
  const a = {
    input: { root, base, worktree: root, mergeSha: 'm0123456789abcdef', secretScan: runSecretScan },
    run: defaultChildRun, now: () => Date.now(), startedAt: Date.now(), deadline: Date.now() + 60_000, remaining: () => 60_000,
    signal: undefined, joined: undefined, log: [] as string[], e2e: [], testCache: { cached: 0, ran: 0 },
    tail: () => '', isTimedOut: () => false, timeoutError: () => { throw new Error('no timeout in this fixture'); },
    enter: () => ({ install: 0, build: 0, selection: 0, tests: 0 }), hostSteps: { setStep() {}, run: async (_t: string, _s: string, body: () => Promise<unknown>) => body(), close() {} },
    stepLabel: '', stepAt: 0, stepLabelFor: () => 'scan', enterStep() {}, imageWait() {}, e2eStep: { label: '', at: 0 }, e2eDone: true, closeStep() {}, stepSeconds: () => '0',
    remoteTrial: null, trialRunHost: 'local', worktree: root,
    failBuild: async (failed: string[]) => ({ build: 'fail', tests: { passed: 0, failed, files: 0 }, durationMs: 1, logTail: '', files: [], proofs: {} }),
    gitRoot: async (args: string[]) => { if (args[0] === 'cat-file') throw new Error('absent'); return `${'m'.repeat(40)}\tv3/tests/review-bridge.py`; },
    runnerFailure: (_phase: string, ended: { ok: boolean; out: string; status: number | null; signal: string | null; cause?: unknown }) =>
      new TrialRunnerError('install', ended.status, ended.signal, [], 0, failureTail([ended.out]), 'm0123456789abcdef', 1),
  } as unknown as TrialAttempt;
  return { a, steps: trialAttemptLog(a) };
}

test('unit:tests/trial-secret-scan-local-finding.test.ts — a local scan finding rides the trial verdict with file, line and rule only', async () => {
  const { a, steps } = await attempt('finding');
  const verdict = await steps.scan();
  assert.ok(verdict, 'a finding still fails the build');
  assert.deepEqual(verdict.tests.failed, ['secret-scan']);
  assert.deepEqual(verdict.secretScan?.finding, { file: 'v3/tests/review-bridge.py', line: 1844, rule: 'generic-api-key' });
  const text = a.log.join('\n') + JSON.stringify(verdict);
  assert.ok(!text.includes(value) && !text.includes(key), 'no matched value leaves the scan');
});

test('unit:tests/trial-secret-scan-local-finding.test.ts — a local scan that ends some other way reaches no finding and no verdict change', async () => {
  const { a, steps } = await attempt('execution');
  await assert.rejects(() => steps.scan(), (error: unknown) => error instanceof TrialRunnerError && error.phase === 'install' && error.status === 2);
  assert.ok(!a.log.join('\n').includes(value));
});

test('unit:tests/trial-secret-scan-local-finding.test.ts — an unavailable local scanner throws a runner failure naming the change unscanned', async () => {
  const { a, steps } = await attempt('unavailable');
  const error = await steps.scan().then(() => null, (error: unknown) => error);
  assert.ok(error instanceof TrialRunnerError, 'an unavailable scanner is no verdict');
  assert.match((error as TrialRunnerError).outputTail, /secret scan unavailable/);
  assert.ok(!a.log.join('\n').includes(value));
});
