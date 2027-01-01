/** GY-6104: a secret-scan finding on a remote-shard trial still names its earliest validated location — offline. */
import { test } from 'node:test';
import assert from 'node:assert/strict';
import { mkdir, writeFile } from 'node:fs/promises';
import { join } from 'node:path';
import { defaultChildRun } from '../src/child-runner.js';
import { runSecretScan, secretScanCacheDirectory } from '../src/merge-writer/secret-scan.js';
import { trialAttemptLog, type TrialAttempt } from '../src/merge-writer/trial-attempt-log.js';
import { gitRepo } from './helpers/git-repo.js';
import { temporaryDirectory } from './helpers/temp-dirs.js';

// Built at run time, so no literal here looks like a credential.
const value = 'mwsyn' + 'Zq4'.repeat(8), key = 'api' + '_key';

// A stand-in gitleaks: `finding` writes gitleaks' JSON report with one finding and exits with the findings status;
// `execution` ends some other way, so the trial reaches no finding and no verdict change.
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

/** A minimal TrialAttempt whose remote scan probe reports a finding; everything the scan and its verdict read is stubbed. */
async function attempt(mode: 'finding' | 'execution') {
  const { root } = await gitRepo({ label: 'remote-scan', files: { 'notes.txt': 'ok\n' }, message: 'ok' });
  const base = await temporaryDirectory('remote-scan-base');
  const cache = secretScanCacheDirectory(base);
  await mkdir(cache, { recursive: true });
  await writeFile(join(cache, 'gitleaks'), stub(mode), { mode: 0o700 });
  const a = {
    input: { root, base, mergeSha: 'm0123456789abcdef', secretScan: runSecretScan },
    run: defaultChildRun, now: () => Date.now(), startedAt: Date.now(), deadline: Date.now() + 60_000, remaining: () => 60_000,
    signal: undefined, joined: undefined, log: [] as string[], e2e: [], testCache: { cached: 0, ran: 0 },
    tail: () => '', isTimedOut: () => false, timeoutError: () => { throw new Error('no timeout in this fixture'); },
    enter: () => ({ install: 0, build: 0, selection: 0, tests: 0 }), hostSteps: { setStep() {}, run: async (_t: string, _s: string, body: () => Promise<unknown>) => body(), close() {} },
    stepLabel: '', stepAt: 0, stepLabelFor: () => 'scan', enterStep() {}, imageWait() {}, e2eStep: { label: '', at: 0 }, e2eDone: true, closeStep() {}, stepSeconds: () => '0',
    remoteTrial: {
      host: 'host', shortHost: 'r', reading: { cores: 1 }, stepIndex: 0,
      session: { step: async () => ({ ok: false, out: 'WRN leaks found: 1', status: 1, verdictError: undefined }) },
    }, trialRunHost: 'local',
    gitRoot: async (args: string[]) => { if (args[0] === 'cat-file') throw new Error('absent'); return `${'m'.repeat(40)}\tnotes.txt`; },
    runnerFailure: (...args: unknown[]) => { throw new Error('unexpected runner failure: ' + JSON.stringify(args[1])); },
  } as unknown as TrialAttempt;
  return { a, steps: trialAttemptLog(a) };
}

test('unit:tests/trial-secret-scan-remote-finding.test.ts — a remote-shard scan finding re-scans once locally for the private report and rides the verdict with file, line and rule only', async () => {
  const { a, steps } = await attempt('finding');
  const verdict = await steps.scan();
  assert.ok(verdict, 'a remote finding still fails the build');
  assert.deepEqual(verdict.tests.failed, ['secret-scan']);
  assert.deepEqual(verdict.secretScan?.finding, { file: 'v3/tests/review-bridge.py', line: 1844, rule: 'generic-api-key' });
  const text = a.log.join('\n') + JSON.stringify(verdict);
  assert.ok(!text.includes(value) && !text.includes(key), 'no matched value leaves the scan');
});

test('unit:tests/trial-secret-scan-remote-finding.test.ts — a remote finding whose local re-scan reaches no finding still fails the build with no location', async () => {
  const { a, steps } = await attempt('execution');
  const verdict = await steps.scan();
  assert.ok(verdict, 'the remote finding still fails the build');
  assert.deepEqual(verdict.tests.failed, ['secret-scan']);
  assert.equal(verdict.secretScan, undefined, 'missing diagnostic data adds no location and never a value');
  assert.ok(!a.log.join('\n').includes(value));
});
