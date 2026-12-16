// Operator-controlled, local Claude subscriptions only. Never select a session or make a model request.
import { realpathSync } from 'node:fs';
import { hostname } from 'node:os';
import { isAbsolute } from 'node:path';
import { z } from 'zod';
import { hostAccountCheck, hostAccountUsage, localAccountSlots } from './host-accounts.js';
import { claudeAccount } from './master/environment-quota.js';
import { defaultQuotaCeilingPercent } from './master/environments.js';

const count = z.number().int().nonnegative();
const role = z.object({ role: z.string() });
const policy = z.object({
  roles: z.array(role.extend({ accounts: z.array(z.string()), concurrency: count })),
  accounts: z.array(z.object({
    name: z.string().regex(/^[a-zA-Z0-9][a-zA-Z0-9_.-]*$/), runtime: z.literal('claude'),
    host: z.string(), home: z.string().refine(isAbsolute), enabled: z.boolean(), eligible: z.boolean(),
    roles: z.array(role), held: z.array(role), maxSessions: count.nullable(),
    daily_cents: count.optional(), max_cents: count.optional(), remaining_credits: count.optional(),
  })),
});

type Account = z.infer<typeof policy>['accounts'][number];

async function health(account: Account, now: number, fetch: typeof globalThis.fetch) {
  const { name, home } = account;
  const last = hostAccountCheck(home);
  if (last && last.quota.state !== 'available' && Date.parse(last.nextCheck) > now) return 'unavailable';
  const saved = hostAccountUsage(home);
  const age = saved ? now - Date.parse(saved.at) : Infinity;
  // Reuse an actual provider observation for at most five minutes. Never renew its timestamp.
  const reading = saved && !saved.key && age >= 0 && age < 180_000
    ? saved.quota
    : await claudeAccount({ name, kind: 'claude', home }, { fetch }, now);
  if (!reading.loggedIn || ('state' in reading && reading.state !== 'available') ||
    !reading.usage.length || !reading.usage.every(w => Number.isFinite(w.percent) && w.percent >= 0)) return 'unavailable';
  return reading.usage.some(w => w.percent >= defaultQuotaCeilingPercent) ? 'exhausted' : 'available';
}

export async function localRegistry(raw: unknown, fetch = globalThis.fetch) {
  const { accounts, roles } = policy.parse(raw);
  const now = Date.now(), names = new Set<string>(), homes = new Set<string>();
  const limits = new Map<string, Map<string, number>>();
  for (const account of accounts) {
    if (names.has(account.name)) throw new Error('Duplicate account');
    names.add(account.name);
    limits.set(account.name, new Map());
    if (!account.enabled || !account.eligible || account.host !== hostname()) continue;
    const home = realpathSync(account.home);
    if (homes.has(home)) throw new Error('Duplicate account home');
    homes.add(home);
  }
  // V3 locks slots by alias. Split a shared reviewer cap in fixed preference order so a
  // busy reviewer cannot lend an already reserved slot to the next account.
  for (const { role, accounts: order, concurrency } of roles) {
    if (!concurrency || !['worker', 'reviewer'].includes(role)) continue;
    let left = concurrency;
    for (const name of order) {
      const a = accounts.find(entry => entry.name === name);
      if (!a?.enabled || !a.eligible || a.host !== hostname() ||
        !a.roles.some(r => r.role === role) || a.held.some(r => r.role === role)) continue;
      const cap = role === 'worker' ? a.maxSessions ?? concurrency : Math.min(a.maxSessions ?? 1, left);
      if (cap > 0) limits.get(name)!.set(role, cap);
      if (role === 'reviewer') left -= cap;
    }
  }
  return Object.fromEntries(await Promise.all(accounts.map(async a => {
    const allowed = limits.get(a.name)!;
    const { host, daily_cents, max_cents, remaining_credits } = a;
    const slots = allowed.size ? await localAccountSlots(a.home, Math.min(...allowed.values()), now) : 0;
    const state = slots && remaining_credits !== 0 ? await health(a, now, fetch) : 'unavailable';
    return [a.name, { host, roles: [...allowed.keys()].sort(), slots, state, daily_cents, max_cents, remaining_credits,
      valid_until: new Date(now + 120_000).toISOString() }];
  })));
}
