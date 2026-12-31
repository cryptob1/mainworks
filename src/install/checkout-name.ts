import { createHash } from 'node:crypto';

/**
 * The digest form of a trial checkout's key (#6003), the fallback when no readable short form is
 * possible: six hash characters standing in for the key. A leaf module, so the master's local-job
 * attribution (master/local-jobs.ts) can recognize a digest-form gate checkout by the same digest
 * without loading the worktree root's removal code. install/worktree-root.ts names checkouts with
 * it and re-exports it.
 */
export const compactCheckoutKey = (kind: string, key: string) =>
  createHash('sha256').update(`${kind}\u0000${key}`).digest('hex').slice(0, 6);
