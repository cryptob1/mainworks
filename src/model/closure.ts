import type { Stage, Work } from './work.js';
import type { z } from 'zod';
import type { closeSchema } from '../model-boundary/closure.js';
// ---------------------------------------------------------------------------
// Closing a work item that will never be delivered: a duplicate, work another change already
// shipped, or work nobody wants any more. A closed item takes the terminal `done` stage — so
// every reader that treats `done` as "no longer open, immutable" keeps working unchanged — and
// carries a `closure` record that says it was closed, not delivered. Every reader that counts
// deliveries asks `isDelivered()` (or requires `work.delivery`, which a closed item never has).
// ---------------------------------------------------------------------------

// GY-1779: `delivered-observation` closes a loop-owned observation item on the loop's own passing
// reading of the serving release (model/loop-observation.ts); `ref` names that release.
export const closureKinds = ['duplicate', 'superseded', 'obsolete', 'delivered-observation'] as const;
export type ClosureKind = typeof closureKinds[number];
export interface Closure {
  kind: ClosureKind; reason: string;
  /** The duplicate item's key, the superseding commit or item key, or the release a delivered observation was read on; null for `obsolete`. */
  ref: string | null;
  by: string; at: string;
  /** The stage the item held when it was closed. */
  from: Stage;
  /**
   * GY-1779: the open pull request a `delivered-observation` closure supersedes (a worker's unsubmitted
   * candidate from before the loop held the item, GY-1725 #1172). Recorded `owed` in the closure's own
   * transaction, before GitHub is touched; the close on GitHub follows the commit, and its outcome is
   * recorded when it lands. One still `owed` is closed on the next close call for the item.
   */
  pullRequest?: { pr: number; outcome: 'owed' | 'closed' | 'already-closed' } | null;
}
export type CloseInput = z.infer<typeof closeSchema>;

type Terminal = Pick<Work, 'stage'> & { closure?: Closure | null };
/** Closed: terminal without having been delivered. */
export const isClosed = (work: Terminal) => work.stage === 'done' && !!work.closure;
/** Delivered: terminal because it merged. A closed item is never delivered. */
export const isDelivered = (work: Terminal) => work.stage === 'done' && !work.closure;

export const commitRef = /^[0-9a-f]{7,40}$/i;
export const itemRef = /^GY-\d+$/;

/**
 * GY-5160: a blocker saying the base branch already carries the fix, in the ways a worker writes
 * it: "Already fixed on main by GY-5152", "already landed on main", "Fixed on main in merge
 * 2cb5e80f", "main already has the fix". One that names a person, a fault of the change, a fix that
 * is only in its own branch, or something that merely already happened on main ("the test already
 * failed on main") does not match.
 */
const alreadyOnBase = new RegExp([
  String.raw`\balready\s+(?:fixed|landed|merged|shipped|handled|addressed|resolved)(?:\s+\w+){0,3}\s+(?:on|in|into|to|onto)\s+(?:the\s+)?(?:main|base)\b`,
  String.raw`\balready\s+(?:on|in)\s+(?:the\s+)?(?:main|base)\b`,
  String.raw`\b(?:fixed|landed|merged|shipped)\s+(?:on|in|into|to|onto)\s+(?:the\s+)?(?:main|base)\b`,
  String.raw`\bmain\s+(?:already\s+)?(?:has|contains|holds|includes|fixes|carries)\s+(?:the\s+)?(?:fix|it|this|one)\b`,
].join('|'), 'i');
/** The merge commit a blocker names as the fix; never a commit it only mentions ("the sweep of 404aa4 failed"). */
const namedMerge = /\b(?:merge(?:\s+commit)?|(?:merged|landed|fixed|shipped)\s+(?:as|in))\s+([0-9a-f]{7,40})\b/i;

/**
 * GY-5160: the closure a worker's blocker asks for when it says main already fixes the item: the
 * fixing item it names (the first other than the item itself, as a hold's reason names the item it
 * waits on), else the merge commit it names. The close route judges the reference it is given — a
 * delivered item, or a commit on the base branch — so nothing closes on the worker's word alone.
 * Null for any other blocker, or one that names no fix.
 */
export function alreadyFixedClosure(blocker: string, key: string): { ref: string } | null {
  if (!alreadyOnBase.test(blocker)) return null;
  const item = blocker.match(new RegExp(`\\b${key.split('-')[0]}-\\d+\\b`, 'gi'))?.map(candidate => candidate.toUpperCase()).find(candidate => candidate !== key);
  if (item) return { ref: item };
  const commit = namedMerge.exec(blocker)?.[1];
  return commit ? { ref: commit } : null;
}

/** Why this item may not be closed now, or null. Pure over the item and the clock. */
export function closeRefusal(work: Work): string | null {
  if (work.closure) return `${work.key} is already closed as ${work.closure.kind}`;
  if (work.stage === 'done') return `${work.key} is delivered; delivered work is immutable`;
  if (work.observation?.merged) return `${work.key}'s pull request is merged; reconciliation records its delivery`;
  return null;
}

/**
 * Why `ref` cannot stand for this closure against the graph, or null. Commit ancestry is judged by
 * the caller, and so is a `delivered-observation` closure's reading (`deliveredObservationRefusal`
 * in loop-observation.ts, which this module cannot import without a cycle): the kind is no
 * client-controlled lifecycle transition, so the close route refuses it on any item that is not a
 * loop-owned observation item with a recorded passing reading taken on `ref`.
 */
export function closureRefRefusal(work: Work, all: readonly Work[], kind: ClosureKind, ref: string | null): string | null {
  if (kind === 'obsolete') return null;
  if (kind === 'delivered-observation') return commitRef.test(ref ?? '') ? null : `A delivered-observation closure names the release commit its reading was taken on, not ${ref}`;
  if (itemRef.test(ref ?? '')) {
    const other = all.find(item => item.key === ref);
    if (!other) return `${ref} is not an existing work item`;
    if (other.id === work.id) return `${work.key} cannot be closed as a ${kind} of itself`;
    if (kind === 'superseded' && !isDelivered(other)) return `${ref} is not delivered, so it has not superseded ${work.key}`;
    return null;
  }
  if (kind === 'duplicate') return `--duplicate-of names a work item (GY-N), not ${ref}`;
  return commitRef.test(ref ?? '') ? null : `--superseded-by names a commit SHA or a work item (GY-N), not ${ref}`;
}
