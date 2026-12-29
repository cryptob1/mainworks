import { test } from 'node:test';
import assert from 'node:assert/strict';
import { runTests } from './helpers/run-tests.js';
import { temporaryDirectory } from './helpers/temp-dirs.js';
import { upDependenciesFixture } from './helpers/up-dependencies-fixture.js';
import { runUp, upSteps, type UpEvent, type UpHerdr } from '../src/up.js';
import { HerdrSetupFailure } from '../src/herdr-host.js';

// GY-5317: GY-5239 introduced migrateOldNames before `up` and `master`, which moves
// `deploy/build`'s legacy state directory to `deploy/build/.mainworks` (leaving the old
// name as a compatibility symlink) and rewrites `master.json`'s `cliPath` to `bin/mainworks.mjs`.
// `tests/clean-host-npx-up.test.ts` still asserted the pre-migration state directory and
// launcher name, causing `e2e:clean-host-npx-up` to fail on main.
// Run the real `tests/clean-host-npx-up.test.ts` entrypoint to pin the fix.
test('unit:e2e-clean-host-npx-up-pinned — clean-host-npx-up passes with the migrated .mainworks release tree and bin/mainworks.mjs launcher', { timeout: 900_000 }, async () => {
  const result = await runTests({
    args: ['tests/clean-host-npx-up.test.ts'],
    stdio: 'pipe',
  });
  const output = `${result.stdout}\n${result.stderr}`;
  assert.equal(result.code, 0, output);
  assert.match(output, /e2e:clean-host-npx-up/, output);
  assert.match(output, /\bpass 1\b/, output);
  assert.match(output, /\bfail 0\b/, output);
});

// d-518b5ce9: on a clean host the herdr stand-in fails and there is no systemd user manager. Whatever
// Herdr throws between preflight and control-plane must leave Herdr out, never end the run after preflight.
const throughOnboarding = upSteps.slice(0, upSteps.indexOf('accounts') + 0).filter(step => upSteps.indexOf(step) <= upSteps.indexOf('onboarding'));

async function upWithHerdr(name: string, herdr: UpHerdr) {
  const root = await temporaryDirectory(name);
  const events: UpEvent[] = [];
  const result = await runUp({ repository: 'owner/scratch', provider: 'compose', agent: true, master: 'claude' }, upDependenciesFixture(root, {
    events, herdr, humanWaitMs: 5, machineWaitMs: 5,
    npmCi: async () => ({ code: 0, command: 'npm ci' }),
  }));
  return { result, events };
}

const herdrStub = (overrides: Partial<UpHerdr>): UpHerdr => ({
  binary: async () => ({ binary: '/stand-in/herdr', installed: false }),
  server: async () => ({ started: false, unit: null, workspace: 'w1' }),
  record: async () => {},
  plugin: async () => ({ url: 'http://127.0.0.1:4310', enabled: true }),
  enable: async () => {},
  ...overrides,
});

function assertPhases(result: Awaited<ReturnType<typeof runUp>>, events: UpEvent[]) {
  assert.deepEqual(result.completed, ['preflight', 'control-plane', 'host-supervisor', 'deploy-key', 'dependencies', 'master-autonomy', 'onboarding'], `${result.next}\n${JSON.stringify(events)}`);
  assert.deepEqual(result.completed, throughOnboarding);
  assert.equal(result.exitCode, 3, result.next);
  const started = events.filter((event): event is Extract<UpEvent, { kind: 'step' }> => event.kind === 'step' && event.state === 'start').map(event => event.step);
  assert.deepEqual(started.slice(0, 7), throughOnboarding, 'the phases run in order after preflight');
}

test('unit:e2e-clean-host-npx-up-pinned — a plain error from the Herdr server leaves Herdr out and up runs control-plane through onboarding', async () => {
  const { result, events } = await upWithHerdr('npx-up-herdr-server-error', herdrStub({ server: async () => { throw new Error('herdr exited 1: no Herdr server on this host'); } }));
  assertPhases(result, events);
  assert.ok(events.some(event => event.kind === 'note' && /Herdr is left out of this install: Herdr setup failed: herdr exited 1/.test(event.text)), JSON.stringify(events));
  assert.equal(result.herdrAttach, null);
});

test('unit:e2e-clean-host-npx-up-pinned — a plain error recording the Herdr workspace leaves Herdr out and up runs control-plane through onboarding', async () => {
  const { result, events } = await upWithHerdr('npx-up-herdr-record-error', herdrStub({ record: async () => { throw new Error('master.json is not written yet'); } }));
  assertPhases(result, events);
  assert.ok(events.some(event => event.kind === 'note' && /Herdr is left out of this install/.test(event.text)), JSON.stringify(events));
  assert.equal(result.herdrAttach, null);
});

test('unit:e2e-clean-host-npx-up-pinned — a named Herdr server failure (no systemd user manager) leaves Herdr out and up runs control-plane through onboarding', async () => {
  const { result, events } = await upWithHerdr('npx-up-herdr-setup-failure', herdrStub({ server: async () => { throw new HerdrSetupFailure('server', 'systemctl --user daemon-reload exited 1: no systemd user manager on this host'); } }));
  assertPhases(result, events);
  assert.ok(events.some(event => event.kind === 'note' && /Herdr server failed: systemctl/.test(event.text)), JSON.stringify(events));
  assert.equal(result.herdrAttach, null);
});
