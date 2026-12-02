// Scheduled work: the owner states a recurring goal once, and the loop files a fresh work item from
// it at each due time. A schedule lives on the event ledger as `schedule.*` rows (no table of its
// own): `schedule.set` and `schedule.remove` are the owner's changes, `schedule.filed` records the
// slot the loop filed, so a slot is filed once however often the loop restarts.

/** What the owner sets; validated by the schedule route's schema. */
export interface ScheduleInput { title: string; description: string; every: 'day' | 'weekday' | 'week'; day?: number; time: string; timeZone: string; enabled: boolean }

export interface Schedule extends ScheduleInput {
  id: string;
  /** When the owner last set it; a slot before this is never filed, so a resumed schedule does not file what it missed while paused. */
  updatedAt: string; by: string;
  /** The last slot the loop filed, and the item it filed or why it could not. */
  last: { slot: string; item?: string; error?: string } | null;
}

export const days = ['Sunday', 'Monday', 'Tuesday', 'Wednesday', 'Thursday', 'Friday', 'Saturday'] as const;

/** "Every Monday at 09:00 (Europe/London)". */
export const cadenceText = (s: Pick<ScheduleInput, 'every' | 'day' | 'time' | 'timeZone'>) =>
  `${s.every === 'day' ? 'Every day' : s.every === 'weekday' ? 'Every weekday' : `Every ${days[s.day ?? 1]}`} at ${s.time} (${s.timeZone})`;

/** The wall clock of `at` in `timeZone`, as if it were UTC. */
function wall(at: number, timeZone: string) {
  const parts = Object.fromEntries(new Intl.DateTimeFormat('en-US', { timeZone, hourCycle: 'h23', year: 'numeric', month: 'numeric', day: 'numeric', hour: 'numeric', minute: 'numeric', second: 'numeric' })
    .formatToParts(at).map(part => [part.type, Number(part.value)]));
  return Date.UTC(parts.year, parts.month - 1, parts.day, parts.hour, parts.minute, parts.second);
}
/** The instant a wall-clock time (given as if UTC) happens in `timeZone`. */
function instant(wallAsUtc: number, timeZone: string) {
  const first = wallAsUtc - (wall(wallAsUtc, timeZone) - wallAsUtc);
  return wallAsUtc - (wall(first, timeZone) - first);
}

/** The schedule's slots around `now`: the newest at or before it (`latest`) and the first after it (`next`). */
export function slots(s: Pick<ScheduleInput, 'every' | 'day' | 'time' | 'timeZone'>, now: number) {
  const today = new Date(wall(now, s.timeZone));
  const [hour, minute] = s.time.split(':').map(Number);
  let latest: number | null = null, next: number | null = null;
  for (let offset = -8; offset <= 8; offset++) {
    const day = new Date(Date.UTC(today.getUTCFullYear(), today.getUTCMonth(), today.getUTCDate() + offset, hour, minute));
    const weekday = day.getUTCDay();
    if (s.every === 'week' ? weekday !== s.day : s.every === 'weekday' && (weekday === 0 || weekday === 6)) continue;
    const at = instant(day.getTime(), s.timeZone);
    if (at <= now) latest = at;
    else if (next === null) next = at;
  }
  return { latest, next };
}

/** The slot to file now, or null: enabled, set before the slot, and not filed for it yet. */
export function dueSlot(s: Schedule, now: number): number | null {
  if (!s.enabled) return null;
  const { latest } = slots(s, now);
  if (latest === null || latest < Date.parse(s.updatedAt)) return null;
  return s.last && Date.parse(s.last.slot) >= latest ? null : latest;
}

/** The current schedules, folded from their `schedule.*` events read newest first. */
export function foldSchedules(rows: { actor: string; kind: string; payload: any; created_at: Date }[]): Schedule[] {
  const byId = new Map<string, Schedule>();
  for (const row of [...rows].reverse()) {
    const entry = row.payload?.schedule, prior = byId.get(entry?.id);
    if (row.kind === 'schedule.set') byId.set(entry.id, { ...entry, updatedAt: row.created_at.toISOString(), by: row.actor, last: prior?.last ?? null });
    else if (row.kind === 'schedule.remove') byId.delete(entry.id);
    else if (row.kind === 'schedule.filed' && prior) prior.last = { slot: entry.slot, ...(entry.item ? { item: entry.item } : {}), ...(entry.error ? { error: entry.error } : {}) };
  }
  return [...byId.values()];
}

/** The work item one slot files: the owner's goal, dated, for the master to write criteria for. */
export function scheduledItem(s: Schedule, slot: number) {
  const date = new Date(wall(slot, s.timeZone)).toISOString().slice(0, 10);
  return {
    title: `${s.title} · ${date}`,
    description: s.description,
    why: `The owner asked for this on a schedule: ${cadenceText(s)}.`.slice(0, 300),
    simplest: 'It repeats a goal the owner stated once; the Lead writes the criteria as for any new item.',
    goal: s.title.slice(0, 120),
    reason: `Scheduled: ${cadenceText(s)}`,
  };
}
