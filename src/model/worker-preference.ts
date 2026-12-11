import type { AgentRegistry, FleetRole } from './registry.js';
import { quotaEnded } from './capacity.js';
import { deriveAccountPlan } from './provider-usage.js';
import { liveSessions } from './registry-sessions.js';
import { globSurface } from './repository-policy.js';
import { pathScopesOverlap, pathScope } from './documentation-glob.js';
/**
 * The order a role's accounts are tried in (GY-1746). Only the worker role has a preference: `fast`
 * moves the Pi accounts ahead of the others and `strong` leaves them out, each group keeping the
 * role's own order, so Pi serves the cheap first attempts and a sensitive or repeatedly reworked
 * item goes to the strong runtimes first. A role with no preference is tried in its stored order.
 */
export function workerOrder(registry: AgentRegistry, role: Pick<FleetRole, 'name' | 'accounts'>, prefer: 'fast' | 'strong' | null): string[] {
  if (role.name !== 'worker' || !prefer) return role.accounts;
  const isPi = (name: string) => { const account = registry.accounts.find(entry => entry.name === name); return registry.runtimes.find(entry => entry.name === account?.runtime)?.launch.kind === 'pi'; };
  const pi = role.accounts.filter(isPi), rest = role.accounts.filter(name => !pi.includes(name));
  // A strong-preferred item is held for a strong runtime rather than falling to Pi when none is eligible.
  return prefer === 'fast' ? [...pi, ...rest] : rest;
}

/**
 * The trial order that spreads concurrent launches across accounts and provider plans (GY-2943, GY-4791):
 * fewest live sessions on the account first, then fewest live sessions on its provider plan, with
 * the role's preference order breaking ties.
 */
export function planSpreadOrder(registry: AgentRegistry, order: readonly string[], hostSessions: readonly { account: string }[] = []): string[] {
  const planOf = (name: string) => { const account = registry.accounts.find(entry => entry.name === name); return account ? deriveAccountPlan(account, registry.accounts).planId : ''; };
  const byAccount = new Map<string, number>(), byPlan = new Map<string, number>();
  for (const session of [...liveSessions(registry), ...hostSessions]) {
    byAccount.set(session.account, (byAccount.get(session.account) ?? 0) + 1);
    const plan = planOf(session.account);
    if (plan) byPlan.set(plan, (byPlan.get(plan) ?? 0) + 1);
  }
  return [...order].sort((a, b) =>
    (byAccount.get(a) ?? 0) - (byAccount.get(b) ?? 0)
    || (byPlan.get(planOf(a)) ?? 0) - (byPlan.get(planOf(b)) ?? 0));
}
/**
 * Why a role cannot run on an account's runtime, or null (GY-3092): a role that limits its sessions
 * to a tool allowlist needs a runtime that names a tools flag, or the session would run every tool.
 */
export function roleUnsupported(registry: { accounts: { name: string; runtime: string }[]; runtimes: AgentRegistry['runtimes'] }, role: Pick<FleetRole, 'name' | 'policy'>, name: string): string | null {
  const account = registry.accounts.find(entry => entry.name === name), runtime = registry.runtimes.find(entry => entry.name === account?.runtime);
  if (!runtime || !role.policy?.tools?.length || runtime.launch.toolsFlag) return null;
  return `${name} runs ${runtime.name}, which names no tools flag for role ${role.name}'s tool allowlist`;
}
/**
 * The accounts a role fails over to once its own are all spent (GY-3092): every other registry
 * account, in registry order. The role's list is a preference, not a fence — except the worker role's,
 * which is one (GY-5124: a Builder never launches outside it, so the worker role asks for none here).
 * A `strong` worker preference still never takes a Pi account (GY-1746).
 */
export function fleetOrder(registry: AgentRegistry, role: Pick<FleetRole, 'name' | 'accounts'>, prefer: 'fast' | 'strong' | null): string[] {
  const pi = (name: string) => { const account = registry.accounts.find(entry => entry.name === name); return registry.runtimes.find(entry => entry.name === account?.runtime)?.launch.kind === 'pi'; };
  return registry.accounts.map(entry => entry.name).filter(name => !role.accounts.includes(name) && !(role.name === 'worker' && prefer === 'strong' && pi(name)));
}

/** The attempts an item gets on Pi before the strong runtimes take it: its first two. */
export const piAttempts = 2;
/**
 * Whether a directory scope overlaps one glob's surface. A literal glob's surface is a path, judged by
 * `pathScopesOverlap`; a wildcard's literal head may end mid-segment (`packages/api*` → `packages/api`),
 * so it is a string prefix: the scope overlaps when either begins with the other, and `packages/api-v2/`
 * is sensitive under `packages/api*\/secrets.json` as `packages/` is.
 */
export const surfaceOverlaps = (entry: string, glob: string) => {
  const surface = globSurface(glob);
  if (surface === glob.replace(/^\.\//, '')) return pathScopesOverlap(entry, surface);
  const scope = pathScope(entry).path;
  return scope.startsWith(surface) || surface.startsWith(scope);
};

/** What the preference reads of an item: the paths its criteria and description name and the attempts already made. The path lane is not among them. */
export interface PreferenceWork { /** Accepted so a whole item can be handed over; never read (GY-1772). */ lane?: string | null; criteria?: readonly { text: string }[] | null; description?: string | null; pipeline?: { reworkRounds?: number; attempts?: { cause?: string | null }[] } | null; reworkRounds?: number; attemptCount?: number; attemptCauses?: (string | null)[] }
/** GY-5736: the attempts an item has made on its own work: one its provider's usage limit ended is not among them. */
export const counted = (work: Pick<PreferenceWork, 'pipeline' | 'attemptCount' | 'attemptCauses'>) => work.pipeline?.attempts
  ? work.pipeline.attempts.filter(attempt => !quotaEnded(attempt?.cause)).length
  : (work.attemptCount ?? 0) - (work.attemptCauses ?? []).filter(quotaEnded).length;
