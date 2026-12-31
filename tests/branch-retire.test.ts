import { test } from 'node:test';
import assert from 'node:assert/strict';
import { readFile } from 'node:fs/promises';
import { join } from 'node:path';
import { git, gitRepo } from './helpers/git-repo.js';
import { runChild, type ChildRun } from '../src/child-runner.js';
import { deliveryRecordOf, retireConfiguredBranches, retireMergedBranches, type DeliveryRecord } from '../src/master/branch-retire.js';
import { branchRetireRemote } from '../src/daemon/cycle-merge-writer.js';
import { legacyName } from '../bin/legacy-names.mjs';

// Retiring delivered factory task branches: every test works in disposable local repositories with
// a bare origin on disk, so nothing outside the temporary directories is read or changed.

/** A task branch with one commit off main, merged into main unless `merge` is false; its head. */
function task(root: string, branch: string, merge = true) {
  git(root, 'checkout', '-q', '-b', branch, 'main');
  git(root, 'commit', '-q', '--allow-empty', '-m', `work on ${branch}`);
  const head = git(root, 'rev-parse', 'HEAD');
  git(root, 'checkout', '-q', 'main');
  if (merge) git(root, 'merge', '-q', '--no-ff', '-m', `deliver ${branch}`, branch);
  return head;
}
const delivered = (branch: string, head: string, extra: Partial<DeliveryRecord> = {}): DeliveryRecord =>
  ({ key: /gy-\d+/i.exec(branch)![0].toUpperCase(), branch, head, delivered: true, ...extra });
const branches = (root: string) => git(root, 'for-each-ref', '--format=%(refname:short)', 'refs/heads').split('\n').filter(Boolean).sort();
const remoteHeads = (root: string) => git(root, 'ls-remote', 'origin').split('\n').filter(Boolean).sort();
const named = (outcomes: { branch: string }[]) => outcomes.map(outcome => outcome.branch).sort();

test('unit:branch-retire — only delivered, unchanged, merged factory branches are retired, locally and on the remote separately, and a rerun does nothing', async () => {
  const { root } = await gitRepo({ label: 'branch-retire', files: { 'README.md': '# fixture\n' }, origin: true });
  const legacy = `${legacyName}/gy-12-1`, first = 'mainworks/gy-11-1', retirable = [first, legacy].sort();
  const heads = {
    first: task(root, first), legacy: task(root, legacy), moved: task(root, 'mainworks/gy-13-1'), unmerged: task(root, 'mainworks/gy-14-1', false),
    worktree: task(root, 'mainworks/gy-15-1'), leased: task(root, 'mainworks/gy-16-1'), openPr: task(root, 'mainworks/gy-17-1'),
    rollback: task(root, 'mainworks/gy-18-1'), undelivered: task(root, 'mainworks/gy-19-1'), unrecorded: task(root, 'mainworks/gy-20-1'), protected: task(root, 'mainworks/gy-21-1'),
  };
  task(root, 'feature/by-hand');
  // Concurrent work after delivery: the branch moved past the head that shipped.
  git(root, 'checkout', '-q', 'mainworks/gy-13-1'); git(root, 'commit', '-q', '--allow-empty', '-m', 'after delivery'); git(root, 'checkout', '-q', 'main');
  git(root, 'worktree', 'add', '-q', join(root, '.mainworks', 'worktrees', 'GY-15-1'), 'mainworks/gy-15-1');
  git(root, 'tag', 'v1', heads.first);
  git(root, 'update-ref', 'refs/mw/evidence/gy-11', heads.first);
  git(root, 'push', '-q', 'origin', '--all');
  const records: DeliveryRecord[] = [
    delivered(first, heads.first), delivered(legacy, heads.legacy), delivered('mainworks/gy-13-1', heads.moved), delivered('mainworks/gy-14-1', heads.unmerged),
    delivered('mainworks/gy-15-1', heads.worktree), delivered('mainworks/gy-16-1', heads.leased, { leased: true }), delivered('mainworks/gy-17-1', heads.openPr, { openPr: true }),
    delivered('mainworks/gy-18-1', heads.rollback, { rollback: true }), delivered('mainworks/gy-19-1', heads.undelivered, { delivered: false }), delivered('mainworks/gy-21-1', heads.protected),
  ];
  const options = { root, run: runChild, baseBranch: 'main', records: (keys: string[]) => records.filter(record => keys.includes(record.key)), protect: ['mainworks/gy-21-*'], remoteBranches: branchRetireRemote(root, runChild) };
  const before = branches(root), remoteBefore = remoteHeads(root);

  const preview = await retireMergedBranches({ ...options, scope: 'local', apply: false });
  assert.deepEqual(named(preview.eligible), retirable);
  const reasons = Object.fromEntries(preview.skipped.map(outcome => [outcome.branch, outcome.reason]));
  for (const [branch, reason] of Object.entries({ main: /^protected/, 'feature/by-hand': /^unknown/, 'mainworks/gy-13-1': /^tip moved/, 'mainworks/gy-14-1': /^unmerged/,
    'mainworks/gy-15-1': /^active worktree/, 'mainworks/gy-16-1': /live lease/, 'mainworks/gy-17-1': /^open pull request/, 'mainworks/gy-18-1': /rollback/,
    'mainworks/gy-19-1': /^not delivered/, 'mainworks/gy-20-1': /^unknown/, 'mainworks/gy-21-1': /^protected/ })) assert.match(reasons[branch] ?? '', reason, branch);
  assert.deepEqual(branches(root), before, 'a preview changes nothing');
  assert.equal(preview.manifest, null);

  const applied = await retireMergedBranches({ ...options, scope: 'local', apply: true });
  assert.deepEqual(named(applied.retired), retirable);
  assert.deepEqual(applied.failed, []);
  assert.deepEqual(branches(root), before.filter(branch => !retirable.includes(branch)));
  const manifest = JSON.parse(await readFile(applied.manifest!, 'utf8'));
  assert.deepEqual(manifest.entries.map((entry: { ref: string; oldId: string; outcome: string }) => [entry.ref, entry.oldId, entry.outcome]).sort(),
    [[`refs/heads/${first}`, heads.first, 'retired'], [`refs/heads/${legacy}`, heads.legacy, 'retired']].sort());
  assert.equal(git(root, 'rev-parse', `refs/mw/retired/local/${first}`), heads.first, 'the old id stays recoverable');
  assert.equal(git(root, 'rev-parse', 'v1'), heads.first, 'tags are kept');
  assert.equal(git(root, 'rev-parse', 'refs/mw/evidence/gy-11'), heads.first, 'evidence refs are kept');
  assert.deepEqual(remoteHeads(root), remoteBefore, 'the local scope leaves the remote alone');
  const again = await retireMergedBranches({ ...options, scope: 'local', apply: true });
  assert.deepEqual([again.eligible, again.retired, again.failed, again.manifest], [[], [], [], null], 'a rerun has nothing to do');

  const remotePreview = await retireMergedBranches({ ...options, scope: 'remote', remote: 'origin', apply: false });
  assert.deepEqual(named(remotePreview.eligible), retirable);
  assert.deepEqual(remoteHeads(root), remoteBefore, 'a remote preview changes nothing');
  const remoteApplied = await retireMergedBranches({ ...options, scope: 'remote', remote: 'origin', apply: true });
  assert.deepEqual(named(remoteApplied.retired), retirable);
  const remoteAfter = remoteHeads(root);
  assert.deepEqual(remoteAfter, remoteBefore.filter(line => !retirable.some(branch => line.endsWith(`\trefs/heads/${branch}`))), 'only the two are deleted and nothing is created');
  assert.ok(!remoteAfter.some(line => /\trefs\/(?:mw|mainworks)\//.test(line)), 'no recovery ref is pushed');
  assert.equal(git(root, 'rev-parse', `refs/mw/retired/origin/${legacy}`), heads.legacy);
  const remoteAgain = await retireMergedBranches({ ...options, scope: 'remote', remote: 'origin', apply: true });
  assert.deepEqual([remoteAgain.eligible, remoteAgain.retired, remoteAgain.manifest], [[], [], null]);
});

test('unit:branch-retire — work that moves a branch during the run fails that branch alone, locally and on the remote', async () => {
  const { root } = await gitRepo({ label: 'branch-retire-race', files: { 'README.md': '# fixture\n' }, origin: true });
  const a = task(root, 'mainworks/gy-31-1'), b = task(root, 'mainworks/gy-32-1'), later = task(root, 'mainworks/gy-33-1', false);
  git(root, 'push', '-q', 'origin', '--all');
  const records = [delivered('mainworks/gy-31-1', a), delivered('mainworks/gy-32-1', b)];
  const run: ChildRun = (command, args, options) => {
    if (args.includes('-d') && args.includes('refs/heads/mainworks/gy-31-1')) git(root, 'update-ref', 'refs/heads/mainworks/gy-31-1', later);
    if (args[2] === 'push' && args.includes(':refs/heads/mainworks/gy-32-1')) git(root, 'push', '-q', '--force', 'origin', `${later}:refs/heads/mainworks/gy-32-1`);
    return runChild(command, args, options);
  };
  const base = { root, run, baseBranch: 'main', records: () => records, apply: true, remoteBranches: branchRetireRemote(root, run) };
  const local = await retireMergedBranches({ ...base, scope: 'local' });
  assert.deepEqual(named(local.retired), ['mainworks/gy-32-1']);
  assert.deepEqual(named(local.failed), ['mainworks/gy-31-1']);
  assert.ok(local.failed[0].reason, 'the failure is reported with git\'s reason');
  assert.equal(git(root, 'rev-parse', 'refs/heads/mainworks/gy-31-1'), later, 'the moved branch keeps the new work');
  const manifest = JSON.parse(await readFile(local.manifest!, 'utf8'));
  assert.deepEqual(Object.fromEntries(manifest.entries.map((entry: { branch: string; outcome: string }) => [entry.branch, entry.outcome])), { 'mainworks/gy-31-1': 'failed', 'mainworks/gy-32-1': 'retired' });
  const remote = await retireMergedBranches({ ...base, scope: 'remote', remote: 'origin' });
  assert.deepEqual(named(remote.retired), ['mainworks/gy-31-1']);
  assert.deepEqual(named(remote.failed), ['mainworks/gy-32-1']);
  assert.ok(git(root, 'ls-remote', 'origin', 'refs/heads/mainworks/gy-32-1').startsWith(later), 'the remote branch keeps the new work');
});

test('unit:branch-retire — a repository with no task branches, or no such remote, retires nothing and says why', async () => {
  const { root } = await gitRepo({ label: 'branch-retire-none', files: { 'README.md': '# fixture\n' } });
  let asked = 0;
  const records = () => { asked++; return []; };
  const report = await retireMergedBranches({ root, run: runChild, baseBranch: 'main', scope: 'local', apply: true, records });
  assert.deepEqual([report.eligible, report.retired, report.failed, report.manifest], [[], [], [], null]);
  assert.deepEqual(named(report.skipped), ['main']);
  assert.equal(asked, 0, 'no record is read when no branch could be retired');
  const remote = await retireMergedBranches({ root, run: runChild, baseBranch: 'main', scope: 'remote', remote: 'origin', apply: true, records, remoteBranches: branchRetireRemote(root, runChild) });
  assert.deepEqual(remote.retired, []);
  assert.match(remote.failed[0]?.reason ?? '', /listing the branches on origin failed/);
  const unported = await retireMergedBranches({ root, run: runChild, baseBranch: 'main', scope: 'remote', remote: 'origin', apply: true, records });
  assert.deepEqual(unported.retired, []);
  assert.match(unported.failed[0]?.reason ?? '', /no remote port/, 'without the merge writer\'s remote port a remote is never read or changed');
});

test('unit:branch-retire — the loop\'s post-delivery cleanup reads delivery from the control plane\'s items and retires local and remote branches separately', async () => {
  const { root } = await gitRepo({ label: 'branch-retire-loop', files: { 'README.md': '# fixture\n' }, origin: true });
  const shipped = task(root, 'mainworks/gy-41-1'), merging = task(root, 'mainworks/gy-42-1');
  git(root, 'push', '-q', 'origin', '--all');
  const future = new Date(Date.now() + 3_600_000).toISOString();
  const items: Record<string, unknown> = {
    'GY-41': { key: 'GY-41', stage: 'done', delivery: { mergeSha: git(root, 'rev-parse', 'main') }, candidate: { sha: shipped, branch: 'mainworks/gy-41-1' }, lease: null, observation: null },
    'GY-42': { key: 'GY-42', stage: 'merge', candidate: { sha: merging, branch: 'mainworks/gy-42-1' }, lease: { expiresAt: future }, observation: null },
  };
  const remoteBefore = remoteHeads(root);
  const reports = await retireConfiguredBranches({ root, run: runChild, baseBranch: 'main', remote: 'origin', remoteBranches: branchRetireRemote(root, runChild), lookup: async key => items[key] ?? null });
  assert.deepEqual(reports.map(report => [report.scope, named(report.retired)]), [['local', ['mainworks/gy-41-1']], ['remote', ['mainworks/gy-41-1']]]);
  for (const report of reports) assert.match(report.skipped.find(outcome => outcome.branch === 'mainworks/gy-42-1')?.reason ?? '', /^not delivered/);
  assert.deepEqual(remoteHeads(root), remoteBefore.filter(line => !line.endsWith('\trefs/heads/mainworks/gy-41-1')));
});

test('unit:branch-retire — a delivery record holds only when the item was delivered from its candidate head', () => {
  const now = Date.parse('2026-12-01T00:00:00Z'), head = 'a'.repeat(40);
  const item = { key: 'GY-51', stage: 'done', delivery: { mergeSha: 'm'.repeat(40) }, candidate: { sha: head, branch: 'mainworks/gy-51-1' }, lease: null, observation: null };
  assert.deepEqual(deliveryRecordOf(item, now), { key: 'GY-51', branch: 'mainworks/gy-51-1', head, delivered: true, leased: false, openPr: false, rollback: false });
  assert.equal(deliveryRecordOf({ ...item, mergeLedger: { head: 'b'.repeat(40), mergeSha: 'm'.repeat(40) } }, now)?.delivered, false, 'another head landed');
  assert.equal(deliveryRecordOf({ ...item, stage: 'merge' }, now)?.delivered, false);
  assert.equal(deliveryRecordOf({ ...item, lease: { expiresAt: '2026-12-02T00:00:00Z' } }, now)?.leased, true);
  assert.equal(deliveryRecordOf({ ...item, observation: { revertedDelivery: { sha: 'x' } } }, now)?.rollback, true);
  assert.equal(deliveryRecordOf({ key: 'GY-52', stage: 'done' }, now), null, 'an item with no candidate branch names nothing');
});

test('unit:branch-retire — a branch recreated at a new tip never overwrites an earlier recovery ref, an unchanged retry reuses it, and a full collision keeps the branch', async () => {
  const { root } = await gitRepo({ label: 'branch-retire-collision', files: { 'README.md': '# fixture\n' } });
  const branch = 'mainworks/gy-11-1', kept = `refs/mw/retired/local/${branch}`;
  let records: DeliveryRecord[] = [];
  const options = { root, run: runChild, baseBranch: 'main', records: () => records, scope: 'local' as const, apply: true };
  const first = task(root, branch);
  records = [delivered(branch, first)];
  assert.deepEqual(named((await retireMergedBranches(options)).retired), [branch]);
  assert.equal(git(root, 'rev-parse', kept), first);
  git(root, 'update-ref', 'refs/mw/evidence/gy-11', first);
  // The same branch name comes back at a new merged tip with its own delivery record.
  const second = task(root, branch), alt = `${kept}-${second.slice(0, 12)}`;
  records = [delivered(branch, second)];
  const again = await retireMergedBranches(options);
  assert.deepEqual([named(again.retired), again.failed], [[branch], []]);
  assert.equal(git(root, 'rev-parse', kept), first, 'the first recovery ref is unchanged');
  assert.equal(git(root, 'rev-parse', alt), second, 'the second tip has its own recovery ref');
  assert.equal(JSON.parse(await readFile(again.manifest!, 'utf8')).entries[0].kept, alt);
  // An unchanged retry of the same tip reuses the ref that already holds it.
  git(root, 'update-ref', `refs/heads/${branch}`, second);
  assert.deepEqual(named((await retireMergedBranches(options)).retired), [branch]);
  assert.deepEqual([git(root, 'rev-parse', kept), git(root, 'rev-parse', alt)], [first, second]);
  // Every recovery name already taken by another id: the branch is kept and the failure reported.
  const third = task(root, branch), taken = `${kept}-${third.slice(0, 12)}`;
  records = [delivered(branch, third)];
  git(root, 'update-ref', taken, first);
  const blocked = await retireMergedBranches(options);
  assert.deepEqual([named(blocked.retired), named(blocked.failed)], [[], [branch]]);
  assert.match(blocked.failed[0]?.reason ?? '', /recovery refs/);
  assert.equal(git(root, 'rev-parse', `refs/heads/${branch}`), third, 'the branch is kept');
  assert.deepEqual([kept, alt, taken, 'refs/mw/evidence/gy-11'].map(ref => git(root, 'rev-parse', ref)), [first, second, first, first], 'every refs/mw ref is preserved');
});

test('unit:branch-retire — a remote branch recreated at a new tip keeps the first recovery ref', async () => {
  const { root } = await gitRepo({ label: 'branch-retire-remote-collision', files: { 'README.md': '# fixture\n' }, origin: true });
  const branch = 'mainworks/gy-61-1', kept = `refs/mw/retired/origin/${branch}`;
  const first = task(root, branch);
  git(root, 'push', '-q', 'origin', '--all');
  let records = [delivered(branch, first)];
  const options = { root, run: runChild, baseBranch: 'main', records: () => records, scope: 'remote' as const, remote: 'origin', apply: true, remoteBranches: branchRetireRemote(root, runChild) };
  assert.deepEqual(named((await retireMergedBranches(options)).retired), [branch]);
  assert.equal(git(root, 'rev-parse', kept), first);
  const second = task(root, 'mainworks/gy-62-1');
  git(root, 'push', '-q', 'origin', 'main', `${second}:refs/heads/${branch}`);
  records = [delivered(branch, second)];
  const again = await retireMergedBranches(options);
  assert.deepEqual([named(again.retired), again.failed], [[branch], []]);
  assert.equal(git(root, 'rev-parse', kept), first, 'the first recovery ref is unchanged');
  assert.equal(git(root, 'rev-parse', `${kept}-${second.slice(0, 12)}`), second);
  assert.equal(git(root, 'ls-remote', 'origin', `refs/heads/${branch}`), '', 'the remote branch is gone');
});
