// Concern: GY-5104 — one goal review run: record it running, capture the goal's pages on the install's
// running dashboard at both viewports, have a model judge them against the goal's outcome, record the
// verdict with its screenshots, then file each shortfall as an item under the goal.
import { readFile } from 'node:fs/promises';
import type { Work } from './model/work.js';
import { goalPages, goalReviewPrompt, goalReviewViewports, goalShotName, goalShortfallItem, itemAlreadyFiled, parseGoalReviewAnswer, type GoalReview } from './model/goal-review.js';

/** `open`: the board's open items (any goal), which a finding may repeat instead of filing a draft. */
export interface GoalReviewInput { goal: string; anchor: Work; items: Work[]; open: Pick<Work, 'key' | 'title'>[] }
/** One screenshot of a goal page; `note` is what the capture measured of that page, such as a sideways scroll. */
export interface GoalShot { name: string; path: string; note?: string }
export interface GoalReviewPorts {
  /** The install's running dashboard. */
  url: string;
  /** Opens `pages` for the goal on the running dashboard at 1280x800 and 390x844; answers each screenshot written. */
  capture: (input: { goal: string; pages: string[] }) => Promise<GoalShot[]>;
  /** One model run over the prompt; answers its whole output. */
  judge: (prompt: string) => Promise<string>;
  createWork: (body: Record<string, unknown>, requestId: string) => Promise<{ key: string }>;
  /** GY-5420: the commit the running dashboard serves now. */
  served: () => Promise<string | null> | string | null;
  /** POSTs `work/:id/goal-review` as the loop's coordinator. */
  record: (anchor: Work, body: Record<string, unknown>, requestId: string) => Promise<unknown>;
}

const firstLine = (error: unknown) => (error instanceof Error ? error.message : String(error)).split('\n')[0]!.slice(0, 900);

export async function runGoalReview(input: GoalReviewInput, ports: GoalReviewPorts, now = () => new Date()): Promise<Pick<GoalReview, 'state' | 'shortfalls' | 'screenshots' | 'reason'>> {
  const { goal, anchor, items, open } = input, run = now().toISOString(), keys = items.map(item => item.key);
  const outcome = anchor.why?.trim() || anchor.description?.trim() || null;
  const record = (body: Record<string, unknown>, step: string) => ports.record(anchor, { goal, items: keys, ...(outcome ? { outcome } : {}), ...body }, `goal-review:${anchor.key}:${run}:${step}`);
  await record({ state: 'running' }, 'running');
  let verdict: Pick<GoalReview, 'state' | 'shortfalls' | 'screenshots'>;
  try {
    const pages = goalPages(goal, outcome, items), servedAt = await ports.served();
    let shots = await ports.capture({ goal, pages });
    if (!shots.length) throw new Error('no page of the running dashboard was captured');
    const judge = async (judged: GoalShot[]) => parseGoalReviewAnswer(await ports.judge(goalReviewPrompt({ goal, outcome, items, open, url: ports.url, shots: judged })), judged.map(shot => shot.name), open.map(item => item.key));
    let shortfalls = await judge(shots);
    // GY-5420: a deploy since the capture may have fixed what a finding shows. The pages the findings name are
    // shot again on the commit served now and judged afresh: only what the fresh screenshots still show is filed.
    if (shortfalls.length && await ports.served() !== servedAt) {
      const named = pages.filter(page => shortfalls.some(shortfall => goalReviewViewports.some(({ width }) => goalShotName(page, width) === shortfall.screenshot)));
      const fresh = await ports.capture({ goal, pages: named });
      shortfalls = await judge(fresh);
      shots = [...shots.filter(shot => !fresh.some(again => again.name === shot.name)), ...fresh];
    }
    const screenshots = await Promise.all(shots.map(async shot => ({ name: shot.name, mediaType: 'image/png', bytes: (await readFile(shot.path)).toString('base64') })));
    // The verdict stands with its screenshots before anything is filed: a run cut off before this filed nothing, and is simply run again.
    verdict = { state: shortfalls.length ? 'shortfalls' : 'delivered', shortfalls, screenshots: shots.map(shot => shot.name) };
    await record({ state: verdict.state, shortfalls, screenshots }, verdict.state);
  } catch (error) {
    const reason = firstLine(error);
    await record({ state: 'could-not-run', reason }, 'could-not-run');
    return { state: 'could-not-run', shortfalls: [], screenshots: [], reason };
  }
  // A finding repeating an open item names it already (GY-5209); only the rest are filed.
  if (verdict.shortfalls.every(shortfall => shortfall.key)) return verdict;
  try {
    for (const [index, shortfall] of verdict.shortfalls.entries()) if (!shortfall.key)
      shortfall.key = (await ports.createWork(goalShortfallItem(goal, anchor, shortfall), `goal-review:${anchor.key}:${run}:${index}`).catch(error => { const filed = itemAlreadyFiled(error); if (!filed) throw error; return filed; })).key;
  } finally {
    // The verdict stands whatever a filing did; this keeps the item of each shortfall filed so far. A filing the plane refused is the loop's to log.
    await record({ state: verdict.state, shortfalls: verdict.shortfalls }, 'filed');
  }
  return verdict;
}
