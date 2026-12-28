import { test } from 'node:test';
import assert from 'node:assert/strict';
import { execFileSync } from 'node:child_process';
import { writeFileSync } from 'node:fs';
import { join } from 'node:path';
import { defaultGit, extractArchitecture, type ArchitectureDocument, type Git } from '../src/architecture/extract.js';
import { gitRepo } from './helpers/git-repo.js';
import { temporaryDirectory } from './helpers/temp-dirs.js';

// Release #6234: recent items were read from only the newest 300 first-parent commits, so a run of
// unrelated commits pushed a component's merges out of the window. This builds real Git history in
// a disposable repository with more than 300 unrelated commits after the component's merges.

test('unit:recent-history-depth — recent merged items survive a run of more than 300 unrelated commits, cold and incremental', async () => {
  const repo = await gitRepo({
    label: 'recent-history-depth',
    files: {
      'package.json': JSON.stringify({ name: 'depth-app' }),
      'src/merge-writer/executor.ts': 'export function mergeOne() { return 0; }\n',
      'src/other/util.ts': 'export function other() { return 0; }\n',
      'notes/log.txt': 'start\n',
    },
  });
  const mergeChange = (key: string, title: string, path: string, content: string) => {
    const branch = `branch-${key.toLowerCase()}`;
    repo.git('checkout', '-q', '-b', branch);
    writeFileSync(join(repo.root, path), content);
    repo.git('add', '-A');
    repo.git('commit', '-qm', `${key}: ${title}`);
    repo.git('checkout', '-q', 'main');
    repo.git('merge', '-q', '--no-ff', branch, '-m', `Merge ${key}: ${title}`);
  };
  /** Appends `count` real unrelated commits (each edits notes/log.txt) to main through git fast-import. */
  const unrelated = (count: number, label: string) => {
    const parent = repo.git('rev-parse', 'HEAD');
    let stream = '';
    for (let i = 0; i < count; i++) {
      const message = `${label} unrelated change ${i}\n`;
      const content = `${label} ${i}\n`;
      stream += `commit refs/heads/main\ncommitter t <t@t> ${1700000000 + i} +0000\ndata ${Buffer.byteLength(message)}\n${message}`
        + `${i === 0 ? `from ${parent}\n` : ''}M 100644 inline notes/log.txt\ndata ${Buffer.byteLength(content)}\n${content}\n`;
    }
    execFileSync('git', ['-C', repo.root, 'fast-import', '--quiet'], { input: stream });
    repo.git('reset', '-q', '--hard', 'main');
    return repo.git('rev-parse', 'HEAD');
  };
  const gitOut = (...args: string[]) => execFileSync('git', ['-C', repo.root, ...args], { encoding: 'utf8' });

  for (let n = 1; n <= 6; n++) mergeChange(`GY-${n}`, `merge writer change ${n}`, 'src/merge-writer/executor.ts', `export function mergeOne() { return ${n}; }\n`);
  mergeChange('GY-50', 'other change one', 'src/other/util.ts', 'export function other() { return 1; }\n');
  for (let n = 7; n <= 12; n++) mergeChange(`GY-${n}`, `merge writer change ${n}`, 'src/merge-writer/executor.ts', `export function mergeOne() { return ${n}; }\n`);
  mergeChange('GY-51', 'other change two', 'src/other/util.ts', 'export function other() { return 2; }\n');
  const tip1 = unrelated(320, 'a');
  assert.ok(Number(gitOut('rev-list', '--count', '--first-parent', `${tip1}`).trim()) > 320);

  const cacheDir = await temporaryDirectory('recent-history-depth-cache');
  let logCalls = 0;
  const inner = defaultGit(repo.root);
  const countingGit: Git = (args, input) => {
    if (args.includes('log')) logCalls++;
    return inner(args, input);
  };
  const mw = (doc: ArchitectureDocument) => doc.components.find(component => component.name === 'src/merge-writer')!;
  const other = (doc: ArchitectureDocument) => doc.components.find(component => component.name === 'src/other')!;
  const checkItems = (doc: ArchitectureDocument, expected: string[]) => {
    const recent = mw(doc).recent;
    assert.deepEqual(recent.map(item => item.key), expected, 'newest first, limited to ten');
    assert.equal(new Set(recent.map(item => item.sha)).size, recent.length, 'no duplicates');
    for (const item of recent) {
      assert.equal(gitOut('show', '-s', '--format=%s', item.sha).trim(), `Merge ${item.key}: ${item.title}`);
      const touched = gitOut('diff-tree', '--no-commit-id', '--name-only', '-r', `${item.sha}^1`, item.sha).split('\n').filter(Boolean);
      assert.ok(touched.some(path => path.startsWith('src/merge-writer/')), `${item.key} touches src/merge-writer/`);
    }
  };
  const expected = (newest: number) => Array.from({ length: 10 }, (_, index) => `GY-${newest - index}`);

  // Cold: the matching merges sit beyond position 300.
  const cold = await extractArchitecture({ repo: repo.root, revision: tip1, cacheDir, git: countingGit });
  checkItems(cold, expected(12));
  assert.deepEqual(other(cold).recent.map(item => item.key), ['GY-51', 'GY-50']);
  assert.ok(logCalls <= 4, `bounded history reads, got ${logCalls} log calls`);

  // Incremental across another run of unrelated commits keeps the same items.
  const tip2 = unrelated(310, 'b');
  const incremental = await extractArchitecture({ repo: repo.root, revision: tip2, previous: cold, cacheDir, git: countingGit });
  checkItems(incremental, expected(12));
  assert.deepEqual(other(incremental).recent.map(item => item.key), ['GY-51', 'GY-50']);

  // A previous document from the old shallow window (too few or no items) is refilled from history.
  const stale = structuredClone(cold);
  for (const component of stale.components) component.recent = component.name === 'src/merge-writer' ? component.recent.slice(0, 3) : [];
  const refilled = await extractArchitecture({ repo: repo.root, revision: tip2, previous: stale, cacheDir, git: countingGit });
  checkItems(refilled, expected(12));
  assert.deepEqual(other(refilled).recent.map(item => item.key), ['GY-51', 'GY-50']);
  const sameRevision = await extractArchitecture({ repo: repo.root, revision: tip1, previous: stale, cacheDir, git: countingGit });
  checkItems(sameRevision, expected(12));

  // A new merge after the run comes first; incremental and cold agree.
  mergeChange('GY-13', 'merge writer change 13', 'src/merge-writer/executor.ts', 'export function mergeOne() { return 13; }\n');
  const tip3 = unrelated(305, 'c');
  const advanced = await extractArchitecture({ repo: repo.root, revision: tip3, previous: incremental, cacheDir, git: countingGit });
  checkItems(advanced, expected(13));
  const coldAdvanced = await extractArchitecture({ repo: repo.root, revision: tip3, cacheDir, git: countingGit });
  assert.deepEqual(mw(coldAdvanced).recent, mw(advanced).recent, 'cold and incremental agree');
  assert.deepEqual(other(coldAdvanced).recent, other(advanced).recent);
});
