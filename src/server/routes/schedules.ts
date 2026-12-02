import { randomUUID } from 'node:crypto';
import { z } from 'zod';
import type pg from 'pg';
import { admin, demand, type Principal } from '../../model.js';
import { ReconciliationRetry, Refusal } from '../../model/refusal.js';
import { dueSlot, foldSchedules, scheduledItem, slots, type Schedule } from '../../model/schedules.js';
import { unownedFamilySql } from '../../store/tables/work.js';
import type { Engine } from '../../engine.js';
import { defineRoutes, parseJson } from '../routes.js';

const validTimeZone = (zone: string) => { try { new Intl.DateTimeFormat('en-US', { timeZone: zone }); return true; } catch { return false; } };

const scheduleInputSchema = z.object({
  id: z.string().uuid().optional(),
  title: z.string().trim().min(1).max(150),
  description: z.string().trim().max(5000).default(''),
  every: z.enum(['day', 'weekday', 'week']),
  /** The weekday of a weekly schedule, 0 = Sunday. */
  day: z.number().int().min(0).max(6).optional(),
  time: z.string().regex(/^([01]\d|2[0-3]):[0-5]\d$/, 'time is HH:MM, 24-hour'),
  timeZone: z.string().trim().min(1).max(100).refine(validTimeZone, 'Unknown time zone'),
  enabled: z.boolean().default(true),
}).strict().refine(input => input.every !== 'week' || input.day !== undefined, 'A weekly schedule names its day');

const append = (db: Pick<pg.Pool, 'query'>, actor: Principal, kind: string, schedule: unknown) =>
  db.query('INSERT INTO events(work_id,actor,kind,payload) VALUES(NULL,$1,$2,$3)', [actor.id, kind, JSON.stringify({ schedule })]);

export async function readSchedules(db: Pick<pg.Pool, 'query'>): Promise<Schedule[]> {
  return foldSchedules((await db.query(`SELECT actor,kind,payload,created_at FROM events WHERE ${unownedFamilySql('schedule.')} ORDER BY seq DESC`)).rows);
}

/**
 * File every due schedule's item (the loop calls this each cycle). Each slot creates under an
 * idempotency key bound to the slot, then records `schedule.filed`, so the slot is never filed again.
 * A create the control plane refuses is recorded too, with why, so it is not retried every cycle.
 */
export async function fileDueSchedules(engine: Engine, actor: Principal, now = Date.now()) {
  const filed: { schedule: string; item?: string; error?: string }[] = [];
  for (const schedule of await readSchedules(engine.store.pool)) {
    const slot = dueSlot(schedule, now);
    if (slot === null) continue;
    const at = new Date(slot).toISOString();
    let result: { item?: string; error?: string };
    try {
      const work = await engine.execute(actor, 'create', null, scheduledItem(schedule, slot), `schedule:${schedule.id}:${at}`) as { key: string };
      result = { item: work.key };
    } catch (error) {
      if (!(error instanceof z.ZodError || (error instanceof Refusal && error.status < 500 && !(error instanceof ReconciliationRetry)))) throw error;
      result = { error: error instanceof z.ZodError ? error.issues.map(issue => issue.message).join(', ') : error.message };
    }
    await append(engine.store.pool, actor, 'schedule.filed', { id: schedule.id, slot: at, ...result });
    filed.push({ schedule: schedule.title, ...result });
  }
  return { filed };
}

/** Scheduled work (admin): add, change, pause and delete schedules; the loop files what is due. */
export const scheduleRoutes = defineRoutes('schedules', [
  { method: 'GET', path: '/api/schedules', async handle({ actor, services }) {
    admin(actor);
    const now = Date.now();
    return { schedules: (await readSchedules(services.engine.store.pool)).map(schedule => ({ ...schedule, next: schedule.enabled ? new Date(slots(schedule, now).next!).toISOString() : null })) };
  } },
  { method: 'POST', path: '/api/schedules', async handle(context) {
    admin(context.actor);
    const { id, ...input } = scheduleInputSchema.parse(await parseJson(context, 20_000));
    return context.services.engine.store.transaction(async db => {
      if (id) demand((await readSchedules(db)).some(schedule => schedule.id === id), 'That schedule no longer exists', 404);
      const schedule = { id: id ?? randomUUID(), ...input, ...(input.every === 'week' ? {} : { day: undefined }) };
      await append(db, context.actor, 'schedule.set', schedule);
      return { schedule };
    }, { coordinationLock: false });
  } },
  { method: 'POST', path: /^\/api\/schedules\/([0-9a-f-]{36})\/remove$/, async handle({ actor, services }, [id]) {
    admin(actor);
    return services.engine.store.transaction(async db => {
      demand((await readSchedules(db)).some(schedule => schedule.id === id), 'That schedule no longer exists', 404);
      await append(db, actor, 'schedule.remove', { id });
      return { removed: id };
    }, { coordinationLock: false });
  } },
  { method: 'POST', path: '/api/schedules/file', async handle({ actor, services }) {
    demand(actor.role === 'operator-agent' || actor.role === 'admin', 'Scheduled work is filed by the loop', 403);
    // Check filing authority before any slot is consumed: a refused create would otherwise mark the slot filed.
    demand(actor.role === 'admin' || actor.scope?.workItems.includes('*'), 'Filing scheduled work needs wildcard work scope', 403);
    return fileDueSchedules(services.engine, actor);
  } },
]);
