import { test } from 'node:test';
import assert from 'node:assert/strict';
import { mkdir, writeFile } from 'node:fs/promises';
import { join, resolve } from 'node:path';
import type { Work } from '../src/model.js';
import { plannerPrompt } from '../src/daemon/planner.js';
import { loadMasterConfig, masterSettingsFromArgs, saveMasterSettings } from '../src/master/config.js';
import { makeWork as sharedMakeWork, plannerCycleFixture, plannerMasterConfig, plannerMasterStatus } from './helpers/planner-fixture.js';
import { gitRepo } from './helpers/git-repo.js';
import { temporaryDirectory } from './helpers/temp-dirs.js';

const proof = 'integration:planner-global-wip-cap';
const start = Date.parse('2026-12-04T10:00:00Z');

const makeWork = (key: string, overrides: Partial<Work> = {}) => sharedMakeWork(key, overrides, start);

const makeOpenBacklog = (count: number, readyCount = 2): Work[] =>
  Array.from({ length: count }, (_, i) => {
    const num = 5000 + i;
    const isReady = i < readyCount;
    return makeWork(`GY-${num}`, {
      title: `Open backlog item ${i + 1}`,
      stage: 'backlog',
      ready: isReady,
      criteria: isReady ? [{ id: 'AC-1', text: 'Works', proofs: ['e2e:fixture'] }] : [],
    });
  });

const makeDoneItems = (count: number): Work[] =>
  Array.from({ length: count }, (_, i) =>
    makeWork(`GY-${4000 + i}`, {
      title: `Done item ${i + 1}`,
      stage: 'done',
      ready: false,
    }),
  );

const singleDraftOutput = JSON.stringify([
  { title: 'High-leverage item', why: 'Improves merge flow.', simplest: 'Smallest targeted change.' },
]);

test(`${proof} — plannerStep skips filing drafts above default WIP cap (25), records skip reason in planner.lastRun.result, and resumes once WIP drops to cap`, async () => {
  const work = [...makeOpenBacklog(26, 2), ...makeDoneItems(5)];
  const f = await plannerCycleFixture({
    label: 'planner-wip-cap-default',
    repository: 'owner/planner-wip-cap-default',
    start,
    work,
    workers: 4,
    plannerOutput: singleDraftOutput,
  });

  await f.cycle();
  assert.equal(f.prompts.length, 0, 'does not launch planner when open items (26) exceed default cap (25)');
  assert.equal(f.createdPayloads.length, 0, 'files no drafts when open items exceed default cap');
  assert.ok(f.state.planner, 'records planner run entry on WIP cap skip');
  assert.match(f.state.planner!.result, /^Skipped:.*26.*25/, `records clear skip reason with open count and cap (got: ${f.state.planner!.result})`);
  assert.equal(f.state.planner!.failures, 0, 'WIP cap skip is not counted as a failure');
  assert.equal(f.state.planner!.nextAt, null, 'WIP cap skip sets no failure backoff');

  const status = await plannerMasterStatus(f.config, f.state, f.work(), f.now());
  assert.equal((status.planner as { lastRun?: { result?: string } }).lastRun?.result, f.state.planner!.result, 'master status exposes skip reason in planner.lastRun.result');

  // Drop one open item to done so open WIP is at cap (25), advance past hold window, and verify planner runs.
  f.setWork([
    ...makeOpenBacklog(25, 2),
    ...makeDoneItems(6),
  ]);
  f.advance(31);
  await f.cycle();
  assert.equal(f.prompts.length, 1, 'launches planner once open WIP drops to cap (25), ignoring done items');
  assert.equal(f.createdPayloads.length, 1, 'files draft when open WIP is at cap');
  assert.ok(f.prompts[0]!.includes('GY-5024: Open backlog item 25'), 'prompt includes item 25 (beyond old 20-item slice)');
});

test(`${proof} — plannerWipCap is configurable via master config (tighter cap skips, higher cap allows and passes all open items to prompt)`, async () => {
  const scratch = await temporaryDirectory('planner-wip-cap-config');
  const repo = join(scratch, 'repo');
  await mkdir(join(repo, '.mainworks'), { recursive: true });
  await gitRepo({ root: repo });
  const credentialFile = join(scratch, 'coordinator.token');
  await writeFile(credentialFile, 'coordinator-token-'.padEnd(40, 'x'), { mode: 0o600 });
  const initialConfig = plannerMasterConfig(repo, {
    repository: 'owner/planner-wip-cap-config',
    workers: 4,
    credentialFile,
    cliPath: resolve('bin/mainworks.mjs'),
  });
  await writeFile(join(repo, '.mainworks', 'master.json'), JSON.stringify(initialConfig, null, 2));

  // Set tighter cap (5) via masterSettingsFromArgs + saveMasterSettings.
  const tightSettings = masterSettingsFromArgs(['plannerWipCap=5']);
  await saveMasterSettings(repo, tightSettings);
  const tightConfig = await loadMasterConfig(repo);
  assert.equal(tightConfig.run.plannerWipCap, 5, 'persists plannerWipCap=5');

  const tightFixture = await plannerCycleFixture({
    label: 'planner-wip-cap-tight',
    directory: repo,
    config: tightConfig,
    start,
    work: makeOpenBacklog(6, 2),
    plannerOutput: singleDraftOutput,
  });
  await tightFixture.cycle();
  assert.equal(tightFixture.prompts.length, 0, 'skips planner when 6 open items exceed configured cap 5');
  assert.match(tightFixture.state.planner?.result ?? '', /^Skipped:.*6.*5/, 'records configured cap in skip reason');

  // Raise cap to 40 so 30 open items are within cap and all 30 appear in the planner prompt.
  await saveMasterSettings(repo, masterSettingsFromArgs(['plannerWipCap=40']));
  const highConfig = await loadMasterConfig(repo);
  assert.equal(highConfig.run.plannerWipCap, 40, 'persists plannerWipCap=40');

  const highFixture = await plannerCycleFixture({
    label: 'planner-wip-cap-high',
    directory: repo,
    config: highConfig,
    start,
    work: makeOpenBacklog(30, 2),
    plannerOutput: singleDraftOutput,
  });
  await highFixture.cycle();
  assert.equal(highFixture.prompts.length, 1, 'launches planner when 30 open items are within configured cap 40');
  for (let i = 0; i < 30; i++) {
    assert.ok(
      highFixture.prompts[0]!.includes(`GY-${5000 + i}: Open backlog item ${i + 1}`),
      `prompt includes open item ${i + 1} of 30`,
    );
  }

  // Clearing plannerWipCap reverts to default (undefined in config -> 25 at runtime).
  await saveMasterSettings(repo, masterSettingsFromArgs(['plannerWipCap=']));
  const clearedConfig = await loadMasterConfig(repo);
  assert.equal(clearedConfig.run.plannerWipCap, undefined, 'clearing plannerWipCap removes override');

  // Invalid cap (0) is rejected by schema validation.
  await assert.rejects(() => saveMasterSettings(repo, masterSettingsFromArgs(['plannerWipCap=0'])), 'rejects plannerWipCap=0');
});

test(`${proof} — plannerPrompt passes all open item keys/titles (121 items) rather than truncating at 20, and compactly bounds long titles and extreme backlogs`, () => {
  const open121 = Array.from({ length: 121 }, (_, i) => `GY-${6000 + i}: Open backlog task number ${i + 1}`);
  const prompt121 = plannerPrompt({ brief: 'Keep flow steady.', flow6h: null, openTitles: open121, now: start });
  for (const entry of open121) {
    assert.ok(prompt121.includes(`- ${entry}`), `prompt includes ${entry}`);
  }

  // Multiline and overly long titles are compacted onto a single bounded line.
  const longTitle = `GY-7001: ${'very long title '.repeat(20)}\nsecond line`;
  const promptLong = plannerPrompt({ brief: 'Keep flow steady.', flow6h: null, openTitles: [longTitle], now: start });
  const openLine = promptLong.split('\n').find(line => line.startsWith('- GY-7001:'));
  assert.ok(openLine, 'long open item is present');
  assert.ok(openLine!.length <= 122, `long open item is compactly bounded (got ${openLine!.length} chars)`);
  assert.ok(openLine!.endsWith('…'), 'truncated long open title ends with ellipsis');

  // Extreme backlog (400 long items) stays compactly bounded with a summary tail.
  const open400 = Array.from({ length: 400 }, (_, i) => `GY-${8000 + i}: ${'x'.repeat(100)}`);
  const prompt400 = plannerPrompt({ brief: 'Keep flow steady.', flow6h: null, openTitles: open400, now: start });
  const sectionStart = prompt400.indexOf('Currently open items (do not duplicate):');
  assert.ok(sectionStart >= 0, 'open items heading is present');
  const openSection = prompt400.slice(sectionStart);
  assert.ok(openSection.length <= 26_000, `extreme open section stays compactly bounded (got ${openSection.length} chars)`);
  assert.match(openSection, /more open items/, 'extreme backlog notes remaining open items count');
});
