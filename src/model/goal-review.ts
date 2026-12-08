// Concern: GY-5104 — the goal review. When a deploy makes a goal's last open item live, one review
// walks the goal's pages on the install's own running dashboard at 1280x800 and 390x844, judges them
// against the goal's stated outcome (not item criteria), and files each shortfall as an item under
// the goal. The review is kept on the goal's first item; the goal is delivered only once it finds none.
import type { Work } from './work.js';
import { isClosed } from './closure.js';
import { goalName } from './project-memory.js';
import { noRelease, verifiedLive, type ReleaseView } from './release.js';
import { duplicateTitleCode } from './refusal.js';

export const goalReviewStates = ['running', 'delivered', 'shortfalls', 'could-not-run'] as const;
export type GoalReviewState = typeof goalReviewStates[number];
/** One thing the live pages fail the goal's outcome on, with the screenshot that shows it and the item filed for it, or the open item it repeats. */
export interface GoalShortfall { text: string; screenshot: string; key?: string }
export interface GoalReview {
  goal: string; state: GoalReviewState; at: string;
  /** Every item of the goal delivered when the review ran (the route names them all, GY-5455), so a later deploy of an item filed for a shortfall reviews the goal again. */
  items: string[];
  /** GY-5427: the goal's recorded outcome text this review judged; when the outcome changes, the review no longer stands for it. */
  outcome?: string | null;
  /** The screenshot names kept on the goal's first item (`GET /api/work/:id/product-review/screenshots/:name`). */
  screenshots: string[];
  shortfalls: GoalShortfall[];
  /** Why the review could not run, in one line. */
  reason?: string;
}

declare module './work.js' {
  interface Work {
    /** GY-5104: the goal review of this item's goal, kept on the goal's first item. */
    goalReview?: GoalReview | null;
  }
}

/** The viewports every goal page is captured at. */
export const goalReviewViewports = [{ width: 1280, height: 800 }, { width: 390, height: 844 }] as const;
/** A could-not-run (or a running review the loop lost) is tried again after this long. */
export const goalReviewRetryMs = 60 * 60_000;
/** How far back a goal the loop finds already live is reviewed: the week the Goals page keeps an unreviewed goal open. */
export const goalReviewLookbackMs = 7 * 24 * 3_600_000;
export const goalShotName = (page: string, width: number) => `goal-review-${page}-${width}.png`;
/** The title every shortfall item carries: what a goal review's finding is known by, on the board and to the next review. */
export const goalReviewPrefix = 'Goal review: ';

/** The goal's items: every open or delivered item under it, closed ones excluded, oldest first. */
export const goalItems = (work: readonly Work[], goal: string) =>
  work.filter(item => item.goal && goalName(item.goal) === goal && !isClosed(item)).sort((a, b) => a.createdAt.localeCompare(b.createdAt));
/** The board's open items (any goal): what a goal review's finding may repeat instead of filing a draft (GY-5209), and is then noted on (GY-5461). */
export const openItems = (work: readonly Work[]) => work.filter(item => !isClosed(item) && item.stage !== 'done').map(({ id, key, title }) => ({ id, key, title }));
/** The goal's first item: the one Delegate goal filed, titled as the goal, else the oldest. It carries the outcome (its why) and the review. */
export const goalAnchor = (items: readonly Work[]): Work | undefined => items.find(item => item.goal && item.title.trim().toLowerCase() === goalName(item.goal).toLowerCase()) ?? items[0];
/** Whether a review stands for a goal's items: it walked every one of them. An item closed since it ran takes nothing from it; an item added since is not one it judged. */
export const reviewCoversItems = (review: GoalReview, items: readonly Work[]) => items.every(item => review.items.includes(item.key));
/** GY-5427: whether a review was taken against this same outcome text (trimmed). */
export const reviewMatchesOutcome = (review: GoalReview | null | undefined, outcome: string | null | undefined): boolean => {
  const current = outcome?.trim(), judged = review?.outcome?.trim();
  return Boolean(current && judged && current === judged);
};
/** Whether a review stands for a goal's current items and, when known, its recorded outcome text. */
const standsFor = (review: GoalReview, items: readonly Work[], outcome?: string | null): boolean => {
  if (!reviewCoversItems(review, items)) return false;
  const current = outcome?.trim() ?? goalAnchor(items)?.why?.trim();
  return !current || reviewMatchesOutcome(review, current);
};
/** The item keeping the goal's latest review: the goal's first item when the review ran, whichever of them was closed since. */
export const goalReviewOn = (work: readonly Work[], goal: string) => work.filter(item => item.goalReview?.goal === goal).sort((a, b) => b.goalReview!.at.localeCompare(a.goalReview!.at))[0];

/** Delivered: every item merged and a goal review that walked each of them found no shortfall. */
export function goalDelivered(work: readonly Work[], goal: string, outcome?: string | null): boolean {
  const items = goalItems(work, goal), review = goalReviewOn(work, goal)?.goalReview;
  return !!review && review.state === 'delivered' && items.length > 0 && items.every(item => item.stage === 'done') && standsFor(review, items, outcome);
}

/** GY-5104: open while an item is, and after the last merge until the goal review delivers it — unless it merged before the week the loop reviews. */
export function goalOpen(work: readonly Work[], goal: string, now: number): boolean {
  const items = goalItems(work, goal);
  if (items.some(w => w.stage !== 'done')) return true;
  return !!goalReviewOn(work, goal) || items.some(w => now - Date.parse(w.delivery?.mergedAt ?? w.stageEnteredAt ?? w.updatedAt) < goalReviewLookbackMs);
}

/**
 * What the Goals page says of a goal whose items are all merged, or null while any is open. Short enough
 * for a row; why a review could not run is the review's own reason (`GoalReview.reason`).
 * GY-5455: a review that walked every item stands, and reads as its own state from the moment it starts. Until one
 * has, the line reads what is served: a change the served commit lacks is what the goal waits for; once every change is
 * served, the loop starts a review within the hour. GY-5427: a review that judged another outcome text than the goal's
 * (`outcome`, else its anchor's why) stands for none, and reads Not yet reviewed.
 */
export function goalReviewLine(work: readonly Work[], goal: string, release: ReleaseView = noRelease, outcome?: string | null): string | null {
  const items = goalItems(work, goal);
  if (!items.length || items.some(item => item.stage !== 'done')) return null;
  const review = goalReviewOn(work, goal)?.goalReview;
  if (review && reviewCoversItems(review, items)) {
    // GY-5427: a review taken against another outcome text than the goal's records now stands for none.
    const current = outcome?.trim() ?? goalAnchor(items)?.why?.trim();
    if (current && !reviewMatchesOutcome(review, current)) return 'Not yet reviewed';
    if (review.state === 'running') return 'Goal review running';
    if (review.state === 'could-not-run') return 'Goal review could not run';
    if (review.state === 'shortfalls') return `${review.shortfalls.length} shortfall${review.shortfalls.length === 1 ? '' : 's'} found`;
    return 'Delivered';
  }
  return items.some(item => !verifiedLive(item, release.environment, release)) ? 'Goal review waits for the deploy' : 'Goal review starts within the hour';
}

/** The goals whose every item is merged and one of which this deploy newly serves: the goals it made live. */
export function goalsMadeLive(work: readonly Work[], newlyServed: ReadonlySet<string>): string[] {
  const goals = [...new Set(work.flatMap(item => item.goal && !isClosed(item) && item.delivery?.mergeSha && newlyServed.has(item.delivery.mergeSha) ? [goalName(item.goal)] : []))];
  return goals.filter(goal => goalItems(work, goal).every(item => item.stage === 'done' && item.delivery?.mergeSha));
}

/**
 * GY-5427: the goals, every item merged, whose standing review stands for none of their outcome: one recorded
 * before reviews named the outcome they judged, or one taken against an outcome edited since. No deploy makes
 * such a goal live, so each owes one review again — and leaves here once its review stands.
 */
export function goalsWithoutStandingReview(work: readonly Work[]): string[] {
  return [...new Set(work.flatMap(item => item.goalReview ? [item.goalReview.goal] : []))].filter(goal => {
    const items = goalItems(work, goal), review = goalReviewOn(work, goal)?.goalReview;
    return !!review && items.length > 0 && items.every(item => item.stage === 'done') && !standsFor(review, items);
  });
}

/**
 * The goals a deploy made live (`pending`, kept on the loop's cursor) and what each owes: `due` when every
 * item is merged and no review that walked each of them is running or settled — or one could not run, or was
 * lost while running, an hour ago — and `settled` once such a review stands, or an item reopened the goal.
 */
export function goalReviewsOwed(work: readonly Work[], pending: readonly string[], now: number): { due: { goal: string; anchor: Work; items: Work[] }[]; settled: string[] } {
  const due: { goal: string; anchor: Work; items: Work[] }[] = [], settled: string[] = [];
  for (const goal of pending) {
    const items = goalItems(work, goal), anchor = goalAnchor(items);
    if (!anchor || items.some(item => item.stage !== 'done')) { settled.push(goal); continue; }
    const standing = goalReviewOn(work, goal)?.goalReview;
    const review = standing && standsFor(standing, items) ? standing : null;
    if (review?.state === 'delivered' || review?.state === 'shortfalls') settled.push(goal);
    else if (!review || now - Date.parse(review.at) >= goalReviewRetryMs) due.push({ goal, anchor, items });
  }
  return { due, settled };
}

/** The dashboard pages a goal review opens: the goal on the Goals page, and each page its outcome or items name. */
const namedPages: Record<string, RegExp> = { map: /\bmap\b/i, work: /\bwork page\b/i, home: /\bhome\b/i, releases: /\breleases?\b/i, tests: /\btests? page\b/i, product: /\bproduct page\b/i, settings: /\bsettings\b/i, lead: /\blead\b/i, 'needs-you': /\bneeds you\b/i, scenarios: /\bscenarios?\b/i };
export function goalPages(goal: string, outcome: string | null, items: readonly Pick<Work, 'title'>[]): string[] {
  const text = [goal, outcome ?? '', ...items.map(item => item.title)].join('\n');
  return ['goals', ...Object.entries(namedPages).filter(([, pattern]) => pattern.test(text)).map(([page]) => page)].slice(0, 4);
}

/** The judge's request: the outcome, the items, the screenshots (each with what the capture measured of its page) — one JSON answer naming each shortfall and its screenshot. */
export function goalReviewPrompt(input: { goal: string; outcome: string | null; items: readonly Pick<Work, 'key' | 'title'>[]; open: readonly Pick<Work, 'key' | 'title'>[]; url: string; shots: readonly { name: string; path: string; note?: string }[] }): string {
  // GY-5461: the findings a goal review already filed come first, one a line by key and title; every other open item follows.
  const filed = input.open.filter(item => item.title.startsWith(goalReviewPrefix)), other = input.open.filter(item => !item.title.startsWith(goalReviewPrefix));
  return [
    `You are the goal reviewer for the goal "${input.goal}". Every item of the goal is live on the install's running dashboard at ${input.url}, with its own repository and data.`,
    `The goal's stated outcome: ${input.outcome ?? input.goal}`,
    `Its items: ${input.items.map(item => `${item.key} ${item.title}`).join('; ')}.`,
    'Judge the finished goal as its owner would use it, on these screenshots of the live pages (each beside a .txt of the page text). Judge the stated outcome, not any item\'s criteria. A page that is unreadable, cramped, scrolls sideways, or does not show what the outcome promises falls short. Read every screenshot:',
    ...input.shots.map(shot => `- ${shot.name}: ${shot.path}${shot.note ? ` (${shot.note})` : ''}`),
    ...(filed.length ? [
      'Findings a goal review already filed, still open. The panel is the same for every goal (its Target, Verified live, Outcome check and Goal review lines), so a fault one of these names can show on your goal\'s page too. When your finding is the same fault, name its key as "repeats": it is noted on that item with your goal and screenshot instead of filed again:',
      ...filed.map(item => `- ${item.key} ${item.title}`),
    ] : []),
    ...(other.length ? [`Open items already filed (any goal): ${other.map(item => `${item.key} ${item.title}`).join('; ')}.`] : []),
    `Answer with one JSON object, the last thing you print: {"shortfalls": [{"finding": "one plain sentence: what falls short of the outcome and where", "screenshot": "the screenshot name that shows it"${input.open.length ? ', "repeats": "the key of the open item above this finding repeats; omit it when none does"' : ''}}]}. Leave shortfalls empty when the live pages deliver the outcome.`,
  ].join('\n');
}

/** The answer's shortfalls; a screenshot it names that was not captured is replaced by the first one taken, and a finding repeating one of the `open` keys carries that key. */
export function parseGoalReviewAnswer(output: string, shots: readonly string[], open: readonly string[] = []): GoalShortfall[] {
  const from = [...output.matchAll(/\{\s*"shortfalls"/g)].at(-1)?.index ?? -1, to = output.lastIndexOf('}');
  let parsed: { shortfalls?: unknown };
  try { parsed = from < 0 ? {} : JSON.parse(output.slice(from, to + 1)); }
  catch { throw new Error('the goal reviewer answered no {"shortfalls": [...]} JSON object'); }
  if (!Array.isArray(parsed.shortfalls)) throw new Error('the goal reviewer\'s answer has no shortfalls list');
  return parsed.shortfalls.flatMap((entry: any) => typeof entry?.finding === 'string' && entry.finding.trim()
    ? [{ text: entry.finding.trim().slice(0, 1000), screenshot: shots.includes(entry.screenshot) ? entry.screenshot : shots[0]!, ...(open.includes(entry.repeats) ? { key: entry.repeats as string } : {}) }] : []);
}

/** The item one shortfall files under the goal: a draft the Lead writes criteria for, naming its screenshot. */
export function goalShortfallItem(goal: string, anchor: Pick<Work, 'id' | 'key'>, shortfall: GoalShortfall) {
  return {
    title: `${goalReviewPrefix}${shortfall.text}`.slice(0, 200),
    description: `The goal review of "${goal}" found this on the live dashboard:\n\n${shortfall.text}\n\nScreenshot: ${shortfall.screenshot} (on ${anchor.key}, /api/work/${anchor.id}/product-review/screenshots/${shortfall.screenshot})`,
    why: `The goal "${goal}" is not delivered until its live pages meet its outcome.`.slice(0, 300),
    simplest: `Fix only what the goal review saw: ${shortfall.text}`.slice(0, 300),
    goal, type: 'bug' as const, priority: 1, criteria: [],
    // The operator agent that files it must state why, as every mutation of its does.
    reason: `The goal review of "${goal}" found this shortfall on the live dashboard`,
  };
}

/**
 * The line a finding repeating an open item adds to it (GY-5461): the goal whose review saw it again, and the screenshot.
 */
export const goalRepeatNote = (goal: string, shortfall: Pick<GoalShortfall, 'text' | 'screenshot'>) =>
  `The goal review of "${goal}" saw this again on its goal page: ${shortfall.text} (screenshot ${shortfall.screenshot})`;

/**
 * The open item a shortfall's filing was refused for already holding its title (src/engine/commands/create.ts) —
 * the item of a finding worded alike filed just before — else null: the item was filed, or the plane refused for any other reason.
 */
export const itemAlreadyFiled = (error: unknown): { key: string } | null => {
  const body = (error as { body?: { code?: unknown; key?: unknown } } | null)?.body;
  return body?.code === duplicateTitleCode && typeof body.key === 'string' ? { key: body.key } : null;
}
