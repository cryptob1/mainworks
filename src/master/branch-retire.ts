// Concern: retiring factory-owned task branches a trusted delivery record says landed — previewed, or applied at their expected old ids behind a manifest that restores them.
import { randomUUID } from 'node:crypto';
import { mkdir, writeFile } from 'node:fs/promises';
import { resolve } from 'node:path';
import { legacyName } from '../../bin/legacy-names.mjs';
import type { ChildRun } from '../child-runner.js';
import { branchHolders } from '../worktree-holders.js';

/*
 * Every attempt creates a local `mainworks/gy-N-E` branch (an install from before the rename used
 * its former name as the prefix), and an install that pushed them left them on its remote too.
 * Once the item is delivered such a branch holds nothing main does not. It is retired only when
 * the control plane's own record says its item was delivered from exactly the tip the branch still
 * holds, and current main contains that tip; every other branch is kept and named with the reason.
 * Local branches and one configured remote are retired separately, each deletion naming the old id
 * it expects, so a branch that moved meanwhile fails alone. Before any deletion the old ids are
 * written to a manifest under the common git dir and kept as `refs/mw/retired/<scope>/<branch>`,
 * which nothing pushes. Tags, `refs/mw/*` and every other ref are never touched, and nothing is
 * ever created on a remote.
 */

const factoryBranch = new RegExp(`^(?:mainworks|${legacyName})/(gy-\\d+)-\\d+$`, 'i');
const factoryKey = (branch: string) => factoryBranch.exec(branch)?.[1].toUpperCase() ?? null;
const rollbackName = (branch: string) => /(?:^|[\/_-])(?:revert|rollback)(?:[\/_-]|$)/i.test(branch);

/** What the control plane recorded about the item a factory branch belongs to. */
export interface DeliveryRecord { key: string; branch: string; head: string; delivered: boolean; leased?: boolean; openPr?: boolean; rollback?: boolean }

/** One branch in a report: its name, full ref, the id it held when read, its item, and why it was kept or failed. */
interface BranchOutcome { branch: string; ref: string; oldId: string; key: string | null; reason?: string }
export interface RetireReport {
  scope: 'local' | 'remote'; remote: string | null; apply: boolean; main: string | null;
  /** Safe to retire; with `apply`, each is then in `retired` or `failed`. */
  eligible: BranchOutcome[]; retired: BranchOutcome[]; skipped: BranchOutcome[]; failed: BranchOutcome[];
  /** The manifest of old ids written before anything was deleted; null when nothing was. */
  manifest: string | null;
}
/** A remote's branches as the merge writer's module reads and deletes them (daemon/cycle-merge-writer.ts branchRetireRemote): its heads listing, and one delete at an expected old id. */
export interface RemoteBranches { heads(remote: string): Promise<string>; remove(remote: string, ref: string, oldId: string): Promise<unknown> }
interface RetireOptions {
  root: string; run: ChildRun; scope: 'local' | 'remote'; remote?: string | null; baseBranch: string; apply: boolean;
  /** The remote scope's reads and deletes; without them a remote is never listed or changed. */
  remoteBranches?: RemoteBranches;
  /** The trusted delivery records of the items these keys name. */
  records: (keys: string[]) => Promise<DeliveryRecord[]> | DeliveryRecord[];
  /** Branch names never retired; a trailing `*` matches a prefix. */
  protect?: string[]; rollback?: string[]; openPullRequests?: string[];
  now?: () => Date;
}

/** The delivery record a work item (as the API serves it) gives its candidate branch, or null when it names none. */
export function deliveryRecordOf(item: unknown, now: number): DeliveryRecord | null {
  if (!item || typeof item !== 'object') return null;
  const work = item as { key?: unknown; stage?: unknown; delivery?: { mergeSha?: unknown } | null; candidate?: { sha?: unknown; branch?: unknown } | null; lease?: { expiresAt?: unknown } | null; observation?: { prState?: unknown; revertedDelivery?: unknown } | null; mergeLedger?: { head?: unknown; mergeSha?: unknown } | null };
  const { candidate } = work;
  if (typeof work.key !== 'string' || typeof candidate?.sha !== 'string' || typeof candidate.branch !== 'string') return null;
  const head = candidate.sha.toLowerCase(), ledger = work.mergeLedger, mergeSha = work.delivery?.mergeSha;
  // A ledger that landed another head under this delivery means the candidate is not what shipped.
  const otherHead = !!ledger && typeof ledger.head === 'string' && ledger.mergeSha === mergeSha && ledger.head.toLowerCase() !== head;
  return {
    key: work.key.toUpperCase(), branch: candidate.branch, head,
    delivered: work.stage === 'done' && typeof mergeSha === 'string' && !otherHead,
    leased: typeof work.lease?.expiresAt === 'string' && Date.parse(work.lease.expiresAt) > now,
    openPr: work.observation?.prState === 'open', rollback: !!work.observation?.revertedDelivery,
  };
}

/** Delivery records read one item at a time through `lookup`; an item that cannot be read gives no record, so its branch is kept. */
export const recordsFrom = (lookup: (key: string) => Promise<unknown>, now: () => number) => async (keys: string[]) =>
  (await Promise.all(keys.map(key => Promise.resolve().then(() => lookup(key)).catch(() => null)))).flatMap(item => { const record = deliveryRecordOf(item, now()); return record ? [record] : []; });

/** Git's own last stderr line for a failed command, else its message's first line. */
const reasonOf = (error: unknown) => {
  const stderr = String((error as { stderr?: unknown } | null)?.stderr ?? '').trim().split('\n').filter(Boolean).at(-1);
  return (stderr || (error instanceof Error ? error.message : String(error)).split('\n')[0]).slice(0, 300);
};
const short = (id: string) => id.slice(0, 12);

/** The worktrees holding `branch` (a checkout, or a rebase, am or bisect of it), or null; worktrees that cannot be read hold it. */
function worktreeHolders(root: string, branch: string): string | null {
  try {
    const holders = branchHolders(root, branch, resolve(root, '.git', 'no-such-worktree'));
    return holders.length ? holders.map(holder => `${holder.path} (${holder.missing ? 'deleted, still recorded' : holder.via})`).join(', ') : null;
  } catch (error) { return `the worktrees could not be read (${reasonOf(error)})`; }
}

/** `<id> <refs/heads/name>` lines, as `for-each-ref` and `ls-remote` print them. */
function parseRefs(text: string) {
  return text.split('\n').flatMap(line => {
    const [id, ref] = line.trim().split(/\s+/);
    return id && ref?.startsWith('refs/heads/') ? [{ branch: ref.slice('refs/heads/'.length), id: id.toLowerCase() }] : [];
  });
}

/**
 * Preview (`apply` false) or retire the factory task branches of one scope: the local
 * `refs/heads`, or one remote's, read with `ls-remote` so a stale tracking ref decides nothing.
 * Kept branches are in `skipped` with their reason; a failed deletion is in `failed` and stops
 * nothing else. A rerun after a full retirement finds nothing to do and writes no manifest.
 */
export async function retireMergedBranches(options: RetireOptions): Promise<RetireReport> {
  const { root, run, scope, baseBranch } = options;
  const remote = scope === 'remote' ? options.remote || 'origin' : null;
  const git = async (...args: string[]) => String(await run('git', ['-C', root, ...args]));
  const quiet = async (...args: string[]) => { try { return (await git(...args)).trim(); } catch { return null; } };
  const report: RetireReport = { scope, remote, apply: options.apply, main: null, eligible: [], retired: [], skipped: [], failed: [], manifest: null };
  let heads: { branch: string; id: string }[];
  try {
    if (remote && !options.remoteBranches) throw new Error('no remote port was given to read it with');
    heads = parseRefs(await (remote ? options.remoteBranches!.heads(remote) : git('for-each-ref', '--format=%(objectname) %(refname)', 'refs/heads')));
  }
  catch (error) {
    report.failed.push({ branch: '*', ref: 'refs/heads/*', oldId: '', key: null, reason: `listing the ${remote ? `branches on ${remote}` : 'local branches'} failed: ${reasonOf(error)}` });
    return report;
  }
  const isCommit = async (id: string) => await quiet('cat-file', '-e', `${id}^{commit}`) !== null;
  // Main as delivery moves it: the remote's own tip for a remote; here the fetched tip, else the local branch.
  const tip = remote ? heads.find(head => head.branch === baseBranch)?.id ?? null
    : await quiet('rev-parse', '--verify', '-q', `refs/remotes/origin/${baseBranch}^{commit}`) || await quiet('rev-parse', '--verify', '-q', `refs/heads/${baseBranch}^{commit}`);
  const main = tip && await isCommit(tip) ? tip : null;
  report.main = main;
  const protectedName = (branch: string) => branch === baseBranch || branch === 'main' || branch === 'master'
    || (options.protect ?? []).some(pattern => pattern.endsWith('*') ? branch.startsWith(pattern.slice(0, -1)) : branch === pattern);
  const candidates: (BranchOutcome & { key: string })[] = [];
  for (const head of heads) {
    const outcome: BranchOutcome = { branch: head.branch, ref: `refs/heads/${head.branch}`, oldId: head.id, key: factoryKey(head.branch) };
    if (protectedName(head.branch)) report.skipped.push({ ...outcome, reason: 'protected' });
    else if (rollbackName(head.branch) || options.rollback?.includes(head.branch)) report.skipped.push({ ...outcome, reason: 'kept for rollback' });
    else if (!outcome.key) report.skipped.push({ ...outcome, reason: 'unknown: not a factory task branch' });
    else candidates.push({ ...outcome, key: outcome.key });
  }
  const keys = [...new Set(candidates.map(candidate => candidate.key))];
  let records: DeliveryRecord[] = [], unread: string | null = null;
  if (keys.length) try { records = await options.records(keys); } catch (error) { unread = `unknown: the delivery records could not be read (${reasonOf(error)})`; }
  const refusal = async (candidate: BranchOutcome & { key: string }): Promise<string | null> => {
    const record = records.find(entry => entry.branch === candidate.branch && entry.key.toUpperCase() === candidate.key);
    if (!record) return unread ?? 'unknown: no trusted delivery record names this branch';
    if (!record.delivered) return `not delivered: ${candidate.key} records no delivery from this branch`;
    if (record.rollback) return 'kept for rollback: the delivery was reverted';
    if (record.leased) return `held by ${candidate.key}'s live lease`;
    if (record.openPr || options.openPullRequests?.includes(candidate.branch)) return 'open pull request';
    if (record.head.toLowerCase() !== candidate.oldId) return `tip moved: ${short(candidate.oldId)} is not the delivered head ${short(record.head)}`;
    if (!main) return `main unresolved: ${baseBranch} names no commit ${remote ? `on ${remote}` : 'here'}`;
    if (!await isCommit(candidate.oldId)) return 'unknown: its tip is not in the local object store';
    if (await quiet('merge-base', '--is-ancestor', candidate.oldId, main) === null) return `unmerged: current ${baseBranch} ${short(main)} does not contain it`;
    const holders = worktreeHolders(root, candidate.branch);
    return holders ? `active worktree: ${holders}` : null;
  };
  for (const candidate of candidates) {
    const why = await refusal(candidate);
    if (why) report.skipped.push({ ...candidate, reason: why }); else report.eligible.push(candidate);
  }
  if (!options.apply || !report.eligible.length) return report;
  const at = (options.now?.() ?? new Date()).toISOString(), scopeName = remote ?? 'local';
  const common = (await git('rev-parse', '--path-format=absolute', '--git-common-dir')).trim();
  const directory = resolve(common, 'mainworks-retired'), manifest = resolve(directory, `${scopeName}-${at.replace(/[:.]/g, '-')}-${randomUUID().slice(0, 8)}.json`);
  const entries = report.eligible.map(outcome => ({ branch: outcome.branch, ref: outcome.ref, oldId: outcome.oldId, key: outcome.key,
    kept: `refs/mw/retired/${scopeName}/${outcome.branch}`, outcome: 'planned', reason: null as string | null }));
  const restore = remote ? `git push ${remote} OLD-ID:REF restores a branch` : 'git update-ref REF OLD-ID restores a branch';
  const write = (flag = 'w') => writeFile(manifest, `${JSON.stringify({ version: 1, scope, remote, base: baseBranch, main, at, restore, entries }, null, 2)}\n`, { flag });
  // On disk before the first deletion, so a run stopped midway still leaves every old id recoverable.
  await mkdir(directory, { recursive: true });
  await write('wx');
  report.manifest = manifest;
  // A recovery ref is only ever created where none exists (an empty expected old id) or reused when it already holds this id, so no earlier retirement's ref is overwritten.
  const keep = async (entry: { kept: string; oldId: string }) => {
    const choices = [entry.kept, `${entry.kept}-${short(entry.oldId)}`];
    for (const ref of choices) {
      const held = async () => (await quiet('rev-parse', '--verify', '-q', ref))?.toLowerCase() || null;
      const before = await held();
      if (before === entry.oldId) return ref;
      if (before) continue;
      try { await git('update-ref', '-m', 'mainworks: delivered branch retired', ref, entry.oldId, ''); return ref; }
      catch (error) { const after = await held(); if (after === entry.oldId) return ref; if (!after) throw error; }
    }
    throw new Error(`recovery refs ${choices.join(' and ')} already hold other ids, so the branch is kept`);
  };
  for (const [index, entry] of entries.entries()) {
    const outcome = report.eligible[index];
    try {
      entry.kept = await keep(entry); await write();
      if (remote) await options.remoteBranches!.remove(remote, entry.ref, entry.oldId);
      else await git('update-ref', '-m', 'mainworks: delivered branch retired', '-d', entry.ref, entry.oldId);
      entry.outcome = 'retired';
      report.retired.push(outcome);
    } catch (error) {
      const reason = reasonOf(error); entry.outcome = 'failed'; entry.reason = reason;
      report.failed.push({ ...outcome, reason });
    }
  }
  await write();
  return report;
}

/** The loop's post-delivery cleanup: this host's task branches, then the configured remote's, each applied on its own. */
export async function retireConfiguredBranches(input: { root: string; run: ChildRun; baseBranch: string; remote: string | null; remoteBranches?: RemoteBranches; lookup: (key: string) => Promise<unknown>; now?: () => number }): Promise<RetireReport[]> {
  const records = recordsFrom(input.lookup, input.now ?? Date.now);
  const base = { root: input.root, run: input.run, baseBranch: input.baseBranch, records, apply: true, remoteBranches: input.remoteBranches };
  const reports = [await retireMergedBranches({ ...base, scope: 'local' })];
  if (input.remote) reports.push(await retireMergedBranches({ ...base, scope: 'remote', remote: input.remote }));
  return reports;
}
