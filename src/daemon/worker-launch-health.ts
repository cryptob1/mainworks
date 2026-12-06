// Concern: a runtime that started but failed before doing useful work is a failed launch.
import type { Work } from '../model.js';
import type { SessionHandle } from '../model/sessions.js';
import type { CoordinationRounds } from '../server/work-view.js';
import { resumeExitWindowMs } from '../master/session-resume.js';
import { launchStartMs } from '../master/launch.js';
import { redactString } from '../redaction.js';
import type { Cycle } from './cycle.js';
import { record } from './effects.js';
import { clearLaunchFailures, recordLaunchFailure } from './sessions.js';

import { earlyExitKey, leaseLossReason } from './repeated-failure.js';
import { detectLoggedOut, detectPaneLoggedOut, detectShellFailure } from '../master/runtime-prompt.js';
import { extractRefusedLoginHome, isLoginUnavailableMessage } from '../login-home.js';
export { earlyExitKey };
/** How long a launched Builder session may stay silent with no run log line before it is ended as a failed launch (GY-4719). */
export const silentLaunchMs = 5 * 60_000;

/** Read before the session closes: diagnose crashes and workers that stopped on a lease refusal. */
export async function workerLaunchHealth(cycle: Cycle, item: Work, session: SessionHandle): Promise<string | null> {
  if (session.kind !== 'implementation') return null;
  const { config, effects, state, clock } = cycle;
  const epoch = session.epoch ?? Number(/:(\d+)$/.exec(session.id)?.[1]);
  const profile = config.workers.find(profile => profile.principal === session.principal);
  const latest = (item as Work & CoordinationRounds).attemptEnd;
  const end = latest?.epoch === epoch ? latest : item.pipeline?.attempts.find(attempt => attempt.epoch === epoch);
  const ended = end?.epoch === epoch && !!end.endedAt;
  const startedAt = session.runtimeStartedAt ?? session.startedAt;
  const age = Date.parse(ended ? end.endedAt! : new Date(clock).toISOString()) - Date.parse(startedAt);
  const key = earlyExitKey(item);
  const runtime = session.runtime ?? null;
  const recovered = () => { if (state.failureRuns[item.id]?.kind === 'lease') delete state.failureRuns[item.id]; delete state.actions[key]; if (runtime) clearLaunchFailures(state, runtime, item); return null; };
  if (item.submission?.epoch === epoch) return epoch === item.epoch ? recovered() : null;
  // Dispatch already held this account and requeued the work. Its login refusal is not a strike.
  if (item.capacity?.exhaustions.some(entry => entry.role === 'worker' && entry.epoch === epoch && detectLoggedOut(entry.reason))) return epoch === item.epoch ? recovered() : null;
  const previous = state.actions[key];
  if (previous?.epoch != null && previous.epoch >= epoch) return previous.epoch === epoch ? previous.detail : null;
  const leaseMissing = !item.lease || item.lease.epoch !== epoch || Date.parse(item.lease.expiresAt) <= clock;
  const exited = ended || session.state === 'finished' || session.observed === 'ended';
  if (!exited) {
    if (epoch === item.epoch && state.failureRuns[item.id]?.kind !== 'lease' && age >= resumeExitWindowMs) {
      const hasLog = await Promise.resolve().then(() => effects.sessionHasLog?.(session)).catch(() => null);
      if (hasLog !== false) return recovered();
    }
    return null;
  }
  const screen = await Promise.resolve().then(() => effects.sessionScreen?.(session)).catch(() => null) ?? '';
  const exit = end?.cause?.match(/the agent process exited \((code (-?\d+)|SIG[A-Z0-9]+)\) while its lease was live/);
  // A clean exit is read from its last lines only: a sign-out it printed while working stays in its tail.
  const cleanExit = exit?.[2] === '0';
  if (!cleanExit && isLoginUnavailableMessage(screen)) {
    if (epoch === item.epoch) recovered();
    const refusedHome = extractRefusedLoginHome(screen);
    return refusedHome
      ? `Host fault: login-home refused ${refusedHome}`
      : `The ${runtime ?? 'Builder'} session waited for a usable login`;
  }
  const login = !exit ? null : cleanExit ? detectPaneLoggedOut(screen)?.reason ?? null : detectLoggedOut(screen);
  if (login) {
    await effects.holdSignedOutWorker?.(session, login, end?.endedAt ? Date.parse(end.endedAt) : clock);
    if (epoch === item.epoch) recovered();
    // Close also records this for an already-finished handle, so later cycles do not report it again.
    return `The ${runtime ?? 'Builder'} account is signed out: ${login}`;
  }
  // GY-5055: a shell that never started fails every command on this host; the runtime is held there, not the item.
  const shell = exit ? detectShellFailure(maskedTail(screen, profile?.environment, 20)) : null;
  if (shell) {
    await effects.holdBrokenRuntime?.(session, shell, end?.endedAt ? Date.parse(end.endedAt) : clock);
    if (epoch === item.epoch) recovered();
    return `The ${runtime ?? 'Builder'} runtime cannot start its shell on this host: ${shell}`;
  }
  // A successful process exit can still be an abandoned assignment: the agent stopped on a
  // lease refusal. Do not forgive it for running longer or preserving a commit first.
  // GY-3586: a run that ended inside its launch window was ended by its own dispatch, which read why
  // and started the next account under the next epoch. The snapshot keeps only the newest attempt's
  // end, so this one's is unknown here, not lost.
  const endedAtLaunch = !end && !!session.endedAt && Date.parse(session.endedAt) - Date.parse(session.startedAt) < launchStartMs(config);
  if ((leaseMissing && !endedAtLaunch && end?.end !== 'released' && end?.end !== 'submitted') || /Lease missing, expired, or superseded/.test(screen)) {
    // A newer attempt already claimed or submitted the item: this one was replaced, not lost; nothing to wake the Lead for.
    const newest = Math.max(item.epoch, item.submission?.epoch ?? 0);
    if (epoch < newest) return `${item.key} attempt ${epoch} superseded by attempt ${newest}`;
    const reason = `${item.key} epoch ${epoch}: ${leaseLossReason}`;
    await record(state, key, { kind: 'dispatch', work: item.key, principal: session.principal, epoch, state: 'failed', detail: reason,
      attempts: (previous?.attempts ?? 0) + 1, cycle: state.cycle }, clock, effects.persist);
    return reason;
  }
  if (epoch !== item.epoch) return null;
  // GY-5026: a session that exits 0 with its lease live stopped before submitting (44 of 49 in 24 h were
  // Muse Builders ending their one task mid-change). Record what it last said as the ending and keep its
  // runtime off this item, so the next attempt runs elsewhere instead of relaunching the same stop.
  if (cleanExit) {
    const said = maskedTail(screen, profile?.environment, 3).split('\n').map(line => line.trim()).filter(Boolean).join(' / ');
    const reason = `${item.key} epoch ${epoch}: the ${runtime ?? 'Builder'} session stopped (code 0) without submitting${said ? `; it last said: ${said}` : ''}`.slice(0, 500);
    recordLaunchFailure(state, runtime, item, reason, clock);
    await record(state, key, { kind: 'dispatch', work: item.key, principal: session.principal, epoch, state: 'failed', detail: reason,
      attempts: (previous?.attempts ?? 0) + 1, cycle: state.cycle }, clock, effects.persist);
    return reason;
  }
  if (age >= resumeExitWindowMs) return recovered();
  const space = item.workspaces.find(space => space.epoch === epoch && space.host === config.hostId);
  const reading = space && session.initialHead ? await Promise.resolve().then(() => effects.worktreeState?.(space)).catch(() => null) : null;
  if (reading?.head && reading.head !== session.initialHead) return recovered();
  // A release, blocker, lease expiry, successful exit or unreadable inventory is not proof of a crash.
  if (!ended || age < 0 || !exit) return recovered();
  const tail = maskedTail(screen, profile?.environment, 20);
  const reason = `${item.key} epoch ${epoch}: worker exited unsuccessfully (${exit[1]}) within ${resumeExitWindowMs / 1000}s without submitting or committing${tail ? `: ${tail}` : ''}`.slice(0, 500);
  recordLaunchFailure(state, runtime, item, reason, clock);
  await record(state, key, { kind: 'dispatch', work: item.key, principal: session.principal, epoch, state: 'failed', detail: reason,
    attempts: (previous?.attempts ?? 0) + 1, cycle: state.cycle }, clock, effects.persist);
  return reason;
}

/** The last LINES lines of a session's screen, credentials masked. */
function maskedTail(screen: string, environment: Record<string, string> | undefined, lines: number) {
  // Mask full values before taking a tail or bounding it: cutting a secret first can leak a prefix.
  let safe = screen;
  for (const [name, value] of Object.entries({ ...process.env, ...environment })) {
    if (value && /token|password|passwd|secret|api[_-]?key|authorization/i.test(name)) safe = safe.split(value).join('[redacted]');
  }
  return redactString(safe.replace(/\u001b\[[0-9;?]*[ -/]*[@-~]/g, '').split('\n').filter(line => line.trim()).slice(-lines).join('\n')).trim();
}
