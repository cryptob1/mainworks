// What changed while the owner looked away: the "while you were away" line, the dot on what finished
// since the last visit, and the desktop notifications for what needs them, finished or got stuck.
import type { Work } from '../src/model';
import type { Board } from './groups';
import { mergedAt } from './groups';
import { outcomeText } from '../src/model/outcome';

/** A clock that reads like a stopwatch: 0:42, 12:04, 1:02:09. */
export const clock = (ms: number) => {
  const total = Math.max(0, Math.floor(ms / 1000)), h = Math.floor(total / 3600), m = Math.floor(total / 60) % 60, s = total % 60;
  return h ? `${h}:${String(m).padStart(2, '0')}:${String(s).padStart(2, '0')}` : `${m}:${String(s).padStart(2, '0')}`;
};

const lastSeenKey = 'mainworks.lastSeen', visitKey = 'mainworks.visitSince';
/**
 * When this browser last looked, as fixed for the whole visit: the first read of a visit takes the
 * time the previous visit ended and keeps it until the tab closes, so the summary and the dots do
 * not vanish while the owner reads them. Null on a first visit or where storage is unavailable.
 */
export function visitSince(): number | null {
  try {
    const kept = sessionStorage.getItem(visitKey);
    if (kept !== null) return kept ? Number(kept) : null;
    const last = localStorage.getItem(lastSeenKey);
    sessionStorage.setItem(visitKey, last ?? '');
    return last ? Number(last) : null;
  } catch { return null; }
}
/** Records that the owner looked until now: called when the tab is hidden or closed. */
export function markSeen(now = Date.now()) { try { localStorage.setItem(lastSeenKey, String(now)); } catch { /* private window: nothing to remember */ } }

const merged = (item: Work) => item.stage === 'done' && Number.isFinite(mergedAt(item));
/** "1 needs you · 3 working · 2 finished": what is waiting, moving, and what finished since `since`. */
export function awaySummary(work: readonly Work[], board: Board | null | undefined, since: number | null) {
  const needsYou = board?.groups['needs-you']?.length ?? 0, working = board?.groups.moving?.length ?? 0;
  const finished = since === null ? 0 : work.filter(item => merged(item) && mergedAt(item) > since).length;
  return { needsYou, working, finished, line: [needsYou && `${needsYou} needs you`, working && `${working} working`, finished && `${finished} finished`].filter(Boolean).join(' · ') };
}
/** Whether a shipped row finished after the owner last looked: the dot beside it. */
export const finishedSince = (item: Work, since: number | null) => since !== null && merged(item) && mergedAt(item) > since;

/** The facts a notification compares between two looks at the board. */
export interface Glance { needsYou: Set<string>; stuck: Set<string>; finished: Set<string> }
export const glance = (work: readonly Work[], board: Board | null | undefined): Glance => ({
  needsYou: new Set((board?.groups['needs-you'] ?? []).map(entry => entry.id)),
  stuck: new Set((board?.groups.blocked ?? []).map(entry => entry.id)),
  finished: new Set(work.filter(merged).map(item => item.id)),
});
export interface Notice { id: string; key: string; title: string; body: string }
/** What became true between two glances, worded for a desktop notification: needs you, finished (with its outcome when there is one), stuck. */
export function notices(before: Glance, after: Glance, work: readonly Work[]): Notice[] {
  const byId = new Map(work.map(item => [item.id, item]));
  const fresh = (now: Set<string>, then: Set<string>) => [...now].filter(id => !then.has(id) && byId.has(id)).map(id => byId.get(id)!);
  return [
    ...fresh(after.needsYou, before.needsYou).map(item => ({ id: item.id, key: item.key, title: 'Needs you', body: item.title })),
    ...fresh(after.finished, before.finished).map(item => ({ id: item.id, key: item.key, title: 'Finished', body: outcomeText(item) ?? item.title })),
    ...fresh(after.stuck, before.stuck).map(item => ({ id: item.id, key: item.key, title: 'Stuck', body: item.title })),
  ];
}
