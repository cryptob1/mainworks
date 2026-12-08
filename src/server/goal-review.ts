// Concern: GY-5104 — `POST /api/work/:id/goal-review`: the loop's coordinator records the goal review
// of the goal this item is first in, with its screenshots, which the item's screenshot route serves.
import type pg from 'pg';
import { z } from 'zod';
import { once } from '../store/mutations.js';
import { save } from '../store.js';
import { decisionWork } from '../store/decision-read.js';
import { demand, type Principal } from '../model.js';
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
    const outcome = data.outcome !== undefined ? data.outcome : work!.goalReview?.goal === data.goal ? work!.goalReview.outcome : undefined;
    const review: GoalReview = { goal: data.goal, state: data.state, at: now.toISOString(), items: data.items, ...(outcome ? { outcome } : {}), screenshots: kept, shortfalls: data.shortfalls, ...(data.reason ? { reason: data.reason } : {}) };
    work!.goalReview = review;
    await save(db, work!, actor.id, 'goal-review.recorded', now, { goal: data.goal, state: data.state, shortfalls: data.shortfalls.length });
    return { recorded: true, key: work!.key, goal: data.goal, state: data.state, screenshots: kept };
  }), { itemLock: id });
}
