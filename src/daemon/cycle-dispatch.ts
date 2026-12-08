// Concern: the cycle's dispatch step — fill the pipeline from backlog, apply reworks, launch workers, ask human proofs, run one dispatch tick, and tend the Lead session.
import { WorkerSandboxError } from '../worker-sandbox.js';
import type { Work } from '../model/work.js';
import { workersAllowed } from '../master/worker-pool.js';
import { assertDispatchable, HeadlessWorkerExit, workerRunHandle, type WorkerRun } from '../master/dispatch.js';
import { BaseFetchError } from '../master/worktrees.js';
import { providerLimit, type ExhaustionSignal } from '../model/capacity.js';
import { checkoutTrustLine } from '../harness.js';
import { dispatchSort, inPipeline, resourceConflicts, sharedPlannedTestFiles, sharedResources } from '../coordination.js';
import { capacityRefusal, capacityWaitHint } from '../fleet.js';
import { loadRefusal, loadWaitPhrase } from '../remote-session.js';
import { isSlotWait } from './master-stalled-delivery.js';
import { isLoginHomeRefusalError, isLoginUnavailableError } from '../login-home.js';
import { reworkCapHeld } from '../model/rework-ground.js';
import { sessionName } from '../session-name.js';
import { dispatchKey } from './reconcile.js';
import { neededRework, reworkKey } from './rework.js';
import { dueHumanProofs } from '../model/human-proof.js';
import { hotspots } from './hotspots.js';
import { hostCauseRefusal, loopOwnedRefusal, ownerHoldRefusal } from '../model/loop-owned.js';
import { actionStallDelay, actionStallThreshold } from '../model/action-progress.js';
import { backedOffAccounts, canaryOffer, canaryVerdict, profileHealth, recordLaunchFailure } from './sessions.js';
import { lastIdleStoppedOwner } from '../model/attempt-bound.js';
import { pinnedInstall, repinRuntime, type CanaryOffer } from '../model/registry.js';
import { snapshotLedger } from './cycle-merge-writer.js';
import type { MergeWriterState } from './merge-writer-state.js';
import { awaitsMerge } from '../model/merge-queue.js';
import { heavyJobLimit, heavyJobsDirectory, reclaimIdleHostSlots, currentSlotHolders } from '../master/verification-slots.js';
import { earlyExitKey, launchObservationExit } from './worker-launch-health.js';
import { cpuWaiting } from './cpu-pressure.js';
import { clearedHolds } from './hold-release.js';
import { plannerStep } from './planner.js';
import { isReadyOrReleasedUnclaimed, isReleasedInFlight, recordSupplyReading } from './supply-history.js';
import { accountNames, advanceFailureRuns, diagnosisSection, failureHeld, repeatingItems } from './repeated-failure.js';
import { recordStallAlarm, stallAlarm } from './stall-alarm.js';
import { emptyMasterSession, message, touchStanding, type DaemonAction, type DaemonState } from './state.js';
import { iso, note, recordAction, tryNote } from './cycle-actions.js';
import { masterSession } from './cycle-master.js';
import type { Cycle } from './cycle.js';

/** GY-3605: how long the dispatch step waits the dispatcher's tick out; a slower tick runs on beside the cycle. */
export const tickWaitMs = 10_000;
/** GY-4992: how long the dispatch step waits its control-plane writes out; slower ones finish beside the cycle. */
export const writeWaitMs = 10_000;
/** GY-5191: how long the dispatch step waits the Lead session's upkeep out; a slower one runs on beside the cycle. */
export const masterWaitMs = 10_000;

/** The cursor key of the standing checkout-trust attention line (GY-3225). */
export const checkoutTrustKey = 'checkout-trust';
/** The standing worker-pool growth failure (GY-3299): master status and Needs you show it until growth succeeds. */
export const workerGrowthKey = 'workers:grow';

/** Dispatch: fill the pipeline from backlog (GY-2991), apply reworks, launch workers, ask human proofs, run dispatch tick, and wake the master. */
const refusalsLogged = new WeakMap<DaemonState, Set<string>>();
/** The dispatch step: the install's own scope, then each person's under that person's master state (GY-3037). */
export async function dispatchStep(cycle: Cycle) {
  await dispatchScope(cycle);
  if (cycle.config.forPerson) return;
  const { config, state, effects } = cycle;
  for (const person of config.people ?? []) {
    const scopedConfig = { ...config, forPerson: person, masterAgentName: sessionName(config.masterAgentName, person) };
    state.personalMasters[person] ??= emptyMasterSession();
    const scopedState = { ...state, get master() { return state.personalMasters[person]; }, set master(value) { state.personalMasters[person] = value; } };
    await dispatchScope({ ...cycle, config: scopedConfig, state: scopedState, effects: { ...effects, release: undefined, dispatchTick: undefined, masterSession: effects.personalMasterSession?.(scopedConfig), persist: () => effects.persist(state) } });
  }
}
async function dispatchScope(cycle: Cycle) {
  const { config, state, effects, snapshot, clock, herdr, credentials, launcher } = cycle;
  const registry = effects.registry ? await effects.registry().catch(() => null) : null;
  const allowed = workersAllowed(config, registry);
  const runningWorkers = () => snapshot.work.flatMap(item => item.sessions ?? []).filter(session => session.kind === 'implementation' && session.state === 'running').length;
  const identity = config.operatorAgent ? { id: config.operatorAgent.id, role: 'operator-agent' as const } : undefined;
  cycle.buildersPaused = registry?.roles.find(role => role.name === 'worker')?.concurrency === 0;
  if (registry && effects.growWorkers) try {
    const added = await effects.growWorkers(config, allowed);
    if (added.length) await note(cycle, `workers:${allowed}`, 'config', null, 'done', `Added worker profile${added.length === 1 ? '' : 's'} ${added.map(profile => profile.name).join(', ')}: the registry worker role allows ${allowed} workers`);
    if (state.actions[workerGrowthKey]) { delete state.actions[workerGrowthKey]; await effects.persist(state); }
  } catch (error) {
    const available = config.workers.filter(profile => profile.mode === 'launch').length;
    await note(cycle, workerGrowthKey, 'attention', null, 'failed', `Could not add worker profiles for the ${allowed} workers the registry worker role allows: ${available} of ${allowed} worker profiles exist, ${runningWorkers()} running. ${message(error)}`);
  }
  advanceFailureRuns(state, snapshot.work, accountNames(config.workers));
  // GY-4992: the control-plane writes, each under the 30 s request bound, get writeWaitMs; slower ones finish beside the cycle, one batch at a time.
  const writing = dispatchWriting.get(state.actions) ?? new Set<string>(), scope = config.forPerson ?? '';
  dispatchWriting.set(state.actions, writing);
  if (!writing.has(scope)) {
    writing.add(scope);
    let timer: NodeJS.Timeout | undefined;
    const writes = dispatchWrites(cycle, allowed, identity)
      .catch(error => cycle.log(`[mainworks-master] cycle ${state.cycle}: the dispatch step's control-plane writes failed and run again next cycle: ${message(error)}`))
      .finally(() => writing.delete(scope));
    try { await Promise.race([writes, new Promise(resolve => { timer = setTimeout(resolve, writeWaitMs); })]); }
    finally { clearTimeout(timer); }
  }
  const open = snapshot.work.filter(item => item.stage !== 'done' && (item.owner ?? null) === (config.forPerson ?? null));
  const health = profileHealth(config.workers, credentials, herdr.agents, state, clock, snapshot.work);
  const taken = cycle.reservedProfiles, hot = new Set(hotspots(open, clock).map(entry => entry.file));
  // GY-3539: log new exclusive-resource refusals once.
  const before = refusalsLogged.get(state) ?? new Set<string>(), standing = new Set<string>();
  refusalsLogged.set(state, standing);
  const refused = (item: Work, resource: string, holder: string) => {
    const line = `${item.key} waits: exclusive resource ${resource} is held by ${holder}`;
    if (!before.has(line) && !standing.has(line)) cycle.log(`[mainworks-master] cycle ${state.cycle}: ${line}`);
    standing.add(line);
  };
  const claimable = dispatchSort(open.filter(item => {
    try { assertDispatchable(item, snapshot.work, snapshot.now); return true; }
    catch (error) {
      if (message(error).startsWith('Dispatch blocked by exclusive resources')) for (const held of resourceConflicts(item, snapshot.work, clock)) refused(item, held.resource, held.key);
      return false;
    }
  }), hot, clock);
  const launched: Work[] = [];
  // GY-3103: offer newer installed runtime versions as single-launch canaries and repin on pass.
  let offers: CanaryOffer[] = [];
  if (registry && !state.diskHeadroom) for (const runtime of registry.runtimes) {
    const offer = canaryOffer(runtime), canary = state.canaries[runtime.name];
    if (!offer || canary?.entry !== offer.entry || (canary.epoch === null && clock - Date.parse(canary.startedAt ?? '') > 1_800_000)) {
      delete state.canaries[runtime.name];
      if (offer) offers.push(offer);
      continue;
    }
    if (canary.inconclusive && canary.startedAt === null) { offers.push(offer); continue; }
    if (canary.failed || canary.epoch === null) continue;
    const item = snapshot.work.find(entry => entry.key === canary.work);
    if (!item) { delete state.canaries[runtime.name]; continue; }
    const verdict = canaryVerdict(item, canary.epoch, clock);
    if (!verdict) continue;
    if (!verdict.passed) {
      const incident = state.actions[earlyExitKey(item)];
      const spent = item.capacity?.exhaustions.findLast(entry => entry.role === 'worker' && entry.epoch === canary.epoch);
      await failCanary(cycle, runtime.name, incident?.epoch === canary.epoch ? incident.detail : `${item.key} epoch ${canary.epoch}: ${verdict.why}`, spent && { reason: spent.reason, resetsAt: spent.resetsAt });
      continue;
    }
    const reason = `Canary ${item.key} epoch ${canary.epoch} on ${runtime.name} ${canary.version} ${verdict.why}; ${runtime.name} now launches from ${canary.entry} instead of ${pinnedInstall(runtime)?.entry}`.slice(0, 500);
    await tryNote(cycle, `runtime-canary:${runtime.name}`, 'judgement', item.key, async () => {
      await effects.setRuntime!(repinRuntime(runtime, canary.entry), reason);
      delete state.canaries[runtime.name];
      return reason;
    }, `Could not switch ${runtime.name} to ${canary.version} after its canary passed`);
  }
  // GY-3149: freed worker slots go to highest-priority waiting items first.
  const waiting = claimable.filter(item => state.actions[dispatchKey(item)]?.state === 'waiting').map(item => item.priority);
  const slotHeldAbove = waiting.length ? Math.min(...waiting) : Infinity;
  const ahead: { key: string; priority: number; done: Promise<void> }[] = [];
  // GY-3225: roles whose launches this checkout's folder-trust check refuses, held with one standing attention line.
  const trustRefusals = await Promise.resolve(effects.checkoutTrust?.(registry)).catch(() => []);
  const refusedRoles = cycle.checkoutTrustRefused = new Set((trustRefusals ?? []).map(entry => entry.role));
  if (!refusedRoles.size) { if (state.actions[checkoutTrustKey]) { delete state.actions[checkoutTrustKey]; await effects.persist(state); } }
  else if (state.actions[checkoutTrustKey]?.state === 'failed') touchStanding(state, checkoutTrustKey, iso(clock));
  else await recordAction(cycle, checkoutTrustKey, 'attention', null, 'failed', checkoutTrustLine(trustRefusals!), { attempts: 1 });
  // GY-3335, GY-3576: resubmit unblocked finished heads beside the cycle without spending a worker session.
  if (effects.resubmit) for (const item of open) {
    const finished = item.finishedBlockerHead;
    if (!finished || !item.ready || item.blocker || item.hold || item.lease || item.submission && !item.reworkRequested) continue;
    const key = `resubmit:${item.id}:${finished.head}:${finished.epoch}`;
    if (launcher.busy(key) || state.actions[key]?.state === 'done') continue;
    launcher.submit(key, [], async () => {
      const attempts = (state.actions[key]?.attempts ?? 0) + 1;
      const entry = (outcome: DaemonAction['state'], detail: string) => recordAction(cycle, key, 'dispatch', item.key, outcome, detail, { epoch: finished.epoch, attempts });
      await entry('started', `Resubmitting ${item.key}'s finished head ${finished.head.slice(0, 12)} with no worker session`);
      try { await entry('done', await effects.resubmit!(item, finished.head)); }
      catch (error) { await entry('failed', `Could not resubmit ${item.key}'s finished head ${finished.head.slice(0, 12)}: ${message(error)}; it is retried next cycle`); }
    });
  }
  const cpuWaitingLine = cpuWaiting(state) ?? undefined;
  if (!state.diskHeadroom && !cpuWaitingLine && !refusedRoles.has('worker')) for (const item of claimable) {
    const holder = launched.find(other => sharedResources(item, other).length);
    if (holder) { refused(item, sharedResources(item, holder)[0]!, holder.key); continue; }
    const incident = state.actions[earlyExitKey(item)], key = dispatchKey(item);
    if (launched.some(other => sharedPlannedTestFiles(item, other).length) || reworkCapHeld(item) || failureHeld(state.failureRuns[item.id])
      || (incident?.state === 'failed' && incident.attempts >= actionStallThreshold && clock - Date.parse(incident.at) < actionStallDelay(incident.attempts))
      || launcher.busy(key) || state.actions[key]?.state === 'done' || item.priority > slotHeldAbove) continue;
    const idleOwner = lastIdleStoppedOwner(item);
    const free = health.filter(entry => entry.busy || taken.has(entry.profile.name)).length < allowed
      ? health.find(entry => entry.healthy && !taken.has(entry.profile.name) && (!idleOwner || entry.profile.principal !== idleOwner))
        ?? health.find(entry => entry.healthy && !taken.has(entry.profile.name))
      : undefined;
    if (!free) continue;
    const held = backedOffAccounts(state, registry, free.profile, item, clock, config.hostId);
    if (held.all) continue;
    taken.add(free.profile.name);
    const canaries = offers;
    offers = [];
    for (const offer of canaries) state.canaries[offer.runtime] = { entry: offer.entry, version: offer.version, work: item.key, epoch: null, startedAt: iso(clock), failed: null, inconclusive: state.canaries[offer.runtime]?.inconclusive ?? null };
    const before = ahead.filter(entry => entry.priority < item.priority);
    let settled!: () => void;
    ahead.push({ key, priority: item.priority, done: new Promise<void>(resolve => { settled = resolve; }) });
    const profile = free.profile, exclude = held.exclude;
    launcher.submit(key, [profile.name], async sink => {
      try {
        await Promise.all(before.map(entry => entry.done));
        if (before.some(entry => state.actions[entry.key]?.state === 'waiting')) return;
        let runtime: string | null = null;
        const settle = async (canary: { runtime: string; failed: string | null } | null | undefined, epoch?: number, startedAt?: string | null) => {
          for (const offer of canaries) {
            const claimed = state.canaries[offer.runtime];
            if (claimed?.work !== item.key || claimed.epoch !== null) continue;
            if (canary?.runtime !== offer.runtime) { if (claimed.inconclusive) state.canaries[offer.runtime] = { ...claimed, startedAt: null }; else delete state.canaries[offer.runtime]; }
            else if (canary.failed) await failCanary(cycle, offer.runtime, `${item.key}: ${canary.failed}`);
            else state.canaries[offer.runtime] = { ...claimed, epoch: epoch ?? item.epoch + 1, startedAt: startedAt ?? iso(cycle.now()), inconclusive: null };
          }
        };
        const standing = state.actions[key], attempts = (standing?.attempts ?? 0) + 1, at = iso(cycle.now());
        // GY-5082: a standing slot wait keeps its record while it is retried, `since` being when the wait began, so
        // the two-hour wake (master-stalled-delivery.ts) comes once per wait; every other outcome keeps its own clock.
        const slotWait = standing?.state === 'waiting' && isSlotWait(standing.detail);
        const entry = (outcome: DaemonAction['state'], detail: string) => recordAction(cycle, key, 'dispatch', item.key, outcome, detail, { principal: profile.principal, epoch: item.epoch, attempts, since: outcome === 'waiting' && slotWait ? standing.since ?? standing.at : at });
        if (!slotWait) await entry('started', `Dispatching ${item.key} to ${profile.name}`);
        try {
          const onRun = async (run: WorkerRun) => effects.recordSession?.(item, workerRunHandle(item, profile, config.hostId, run));
          const launched = await effects.dispatch(item, profile, herdr.agents, snapshot, { diagnosis: diagnosisSection(state.failureRuns[item.id]), canaries, exclude, onRuntime: kind => { runtime = kind; }, onRun }) as { run?: string; epoch?: number; runtime?: string | null; initialHead?: string | null; runtimeStartedAt?: string | null; canary?: { runtime: string; failed: string | null } | null; account?: { environment: string } | null; passedOver?: { account: string; reason: string }[] } | undefined;
          await settle(launched?.canary, launched?.epoch, launched?.runtimeStartedAt);
          if (launched?.run && launched.epoch) await effects.recordSession?.(item, workerRunHandle(item, profile, config.hostId, { epoch: launched.epoch, run: launched.run, runtime: launched.runtime ?? profile.kind ?? profile.mode, account: null, outcome: null,
            initialHead: launched.initialHead, runtimeStartedAt: launched.runtimeStartedAt }))?.catch(() => undefined);
          const builder = launched?.account ? `${launched.account.environment} (${launched.runtime ?? 'unknown runtime'})` : profile.name;
          // GY-5114: an account the dispatch could not borrow is named with why, beside the account that took the item.
          const passedOver = launched?.passedOver ?? [];
          sink.push(await entry('done', `Dispatched ${item.key} to ${builder}; the worker launcher claimed under ${profile.principal}${passedOver.map(passed => `; ${passed.account} was passed over: ${passed.reason}`).join('')}`));
        } catch (error) {
          await settle(null);
          const full = capacityRefusal(error);
          if (full) { sink.push(await entry('waiting', `Dispatch of ${item.key} waits for a worker slot (${capacityWaitHint(full)}), retried on the first cycle one frees: ${full}`)); return; }
          const load = loadRefusal(error);
          if (load) { sink.push(await entry('waiting', `Dispatch of ${item.key} ${loadWaitPhrase}: ${load}`)); return; }
          if (isLoginHomeRefusalError(error)) { sink.push(await entry('waiting', `Host fault: login-home refused ${error.home || 'a login home'} (${message(error)}); ${item.key} is retried next cycle`)); return; }
          if (isLoginUnavailableError(error)) { sink.push(await entry('waiting', `Dispatch of ${item.key} waits for a usable login, retried next cycle: ${message(error)}`)); return; }
          if (error instanceof WorkerSandboxError) { sink.push(await entry('done', `Blocked ${item.key} until its sandbox is repaired: ${message(error)}`)); return; }
          // GY-5105: a failed fetch of origin/main is the host's step; it backs off no runtime or account.
          if (error instanceof BaseFetchError) { sink.push(await entry('failed', `Dispatch of ${item.key} failed before launch: ${message(error)}; it is retried next cycle on any eligible account`)); return; }
          // GY-5069: a worker that exited at once with no commit and no Mainworks call fails its account on this host, which cools down; the item keeps no strike, wakes nobody and is relaunched elsewhere.
          const launchFailure = error instanceof HeadlessWorkerExit ? await launchObservationExit(cycle, item, error, profile.environment) : null;
          if (launchFailure) { sink.push(await entry('done', `Dispatch of ${item.key} to ${profile.name} ended at once: ${launchFailure}; the account is cooled down on this host and the item is relaunched off it`)); return; }
          recordLaunchFailure(state, runtime, item, message(error), cycle.now());
          if (error instanceof HeadlessWorkerExit) await recordAction(cycle, earlyExitKey(item), 'dispatch', item.key, 'failed', `${item.key} epoch ${error.epoch}: ${error.message}`.slice(0, 500), { principal: profile.principal, epoch: error.epoch });
          sink.push(await entry('failed', `Dispatch of ${item.key} to ${profile.name} failed: ${message(error)}; it is retried next cycle`));
        }
      } finally { settled(); }
    });
    launched.push(item);
  }
  if (effects.askHumanProof) for (const item of open) for (const proof of dueHumanProofs(item)) {
    await tryNote(cycle, `human-proof:${item.id}:${proof}:${item.candidate!.sha}:${item.policyRevision}`, 'judgement', item.key, async () => {
      await effects.askHumanProof!(item, proof);
      return `Asked a person for ${proof} on ${item.candidate!.sha.slice(0, 12)}`;
    }, `Could not ask a person for ${proof} on ${item.key}`, null, true);
  }
  // GY-3502: prune expired or settled launch back-offs.
  const live = new Set(snapshot.work.filter(item => item.stage !== 'done').map(item => item.id));
  const launching = new Set(open.filter(item => launched.includes(item) || launcher.busy(dispatchKey(item))).map(item => item.id));
  for (const [key, entry] of Object.entries(state.launchBackoff)) {
    const id = key.slice(key.indexOf(':') + 1);
    if (!live.has(id) || Date.parse(entry.until) <= clock && !launching.has(id)) delete state.launchBackoff[key];
  }
  // GY-5069: a cooldown is kept while it holds or its last launch failure is within the hour it counts.
  for (const [key, entry] of Object.entries(state.launchCooldowns)) if (Date.parse(entry.until) <= clock && entry.failures.every(failure => clock - Date.parse(failure.at) >= 3_600_000)) delete state.launchCooldowns[key];
  // GY-3432, GY-3835, GY-4334: update stall alarm, supply reading and headless planner when ready work is low.
  if (!config.forPerson) {
    const freeSlots = allowed - runningWorkers();
    const repeating = repeatingItems(state.failureRuns), unheld = (item: Work) => !repeating.has(item.key) && !reworkCapHeld(item);
    const releasable = releasableBacklog(snapshot.work, identity).filter(item => (item.owner ?? null) === null);
    const alarm = stallAlarm({ now: clock, work: snapshot.work, open: open.filter(unheld), ready: claimable.filter(unheld), releasable,
      released: open.filter(item => item.ready && item.stage !== 'done').length, freeSlots, state,
      hosts: state.hosts, holders: currentSlotHolders(heavyJobsDirectory()),
      waitingTrials: (state.mergeWriter.inFlights ?? []).filter(trial => trial.step.includes('waiting for a host heavy-job slot')).map(({ key }) => ({ key })) });
    await reclaimIdleHostSlots(heavyJobsDirectory());
    if (recordStallAlarm(state, alarm, clock)) { cycle.log(`[mainworks-master] cycle ${state.cycle}: ${alarm ?? 'the stall alarm cleared'}`); await effects.persist(state); }
    recordSupplyReading(state, { inFlight: snapshot.work.filter(isReleasedInFlight).length, ready: snapshot.work.filter(item => isReadyOrReleasedUnclaimed(item, clock)).length, freeSlots: Math.max(0, freeSlots) }, clock);
    plannerStep(cycle, { freeSlots, releasableCount: releasable.length });
  }
  // GY-3605, GY-3965: run one dispatch tick at a time, waiting up to tickWaitMs before continuing to masterSession.
  let timer: NodeJS.Timeout | undefined;
  const tick = ticking.has(state) ? undefined : effects.dispatchTick?.(snapshot, cpuWaitingLine)?.finally(() => ticking.delete(state));
  if (tick) ticking.add(state);
  try { if (tick) await Promise.race([tick, new Promise(resolve => { timer = setTimeout(resolve, tickWaitMs); })]); }
  finally { clearTimeout(timer); await tendMaster(cycle, open, registry); }
}
const ticking = new WeakSet<DaemonState>();
const tending = new WeakMap<DaemonState['actions'], Map<string, number>>();

/** GY-5191: the Lead session's upkeep gets masterWaitMs; a slower one finishes beside the cycle, one per scope at a time. GY-5304: it judges the Lead's account against `registry`, the document this scope already read. */
async function tendMaster(cycle: Cycle, open: Work[], registry: Parameters<typeof masterSession>[2]) {
  const { state, config } = cycle, scope = config.forPerson ?? '';
  const running = tending.get(state.actions) ?? new Map<string, number>();
  tending.set(state.actions, running);
  const since = running.get(scope);
  if (since !== undefined) { cycle.log(`[mainworks-master] cycle ${state.cycle}: the Lead session upkeep is still running since ${iso(since)}; skipping it until it settles`); return; }
  running.set(scope, cycle.now());
  let timer: NodeJS.Timeout | undefined, late = false;
  const upkeep = masterSession(cycle, open, registry).finally(() => running.delete(scope));
  upkeep.catch(error => { if (late) cycle.log(`[mainworks-master] cycle ${state.cycle}: the Lead session upkeep failed and runs again next cycle: ${message(error)}`); });
  try { await Promise.race([upkeep, new Promise(resolve => { timer = setTimeout(() => { late = true; resolve(undefined); }, masterWaitMs); })]); }
  finally { clearTimeout(timer); }
}
const dispatchWriting = new WeakMap<DaemonState['actions'], Set<string>>();

/** The dispatch step's control-plane writes: release cleared holds (GY-4917), fill the pipeline from backlog (GY-2991), apply reworks. */
async function dispatchWrites(cycle: Cycle, allowed: number, identity: { id: string; role: 'operator-agent' } | undefined) {
  const { config, state, effects, snapshot, clock } = cycle;
  // GY-4917: release each typed hold whose condition now holds.
  const holds = effects.release ? await clearedHolds(snapshot.work, clock, effects.deployed) : { cleared: [], failed: [] };
  // GY-5021: a check that cannot answer is noted once per item and revision; the hold stays.
  for (const { item, error } of holds.failed) {
    const key = `hold-check:${item.id}:${item.revision}`;
    if (!state.actions[key]) await note(cycle, key, 'judgement', item.key, 'failed', `Could not check ${item.key}'s hold: ${error}`.slice(0, 1900), config.operatorAgent?.id ?? null);
  }
  for (const { item, reason } of holds.cleared) {
    await tryNote(cycle, `hold-release:${item.id}:${item.revision}`, 'judgement', item.key, async () => {
      const released = await effects.release!(item, reason) as Work | undefined;
      const index = snapshot.work.findIndex(entry => entry.id === item.id);
      if (index >= 0 && released && typeof released === 'object' && 'ready' in released) snapshot.work[index] = released;
      return `Released ${item.key}: ${reason}`;
    }, `Could not release ${item.key} from its hold`, config.operatorAgent?.id ?? null);
  }
  if (effects.release) {
    let pipelineRoom = allowed - snapshot.work.filter(item => inPipeline(item, snapshot.work, clock)).length;
    const queue = testQueueStatus(snapshot.work, state.mergeWriter, state.hosts, clock);
    let queued = queue.count, queueRoom = queue.limit - queued;
    let landsAloneInFlight = snapshot.work.some(item => item.landsAlone && inPipeline(item, snapshot.work, clock));
    for (const item of releasableBacklog(snapshot.work, identity)) {
      const ledger = item.landsAlone ? snapshotLedger(snapshot.work) : null;
      const busyInTestOrMerge = !!ledger && (snapshot.work.some(other => other.id !== item.id && other.stage !== 'done'
        && (other.stage === 'test' || other.stage === 'acceptance' || other.stage === 'merge' || awaitsMerge(other, ledger)))
        || activeMergeEntries(snapshot.work, state.mergeWriter, item.id).length > 0);
      if (!item.yardRepair && (landsAloneInFlight || pipelineRoom <= 0 || queueRoom <= 0 || busyInTestOrMerge)) continue;
      if (resourceConflicts(item, snapshot.work, clock).length || snapshot.work.some(other => other.id !== item.id && other.stage !== 'done' && other.ready && sharedResources(item, other).length)) continue;
      const filled = snapshot.work.filter(entry => inPipeline(entry, snapshot.work, clock)).length;
      await tryNote(cycle, `release:${item.id}:${item.revision}`, 'judgement', item.key, async () => {
        const overCap = !!item.yardRepair && (pipelineRoom <= 0 || queueRoom <= 0 || landsAloneInFlight);
        const governing = queueRoom <= pipelineRoom ? `test-queue limit (${queued} of ${queue.limit} queued)` : `worker-concurrency limit (${filled} of ${allowed} in flight)`;
        const reason = overCap
          ? `${item.key} is a yard repair, so the loop releases it past the pipeline cap: ${filled} item(s) in flight of concurrency ${allowed}, ${queued} head(s) in the test queue of limit ${queue.limit}, and every dependency of ${item.key} is done`
          : `The loop keeps the pipeline full under the ${governing}: ${filled} item(s) in flight of concurrency ${allowed}, ${queued} head(s) in the test queue of limit ${queue.limit}${item.landsAlone ? ', lands alone with nothing else in test or merge' : ''}, and every dependency of ${item.key} is done`;
        const released = await effects.release!(item, reason) as Work | undefined;
        const index = snapshot.work.findIndex(entry => entry.id === item.id);
        if (index >= 0 && released && typeof released === 'object' && 'ready' in released) snapshot.work[index] = released;
        if (!item.yardRepair) { pipelineRoom -= 1; queueRoom -= 1; queued += 1; if (item.landsAlone) landsAloneInFlight = true; }
        return overCap
          ? `Released yard repair ${item.key} past the pipeline cap: ${filled}/${allowed} in flight, ${queued}/${queue.limit} test queue, and every dependency is done`
          : `Released ${item.key} to keep the pipeline full under the ${governing}: ${filled}/${allowed} in flight, ${queue.limit - queueRoom}/${queue.limit} test queue, and every dependency is done`;
      }, `Could not release ${item.key} from backlog`, config.operatorAgent?.id ?? null);
    }
  }
  // GY-3965: apply reworks before choosing launches so a returned item takes a free builder this cycle.
  if (effects.rework) for (const item of snapshot.work.filter(item => item.stage !== 'done' && (item.owner ?? null) === (config.forPerson ?? null))) {
    const rework = neededRework(item);
    if (!rework) continue;
    await tryNote(cycle, reworkKey(item, rework.binding), 'judgement', item.key, async () => {
      const lastRework = { reason: rework.reason, binding: rework.binding ?? null, at: iso(clock) };
      await effects.rework!(item, rework.reason, rework.binding);
      Object.assign(item, { reworkRequested: true, lease: null, lastRework, reworkHistory: [...item.reworkHistory ?? [], { attempt: item.submission?.epoch ?? item.epoch, ...lastRework }] });
      return `Returned ${item.key} to a worker: ${rework.reason}`;
    }, `Could not return ${item.key} to a worker`, null, true);
  }
}

type MergeWriterQueue = Pick<MergeWriterState, 'queue' | 'inFlight' | 'inFlights'> | null | undefined;
function activeMergeEntries(work: readonly Work[], mergeWriter: MergeWriterQueue, excludeId?: string) {
  const byKey = new Map(work.map(item => [item.key, item]));
  const flying = mergeWriter?.inFlights ?? (mergeWriter?.inFlight && !mergeWriter.inFlight.revert ? [mergeWriter.inFlight] : []);
  return [...flying, ...(mergeWriter?.queue ?? [])].filter(entry => {
    const item = byKey.get(entry.key);
    return !item || (item.id !== excludeId && item.stage !== 'done' && !item.reworkRequested);
  });
}
/** GY-3694: current test-queue count beside its limit (twice the available trial slots). */
export function testQueueStatus(work: readonly Work[], mergeWriter: MergeWriterQueue, hosts: readonly { local?: boolean; away: boolean }[] = [], now: number = Date.now(), localLimit: number = heavyJobLimit(heavyJobsDirectory())) {
  const slots = localLimit + hosts.filter(host => !host.local && !host.away).length, ledger = snapshotLedger(work);
  const keys = new Set(work.filter(item => awaitsMerge(item, ledger)).map(item => item.key));
  for (const entry of activeMergeEntries(work, mergeWriter)) keys.add(entry.key);
  return { count: keys.size, limit: slots * 2, slots };
}

/** GY-2991, GY-3694, GY-3102: backlog items eligible for auto-release, ordered by yardRepair, priority, then age. */
function releasableBacklog(work: readonly Work[], identity?: { id: string; role: 'operator-agent' }): Work[] {
  return work
    .filter(item => item.criteria.length > 0 && item.stage !== 'done' && !item.ready && (item.horizon ?? 'now') === 'now' && !item.hold && !item.blocker && !loopOwnedRefusal(item) && !ownerHoldRefusal(item, identity) && !hostCauseRefusal(item)
      && item.dependencies.every(dep => work.find(entry => entry.id === dep)?.stage === 'done'))
    .sort((a, b) => Number(!!b.yardRepair) - Number(!!a.yardRepair) || a.priority - b.priority || Date.parse(a.createdAt) - Date.parse(b.createdAt));
}

/** GY-3883: provider-limit canary stops are inconclusive and retried; real failures keep the runtime pinned. */
async function failCanary(cycle: Cycle, runtime: string, error: string, spent?: ExhaustionSignal | null) {
  const canary = cycle.state.canaries[runtime];
  if (!canary) return;
  const notice = spent ?? providerLimit(error, cycle.clock);
  if (notice) {
    Object.assign(canary, { epoch: null, startedAt: null, inconclusive: { notice: notice.reason.slice(0, 500), resetsAt: notice.resetsAt } });
    await note(cycle, `runtime-canary:${runtime}`, 'judgement', canary.work, 'waiting', `The canary of ${runtime} ${canary.version} stopped on its provider's limit notice, so it is inconclusive: retried on another ${runtime} account or after ${notice.resetsAt ?? 'the reset'}. ${notice.reason}`);
    return;
  }
  canary.failed = error.slice(0, 500);
  await note(cycle, `runtime-canary:${runtime}`, 'judgement', canary.work, 'failed', `The canary of ${runtime} ${canary.version} failed, so ${runtime} stays on its pinned version: ${error}`);
}
