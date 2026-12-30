// Operator-controlled, local Claude subscriptions only. Never select a session or make a model request.
import { createHash } from 'node:crypto';
import { readFileSync, realpathSync } from 'node:fs';
import { hostname } from 'node:os';
import { isAbsolute, resolve } from 'node:path';
import { z } from 'zod';
import { hostAccountCheck, hostAccountRecordUsable, hostAccountUsage, hostAccountUsageBackoff, hostAccountUsageLogin, localAccountSlots, recordHostAccountUsage, recordHostAccountUsageBackoff, recordHostAccountUsageLogin, withHostAccountUsageLock, type HostAccountUsage } from './host-accounts.js';
import { claudeAccount, claudeKeychainLogin } from './master/environment-quota.js';
import { defaultQuotaCeilingPercent } from './master/environments.js';
import type { UsageWindow } from './provider-usage.js';

const count = z.number().int().nonnegative();
const role = z.object({ role: z.string() });
const policy = z.object({
  roles: z.array(role.extend({ accounts: z.array(z.string()), concurrency: count })),
  accounts: z.array(z.object({
    name: z.string().regex(/^[a-zA-Z0-9][a-zA-Z0-9_.-]*$/), runtime: z.literal('claude'),
    host: z.string(), home: z.string().refine(isAbsolute), enabled: z.boolean(), eligible: z.boolean(),
    roles: z.array(role), held: z.array(role), maxSessions: count.nullable(),
    daily_cents: count.optional(), max_cents: count.optional(), remaining_credits: count.optional(),
    review_first: z.boolean().optional(),
    repair_review_first: z.boolean().optional(),
  })),
});

type Account = z.infer<typeof policy>['accounts'][number];
type Reading = { loggedIn: boolean | null; state?: string; usage: readonly { percent: number }[] };
/** A health answer plus when the observation it acted on was taken; null `sourceAt` means it was read from the provider just now. */
type Health = { state: 'available' | 'exhausted' | 'unavailable'; sourceAt: number | null };
/** How a login's credentials are read for identity: the file, or on macOS the Keychain entry Claude Code keeps them in. */
type KeychainReader = (service: string) => Promise<string | null>;

/** Reuse an actual provider observation for less than three minutes. Never renew its timestamp. */
const usageFreshMs = 180_000;
/** How long a registry row may be acted on, bounded by the observation's age and the login's own expiry. */
const registryRowMs = 120_000;
/** Bounds on the wait after a refused or failed usage request, shared by every probe on the host. */
const usageCooldown = { minMs: 60_000, maxMs: 3_600_000, fallbackMs: 120_000, maxFallbackMs: 1_800_000 } as const;
/** A timestamp just written by another probe on the host may sit moments ahead of this one's clock. */
const clockSkewMs = 5_000;
/** One request per login in this process; the login's usage lock serialises the other processes on the host. */
const inFlight = new Map<string, Promise<Reading>>();
const cooling: Reading = { loggedIn: true, state: 'cooling', usage: [] };
/** The login changed while its request ran: the answer belongs to the login that was replaced. */
const replaced: Reading = { loggedIn: true, state: 'replaced', usage: [] };

/** The login a usage request would use right now: a fingerprint of its access token and the token's own expiry. Null when there is none. */
async function currentLogin(home: string, keychain?: KeychainReader): Promise<{ token: string; expiresAt: number | null } | null> {
  const from = (oauth: any) => oauth && typeof oauth === 'object' && typeof oauth.accessToken === 'string' && oauth.accessToken
    ? { token: createHash('sha256').update(oauth.accessToken).digest('hex'), expiresAt: typeof oauth.expiresAt === 'number' ? oauth.expiresAt : null } : null;
  let oauth: any;
  try { oauth = JSON.parse(readFileSync(resolve(home, '.credentials.json'), 'utf8'))?.claudeAiOauth; } catch { oauth = null; }
  // macOS Claude Code writes no .credentials.json: the same login lives in its Keychain entry,
  // read through the same source the usage request uses (only on macOS, with any injected reader).
  const entry = from(oauth) ?? from((await claudeKeychainLogin(home, keychain))?.claudeAiOauth);
  if (entry) return entry;
  return null;
}

/** Whether two reads of a login name the same access token and the same expiry. */
const sameLogin = (a: { token: string | null; expiresAt: number | null } | null, b: { token: string | null; expiresAt: number | null } | null) =>
  a !== null && b !== null && a.token !== null && a.token === b.token && (a.expiresAt ?? null) === (b.expiresAt ?? null);

function retryAfterMs(value: string | null, now: number) {
  const text = value?.trim();
  if (!text) return null;
  if (/^\d+$/.test(text)) return Number(text) * 1000;
  const at = Date.parse(text);
  return Number.isNaN(at) ? null : at - now;
}

/** The provider's Retry-After kept within bounds, or a fallback that doubles per consecutive failure. */
function usageCooldownMs(retryAfter: string | null, failures: number, now: number) {
  const stated = retryAfterMs(retryAfter, now);
  if (stated !== null) return Math.min(usageCooldown.maxMs, Math.max(usageCooldown.minMs, stated));
  return Math.min(usageCooldown.maxFallbackMs, usageCooldown.fallbackMs * 2 ** Math.min(Math.max(failures - 1, 0), 10));
}

const validUsage = (usage: Reading['usage']) => usage.length > 0 && usage.every(w => Number.isFinite(w.percent) && w.percent >= 0);

function judge(reading: Reading) {
  if (!reading.loggedIn) return 'unavailable';
  if (reading.state === 'exhausted') return 'exhausted';
  if ((reading.state !== undefined && reading.state !== 'available') || !validUsage(reading.usage)) return 'unavailable';
  return reading.usage.some(w => w.percent >= defaultQuotaCeilingPercent) ? 'exhausted' : 'available';
}

/** The provider's answer as the host's shared usage record. */
function observation(reading: { loggedIn: boolean; usage: UsageWindow[]; note: string | null }): HostAccountUsage['quota'] {
  const usage = reading.usage.map(w => ({ window: w.window, percent: w.percent, resetsAt: w.resetsAt, ...(w.limitList ? { limitList: true as const } : {}) }));
  const spent = validUsage(usage) && usage.some(w => w.percent >= defaultQuotaCeilingPercent);
  const state: HostAccountUsage['quota']['state'] = !reading.loggedIn || !validUsage(usage) ? 'unknown' : spent ? 'exhausted' : 'available';
  const resetsAt = spent ? usage.map(w => w.resetsAt).filter((at): at is string => !!at).sort().at(-1) ?? null : null;
  return { loggedIn: reading.loggedIn, state, usage, resetsAt, reason: reading.note };
}

/** A saved observation still fresh for the login that made it, or a shared cooldown still running; null when the provider may be asked. */
async function remembered(home: string, now: number, keychain?: KeychainReader): Promise<{ reading: Reading; sourceAt: number } | null> {
  // A record that exists but cannot be used, or a directory that cannot be written, would let
  // every caller ask again: fail closed without a request until the operator restores it.
  if (!hostAccountRecordUsable(home)) return { reading: cooling, sourceAt: now };
  const saved = hostAccountUsage(home);
  if (saved && !saved.key) {
    const at = Date.parse(saved.at);
    // A timestamp written moments ahead by another probe is the freshest read there is; an
    // observation dated further ahead is arbitrary data and is not trusted (negative age).
    const age = now - at;
    if (age >= -clockSkewMs && age < usageFreshMs) {
      // Expiry is checked against the login only where it can matter: a reading that is not
      // offered as available carries no allowance to inherit.
      if (judge(saved.quota) !== 'available') return { reading: saved.quota, sourceAt: at };
      const recorded = hostAccountUsageLogin(home);
      if (recorded) {
        const current = await currentLogin(home, keychain);
        // Fail closed: a replaced, refreshed or expired login inherits no earlier allowance.
        const same = current !== null && sameLogin(current, recorded) && (current.expiresAt === null || current.expiresAt > now);
        if (same) return { reading: saved.quota, sourceAt: at };
      }
    }
  }
  const backoff = hostAccountUsageBackoff(home);
  const left = backoff ? Date.parse(backoff.until) - now : NaN;
  return left > 0 && left <= usageCooldown.maxMs ? { reading: cooling, sourceAt: now } : null;
}

/** The login's usage: remembered, or one provider request whose outcome every probe on the host shares. */
async function usage(account: Account, now: number, fetch: typeof globalThis.fetch, keychain?: KeychainReader): Promise<Reading> {
  const { name, home } = account;
  const known = await remembered(home, now, keychain);
  if (known) return known.reading;
  const pending = inFlight.get(home);
  if (pending) return pending;
  const running = withHostAccountUsageLock<Reading>(home, async () => {
    // Another probe on the host may have asked while this one waited for the lock.
    const again = await remembered(home, now, keychain);
    if (again) return again.reading;
    const sent = await currentLogin(home, keychain); // The login this request is made with, captured before it is sent.
    const seen: { called: boolean; status: number | null; retryAfter: string | null } = { called: false, status: null, retryAfter: null };
    const observed = (async (input: Parameters<typeof globalThis.fetch>[0], init?: RequestInit) => {
      seen.called = true;
      const response = await fetch(input, init);
      seen.status = response.status;
      seen.retryAfter = response.headers.get('retry-after');
      return response;
    }) as typeof globalThis.fetch;
    const reading = await claudeAccount({ name, kind: 'claude', home }, { fetch: observed, keychain }, now);
    if (!seen.called) return reading; // No credentials or an expired token: nothing was sent.
    try {
      if (seen.status !== null && seen.status >= 200 && seen.status < 300) {
        // The observation belongs to the login that was sent, not whatever is on disk afterwards:
        // a login replaced or refreshed in flight asks the provider again instead of inheriting it.
        recordHostAccountUsage(home, { key: null, at: new Date(now).toISOString(), health: null, quota: observation(reading) });
        recordHostAccountUsageLogin(home, sent);
        recordHostAccountUsageBackoff(home, null);
      } else {
        const previous = hostAccountUsageBackoff(home);
        const failures = previous && Number.isInteger(previous.failures) && now - Date.parse(previous.until) < usageCooldown.maxFallbackMs ? previous.failures + 1 : 1;
        recordHostAccountUsageBackoff(home, { at: new Date(now).toISOString(), until: new Date(now + usageCooldownMs(seen.retryAfter, failures, now)).toISOString(), failures, status: seen.status });
      }
    } catch { /* unrecorded: the next refresh may ask again */ }
    // A login replaced or refreshed while the request ran is not the one that answered: this
    // refresh fails closed for the alias rather than offering the old login's allowance. Two
    // missing identities on both sides are not a replacement: an identity this host cannot read
    // (and could not send) is treated as unchanged.
    const after = await currentLogin(home, keychain);
    return sent === null && after === null ? reading : sameLogin(sent, after) ? reading : replaced;
  }).finally(() => inFlight.delete(home));
  inFlight.set(home, running);
  return running;
}

async function health(account: Account, now: number, fetch: typeof globalThis.fetch, keychain?: KeychainReader): Promise<Health> {
  const last = hostAccountCheck(account.home);
  if (last && last.quota.state !== 'available' && Date.parse(last.nextCheck) > now) return { state: 'unavailable', sourceAt: null };
  const known = await remembered(account.home, now, keychain);
  // Reuse an actual provider observation for at most three minutes, and only for the login that made it. Never renew its timestamp.
  if (known) return { state: judge(known.reading), sourceAt: known.sourceAt };
  return { state: judge(await usage(account, now, fetch, keychain)), sourceAt: null };
}

export async function localRegistry(raw: unknown, fetch = globalThis.fetch, now = Date.now(), keychain?: KeychainReader) {
  const { accounts, roles } = policy.parse(raw);
  const names = new Set<string>(), homes = new Set<string>();
  for (const account of accounts) {
    if (names.has(account.name)) throw new Error('Duplicate account');
    names.add(account.name);
    if (!account.enabled || !account.eligible || account.host !== hostname()) continue;
    const home = realpathSync(account.home);
    if (homes.has(home)) throw new Error('Duplicate account home');
    homes.add(home);
  }
  const worker = roles.find(r => r.role === 'worker');
  const reviewer = roles.find(r => r.role === 'reviewer');
  const rows = await Promise.all(accounts.map(async a => {
    const capacity = (pool: typeof worker) => {
      if (!pool?.concurrency || !a.enabled || !a.eligible || a.host !== hostname() ||
        !pool.accounts.includes(a.name) || !a.roles.some(r => r.role === pool.role) ||
        a.held.some(r => r.role === pool.role)) return 0;
      return a.maxSessions ?? (pool.role === 'worker' ? pool.concurrency : 1);
    };
    const build = capacity(worker), review = capacity(reviewer);
    const limit = Math.max(build, review);
    const free = limit ? await localAccountSlots(a.home, limit, now) : 0;
    const daily = a.daily_cents ?? 0, max = a.max_cents ?? 0;
    const budget = (!daily && !max) || (max > 0 && daily >= max);
    const { state, sourceAt } = free && budget && a.remaining_credits !== 0 ? await health(a, now, fetch, keychain) : { state: 'unavailable' as const, sourceAt: null };
    // The row is acted on only while its observation is fresh and the login itself still stands.
    let until = now + registryRowMs;
    if (sourceAt !== null) until = Math.min(until, sourceAt + usageFreshMs);
    // Only a row that would be offered reads the login again; a disabled or unavailable account
    // makes no identity read, so no Keychain or credential file is touched for it.
    if (state === 'available') {
      const expiresAt = (await currentLogin(a.home, keychain))?.expiresAt;
      if (typeof expiresAt === 'number') until = Math.min(until, Math.max(expiresAt, now));
    }
    return { a, build, review, free, state, until };
  }));

  // Spend shared reviewer capacity in policy order only after checking local availability.
  const assigned = new Map<string, number>();
  let left = reviewer?.concurrency ?? 0;
  for (const name of reviewer?.accounts ?? []) {
    if (!left) break;
    const row = rows.find(entry => entry.a.name === name);
    if (!row?.review || row.state !== 'available' || assigned.has(name)) continue;
    const slots = Math.min(row.free, row.review, row.build || row.free, left);
    assigned.set(name, slots);
    left -= slots;
  }
  return Object.fromEntries(rows.map(({ a, build, free, state, until }) => {
    const { host, daily_cents, max_cents, remaining_credits } = a;
    const review = assigned.get(a.name);
    const roles: string[] = [];
    if (review) roles.push('reviewer');
    if (build) roles.push('worker');
    // Both roles share one alias lock. A dual-role alias uses the smaller cap.
    const slots = review ?? Math.min(build, free);
    return [a.name, { host, roles, slots, state: !slots && state === 'available' ? 'unavailable' : state,
      ...(a.review_first ? { review_first: true } : {}),
      ...(a.repair_review_first ? { repair_review_first: true } : {}),
      daily_cents, max_cents, remaining_credits, valid_until: new Date(until).toISOString() }] as const;
  }));
}
