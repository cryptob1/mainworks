// Concern: GY-5104 — `POST /api/work/:id/goal-review`: the loop's coordinator records the goal review
// of the goal this item is first in, with its screenshots, which the item's screenshot route serves.
import type pg from 'pg';
import { z } from 'zod';
import { once } from '../store/mutations.js';
import { save } from '../store.js';
import { decisionWork } from '../store/decision-read.js';
import { demand, type Principal, type Work } from '../model.js';
import { goalName } from '../model/project-memory.js';
import { goalReviewStates, type GoalReview } from '../model/goal-review.js';
import { productScreenshotBytesMax, screenshotUpload } from './review-verdict.js';
import type { Services } from './routes.js';

/** Every page a goal review opens (at most four), at both widths. */
const goalScreenshotsMax = 8;
export const goalReviewBodyLimit = goalScreenshotsMax * Math.ceil(productScreenshotBytesMax / 3) * 4 + 200_000;
const goalReviewBodySchema = z.object({
  goal: z.string().trim().min(1).max(120),
  state: z.enum(goalReviewStates),
  items: z.array(z.string().min(1).max(40)).max(500),
  outcome: z.string().trim().min(1).max(1000).nullable().optional(),
  shortfalls: z.array(z.object({ text: z.string().trim().min(1).max(1000), screenshot: z.string().min(1).max(200), key: z.string().max(40).optional() }).strict()).max(50).default([]),
  reason: z.string().trim().min(1).max(1000).optional(),
  screenshots: z.array(screenshotUpload.extend({ name: z.string().regex(/^goal-review-[a-z-]+-\d+\.png$/) })).max(goalScreenshotsMax).default([]),
}).strict();

/**
 * GY-5455: every item of the goal delivered now, as the work index holds a done item. The live loop's own read is open-only
 * (store.ts `coordinationSnapshot`: a cycle's open items and the last day's deliveries), so the items it posts name the
 * day's changes alone; a review recorded with those never covered the goal's older items, and the page — reading every
 * item — said the goal waited for the deploy while the review ran. An item still open, as one the review files, is not
 * one it walked. Read when the review starts ('running'); its verdict carries that set forward.
 * GY-5427: the same read names the outcome judged — the goal's own anchor's why (the item titled as the goal, else the
 * oldest: src/model/goal-review.ts `goalAnchor`) — since the anchor the loop's own read happened to hold may be a later
 * item whose why is not the goal's outcome.
 */
const deliveredItems = async (db: pg.PoolClient, goal: string) =>
  (await db.query("SELECT closed->>'key' AS key, closed->>'title' AS title, closed->'why' AS why, closed->'createdAt' AS \"createdAt\", closed->>'goal' AS goal, closed->'closure' AS closure FROM work_index WHERE stage = 'done'")).rows
    .filter(row => row.goal && goalName(row.goal) === goal && !row.closure)
    .sort((a, b) => String(a.createdAt).localeCompare(String(b.createdAt)));

/**
 * GY-5427: `GET /api/goal-reviews/board`: every done item of each goal that carries a review, in the board's form as the
 * work index holds it. The loop's own read holds open items and the day's deliveries alone, so a goal delivered before
 * that day is invisible to its cycle; this is how it finds a goal whose standing review stands for none of its outcome.
 */
export async function goalReviewBoard(services: Services, actor: Principal) {
  demand(actor.role === 'admin' || actor.role === 'coordinator', 'Only an admin or the loop\'s coordinator reads the reviewed goals\' board', 403);
  const reviewed = new Set((await services.engine.store.pool.query("SELECT closed->>'goal' AS goal FROM work_index WHERE stage = 'done' AND jsonb_typeof(closed->'goalReview') = 'object'")).rows.map(row => goalName(row.goal)));
  const work = (await services.engine.store.pool.query("SELECT closed AS document FROM work_index WHERE stage = 'done' AND closed->>'goal' IS NOT NULL")).rows.map(row => row.document as Work)
    .filter(item => reviewed.has(goalName(item.goal!)));
  return { work };
}

export async function recordGoalReview(services: Services, actor: Principal, id: string, body: unknown, key: string) {
  demand(actor.role === 'admin' || actor.role === 'coordinator', 'Only an admin or the loop\'s coordinator records a goal review', 403);
  const data = goalReviewBodySchema.parse(body);
  demand(key && key.length <= 200, 'An Idempotency-Key is required', 400);
  return services.engine.store.transaction(async (db: pg.PoolClient, now: Date) => once(db, actor, key, { id, data: { ...data, screenshots: data.screenshots.map(shot => shot.name) } }, async () => {
    const work = (await decisionWork(db, [id])).find(item => item.id === id || item.key === id);
    demand(work, 'Work item not found', 404);
    if (data.screenshots.length) await db.query("DELETE FROM product_review_screenshots WHERE work_id=$1 AND name LIKE 'goal-review-%'", [work!.id]);
    for (const shot of data.screenshots) {
      const bytes = Buffer.from(shot.bytes, 'base64');
      demand(bytes.length > 0 && bytes.length <= productScreenshotBytesMax, `Screenshot ${shot.name} must be at most ${productScreenshotBytesMax} bytes`, 400);
      await db.query('INSERT INTO product_review_screenshots(work_id,name,media_type,bytes) VALUES($1,$2,$3,$4) ON CONFLICT (work_id,name) DO UPDATE SET media_type=EXCLUDED.media_type, bytes=EXCLUDED.bytes', [work!.id, shot.name, shot.mediaType, bytes]);
    }
    const kept = data.screenshots.length ? data.screenshots.map(shot => shot.name) : work!.goalReview?.goal === data.goal ? work!.goalReview.screenshots : [];
    // The items and the outcome are read once, as the review starts: its verdict covers those items, not one merged while
    // the judge ran, and names that outcome, the goal's own. A later record keeps both unless it names the outcome itself.
    const standing = data.state !== 'running' ? work!.goalReview?.goal === data.goal ? work!.goalReview : null : null;
    const delivered = standing ? null : await deliveredItems(db, data.goal);
    const prior = standing ? standing.items : delivered!.map(item => item.key as string);
    const own = delivered?.find(item => String(item.title ?? '').trim().toLowerCase() === data.goal.trim().toLowerCase())?.why ?? delivered?.[0]?.why;
    const outcome = data.state === 'running' ? (typeof own === 'string' && own.trim() ? own.trim() : data.outcome)
      : data.outcome !== undefined ? data.outcome : standing?.outcome;
    const review: GoalReview = { goal: data.goal, state: data.state, at: now.toISOString(), items: [...new Set([...data.items, ...prior])], ...(outcome ? { outcome } : {}), screenshots: kept, shortfalls: data.shortfalls, ...(data.reason ? { reason: data.reason } : {}) };
    work!.goalReview = review;
    await save(db, work!, actor.id, 'goal-review.recorded', now, { goal: data.goal, state: data.state, shortfalls: data.shortfalls.length });
    return { recorded: true, key: work!.key, goal: data.goal, state: data.state, screenshots: kept, outcome: review.outcome ?? null };
  }), { itemLock: id });
}
