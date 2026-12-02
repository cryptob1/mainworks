import { test } from 'node:test';
import assert from 'node:assert/strict';
import { writeFileSync } from 'node:fs';
import { join } from 'node:path';
import { temporaryDirectory } from './helpers/temp-dirs.js';
import { parseCase } from '../src/e2e/case.js';
import { runCases, type E2eLauncher, type E2ePage } from '../src/e2e/runner.js';
import type { ProcessRunner } from '../src/e2e/steps.js';

// A case whose app signs in through Google or SSO starts its browser signed in: its sign-in command,
// run with the case's secrets, prints a Playwright storage state, and the browser steps start from it.

const state = { cookies: [{ name: 'sb-ref-auth-token', value: 'base64-session', domain: 'staging.example.test', path: '/', expires: -1, httpOnly: false, secure: true, sameSite: 'Lax' }], origins: [] };
const signedInCase = (signIn: object) => ({ file: 'e2e/cases/dashboard.json', definition: parseCase('e2e/cases/dashboard.json', JSON.stringify({
  id: 'dashboard', title: 'The dashboard opens signed in', target: 'uat', required: true, secrets: ['E2E_EMAIL', 'E2E_PASSWORD'], signIn,
  steps: [{ kind: 'browser', action: 'open', path: '/dashboard' }, { kind: 'browser', action: 'expectText', text: 'Orders', exact: false }] })) });

function browser(opened: unknown[]): E2eLauncher {
  const locator = { first: () => locator, click: async () => {}, fill: async () => {}, waitFor: async () => {} };
  const page: E2ePage = { on: () => {}, goto: async () => {}, getByLabel: () => locator, getByRole: () => locator, getByText: () => locator, close: async () => {} };
  return { launch: async () => ({ newPage: async (options?: unknown) => { opened.push(options); return page; }, close: async () => {} }) };
}

test('unit:tests/e2e-sign-in-command.test.ts — the sign-in command gets the case\'s secrets and its last line becomes the browser\'s starting session', async () => {
  const secrets = await temporaryDirectory('sign-in-secrets');
  writeFileSync(join(secrets, 'e2e-secrets.uat.env'), 'E2E_EMAIL=qa@example.test\nE2E_PASSWORD=test-only-password\n', { mode: 0o600 });
  const ran: { command: string; env: Record<string, string> }[] = [], opened: unknown[] = [];
  const processRunner: ProcessRunner = async (command, _args, options) => { ran.push({ command, env: options.env }); return { code: 0, output: `signing in qa\n${JSON.stringify(state)}`, timedOut: false }; };
  const report = await runCases([signedInCase({ command: 'node scripts/session.mjs' })], { url: 'https://staging.example.test', token: '', root: secrets, secretsDirectory: secrets, processRunner, launcher: browser(opened) });
  assert.equal(report.cases[0].verdict, 'passed', report.cases[0].failingStep?.reason);
  assert.equal(ran[0]!.command, 'node scripts/session.mjs');
  assert.equal(ran[0]!.env.E2E_EMAIL, 'qa@example.test');
  assert.equal(ran[0]!.env.TARGET_URL, 'https://staging.example.test');
  assert.deepEqual(opened, [{ storageState: state }]);
});

test('unit:tests/e2e-sign-in-command.test.ts — a sign-in that fails or prints no session fails the case, never the host, and prints no session', async () => {
  const secrets = await temporaryDirectory('sign-in-fails');
  writeFileSync(join(secrets, 'e2e-secrets.uat.env'), 'E2E_EMAIL=qa@example.test\nE2E_PASSWORD=test-only-password\n', { mode: 0o600 });
  const run = (output: string, code: number) => runCases([signedInCase({ command: 'sign-in' })], { url: 'https://staging.example.test', token: '', root: secrets, secretsDirectory: secrets, retries: 0,
    processRunner: async () => ({ code, output, timedOut: false }), launcher: browser([]) });
  const refused = (await run('Invalid login credentials', 1)).cases[0]!;
  assert.equal(refused.verdict, 'failed');
  assert.match(refused.failingStep!.reason, /signing in failed \(exit 1\): Invalid login credentials/);
  assert.equal(refused.attemptResults?.at(-1)?.hostFailure, undefined, 'the case\'s failure, not the host\'s');
  const silent = (await run('done', 0)).cases[0]!;
  assert.match(silent.failingStep!.reason, /printed no storage state/);
});
