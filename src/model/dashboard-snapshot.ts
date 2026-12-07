import type { Work } from './work.js';
import { isClosed } from './closure.js';
import { mergedAt, releasedAt } from './board.js';
import { liveInRelease, noRelease, type ReleaseView } from './release.js';
import { goalName } from './project-memory.js';

export interface DashboardCounts {
  open: number; delivered: number; closed: number; mergedToday: number; merged6h: number; mergedWeek: number;
  reviewToLive: number | null;
  awaitingRelease?: number;
  goals: Record<string, { shipped: number; total: number; verifiedLive?: number }>;
}

/** A merged item counts verified live once an environment release verified it or the serving release contains its merge commit. */
export const verifiedLive = (work: Work, environment: string, release?: ReleaseView) =>
  work.stage === 'done' && !isClosed(work) && (
    Boolean(work.releaseDeliveries?.some(entry => entry.environment === environment && Number.isFinite(Date.parse(entry.verifiedAt))))
    || (release ? liveInRelease(work, release) : false)
  );

export function dashboardCounts(work: Work[], now: number, dayStart: number, release: ReleaseView = noRelease): DashboardCounts {
  const delivered = work.filter(w => w.stage === 'done' && !isClosed(w) && !!(w.delivery?.mergedAt ?? w.observation?.mergedAt));
  const durations = delivered.flatMap(w => {
    const live = releasedAt(w, release), submitted = Date.parse(w.pipeline?.submittedAt ?? w.candidate?.createdAt ?? '');
    return live !== null && now - live <= 86_400_000 && Number.isFinite(submitted) && live >= submitted ? [live - submitted] : [];
  }).sort((a, b) => a - b);
  const middle = Math.floor(durations.length / 2);
  const goals: DashboardCounts['goals'] = {};
  for (const w of work) if (w.goal && !isClosed(w)) {
    const goal = goals[goalName(w.goal)] ??= { shipped: 0, total: 0, verifiedLive: 0 }; goal.total++; if (w.stage === 'done') {
      goal.shipped++;
      if (verifiedLive(w, release.environment, release)) goal.verifiedLive!++;
    }
  }
  return { open: work.filter(w => w.stage !== 'done').length, delivered: delivered.length, closed: work.filter(isClosed).length,
    awaitingRelease: delivered.filter(w => !verifiedLive(w, release.environment, release)).length,
    mergedToday: delivered.filter(w => mergedAt(w) >= dayStart).length,
    merged6h: delivered.filter(w => now - mergedAt(w) <= 6 * 3_600_000).length,
    mergedWeek: delivered.filter(w => now - mergedAt(w) <= 7 * 86_400_000).length,
    reviewToLive: durations.length ? durations.length % 2 ? durations[middle]! : (durations[middle - 1]! + durations[middle]!) / 2 : null, goals };
}
