import { legacyName } from '../../bin/legacy-names.mjs';
// Concern: the cycle's close step — end finished, failed-launch and attempt-bound sessions, reclaim lapsed leases, leftover worktrees and panes, and read the host's headroom, pressure and blockers.
import { existsSync } from 'node:fs';
import { basename, resolve, sep } from 'node:path';
import { dataDirectory } from '../install/worktree-root.js';
import { endedRuntimeStates } from '../model/sessions.js';
import type { Work } from '../model/work.js';
import { alreadyFixedClosure } from '../model/closure.js';
import type { CoordinationRounds } from '../server/work-view.js';
import { settledPurpose } from '../model/session-state.js';
import { attemptClaimedAt, attemptProgressFresh, attemptProgressWindowMs, noFileChangeEnding } from '../model/attempt-bound.js';
import { attemptCeilingMs, boundMinutes } from '../master/attempt-bound.js';
import { liveSessions } from '../model/registry-sessions.js';
import { reworkWorktreePath } from '../cli/workspace-worktree.js';
import { skipHostHelperUpdate } from '../hosts.js';
import { hostShimDigest } from '../host-shim.js';
import { recordLaunchFailure } from './sessions.js';
import { record, type DaemonEffects } from './effects.js';
import { message } from './state.js';
import { diskHeadroomStep, noteReclaimSkip } from './disk-headroom.js';
import { cpuPressureStep, heatClear, sessionUsageStep } from './cpu-pressure.js';
import { causeCleared, environmentCause } from './environment-blockers.js';
import { tallyLeftovers } from './leftovers.js';
import { earlyExitKey, silentLaunchMs, workerLaunchHealth } from './worker-launch-health.js';
import { closePane, iso, note, recordAction, tryNote } from './cycle-actions.js';
import type { Cycle } from './cycle.js';

const sessionEpoch = (session: { id: string; epoch?: number | null }) => session.epoch ?? Number(/:(\d+)$/.exec(session.id)?.[1]);

const recordSessionPatch = (effects: DaemonEffects, item: Work, session: NonNullable<Work['sessions']>[number], patch: { state: 'running' | 'finished'; outcome?: string; workTree?: { head: string | null; dirty: string | null; at: string } }) =>
  effects.recordSession?.(item, { id: session.id, kind: session.kind, principal: session.principal, runtime: session.runtime, host: session.host, subject: session.subject, ...patch });
const isControlPlaneUnreachable = (error: unknown): boolean => {
  if (!error || typeof error !== 'object') return false;
  if ((error as { confirmedRefusal?: unknown }).confirmedRefusal === true) return false;
  const status = (error as { status?: unknown }).status;
  if (typeof status === 'number') return status === 502 || status === 503 || status === 504;
  const name = (error as { name?: unknown }).name;
  if (name === 'TimeoutError' || name === 'AbortError' || name === 'FleetUnreachableError') return true;
  const text = typeof (error as { message?: unknown }).message === 'string' ? (error as { message: string }).message : '';
  return /^(?:fetch failed|terminated)$/i.test(text)
    || /is unreachable:|operation was aborted due to timeout|timed out|socket hang up|ECONNRESET|ECONNREFUSED|ETIMEDOUT/i.test(text);
};

export async function closeStep(cycle: Cycle) {
  const attemptedPanes = new Set<string>(), original = cycle.effects;
  // GY-4968: once a control-plane call in closeStep fails as unreachable (e.g. a 30 s HTTP timeout),
  // skip later control-plane calls in this cycle so sequential timeouts never stack past the 60 s step bound.
  let planeUnreachable = false;
  const trackPlane = <T>(call: () => Promise<T> | undefined): Promise<T | undefined> =>
    Promise.resolve().then(call).catch(error => { if (isControlPlaneUnreachable(error)) planeUnreachable = true; throw error; });
  cycle = { ...cycle, effects: { ...original, closeSession: pane => {
    attemptedPanes.add(pane);
    let timer: NodeJS.Timeout | undefined;
    return Promise.race([Promise.resolve().then(() => original.closeSession(pane)), new Promise<never>((_, reject) => {
      timer = setTimeout(() => reject(new Error('session close timed out after 5s; retrying next cycle')), 5_000);
    })]).finally(() => clearTimeout(timer));
  } } };
  const { config, state, effects, snapshot, clock } = cycle;
  for (const item of snapshot.work) if (item.stage === 'done') delete state.actions[earlyExitKey(item)];
  // Close ended, failed-launch, or attempt-bound sessions and record worktree progress on live ones (GY-2961).
  await Promise.all(snapshot.work.flatMap(item => (item.sessions ?? []).map(async session => {
    const here = session.host === config.hostId, key = `close:${item.id}:${session.id}`;
    if ((!here && session.state !== 'running') || state.actions[key]?.state === 'done' || cycle.launcher.busy(key) || (session.state !== 'running' && item.stage === 'done')) return;
    const failure = item.stage === 'done' || !here ? null : await workerLaunchHealth(cycle, item, session);
    if (session.state !== 'running' && !failure) return;
    const epoch = sessionEpoch(session), lease = item.lease;
    const endedReason = item.stage === 'done' ? `${item.key} is done`
      : session.kind !== 'implementation' ? null
      : !lease || lease.owner !== session.principal || lease.epoch !== epoch ? `${item.key}'s attempt ${epoch} has ended`
      : Date.parse(lease.expiresAt) <= clock ? `${item.key}'s lease for attempt ${epoch} lapsed` : null;
    const reason = endedReason ?? (session.state !== 'running' ? failure : null);
    const closeAndRecord = (outcome: string, failed: string, run: () => Promise<string>) =>
      tryNote(cycle, key, 'close', item.key, async () => {
        if (here) await closePane(effects, session.pane);
        const detail = await run();
        await trackPlane(() => recordSessionPatch(effects, item, session, { state: 'finished', outcome: outcome.slice(0, 500) }));
        return detail;
      }, failed, session.principal);
    if (reason) {
      await closeAndRecord(failure ?? `closed by the loop: ${reason}${here ? '' : ` (it ran on ${session.host})`}`, `Could not close ${session.id}`, async () => {
        if (here && session.pane) tallyLeftovers(state, 'panes');
        return `Closed ${session.id}${session.pane ? ` (pane ${session.pane})` : ''}: ${failure ?? reason}`;
      });
      return;
    }
    if (!here || session.kind !== 'implementation') return;
    // GY-4719: a launched Builder session that writes no run log line within 5 minutes is ended as a failed launch.
    // Launch preparation belongs to the silence window; completing it must not restart the clock.
    const dispatch = state.actions[`dispatch:${item.id}:${epoch - 1}`];
    const launchStartedAt = dispatch?.state === 'done' && dispatch.principal === session.principal
      ? dispatch.since ?? dispatch.at : session.runtimeStartedAt ?? session.startedAt;
    const launchAge = clock - Date.parse(launchStartedAt);
    if (effects.sessionHasLog && effects.endSilentLaunch && Number.isFinite(launchAge) && launchAge >= silentLaunchMs) {
      const hasLog = await Promise.resolve(effects.sessionHasLog(session)).catch(() => null);
      if (hasLog === false) {
        const mins = Math.round(silentLaunchMs / 60_000);
        const why = `${item.key} epoch ${epoch}: failed launch — the ${session.runtime ?? 'worker'} session wrote no run log line within ${mins} minutes of launch`;
        await closeAndRecord(why, `Could not end silent launch ${session.id}`, async () => {
          await trackPlane(() => effects.endSilentLaunch!(item, session, why));
          recordLaunchFailure(state, session.runtime ?? null, item, why, clock);
          const previous = state.actions[earlyExitKey(item)];
          await record(state, earlyExitKey(item), { kind: 'dispatch', work: item.key, principal: session.principal, epoch, state: 'failed', detail: why.slice(0, 500),
            attempts: (previous?.attempts ?? 0) + 1, cycle: state.cycle }, clock, effects.persist);
          return `Ended ${session.id}: ${why}`;
        });
        return;
      }
    }
    if (!effects.endAttemptBound) return;
    const claimedAt = attemptClaimedAt(item, epoch);
    if (!claimedAt || !Number.isFinite(Date.parse(claimedAt))) return;
    const space = item.workspaces?.find(entry => entry.epoch === epoch && entry.host === config.hostId);
    const reading = space ? await Promise.resolve(effects.worktreeState?.(space)).catch(() => null) ?? null : null;
    const baseline = !session.workTree && !!reading && !reading.dirty && (!session.initialHead || reading.head === session.initialHead);
    // GY-5259: a test script live in the checkout, or the attempt's own verification still pending, is progress like a file change.
    const running = !!reading?.testing || !!snapshot.workerVerifications?.some(job => job.key === item.key && job.epoch === epoch);
    const changed = (!!reading && !baseline && (!session.workTree || session.workTree.head !== reading.head || session.workTree.dirty !== reading.dirty)) || running;
    const tree = reading ?? (running ? { head: session.workTree?.head ?? session.initialHead ?? null, dirty: session.workTree?.dirty ?? null } : null);
    if (tree && (changed || baseline) && !planeUnreachable) try {
      await trackPlane(() => recordSessionPatch(effects, item, session, { state: 'running', workTree: { head: tree.head, dirty: tree.dirty, at: baseline && !running ? claimedAt : iso(clock) } }));
      session.updatedAt = iso(clock);
    } catch { /* the reading stands for the next cycle */ }
    const age = clock - Date.parse(claimedAt), ceiling = attemptCeilingMs(config.run);
    if (age < attemptProgressWindowMs || (age < ceiling && (changed || attemptProgressFresh(item, epoch, session.principal, claimedAt, clock)))) return;
    const why = age >= ceiling
      ? `it ran past the ${boundMinutes(ceiling)} ceiling with no submission, however steadily it progressed`
      : noFileChangeEnding;
    // GY-5203: the stop commits the attempt's uncommitted work and writes the capacity record, which on a loaded host outlasts the step; it runs beside the cycle.
    cycle.launcher.submit(key, [], async sink => {
      try {
        await closePane(effects, session.pane);
        const kept = await effects.endAttemptBound!(item, session, why);
        await recordSessionPatch(effects, item, session, { state: 'finished', outcome: `stopped by the attempt bound: ${why}`.slice(0, 500) });
        sink.push(await recordAction(cycle, key, 'close', item.key, 'done', `Ended ${session.id}${session.pane ? ` (pane ${session.pane})` : ''}: the attempt ${why}${kept?.state === 'committed' && kept.commit ? `; its uncommitted work is kept as ${kept.commit.slice(0, 12)}` : kept?.state === 'discarded' ? `; its uncommitted work could not be kept (${kept.detail ?? 'no detail'})` : ', and its worktree is as the attempt left it'}`, { principal: session.principal }));
      } catch (error) { sink.push(await recordAction(cycle, key, 'close', item.key, 'failed', `Could not end ${session.id} at its attempt bound: ${message(error)}`, { principal: session.principal })); }
    });
  })));
  // GY-3346: end live registry sessions recorded on another host so their role slots return before dispatch.
  if (!planeUnreachable && effects.registry && effects.endRegistrySession) {
    const registry = await trackPlane(() => effects.registry!()).catch(() => null);
    for (const session of liveSessions({ sessions: registry?.sessions ?? [] })) {
      if (planeUnreachable) break;
      if (session.host === config.hostId) continue;
      await tryNote(cycle, `close:registry:${session.id}`, 'close', session.work, async () => {
        await trackPlane(() => effects.endRegistrySession!(session.id, `recorded on ${session.host}, this install runs on ${config.hostId}`));
        return `Ended the ${session.role} registry session ${session.id}: recorded on ${session.host}, this install runs on ${config.hostId}`;
      }, `Could not end the ${session.role} registry session ${session.id} recorded on ${session.host}`);
    }
  }
  if (!planeUnreachable && effects.reclaimLease) for (const item of snapshot.work) {
    if (planeUnreachable) break;
    if (item.stage === 'done' || item.submission) continue;
    const lease = item.lease, end = (item as Work & CoordinationRounds).attemptEnd;
    // GY-2953, GY-2956: preserve uncommitted work on a lapsed or already-reconciled expired lease.
    const reconciled = !lease && effects.endExpiredLease && end?.end === 'expired' && end.epoch === item.epoch
      && !(item.capacity?.exhaustions ?? []).some(entry => entry.role === 'worker' && entry.epoch === end.epoch)
      ? item.workspaces?.find(entry => entry.epoch === end.epoch && entry.host === config.hostId) : null;
    const ended = lease ? (Date.parse(lease.expiresAt) <= clock ? lease : null) : reconciled ? { owner: reconciled.owner, epoch: reconciled.epoch } : null;
    if (!ended) continue;
    await tryNote(cycle, `reclaim:lease:${item.id}:${ended.epoch}`, 'reclaim', item.key, async () => {
      const kept = effects.endExpiredLease ? await trackPlane(() => effects.endExpiredLease!(item, ended)) : null;
      if (!kept && lease) await trackPlane(() => effects.reclaimLease!(item));
      return kept
        ? `${item.key}: epoch ${ended.epoch}'s lease lapsed with nothing submitted; its work is on the record for the redispatch's handoff (${kept.state}${kept.commit ? `, commit ${kept.commit.slice(0, 12)}` : ''}${kept.branch ? ` on ${kept.branch}` : ''})${lease ? ', and the lease is ended' : ', whose reconciliation the control plane had already recorded'}`
        : `${item.key}: the lease ${ended.owner} held under epoch ${ended.epoch} lapsed with nothing submitted; the control plane reconciles it`;
    }, `${item.key}: the lapsed lease could not be reconciled`, ended.owner, true);
  }
  // GY-3191, GY-3341, GY-3397, GY-3691: remove ended and leftover worktrees beside the cycle (up to 3 attempts per key).
  if (effects.removeWorktree) {
    const removeWorktree = (key: string, work: string, path: string, force: boolean, done: string, failed: string) => {
      const prior = state.actions[key];
      if (prior && (prior.state === 'done' || prior.attempts >= 3)) return;
      cycle.launcher.submit(key, [], async sink => {
        try { if (await effects.removeWorktree!(path, force)) { tallyLeftovers(state, 'worktrees'); if (state.leftovers.worktreeDisk) state.leftovers.worktreeDisk.stale = true; sink.push(await recordAction(cycle, key, 'reclaim', work, 'done', done)); } }
        catch (error) { sink.push(await recordAction(cycle, key, 'reclaim', work, 'failed', `${failed}: ${message(error)}`)); }
      });
    };
    for (const item of snapshot.work) for (const space of item.workspaces ?? []) {
      // GY-3632, GY-3689: skip worktrees reused by a later epoch, an open submitted item's rework, a live lease, or a running session.
      if (space.host !== config.hostId
        || (item.workspaces ?? []).some(later => later.epoch > space.epoch && later.host === config.hostId && later.path === space.path)
        || (item.stage !== 'done' && item.submission && reworkWorktreePath(item, space.branch, config.hostId) === space.path)
        || (item.lease && item.lease.epoch === space.epoch && Date.parse(item.lease.expiresAt) > clock)
        || (item.sessions ?? []).some(handle => handle.kind === 'implementation' && handle.state === 'running' && sessionEpoch(handle) === space.epoch)) continue;
      const force = item.stage === 'done' || space.epoch < item.epoch;
      removeWorktree(`worktree:${item.id}:${space.epoch}${force ? ':forced' : ''}`, item.key, space.path, force,
        `Removed ${item.key} epoch ${space.epoch}'s worktree ${space.path}: its attempt ended`,
        `Could not remove ${item.key} epoch ${space.epoch}'s worktree ${space.path}`);
    }
    for (const leftover of await effects.attemptWorktrees?.() ?? []) {
      const named = /^(GY-\d+)-(\d+)$/i.exec(basename(leftover.path));
      if (!named) continue;
      const workKey = named[1].toUpperCase(), held = snapshot.work.find(item => item.key.toUpperCase() === workKey);
      if (held ? held.stage !== 'done' || held.workspaces?.length : leftover.changedAt >= clock) continue;
      removeWorktree(`worktree:${named[1].toLowerCase()}-${named[2]}:forced`, workKey, leftover.path, true,
        `Removed the worktree ${leftover.path} of settled ${workKey} epoch ${named[2]}: nothing will resume in it`,
        `Could not remove the worktree ${leftover.path} of settled ${workKey}`);
    }
  }
  // GY-3691: measure worktree disk use beside the cycle when missing, stale, or over an hour old.
  const reading = state.leftovers.worktreeDisk;
  if (effects.worktreeDisk && (!reading || reading.stale || clock - Date.parse(reading.at) > 3_600_000)) {
    if (reading) reading.stale = false;
    cycle.launcher.submit('leftovers:worktree-disk', [], async () => {
      const bytes = await effects.worktreeDisk!();
      if (bytes === null) return;
      state.leftovers.worktreeDisk = { bytes, at: iso(cycle.now()), stale: !!state.leftovers.worktreeDisk?.stale };
      await effects.persist(state);
    });
  }
  // GY-2944: release agent-registry sessions for settled or vanished review/proof panes.
  if (!planeUnreachable && effects.releaseRegistrySession) for (const item of snapshot.work) {
    if (planeUnreachable) break;
    for (const session of item.sessions ?? []) {
      if (planeUnreachable) break;
      if (session.state !== 'running' || session.host !== config.hostId || (session.kind !== 'review' && session.kind !== 'proof')) continue;
      const paneGone = !!session.pane && cycle.herdr.available && !cycle.herdr.agents.some(agent => agent.pane_id === session.pane);
      const reason = settledPurpose(item, session, clock)
        ?? (paneGone ? `the Herdr inventory no longer reports pane ${session.pane} (${session.agentName ?? session.id}), so its session is gone` : null);
      if (!reason) continue;
      const kind = session.kind;
      await tryNote(cycle, `release:${item.id}:${session.id}`, 'close', item.key, async () => {
        const ended = await trackPlane(() => effects.releaseRegistrySession!({ key: item.key, id: session.id, kind, head: session.head ?? null, pane: session.pane ?? null, agentName: session.agentName ?? null }, reason));
        return `Released ${session.id}'s agent-registry session (${ended ?? 'none recorded'}): ${reason}`;
      }, `Could not release ${session.id}'s agent-registry session`, session.principal ?? null, true);
    }
  }
  // GY-3188: close idle panes whose session ended or whose runtime exited in a removed worktree.
  const launched = new Set<string>(), ended = new Set<string>(), live = new Set<string>();
  const judge = (item: Work, session: NonNullable<Work['sessions']>[number]) => {
    if (!session.pane) return;
    launched.add(session.pane);
    if (item.stage === 'done' || session.state !== 'running') { if (!live.has(session.pane)) ended.add(session.pane); }
    else { live.add(session.pane); ended.delete(session.pane); }
  };
  for (const item of snapshot.work) for (const session of item.sessions ?? []) judge(item, session);
  const masters = new Set([state.master, ...Object.values(state.personalMasters)].map(master => master.pane));
  const managedRoots = [resolve(dataDirectory(), 'worktrees'), ...(config.run.worktreeRoot ? [resolve(config.run.worktreeRoot)] : [])];
  const recoveredItems = new Set<string>();
  if (cycle.herdr.available) for (const agent of cycle.herdr.agents) {
    const cwd = (agent.cwd ?? '').replace(/ \(deleted\)$/, ''), pane = agent.pane_id;
    if (!pane || attemptedPanes.has(pane) || masters.has(pane) || live.has(pane) || agent.agent_status === 'working') continue;
    if (!new RegExp("\\/\\.(" + legacyName + "|mainworks)\\/worktrees\\/").test(cwd) && !managedRoots.some(root => cwd.startsWith(root + sep))) continue;
    const gone = !existsSync(cwd), exited = !agent.agent || endedRuntimeStates.includes(agent.agent_status ?? '');
    const due = () => ended.has(pane) || (gone && exited && launched.has(pane));
    if (!due() && !planeUnreachable && effects.sessionHistory) {
      const key = [...cwd.matchAll(/(?:^|[/-])(GY-\d+)(?=[/-]|$)/gi)].at(-1)?.[1].toUpperCase();
      const item = snapshot.work.find(work => work.key === key || work.workspaces?.some(space => space.path === cwd));
      if (item && !recoveredItems.has(item.id)) {
        const history = await trackPlane(() => effects.sessionHistory!(item)).catch(error => {
          if (isControlPlaneUnreachable(error)) return null;
          throw error;
        });
        if (history) {
          for (const session of history) judge(item, session);
          recoveredItems.add(item.id);
        }
      }
    }
    if (live.has(pane) || !due()) continue;
    const why = ended.has(pane) ? 'its session has ended' : `its runtime exited and its worktree ${cwd} is removed`;
    await tryNote(cycle, `pane:${pane}`, 'close', null, async () => { await closePane(effects, pane); tallyLeftovers(state, 'panes'); return `Closed pane ${pane}: ${why}`; }, `Could not close pane ${pane}`);
  }
  await effects.sweepCheckouts?.();
  for (const [fn, bucket, prefix, why] of [
    [effects.stopOrphanedProcesses, 'processes', 'orphans', 'still running against a removed worktree'],
    [effects.stopOrphanTrials, 'trialContainers', 'trial-orphans', 'a trial container whose checkout is gone or that outlived twice the trial deadline'],
  ] as const) {
    const stopped = await fn?.() ?? [];
    tallyLeftovers(state, bucket, stopped.length);
    if (stopped.length) await note(cycle, `${prefix}:${state.cycle}`, 'reclaim', null, 'done', `Stopped ${stopped.join(', ')}: ${why}`);
  }
  // GY-4128: hourly job-leftovers reclaim and CLI release sweep run beside the cycle, one at a time.
  let reclaimDone: Promise<void> | undefined;
  if (effects.reclaimJobLeftovers) {
    const cycleNumber = state.cycle;
    let settled!: () => void;
    const pending = new Promise<void>(resolve => { settled = resolve; });
    if (cycle.launcher.submit('leftovers:job-reclaim', [], async sink => {
      try {
        const before = await effects.diskVolumes?.();
        const swept = await effects.reclaimJobLeftovers!() ?? null;
        if (swept?.length && before) {
          const volume = before.find(volume => volume.docker) ?? before[0];
          const after = (await effects.diskVolumes!()).find(entry => entry.path === volume?.path);
          if (volume?.freeBytes != null && after?.freeBytes != null) {
            const reclaimed = { at: new Date(cycle.now()).toISOString(), bytes: Math.max(0, after.freeBytes - volume.freeBytes), freeBytes: after.freeBytes, removed: [...swept], ...(swept.freed ? { freed: swept.freed } : {}) };
            state.diskUse = { at: reclaimed.at, readings: [], top: [], ...state.diskUse, freeBytes: after.freeBytes, reclaimed };
            await effects.persist(state);
          }
        }
        if (!swept) return;
        const networks = swept.filter(entry => entry.startsWith('network ')).length;
        tallyLeftovers(state, 'reclaimed', swept.length - networks);
        tallyLeftovers(state, 'networks', networks);
        if (swept.length) sink.push(await recordAction(cycle, `job-leftovers:${cycleNumber}`, 'reclaim', null, 'done', `Removed ${swept.join(', ')}: left behind by jobs that have ended`, { cycle: cycleNumber }));
        const skip = await noteReclaimSkip(state, 'job-leftovers:skipped', swept, cycle.now(), effects.persist);
        if (skip) sink.push(skip);
      } catch (error) { cycle.log(`[mainworks-master] the job leftovers reclaim failed: ${message(error)}`); }
      finally { settled(); }
    })) reclaimDone = pending;
  }
  if (effects.sweepCliReleases) {
    const cycleNumber = state.cycle;
    cycle.launcher.submit('leftovers:cli-releases', [], async sink => {
      const releases = await effects.sweepCliReleases!().catch(error => { cycle.log(`[mainworks-master] the CLI release sweep failed: ${message(error)}`); return null; });
      if (releases?.removed.length) {
        tallyLeftovers(state, 'cliReleases', releases.removed.length);
        tallyLeftovers(state, 'cliReleaseBytes', releases.bytes);
        sink.push(await recordAction(cycle, `cli-releases:${cycleNumber}`, 'reclaim', null, 'done', `Removed ${releases.removed.length} CLI release copies (${Math.round(releases.bytes / 1e6)} MB) nothing serves or runs: ${releases.removed.join(', ')}`, { cycle: cycleNumber }));
      }
      if (releases?.left.length) cycle.log(`[mainworks-master] CLI release copies left in place: ${releases.left.join('; ')}`);
    });
  }
  const restamped = await effects.repairCliStamp?.().catch(error => { cycle.log(`[mainworks-master] the CLI release stamp check failed: ${message(error)}`); return null; });
  if (restamped) await note(cycle, `cli-stamp:${restamped.commit}`, 'reclaim', null, 'done', `Restored the CLI release commit stamp ${restamped.file} to ${restamped.commit.slice(0, 12)}, the commit checked out in it (was ${restamped.was?.slice(0, 12) ?? 'missing'})`);
  await diskHeadroomStep(reclaimDone ? { ...cycle, afterReclaim: reclaimDone } : cycle);
  await cpuPressureStep(cycle);
  // GY-3553: clear host-caused blockers once their cause clears; person/change blockers stay.
  if (!planeUnreachable && effects.unblock && effects.environmentReadings) {
    const blocked = snapshot.work.flatMap(item => {
      const cause = item.stage !== 'done' && item.blocker && !item.lease ? environmentCause(item.blocker) : null;
      return cause ? [{ item, cause }] : [];
    });
    if (blocked.length) {
      const readings = { ...await effects.environmentReadings(), heatClear: heatClear(state) };
      for (const { item, cause } of blocked) {
        if (planeUnreachable) break;
        const key = `environment-unblock:${item.id}:${item.blockedAt ?? item.revision}`;
        if (state.actions[key]?.state === 'done' || !await causeCleared(cause, item, readings)) continue;
        const reason = `The loop cleared the blocker: the ${cause} has cleared`;
        await tryNote(cycle, key, 'blocker', item.key, async () => { await trackPlane(() => effects.unblock!(item, reason)); return `${item.key}: ${reason}`; }, `Could not clear ${item.key}'s blocker (${cause} cleared)`);
      }
    }
  }
  // GY-5160: an item whose worker's blocker says main already fixes it is closed on this pass, as superseded by the fix it names. The close route judges that reference;
  // its refusal is the one note, per item and blocker, that says why the item cannot be closed, and the close is tried again next pass.
  if (!planeUnreachable && effects.close) for (const item of snapshot.work) {
    if (planeUnreachable) break;
    const blocker = item.stage !== 'done' && item.ready && !item.lease ? item.blocker : null;
    const fixed = blocker ? alreadyFixedClosure(blocker, item.key) : null;
    if (!blocker || !fixed) continue;
    const key = `already-fixed-close:${item.id}:${item.blockedAt ?? item.revision}`;
    await tryNote(cycle, key, 'judgement', item.key, async () => {
      await trackPlane(() => effects.close!(item, { kind: 'superseded', reason: blocker, ref: fixed.ref }, key));
      return `${item.key} closed as superseded by ${fixed.ref}: its blocker says main already fixes it`;
    }, `Could not close ${item.key}, whose blocker says main already fixes it`, config.operatorAgent?.id ?? null);
  }
  sessionUsageStep(cycle);
  const previousHosts = state.hosts;
  if (effects.hostReadings) {
    const nextHosts = await effects.hostReadings(previousHosts).catch(error => { cycle.log(`[mainworks-master] the host readings failed: ${message(error)}`); return previousHosts; });
    state.hosts = nextHosts.map(entry => {
      if (!entry.older || entry.away || entry.updateError) return entry;
      const prev = previousHosts.find(host => host.host === entry.host);
      return skipHostHelperUpdate(prev, cycle.now())
        ? { ...entry, updateError: prev!.updateError, updateFailedAt: prev!.updateFailedAt, ...(prev!.updateDigest ? { updateDigest: prev!.updateDigest } : {}) }
        : entry;
    });
  }
  if (effects.refreshHostHelper) for (const entry of state.hosts) {
    if (entry.local || entry.away || !entry.older || skipHostHelperUpdate(entry, cycle.now())) continue;
    cycle.launcher.submit(`host-helper-refresh:${entry.host}`, [], async () => {
      let error: string | null = null;
      try { error = (await effects.refreshHostHelper!(entry.host, entry.login)) ?? null; }
      catch (thrown) { error = message(thrown); }
      if (error) {
        state.hosts = state.hosts.map(host => host.host === entry.host ? { ...host, updateError: error!, updateFailedAt: iso(cycle.now()), updateDigest: hostShimDigest } : host);
        cycle.log(`[mainworks-master] host helper refresh failed for ${entry.host}: ${error}`);
        await effects.persist(state).catch(() => {});
      }
    });
  }
}
