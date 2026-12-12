// GY-5754 AC-1: e2e/cases/create-work-item.json's steps live in area cases, unchanged, and every
// reference to e2e:create-work-item names a new case.
// GY-5754 AC-2: a change only the slots-and-hosts step files reach selects only that area's case.
import { test } from 'node:test';
import assert from 'node:assert/strict';
import { execFileSync } from 'node:child_process';
import { existsSync, readdirSync, readFileSync } from 'node:fs';
import { join } from 'node:path';
import { loadCases } from '../src/e2e/case.js';
import { temporaryDirectory } from './helpers/temp-dirs.js';
import { reachedReleaseCases } from '../src/merge-writer/worker-check.js';

const root = process.cwd();
const areas = [
  'work-item-intake', 'slots-and-hosts', 'planner', 'release-gate', 'reviews', 'accounts',
  'loop-and-status', 'sre-and-faults', 'install-and-deploy', 'worktrees', 'knowledge-and-guides', 'ui', 'trial-and-e2e',
];
const gitText = (...args: string[]) => execFileSync('git', ['-C', root, ...args], { encoding: 'utf8' });
const git = (...args: string[]) => gitText(...args).trim();
const config = () => JSON.parse(readFileSync(join(root, 'mainworks.json'), 'utf8')) as { gate?: { core?: string[] } };

test('e2e:create-work-item-split — the area cases hold every step of the old case unchanged, each runs in the gate core, and no reference keeps the old id', async () => {
  assert.equal(existsSync(join(root, 'e2e/cases/create-work-item.json')), false, 'the one big case file is replaced');
  const deletion = git('log', '-1', '--format=%H', '--diff-filter=D', '--', 'e2e/cases/create-work-item.json');
  assert.ok(deletion, 'this history holds the commit that removed e2e/cases/create-work-item.json');
  const before = `${deletion}^`;
  // One archive read holds the old case and every step file, without a `git show` per file.
  const past = await temporaryDirectory('gy-5754-before');
    const archive = join(past, 'before.tar');
    execFileSync('git', ['-C', root, 'archive', '--format=tar', `--output=${archive}`, before, 'e2e/cases/create-work-item.json', 'e2e/cases/create-work-item.d']);
    execFileSync('tar', ['-xf', archive, '-C', past]);
  const oldCase = JSON.parse(readFileSync(join(past, 'e2e/cases/create-work-item.json'), 'utf8')) as { steps: unknown[] };
  const oldStepFiles = readdirSync(join(past, 'e2e/cases/create-work-item.d')).filter(name => name.endsWith('.json')).sort();
  assert.ok(oldStepFiles.length > 0, 'the old case had step files');
  const shipped = await loadCases(root);
  const byId = new Map(shipped.map(entry => [entry.definition.id, entry] as const));
  const core = config().gate?.core ?? [];
  for (const area of areas) {
    const entry = byId.get(area);
    assert.ok(entry, `the repository ships the ${area} area case`);
    assert.ok(entry.definition.steps.length > 0, `${area} holds steps`);
    assert.ok(core.includes(area), `gate.core runs the ${area} area case`);
  }
  // Every old step file moved unchanged into one area case's step directory.
  const newStepFiles = new Map<string, string>();
  for (const entry of shipped) {
    const directory = `e2e/cases/${entry.definition.id}.d`;
    if (!existsSync(join(root, directory))) continue;
    for (const name of readdirSync(join(root, directory)).filter(name => name.endsWith('.json'))) newStepFiles.set(`${directory}/${name}`, readFileSync(join(root, directory, name), 'utf8'));
  }
  // AC-1 renames the criteria, descriptions and ids naming e2e:create-work-item to the new cases; nothing else in a step changes.
  const renamed = (step: unknown) => JSON.stringify(step)
    .replaceAll('e2e:create-work-item', 'e2e:work-item-intake')
    .replaceAll('the create-work-item E2E case', 'the work-item-intake E2E case');
  const oldAll = [...oldCase.steps];
  for (const name of oldStepFiles) {
    const text = readFileSync(join(past, 'e2e/cases/create-work-item.d', name), 'utf8'), step = JSON.parse(text);
    oldAll.push(step);
    const matches = [...newStepFiles].filter(([path, held]) => held === text && !path.startsWith('e2e/cases/create-work-item'));
    assert.ok(matches.length <= 1, `${name} is held at most once`);
    if (matches.length === 1) {
      const area = matches[0]![0].slice('e2e/cases/'.length).split('.d/')[0]!;
      assert.ok(areas.includes(area), `${name} lives in an area case, not ${area}`);
    } else {
      // One step of each area case holds its first step inline, so its file is gone and the step itself is compared below.
      const held = JSON.stringify(step);
      assert.ok(shipped.filter(entry => areas.includes(entry.definition.id)).some(entry => entry.definition.steps.some(candidate => JSON.stringify(candidate) === held || renamed(candidate) === held)), `${name} is held unchanged by an area case inline or in its step directory`);
    }
  }
  const newAll = shipped.filter(entry => areas.includes(entry.definition.id)).flatMap(entry => entry.definition.steps);
  const sorted = (list: unknown[], map: (step: unknown) => string) => [...list].map(map).sort();
  // Later items add their own step files to the area cases (GY-5798, GY-5833): every original step stays exact and once,
  // and the only other steps are those new files, so nothing else in the catalog drifts.
  const added = [...newStepFiles].filter(([path]) => areas.some(area => path.startsWith(`e2e/cases/${area}.d/`)) && !oldStepFiles.includes(path.split('/').at(-1)!)).map(([, text]) => JSON.parse(text));
  assert.deepEqual(sorted(newAll, step => JSON.stringify(step)), sorted([...oldAll, ...added], renamed), 'the area cases hold every original step unchanged, the step files later items added, and no other');
  // No criteria, gate core list or doc keeps the old case id.
  assert.equal(core.includes('create-work-item'), false, 'gate.core names the new cases, not the old one');
  let stale = '';
  try { stale = gitText('grep', '-I', '-l', '-E', '-e', 'e2e:create-work-item([^a-z-]|$)', '-e', 'e2e/cases/create-work-item\\.json', '-e', 'e2e/cases/create-work-item\\.d', 'HEAD', '--', 'src', 'e2e', 'mainworks.json', 'README.md', 'docs').trim(); }
  catch (error) { if ((error as { status?: number }).status !== 1) throw error; }
  assert.equal(stale, '', `no criteria, gate core list or doc keeps the old case reference:\n${stale}`);
});

test('e2e:create-work-item-split — a change only the slots-and-hosts step files reach selects only the slots-and-hosts case', async () => {
  const head = git('rev-parse', 'HEAD');
  const shipped = await loadCases(root);
  const byId = new Map(shipped.map(entry => [entry.definition.id, entry] as const));
  const core = config().gate?.core ?? [];
  const testsOf = (steps: readonly { kind: string; run?: string }[]) => new Set(steps.flatMap(step =>
    step.kind === 'command' ? step.run?.match(/(?:tests|browser-tests)\/[\w./-]+\.(?:test|spec)\.[cm]?[jt]sx?/g) ?? [] : []));
  const slotTests = testsOf(byId.get('slots-and-hosts')!.definition.steps);
  assert.ok(slotTests.size > 0, 'the slots-and-hosts case runs checkout tests');
  const otherTests = new Set(core.filter(id => id !== 'slots-and-hosts').flatMap(id => [...testsOf(byId.get(id)!.definition.steps)]));
  // The repository files those tests import or read, as the change's files.
  // GY-5820: a guarded step may name a checkout test that was retired; it reaches no source file, as it runs nothing.
  const mentions = (test: string) => new Set([...(existsSync(join(root, test)) ? readFileSync(join(root, test), 'utf8') : '').matchAll(/src\/[\w./-]+\.[cm]?[jt]sx?/g)].map(match => {
    const path = match[0];
    if (existsSync(join(root, path))) return path;
    const typed = path.replace(/\.js$/, '.ts');
    return existsSync(join(root, typed)) ? typed : null;
  }).filter((path): path is string => path !== null));
  const reach = (tests: Iterable<string>) => new Set([...tests].flatMap(test => [...mentions(test)]));
  const others = reach(otherTests), candidates = [...reach(slotTests)].filter(file => !others.has(file));
  assert.ok(candidates.length > 0, 'some source file is reached only by the slots-and-hosts step files');
  // Selection is monotone in the changed files: one call over every file only those step files reach proves each change among them selects the one area case.
  assert.deepEqual(await reachedReleaseCases(root, head, candidates), ['slots-and-hosts'], `a change reaching only the slots-and-hosts step files selects only that case: ${candidates.join(', ')}`);
});
