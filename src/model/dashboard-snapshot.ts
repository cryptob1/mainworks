import type { Work } from './work.js';
import { isClosed } from './closure.js';
import { mergedAt, releasedAt } from './board.js';
import { liveInRelease, noRelease, type ReleaseView } from './release.js';
import { goalName } from './project-memory.js';
import { goalDelivered, goalOpen, goalReviewLine } from './goal-review.js';

export interface DashboardCounts {
  open: number; delivered: number; closed: number; mergedToday: number; merged6h: number; mergedWeek: number;
  reviewToLive: number | null;
  awaitingRelease?: number;
  /** Per goal: its counts and, for the Goals list (GY-5348), whether it lists as open or delivered and its review line, so the page needs no done items. */
  goals: Record<string, { shipped: number; total: number; verifiedLive?: number; state?: 'open' | 'delivered' | null; review?: string | null }>;
}

/**
 * A merged item counts verified live once the serving release contains its merge commit; GY-5428: where a served commit
 * is known, that alone decides, since a goal's Verified live and Delivery count from the same commit. Only where none is
 * known does an environment release's verification of it stand.
 */
export const verifiedLive = (work: Work, environment: string, release?: ReleaseView) =>
  work.stage === 'done' && !isClosed(work) && (release?.live
    ? liveInRelease(work, release)
    : Boolean(work.releaseDeliveries?.some(entry => entry.environment === environment && Number.isFinite(Date.parse(entry.verifiedAt)))));

export function dashboardCounts(work: Work[], now: number, dayStart: number, release: ReleaseView = noRelease): DashboardCounts {
  const delivered = work.filter(w => w.stage === 'done' && !isClosed(w) && !!(w.delivery?.mergedAt ?? w.observation?.mergedAt));
  const durations = delivered.flatMap(w => {
    const live = releasedAt(w, release), submitted = Date.parse(w.pipeline?.submittedAt ?? w.candidate?.createdAt ?? '');
    return live !== null && now - live <= 86_400_000 && Number.isFinite(submitted) && live >= submitted ? [live - submitted] : [];
  }).sort((a, b) => a - b);
  const middle = Math.floor(durations.length / 2);
  const goals: DashboardCounts['goals'] = {};
  const byGoal = new Map<string, Work[]>();
  for (const w of work) if (w.goal && !isClosed(w)) {
    const name = goalName(w.goal);
    if (!byGoal.has(name)) byGoal.set(name, []);
    byGoal.get(name)!.push(w);
    const goal = goals[name] ??= { shipped: 0, total: 0, verifiedLive: 0 }; goal.total++; if (w.stage === 'done') {
      goal.shipped++;
      if (verifiedLive(w, release.environment, release)) goal.verifiedLive!++;
    }
  }
  // GY-5214, GY-5104: delivered once the review found nothing short and every item is verified live; open while the week keeps it.
  const reviewed = work.filter(w => w.goalReview);
  for (const [name, items] of byGoal) {
    const scope = [...new Set([...items, ...reviewed])];
    const delivered = goalDelivered(scope, name) && items.every(w => verifiedLive(w, release.environment, release));
    Object.assign(goals[name]!, { state: delivered ? 'delivered' : goalOpen(scope, name, now) ? 'open' : null, review: goalReviewLine(scope, name) });
  }
  return { open: work.filter(w => w.stage !== 'done').length, delivered: delivered.length, closed: work.filter(isClosed).length,
    awaitingRelease: delivered.filter(w => !verifiedLive(w, release.environment, release)).length,
    mergedToday: delivered.filter(w => mergedAt(w) >= dayStart).length,
    merged6h: delivered.filter(w => now - mergedAt(w) <= 6 * 3_600_000).length,
    mergedWeek: delivered.filter(w => now - mergedAt(w) <= 7 * 86_400_000).length,
    reviewToLive: durations.length ? durations.length % 2 ? durations[middle]! : (durations[middle - 1]! + durations[middle]!) / 2 : null, goals };
}
