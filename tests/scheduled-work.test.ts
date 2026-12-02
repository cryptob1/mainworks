import { test } from 'node:test';
import assert from 'node:assert/strict';
import { useTestStore } from './helpers/test-store.js';
import { api, apiOk } from './helpers/api.js';
import { slots } from '../src/model/schedules.js';
import { fileDueSchedules } from '../src/server/routes/schedules.js';
import type { Engine } from '../src/engine.js';
import type { Principal } from '../src/model.js';

// Scheduled work: the owner states a recurring goal once, and the loop files a fresh work item
// from it at each due time — exactly once per slot, however often the loop restarts.

test('unit:schedule-slots — a weekly slot lands on its weekday and wall time in the schedule\'s time zone', () => {
  const weekly = { every: 'week' as const, day: 1, time: '09:00', timeZone: 'America/New_York' };
  // Monday 2026-11-30 15:00 UTC is 10:00 in New York: the latest slot is that morning at 09:00 (14:00 UTC).
  const { latest, next } = slots(weekly, Date.parse('2026-11-30T15:00:00Z'));
  assert.equal(new Date(latest!).toISOString(), '2026-11-30T14:00:00.000Z');
  assert.equal(new Date(next!).toISOString(), '2026-12-07T14:00:00.000Z');
  const weekdays = slots({ every: 'weekday', time: '08:30', timeZone: 'UTC' }, Date.parse('2026-12-06T12:00:00Z')); // a Sunday
  assert.equal(new Date(weekdays.latest!).toISOString(), '2026-12-04T08:30:00.000Z', 'the weekend is skipped');
  assert.equal(new Date(weekdays.next!).toISOString(), '2026-12-07T08:30:00.000Z');
});

const admin: Principal = { id: 'owner', role: 'admin' };
const adminToken = `owner-${'t'.repeat(32)}`, loopToken = `loop-${'l'.repeat(40)}`;
let url = '', engine: Engine, services: { operatorAgents: { authenticate(secret: string): Promise<Principal | undefined> } };
useTestStore('scheduled-work', { principals: [admin], credentials: [{ ...admin, token: adminToken }] }, ctx => { ({ url, engine } = ctx); services = (ctx.http as unknown as { services: typeof services }).services; });

test('integration:scheduled-work — a due slot files one item, a restart in the same slot files none, a paused schedule files nothing', async () => {
  const owner = (path: string, body?: unknown) => apiOk(url, adminToken, path, body === undefined ? {} : { body });
  await owner('operator-agents', { id: 'master-loop', displayName: 'Loop', capabilities: [], scope: { repositories: ['owner/project'], workItems: ['*'] }, token: loopToken, reason: 'the loop files scheduled work' });
  const loop = (await services.operatorAgents.authenticate(loopToken))!;
  const time = new Date(Date.now() + 60_000).toISOString().slice(11, 16);
  const daily = (await owner('schedules', { title: 'Summarize competitor docs', description: 'What changed this week.', every: 'day', time, timeZone: 'UTC' })).schedule;
  await owner('schedules', { title: 'Paused digest', every: 'day', time, timeZone: 'UTC', enabled: false });

  // Nothing is due before the first slot after the schedule was set.
  assert.deepEqual((await fileDueSchedules(engine, loop, Date.now())).filed, []);

  // The loop wakes a minute after a slot two days on.
  const slot = slots(daily, Date.now() + 2 * 86_400_000).latest! + 60_000;
  const first = await fileDueSchedules(engine, loop, slot);
  assert.equal(first.filed.length, 1, 'one due slot files exactly one item, and the paused schedule none');
  assert.match(first.filed[0].item!, /^GY-\d+$/, JSON.stringify(first));
  const item = (await apiOk(url, adminToken, `work/${first.filed[0].item}`));
  const document = item.work ?? item;
  assert.match(document.title, /^Summarize competitor docs · \d{4}-\d{2}-\d{2}$/);
  assert.equal(document.description, 'What changed this week.');

  // A restart within the same slot (the loop calls again, later in the same day) files nothing.
  assert.deepEqual((await fileDueSchedules(engine, loop, slot)).filed, []);
  assert.deepEqual((await fileDueSchedules(engine, loop, slot + 3_600_000)).filed, []);

  const listed = (await owner('schedules')).schedules as { id: string; enabled: boolean; last: { item?: string } | null; next: string | null }[];
  assert.equal(listed.find(s => s.id === daily.id)!.last!.item, first.filed[0].item);
  assert.equal(listed.find(s => !s.enabled)!.next, null);

  // Pausing stops it; the next day's slot files nothing while it is paused.
  await owner('schedules', { ...daily, enabled: false });
  assert.deepEqual((await fileDueSchedules(engine, loop, slot + 86_400_000)).filed, []);

  // Only an admin manages schedules; the loop's identity may only file them.
  assert.equal((await api(url, loopToken, 'schedules', { body: { title: 'x', every: 'day', time: '09:00', timeZone: 'UTC' } })).status, 403);
  assert.equal((await api(url, loopToken, 'schedules/file', { body: {} })).status, 200);
  await owner(`schedules/${daily.id}/remove`, {});
  assert.equal(((await owner('schedules')).schedules as unknown[]).length, 1);
});
