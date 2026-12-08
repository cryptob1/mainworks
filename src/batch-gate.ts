// Concern: the batch gate on main (GY-3119). Merged work is verified together, one batch at a time,
// in the private trial container before anything serves it. Passing commits are recorded in
// .mainworks/main-gate.json; failing checks are re-run once (passes file flakes; open flaky items
// exempt without rerun, and spare smoke its rerun, GY-4950), every failing check is probed on the verified
// commit (GY-5071: core and bound cases too — a fail there is a known-red / base break that never holds
// Builders), and tip-only confirmed failures bisect by halving prefixes and revert the culprit
// (preferring a forward fix on newest main, GY-4337; GY-4900: smoke is judged by its failing step against
// the verified commit and never excused as flaky). A revert that times out keeps its culprit: the next run
// on a tip that still holds that merge starts with the revert (GY-5284). A loop restart adopts the in-flight batch as cut (GY-3135).
// The verdict blocks only on the build and the core and bound cases (smoke among them); after each verified
// commit a sweep runs its affected tests and the E2E catalog, and a daily run the full suite, as diagnostics that file items without blocking.
import { createHash } from 'node:crypto';
import { existsSync, readFileSync } from 'node:fs';
import { mkdir, rename, writeFile } from 'node:fs/promises';
import { cpus, hostname, loadavg } from 'node:os';
import { flakeBurstFiling, flakeBurstThreshold, type FlakeBurstMachine } from './model/flake-burst.js';
import { machineName } from './model/machine-load.js';
import { trialAssertionBound } from './model/merge-ledger.js';
import { smokeProof } from './model/proof.js';
import { dirname, join } from 'node:path';
import { EnvironmentFault } from './app-environments.js';
import { failingStepName, judgeSmoke, type SmokeFailure } from './model/smoke-failure.js';
import type { Work } from './model.js';
import { baseStillFails, type ServeLanding } from './merge-writer/serve-revert.js';
import type { PreviewCaseRun } from './merge-writer/served-previews.js';
import { neverRan } from './merge-writer/e2e-trial.js';
import { onboardingFailure, type OnboardingRun } from './onboarding-time.js';
import { TrialHeatError, trialFileTimeoutMs } from './merge-writer/trial-load.js';
import { hostCause } from './dispatch/host-cause.js';
import { TrialTimeoutError } from './merge-writer/trial-log.js';
import { stateDirectory } from './install/layout.js';
import { bisectCapLine, gateInFlightSummary, recordCodeSize, timeoutHold, type CodeSizeReading } from './batch-gate-status.js';

export { codeSizeSummary, diagnosticsAttention, gateHoldAttention } from './batch-gate-status.js';

export const gateLimitMs = 45 * 60_000;
export const gateNoTestRetryMs = 15 * 60_000;
export const gateCeilingMs = 90 * 60_000;
export const diagnosticsIntervalMs = 24 * 60 * 60_000;

const gateRunsWindow = 5;
const revertRateWindow = 20;
const revertRateLimit = 1 / 5;
const filingNotesWindow = 5;
const onboardingCheck = 'onboarding:first-merge';

const short = (sha: string) => sha.slice(0, 12);
const iso = (ms: number) => new Date(ms).toISOString();
const minutes = (ms: number) => Math.round(ms / 60_000);
const errorText = (error: unknown) => error instanceof Error ? error.message : String(error);
const pushBounded = <T>(list: readonly T[] | undefined, items: readonly T[], limit: number) => [...(list ?? []), ...items].slice(-limit);
const stepKey = (commit: string, checks: readonly string[]) => `${commit} ${[...checks].sort().join(' ')}`;
/** A re-run of every check of the batch on its tip — a batch of build and smoke alone — keeps its own result beside the batch run's. */
const rerunKey = (tip: string, run: readonly string[], batch: readonly string[]) => { const key = stepKey(tip, run); return key === stepKey(tip, batch) ? `${key} rerun` : key; };
const revertedShas = (record: Pick<GateRecord, 'merges'>) => new Set(record.merges.filter(merge => merge.reverted).map(merge => merge.sha));

/** Whether the gate's last settled outcome on `tip` was an error naming no failing test (GY-4159). */
export const gateFailedNamingNoTest = (record: Pick<GateRecord, 'lastOutcome'> | null | undefined, tip: string): boolean =>
  record?.lastOutcome?.outcome === 'error'
  && record.lastOutcome.tip?.toLowerCase() === tip.toLowerCase()
  && /naming no failing test/i.test(record.lastOutcome.reason ?? '');

/** One gate run's bound: 2x recent verified median, floored at max(45m, 1.5x catalogMs) and capped at 90m (GY-3507, GY-3523). */
export function gateBoundMs(record: Pick<GateRecord, 'verifiedRuns'> & Partial<Pick<GateRecord, 'catalogMs'>>): number {
  const runs = (record.verifiedRuns ?? []).map(run => run.ms).sort((a, b) => a - b), middle = runs.length >> 1;
  const catalog = record.catalogMs ?? 0, floor = catalog <= gateCeilingMs ? Math.max(gateLimitMs, Math.ceil(1.5 * catalog)) : gateLimitMs;
  const median = !runs.length ? 0 : runs.length % 2 ? runs[middle]! : (runs[middle - 1]! + runs[middle]!) / 2;
  return Math.min(gateCeilingMs, Math.max(floor, Math.ceil(2 * median)));
}

interface GateMerge { sha: string; item: string; reverted: boolean }
interface GateLastOutcome {
  tip: string | null;
  outcome: 'verified' | 'reverted' | 'timeout' | 'retry' | 'held' | 'error';
  reason: string | null;
  finishedAt: string;
  cases?: Record<string, 'pass' | 'fail'>;
}
interface ReleaseFlake { file: string; tip: string; at: string; assertion: string | null }
interface DiagnosticsRun { at: string; outcome: 'passed' | 'failed' | 'threw'; reason: string | null; shards?: CatalogShard[] }
export interface CatalogShard { host: string; cases: number; ms?: number }
interface DiagnosticFailure { commit: string; detail: string | null; at: string; filedKey?: string }
/** A check's failing step and the tail of its output, as one run reported them. */
export interface CheckFailure { detail: string | null; output: string[] }
/** How a gate filing shows a failure, a few KB at most, so its Builder sees exactly what failed. */
const failureText = (failure: CheckFailure | undefined) => !failure ? '' : `${failure.detail ? ` The failing run reported: ${failure.detail.slice(0, 2000)}.` : ''}${failure.output.length ? `\n\nThe last lines of its output:\n\n\`\`\`\n${failure.output.join('\n').slice(-3000)}\n\`\`\`` : ''}`;
type OwnedLanding = ServeLanding & { item: Work };

/** GY-3840: a release check's items and the test files it caught failing (that failed again and pass on the verified commit). */
export interface ReleaseSweep { at: string; /** The batch tip the check ran on. */ tip?: string; items: string[]; failed: string[] }
/** The gate's persisted state in `.mainworks/main-gate.json`. */
export interface GateRecord {
  repository: string | null;
  verified: string | null;
  verifiedAt: string | null;
  inFlight: {
    tip: string; startedAt: string; files?: string[]; checks?: string[]; results?: Record<string, string[]>;
    step?: string; progress?: string; waitedMs?: number; seenAt?: string;
    run?: { commit: string; input: string; directory: string }; newestFails?: Record<string, number>; smokeOff?: boolean; // GY-4960: cut with the shared smoke left out by the owner's gateSmoke=off, so the outcome says so however the setting stands when the batch settles
  } | null;
  lastOutcome: GateLastOutcome | null;
  attempt: { recuts: number; timeouts: number };
  published?: string | null;
  releaseTagged?: string | null;
  held: { tip: string; reason: string; at: string } | null;
  results: Record<string, Record<string, boolean>>;
  merges: GateMerge[];
  reverts?: { item: string; at: string }[];
  /** GY-5284: the culprit whose revert was running when the run timed out, by its merge sha and the check it failed; the next run on a tip that still holds that merge and still gates that check starts with the revert, and a reverted, held or verified outcome ends it. */
  culprit?: { sha: string; check: string };
  catalogMs: number | null;
  verifiedRuns?: { ms: number; at: string }[];
  diagnosticsAt: string | null;
  /** The verified commit the last post-verify sweep (or daily run) covered. */
  swept?: string;
  diagnosticsRun?: DiagnosticsRun;
  diagnosticsTrials?: { commit: string; input: string; directory: string }[];
  diagnosticFailures?: Record<string, DiagnosticFailure>;
  /** E2E cases (main journeys) the last diagnostics run found failing on the verified commit, again on their rerun: each wakes the Lead to decide on a rollback. */
  journeysRed?: { check: string; commit: string }[];
  previewCases?: Record<string, PreviewCaseRun>;
  onboarding?: OnboardingRun;
  filed?: Record<string, { item: string | null; at: string }>;
  notes?: string[];
  flaky?: Record<string, { check: string; tip: string; at: string }[]>;
  flakes?: ReleaseFlake[];
  sweeps?: ReleaseSweep[];
  codeSize?: CodeSizeReading[];
  deploy?: import('./deploy-commands.js').DeployAttempt;
  at: string;
}

export const gateRecordPath = (root: string) => join(stateDirectory(root), 'main-gate.json');
export function readGateRecord(file: string): GateRecord | null {
  if (!existsSync(file)) return null;
  try { return JSON.parse(readFileSync(file, 'utf8')) as GateRecord; } catch { return null; }
}
export async function writeGateRecord(file: string, record: GateRecord) {
  await mkdir(dirname(file), { recursive: true });
  await writeFile(`${file}.tmp`, `${JSON.stringify({ ...record, at: new Date().toISOString() }, null, 2)}\n`);
  await rename(`${file}.tmp`, file);
}

/** At rollout, the currently served commit is the first verified commit. */
export const bootstrapGate = (repository: string | null, served: string): GateRecord => ({
  repository, verified: served, verifiedAt: new Date().toISOString(), inFlight: null, attempt: { recuts: 0, timeouts: 0 }, held: null, lastOutcome: null,
  results: {}, merges: [], catalogMs: null, diagnosticsAt: null, filed: {}, notes: [], at: new Date().toISOString(),
});

/** The reads and runs one gate goes through. */
export interface GatePorts {
  now(): number;
  fetch(): Promise<string>;
  landings(from: string, to: string): Promise<ServeLanding[]>;
  files(from: string, to: string): Promise<string[]>;
  catalog(commit: string): Promise<string[]>;
  core(commit: string): Promise<string[]>;
  run(commit: string, checks: readonly string[], files: readonly string[], timeoutMs: number, signal?: AbortSignal, onStep?: (step: string) => void, rerun?: boolean): Promise<string[]>;
  waiting?(): boolean;
  without?(commit: string, reverted: readonly ServeLanding[]): Promise<string | null>;
  /** `alreadyRevertedAt` (GY-5046): main's tip already reverts this landing; the gate records it and verifies that tip. */
  /** `knownRed` (GY-5058): which of the revert trial's failing checks also fail on the verified commit; only those never fail the revert, and it reports them beside it. */
  revert(landing: OwnedLanding, tip: string, check: string, prior?: readonly OwnedLanding[], onStep?: (step: string) => void,
    knownRed?: (failing: readonly string[], output: string) => Promise<readonly string[]>): Promise<{ revertSha: string; knownRed?: string[] } | { held: string } | { retry: string; revertSha?: string } | { alreadyRevertedAt: string }>;
  /** `assertions`: each failing test file's assertion; `flaked`: the files a rerun cleared. `steps` (GY-4900): each e2e check's failing step at the commit it ran on, keyed `COMMIT CHECK`, null when it passed there. `failures`: each check's last failure there, kept when a re-run passes, so a filing names what failed. `loads` (GY-5101): each failing check's host and load reading from its last run. */
  seen?: { assertions: Record<string, string>; flaked: Set<string>; steps?: Record<string, string | null>; failures?: Record<string, CheckFailure>; loads?: Record<string, HostLoad> };
  /** `host`: the host cause a filing is for — the operator's fix and the sentence saying where it was hit — which the port routes as a Mainworks fault (GY-5085). */
  file(input: { title: string; description: string; key: string; refile?: string; host?: { fix: string; found: string } }): Promise<{ item: string | null } | void>;
  faultDedup?(key: string): boolean;
  open?(item: string): boolean;
  flaky?(check: string): string | null;
  /** GY-4436: current machine load and reachability readings for flake-burst reporting. */
  machines?(): readonly FlakeBurstMachine[];
  runsSmoke?(): boolean; // GY-4960: `runsSmoke` is false while the owner's `lead config gateSmoke=off` stands
  publish?(commit: string): Promise<void>;
  codeSize?(commit: string): Promise<{ source: number; tests: number } | null>;
  checkpoint?(): Promise<void>;
  log?(line: string): void;
}

const withoutNote = (notes: readonly string[] | undefined, source: string) => (notes ?? []).filter(note => !note.startsWith(`${source}: `));
const isDiagnosticNote = (note: string) => note.startsWith('diagnostic:');
const isSkippedCaseNote = (note: string) => /: .+ bound this case; it is gone from the catalog/.test(note);

function setGateNote(record: Pick<GateRecord, 'notes'>, source: string, text: string) {
  record.notes = pushBounded(withoutNote(record.notes, source), [`${source}: ${text}`.slice(0, 200)], filingNotesWindow);
}

export function clearGateNote(record: Pick<GateRecord, 'notes'>, source: string) {
  if (record.notes?.length) record.notes = withoutNote(record.notes, source);
}

async function noteFailure(record: Pick<GateRecord, 'notes'>, source: string, action: () => Promise<void>) {
  try { await action(); clearGateNote(record, source); } catch (error) { setGateNote(record, source, errorText(error)); }
}

type Failure = Parameters<GatePorts['file']>[0];
const checkFailure = (kind: 'flake' | 'known-red' | 'diagnostic', check: string, description: string): Failure => ({
  key: `${kind}:${check}`, title: `${{ flake: 'Flaky check', 'known-red': 'Known red', diagnostic: 'Diagnostic failure' }[kind]} on main: ${check}`, description,
});

/** Files the item owning one gate failure once per key, refiling when the recorded item is closed (GY-3147, GY-3973). */
async function fileFailure(ports: Pick<GatePorts, 'file' | 'faultDedup' | 'open'>, record: Pick<GateRecord, 'filed' | 'notes'>, at: string, input: Failure) {
  const recorded = record.filed?.[input.key]?.item, refile = recorded && ports.open && !ports.open(recorded) ? recorded : null;
  if (!refile && !ports.faultDedup?.(input.key) && input.key in (record.filed ?? {})) { clearGateNote(record, input.key); return; }
  let item: string | null = null;
  try { item = (await ports.file(refile ? { ...input, refile } : input))?.item ?? null; }
  catch (error) { if (!/Idempotency key reused with different input/.test(errorText(error))) { setGateNote(record, input.key, errorText(error)); return; } }
  (record.filed ??= {})[input.key] = { item, at };
  clearGateNote(record, input.key);
}

function partitionChecks<T>(checks: readonly string[], match: (check: string) => { key: string; value: T } | null, minGroup = 1) {
  const byKey = new Map<string, { value: T; checks: string[] }>();
  for (const check of checks) {
    const hit = match(check), group = hit && (byKey.get(hit.key) ?? { value: hit.value, checks: [] });
    if (hit && group) { group.checks.push(check); byKey.set(hit.key, group); }
  }
  const groups = [...byKey.values()].filter(group => group.checks.length >= minGroup);
  const taken = new Set(groups.flatMap(group => group.checks));
  return { groups, rest: checks.filter(check => !taken.has(check)) };
}

/** Files ordinary failures before host causes, once per cause (GY-4121). */
async function fileWithHostCauses(
  ports: Pick<GatePorts, 'file' | 'faultDedup' | 'open'>, record: Pick<GateRecord, 'filed' | 'notes'>, at: () => string, checks: readonly string[], textFor: (check: string) => string, context: string,
  failures: (rest: readonly string[]) => Failure[], hostTail: (hit: readonly string[]) => string = () => '',
) {
  const { groups, rest } = partitionChecks(checks, check => { const cause = hostCause(textFor(check)); return cause ? { key: cause.key, value: cause } : null; });
  for (const input of [...failures(rest), ...groups.map(({ value: cause, checks: hit }) => {
    const found = `${context} hit one host cause (${cause.key}) across ${hit.length} case${hit.length === 1 ? '' : 's'}: ${hit.join(', ')}.`;
    return {
      key: `host-cause:${cause.key}`, title: `Host cause: ${cause.key}`, host: { fix: cause.fix, found },
      description: `next: operator — ${cause.fix}\n\n${found} This is a host fault, not a code bug; do not dispatch to a worker.${hostTail(hit)}`,
    };
  })]) await fileFailure(ports, record, at(), input);
}

const sharedBuildStep = (detail: string | null | undefined): string | null =>
  /^(the (?:(?:build|install) step .+?|node application's `[^`]+`)) failed(?:\s*\([^)]*\))?:/i.exec(detail?.trim() ?? '')?.[1]?.trim() ?? null;
const sharedBuildKey = (step: string) => `diagnostic:build:${createHash('sha256').update(step).digest('hex').slice(0, 12)}`;
export const sharedAssertionKey = (assertion: string) => `diagnostic:assertion:${createHash('sha256').update(assertion).digest('hex').slice(0, 12)}`;

/** Merges flakes of concurrent gate and diagnostics writers so neither drops the other's flakes (GY-5101). */
export function mergeFlakes(latest: readonly ReleaseFlake[] | undefined, mine: readonly ReleaseFlake[] | undefined): ReleaseFlake[] | undefined {
  if (!latest?.length && !mine?.length) return undefined;
  const seen = new Set((latest ?? []).map(flake => `${flake.file}\0${flake.tip}\0${flake.at}`));
  const added = (mine ?? []).filter(flake => !seen.has(`${flake.file}\0${flake.tip}\0${flake.at}`));
  return pushBounded(latest, added, 200);
}

/** Merges filings of concurrent gate and diagnostics writers so neither resurrects the other's cleared notes. */
export function mergeFilings(latest: Pick<GateRecord, 'filed' | 'notes'> | null, mine: Pick<GateRecord, 'filed' | 'notes'>, writer: 'gate' | 'diagnostics' = 'gate'): Pick<GateRecord, 'filed' | 'notes'> {
  const own = (note: string) => (writer === 'diagnostics') === isDiagnosticNote(note);
  const kept = [...(latest?.notes ?? []).filter(note => !own(note)), ...(mine.notes ?? []).filter(own)];
  return { filed: { ...latest?.filed, ...mine.filed }, notes: [...new Set(kept)].slice(-filingNotesWindow) };
}

export type GateOutcome =
  | { outcome: 'idle' }
  | { outcome: 'verified'; tip: string; checks: string[]; flakes: string[]; knownRed: string[]; knownFlaky?: { check: string; item: string }[]; smokeOff?: true }
  | { outcome: 'reverted'; tip: string; check: string; culprit: string; revertSha: string; fallback?: string; knownRed?: string[] }
  | { outcome: 'timeout'; tip: string; boundMs: number }
  | { outcome: 'retry'; tip: string; reason: string }
  | { outcome: 'held'; tip: string; reason: string };

class GateTimeout extends Error {}
class SwitchTip extends Error { constructor(readonly tip: string) { super(tip); } }
class BisectCapped extends Error { constructor(readonly checks: string[], readonly latest: string) { super(checks.join(', ')); } }

function boundCases(record: Pick<GateRecord, 'merges'>, landings: readonly ServeLanding[]): { id: string; item: string }[] {
  const reverted = revertedShas(record);
  return landings.filter(landing => !reverted.has(landing.sha)).flatMap(landing =>
    landing.item?.criteria.flatMap(criterion => criterion.proofs.filter(proof => proof.startsWith('e2e:')).map(proof => ({ id: proof.slice(4), item: landing.item!.key }))) ?? []);
}

const pageGuardCase = 'page-guard';

/** Checks one batch's verdict waits for: the build, the bound and core E2E cases, and page-guard when the batch changes web/, skipping deleted bound cases with one note; the rest is the post-verify sweep's. */
export async function gateChecks(ports: Pick<GatePorts, 'catalog' | 'core'>, record: Pick<GateRecord, 'merges' | 'notes'>, tip: string, landings: readonly ServeLanding[], files: readonly string[] = []): Promise<string[]> {
  const catalog = await ports.catalog(tip), bound: string[] = [];
  if (record.notes?.length) record.notes = record.notes.filter(note => !isSkippedCaseNote(note));
  for (const { id, item } of boundCases(record, landings)) {
    if (catalog.includes(id)) bound.push(id);
    else setGateNote(record, id, `${item} bound this case; it is gone from the catalog, so the gate skips it`);
  }
  const webGuard = files.some(file => file.startsWith('web/')) && catalog.includes(pageGuardCase) ? [pageGuardCase] : [];
  const cases = [...new Set([...bound, ...await ports.core(tip), ...webGuard])];
  return ['build', ...cases.map(id => `e2e:${id}`)];
}

export function gateOutcomeReason(outcome: GateOutcome): string | null {
  if (outcome.outcome === 'reverted') return `reverted ${outcome.culprit} for failing ${outcome.check}${outcome.fallback ? ` (${outcome.fallback})` : ''}${outcome.knownRed?.length ? `; ${outcome.knownRed.join(', ')} ${outcome.knownRed.length === 1 ? 'fails' : 'fail'} on the verified commit too` : ''}`;
  if (outcome.outcome === 'timeout') return `past ${minutes(outcome.boundMs)} minutes`;
  if (outcome.outcome === 'verified') return [outcome.knownFlaky?.length ? `kept the batch: ${outcome.knownFlaky.map(flaky => `${flaky.check} failed and has the open flaky item ${flaky.item}`).join('; ')}` : null, outcome.smokeOff ? `${smokeProof} skipped by the owner setting (mainworks lead config gateSmoke=off)` : null].filter(Boolean).join('; ') || null;
  return 'reason' in outcome ? outcome.reason : null;
}

function gatedCases(flight: GateRecord['inFlight']): Record<string, 'pass' | 'fail'> | null {
  const first = flight?.checks && flight.results?.[stepKey(flight.tip, flight.checks)];
  if (!first) return null;
  const failed = first.length ? flight!.results![rerunKey(flight!.tip, first, flight!.checks!)] ?? first : [];
  return Object.fromEntries(flight!.checks!.filter(check => check.startsWith('e2e:')).map(check => [check.slice(4), failed.includes(check) ? 'fail' : 'pass']));
}

/** Runs one gate from the last verified commit to main's tip (or adopts an in-flight batch), updating `record` in place. */
export async function runGate(ports: GatePorts, record: GateRecord): Promise<GateOutcome> {
  let keepInFlight = false;
  // GY-5284: the culprit a timed-out revert kept ends with the outcome that acted on it (reverted, held or verified); a run that failed or waits to retry leaves it for the next.
  const settle = (tip: string | null, outcome: GateLastOutcome['outcome'], reason: string | null, cases = gatedCases(record.inFlight)) => {
    record.lastOutcome = { tip, outcome, reason, finishedAt: iso(ports.now()), ...(cases ? { cases } : {}) };
    if (outcome === 'reverted' || outcome === 'held' || outcome === 'verified') delete record.culprit;
  };
  try {
    const outcome = await gateFlight(ports, record, () => { keepInFlight = true; });
    if (outcome.outcome !== 'idle') settle(outcome.tip, outcome.outcome, gateOutcomeReason(outcome));
    return outcome;
  } catch (error) { settle(record.inFlight?.tip ?? null, 'error', errorText(error), null); keepInFlight = false; throw error; }
  finally { if (!keepInFlight) record.inFlight = null; }
}

async function gateFlight(ports: GatePorts, record: GateRecord, keepInFlight: () => void, overrideTip?: string, visitedTips = new Set<string>()): Promise<GateOutcome> {
  const verified = record.verified;
  if (!verified) return { outcome: 'idle' };
  const adopted = !overrideTip && record.inFlight && record.inFlight.tip !== verified ? record.inFlight : null;
  const tip = overrideTip ?? adopted?.tip ?? (await ports.fetch()).toLowerCase();
  visitedTips.add(tip);
  if (tip === verified) return { outcome: 'idle' };
  const held = record.held;
  if (held && held.tip === tip && !timeoutHold(held)) return { outcome: 'idle' };
  if (held) { record.held = null; record.attempt = { recuts: 0, timeouts: 0 }; }
  if (!adopted && gateFailedNamingNoTest(record, tip) && ports.now() - Date.parse(record.lastOutcome!.finishedAt) < gateNoTestRetryMs) return { outcome: 'idle' };
  const at = () => iso(ports.now());
  const landings = await ports.landings(verified, tip), files = adopted?.files?.length ? adopted.files : await ports.files(verified, tip);
  let reverting: NonNullable<GateRecord['culprit']> | null = null;
  const cut = adopted?.checks?.length ? adopted.checks : await gateChecks(ports, record, tip, landings, files);
  // GY-4960: with the owner's gateSmoke=off, the shared smoke is left out of the batch's checks, and the outcome says so; a batch adopted after a restart keeps the list it was cut with.
  const smokeOff = adopted ? !!adopted.smokeOff : ports.runsSmoke?.() === false && cut.includes(smokeProof), checks = smokeOff && !adopted ? cut.filter(id => id !== smokeProof) : cut;
  // GY-5284: a revert that timed out keeps its verdict — a run on a tip that still holds the culprit's merge starts with that revert.
  const timedOut = record.culprit;
  const named = timedOut && checks.includes(timedOut.check) && landings.some(landing => landing.sha === timedOut.sha && !!landing.item && !revertedShas(record).has(landing.sha)) ? timedOut : null;
  const finished: Record<string, string[]> = adopted?.results ?? {};
  const patchFlight = (patch: Partial<NonNullable<GateRecord['inFlight']>>) => { record.inFlight = { ...record.inFlight!, ...patch }; };
  record.inFlight = { ...(adopted ?? { tip, startedAt: at() }), files, checks, results: finished, ...(smokeOff ? { smokeOff: true } : {}), step: undefined, progress: undefined };
  if (adopted?.seenAt) patchFlight({ seenAt: at(), waitedMs: (adopted.waitedMs ?? 0) + Math.max(0, ports.now() - Date.parse(adopted.seenAt)) });
  await ports.checkpoint?.();
  const step = async (label: string) => { patchFlight({ step: label.slice(0, 200) }); await ports.checkpoint?.(); };
  const bound = gateBoundMs(record), deadline = () => Date.parse(record.inFlight!.startedAt) + bound + (record.inFlight!.waitedMs ?? 0);
  const mainKey = stepKey(tip, checks);
  const noteFlake = (file: string) => { if (!record.flakes?.some(flake => flake.file === file && flake.tip === tip))
    record.flakes = pushBounded(record.flakes, [{ file, tip, at: at(), assertion: ports.seen?.assertions[file] ?? null }], 200); };
  // GY-4900: smoke is judged by its failing step at each commit, which a batch adopted after a restart did not keep; such a cached smoke failure runs again, the whole batch run aside.
  const stepAt = (commit: string, check: string) => ports.seen?.steps?.[`${commit} ${check}`];
  const failureAt = (commit: string, check: string) => failureText(ports.seen?.failures?.[`${commit} ${check}`]);
  const stepless = (commit: string, failed: readonly string[]) => !!ports.seen?.steps && failed.includes(smokeProof) && stepAt(commit, smokeProof) === undefined;
  const run = async (commit: string, runChecks: readonly string[], perFile = false, batchRun = false) => {
    const key = batchRun || commit !== tip ? stepKey(commit, runChecks) : rerunKey(commit, runChecks, checks);
    if (key in finished && (batchRun || !stepless(commit, finished[key]!))) return finished[key]!;
    const left = deadline() - ports.now();
    if (left <= 0) throw new GateTimeout();
    let last = ports.now(), saved = last, timer: NodeJS.Timeout | undefined, testsAt: number | null = null;
    let setupMs = 0, reachedRunner = false, waitingSlot = false;
    const probe = perFile && commit === verified, testFiles = runChecks.filter(check => check.startsWith('test:')).length, fileBound = trialFileTimeoutMs * testFiles;
    const onStep = probe || (perFile && testFiles) ? (line: string) => {
      waitingSlot = line.startsWith('waiting ');
      if (line === 'tests' || line.startsWith('tests:')) reachedRunner = true;
      if (testsAt === null && testFiles && line === 'tests') testsAt = ports.now();
    } : undefined;
    const tick = () => {
      const now = ports.now(), delta = Math.max(0, now - last), waiting = !!ports.waiting?.();
      patchFlight({ seenAt: iso(now), ...(waiting ? { waitedMs: (record.inFlight!.waitedMs ?? 0) + delta } : {}) });
      if (probe && !reachedRunner && !waiting && !waitingSlot) setupMs += delta;
      last = now;
      if (now - saved >= 30_000) { saved = now; void ports.checkpoint?.(); }
    };
    const stop = new AbortController();
    try {
      const failed = await Promise.race([ports.run(commit, runChecks, files, left, stop.signal, onStep), new Promise<string[]>((resolve, reject) => { timer = setInterval(() => {
        tick();
        if (ports.now() > deadline()) { reject(new GateTimeout()); stop.abort(new GateTimeout()); }
        else if (probe && !reachedRunner && setupMs > trialFileTimeoutMs) { resolve([...runChecks]); stop.abort(new Error(`the verified-commit probe setup ran past the ${minutes(trialFileTimeoutMs)}-minute per-step timeout`)); }
        else if (testsAt !== null && ports.now() - testsAt > fileBound) { resolve([...runChecks]); stop.abort(new Error(`a test file ran past the ${minutes(trialFileTimeoutMs)}-minute per-file timeout`)); }
      }, 1000); })]);
      tick();
      for (const file of ports.seen?.flaked ?? []) noteFlake(file);
      ports.seen?.flaked.clear();
      if (ports.now() > deadline()) throw new GateTimeout();
      finished[key] = failed;
      await ports.checkpoint?.();
      return failed;
    } finally { clearInterval(timer); }
  };
  const inStep = async <T>(label: string, action: () => Promise<T>) => {
    const text = label.slice(0, 200);
    await step(text);
    const result = await action();
    if (record.inFlight && (record.inFlight.step === text || record.inFlight.step?.startsWith(`${text}: `))) {
      patchFlight({ step: undefined, progress: undefined }); await ports.checkpoint?.();
    }
    return result;
  };
  const hold = (reason: string): GateOutcome => { record.held = { tip, reason, at: at() }; return { outcome: 'held', tip, reason }; };
  const knownFlaky: { check: string; item: string }[] = [];
  const recordFlaky = (check: string, flakyItem: string) => {
    const { [flakyItem]: earlier = [], ...others } = record.flaky ?? {};
    record.flaky = Object.fromEntries([...Object.entries(others), [flakyItem, pushBounded(earlier, [{ check, tip, at: at() }], filingNotesWindow)]].slice(-10));
  };
  const noteFlaky = (check: string, flakyItem: string | null | undefined) => {
    if (!flakyItem) return false;
    knownFlaky.push({ check, item: flakyItem });
    recordFlaky(check, flakyItem);
    return true;
  };
  const exemptFlaky = async (check: string, description: string) => {
    await fileFailure(ports, record, at(), checkFailure('flake', check, `${description}${failureAt(tip, check)}`));
    noteFlaky(check, record.filed?.[`flake:${check}`]?.item);
  };
  try {
    const failed = named ? [] : await inStep(`running ${checks.length} check(s) on ${short(tip)}`, () => run(tip, checks, false, true));
    const confirmed: string[] = named ? [named.check] : [], knownRed: string[] = [];
    let flakes: string[] = [];
    const probe = async (probed: readonly string[]) => {
      const needed = probed.filter(check => record.results[verified]?.[check] === undefined);
      if (!needed.length) return;
      const failsThere = await inStep(`probing ${needed.join(', ')} on the verified commit`, () => run(verified, needed, true));
      for (const check of needed) (record.results[verified] ??= {})[check] = failsThere.includes(check);
      await ports.checkpoint?.();
    };
    // GY-4900: smoke is judged against the verified commit by its failing step: one that fails there too is a known red that reverts nothing and is filed once; any other is the batch's.
    let smoke: SmokeFailure | null = null;
    if (failed.length) {
      // GY-4900: smoke is never excused by an open flaky item; GY-4950: one keeps its failure and, once its failing step is known (not after a restart adopted the batch), skips the re-run and is judged below as if it failed again.
      const smokeItem = failed.includes(smokeProof) ? ports.flaky?.(smokeProof) : null, skipSmoke = !!smokeItem && !stepless(tip, failed);
      if (smokeItem) recordFlaky(smokeProof, smokeItem);
      const rerun = failed.filter(check => check === smokeProof ? !skipSmoke : !noteFlaky(check, ports.flaky?.(check)));
      // GY-3620: test files rerun in a step of their own, so a hanging one never takes other checks' results with it.
      const again = [...skipSmoke ? [smokeProof] : [], ...rerun.length ? await inStep(`re-running ${rerun.join(', ')}`, async () => {
        const testChecks = rerun.filter(check => check.startsWith('test:')), others = rerun.filter(check => !check.startsWith('test:'));
        return [...others.length ? await run(tip, others) : [], ...testChecks.length ? await run(tip, testChecks, true) : []];
      }) : []];
      // A test file's assertion, else an E2E case's failing step on the tip (GY-5085), is the text that names a failure the host's.
      const seenAssertion = (check: string) => ports.seen?.assertions[check] ?? (check.startsWith('test:') ? ports.seen?.assertions[check.slice(5)] : stepAt(tip, check)) ?? '';
      // GY-5301: a case the first run never started (its budget ran out, or another required case stopped it) failed nothing of its own, so passing its re-run is no flake.
      flakes = rerun.filter(check => !again.includes(check) && !neverRan(ports.seen?.failures?.[`${tip} ${check}`]?.detail));
      for (const check of flakes) if (check.startsWith('test:')) noteFlake(check.slice(5));
      await fileWithHostCauses(ports, record, at, flakes, seenAssertion, `The batch gate on ${short(tip)}`, rest => {
        const machines = rest.length >= flakeBurstThreshold ? ports.machines?.() : undefined;
        return rest.length >= flakeBurstThreshold ? [flakeBurstFiling({
          trial: `batch gate on ${short(tip)}`, checks: rest,
          machines: machines?.length ? machines : [{ host: hostname(), local: true, away: false, cores: cpus().length, busy: loadavg()[0] ?? null, celsius: null }],
        })] : rest.map(check => checkFailure('flake', check, `The batch gate's check ${check} failed on ${short(tip)} and passed on its re-run. Make it deterministic.${failureAt(tip, check)}`));
      });
      // GY-5071: every confirmed fail (except smoke, judged by its failing step) is probed on the
      // verified tip — core and bound cases included — so an unchanged-base fail is a base break,
      // not a hold or a blamed Builder.
      if (again.includes(smokeProof)) {
        const failsThere = await inStep(`probing ${smokeProof} on the verified commit`, () => run(verified, [smokeProof], true));
        (record.results[verified] ??= {})[smokeProof] = failsThere.includes(smokeProof);
        await ports.checkpoint?.();
        smoke = judgeSmoke(failsThere.includes(smokeProof) ? stepAt(verified, smokeProof) : null, stepAt(tip, smokeProof));
      }
      const probed = again.filter(check => check !== smokeProof);
      await probe(probed);
      for (const check of again) ((check === smokeProof ? !!smoke?.known : probed.includes(check) && !!record.results[verified]![check]) ? knownRed : confirmed).push(check);
      await fileWithHostCauses(ports, record, at, knownRed, seenAssertion, `The batch gate on ${short(tip)} and verified commit ${short(verified)}`, rest =>
        rest.map(check => checkFailure('known-red', check, `${check.startsWith('test:') ? `The test ${check.slice(5)}` : `The E2E case ${check.slice(4)}`} fails on the verified commit ${short(verified)} and on ${short(tip)}. The batch gate exempts it until it is fixed.${failureAt(tip, check)}`)));
    }
    const verifiedPasses = async (check: string): Promise<boolean> => { await probe([check]); return !record.results[verified]![check]; };
    if (!named) record.sweeps = pushBounded((record.sweeps ?? []).filter(sweep => sweep.tip !== tip), [{
      at: at(), tip, items: landings.flatMap(landing => landing.item ? [landing.item.key] : []), failed: confirmed.filter(check => check.startsWith('test:')).map(check => check.slice(5)),
    }], 20);
    // GY-4337, GY-4934: re-check failing checks on newest main; end bisect after two confirmations without a culprit.
    const checkedNewest = new Set<string>(), newestFails: Record<string, number> = { ...adopted?.newestFails };
    const checkNewestTip = async () => {
      const latest = (await ports.fetch()).toLowerCase();
      if (latest === tip || latest === verified || visitedTips.has(latest) || checkedNewest.has(latest)) return;
      checkedNewest.add(latest);
      const stillFailing = await inStep(`re-checking ${confirmed.join(', ')} on newest main ${short(latest)}`, () => run(latest, confirmed));
      for (const check of stillFailing) newestFails[check] = (newestFails[check] ?? 0) + 1;
      const capped = stillFailing.filter(check => newestFails[check]! >= 2);
      if (stillFailing.length) { patchFlight({ newestFails: { ...newestFails } }); await ports.checkpoint?.(); }
      ports.log?.(`Batch gate on ${short(tip)}: ${capped.length ? `${capped.join(', ')} still failed on newest main ${short(latest)} twice without a culprit; ending bisect` : stillFailing.length ? `${stillFailing.join(', ')} still failed on newest main ${short(latest)}; continuing bisect` : `${confirmed.join(', ')} passed on newest main ${short(latest)}; stopping bisect to verify ${short(latest)}`}`);
      if (!stillFailing.length) throw new SwitchTip(latest);
      if (capped.length) throw new BisectCapped(capped, latest);
    };
    if (confirmed.length && !named) await checkNewestTip();
    if (confirmed.length && record.attempt.recuts >= 1) await probe(confirmed);
    for (const check of confirmed) {
      const reverted = revertedShas(record), withItem = landings.filter((landing): landing is OwnedLanding => !!landing.item);
      const alreadyReverted = withItem.filter(landing => reverted.has(landing.sha)), owned = withItem.filter(landing => !reverted.has(landing.sha));
      // GY-4900: a smoke the batch newly fails is never kept as flaky: with nothing left to revert for it, or behind its known step, the gate holds.
      const smokeHold = (why: string) => hold(`${short(tip)} fails ${smokeProof} at a step that passes on ${short(verified)}${why}; ${short(verified)} stays served until a merge moves main off this batch`);
      if (check !== smokeProof && record.attempt.recuts >= 1 && !(await verifiedPasses(check))) return hold(`the recut batch ${short(tip)} still fails ${check}; ${short(verified)} stays served`);
      if (!owned.length) {
        if (!(record.attempt.recuts >= 1)) return hold(`${short(tip)} fails ${check} and no merged item in the batch is left to revert`);
        if (check === smokeProof) return smokeHold(' with every merged item in the batch reverted');
        await exemptFlaky(check, `The batch gate's check ${check} passes on ${short(verified)} and still fails on ${short(tip)} with every culprit reverted. The batch gate exempts it; make it deterministic.`);
        continue;
      }
      if (smoke?.masked) return smokeHold(` behind ${smoke.knownStep!.name}, which already fails on ${short(verified)}, and no re-run of smoke on the batch's prefixes can show which merge introduced it`);
      // GY-3409: start bisect at the landing that introduced a new e2e case, and use it as revert fallback.
      const id = check.startsWith('e2e:') ? check.slice(4) : null;
      let introduced: OwnedLanding | undefined;
      if (id && !(await ports.catalog(verified)).includes(id))
        for (const landing of owned) if ((await ports.catalog(landing.sha)).includes(id)) { introduced = landing; break; }
      // GY-4900: a smoke step that already fails on the verified commit fails every prefix, so it is not the failure bisected.
      const failsHere = async (commit: string) => (await run(commit, [check])).includes(check) && (check !== smokeProof || smoke?.knownStep?.name !== failingStepName(stepAt(commit, check)));
      const bisect = async (candidates: readonly OwnedLanding[], priorReverts: readonly OwnedLanding[], tipCommit: string, testLast: boolean): Promise<OwnedLanding | null> => {
        if (!candidates.length) return null;
        let lo = 0, hi = testLast ? candidates.length : candidates.length - 1;
        while (lo < hi) {
          const middle = (lo + hi - 1) >> 1, landing = candidates[middle]!;
          const commit = middle === candidates.length - 1 ? tipCommit
            : priorReverts.length && ports.without ? (await ports.without(landing.sha, priorReverts)) ?? landing.sha
            : landing.sha;
          if (await inStep(`bisecting ${check} over the batch's prefixes`, () => failsHere(commit))) hi = middle; else lo = middle + 1;
          await checkNewestTip();
        }
        return candidates[lo] ?? null;
      };
      const pendingReverts: OwnedLanding[] = [];
      // GY-5284: the kept culprit is reverted as the bisect named it; without one the bisect finds it here.
      let remaining = introduced ? owned.slice(owned.indexOf(introduced)) : owned, culprit = (named && owned.find(landing => landing.sha === named.sha)) || await bisect(remaining, alreadyReverted, tip, false);
      // GY-5058: a check the revert's trial fails that also fails on the verified commit never holds the revert; it is filed once as known red.
      const reportKnownRed = async (failing: readonly string[], output: string) => {
        await probe(failing);
        const known = failing.filter(entry => record.results[verified]![entry]);
        await fileWithHostCauses(ports, record, at, known, () => output, `The revert trial on ${short(tip)} and verified commit ${short(verified)}`, rest =>
          rest.map(entry => checkFailure('known-red', entry, `${entry.startsWith('test:') ? `The test ${entry.slice(5)}` : `The E2E case ${entry.slice(4)}`} fails on the verified commit ${short(verified)} and on the revert of ${check}'s culprit on ${short(tip)}. The batch gate exempts it until it is fixed.\n\n${output}`)));
        return known;
      };
      const tryRevert = (target: OwnedLanding, label: string) => inStep(label, async () => {
        let active = true;
        reverting = { sha: target.sha, check };
        try { const out = await ports.revert(target, tip, check, pendingReverts, line => { if (active) void step(`${label}: ${line}`).catch(() => undefined); }, reportKnownRed); reverting = null; return out; }
        finally { active = false; }
      });
      while (culprit) {
        let revertedOut = await tryRevert(culprit, `reverting ${culprit.item.key} for ${check}`), fallback: string | undefined;
        if ('held' in revertedOut && introduced && introduced !== culprit && !pendingReverts.length) {
          fallback = `${revertedOut.held}; reverted ${introduced.item.key}, which added ${check}, instead`;
          culprit = introduced;
          revertedOut = await tryRevert(culprit, `reverting ${culprit.item.key}, which added ${check}`);
        }
        if ('held' in revertedOut) return hold(revertedOut.held);
        // GY-5046: main already carries a revert of this culprit — record only it, then verify that tip.
        if ('alreadyRevertedAt' in revertedOut) {
          const found = culprit!;
          record.merges = pushBounded(record.merges.filter(merge => merge.sha !== found.sha), [{ sha: found.sha, item: found.item.key, reverted: true }], revertRateWindow);
          record.reverts = pushBounded(record.reverts, [{ item: found.item.key, at: at() }], 50);
          record.attempt = { ...record.attempt, recuts: record.attempt.recuts + 1 };
          throw new SwitchTip(revertedOut.alreadyRevertedAt);
        }
        if ('retry' in revertedOut && revertedOut.retry === baseStillFails) {
          await checkNewestTip();
          if (check !== smokeProof && !(await verifiedPasses(check))) return hold(`${short(tip)} fails ${check} on the verified commit too and its revert proved nothing`);
          pendingReverts.push(culprit);
          remaining = remaining.filter(landing => landing.sha !== culprit!.sha);
          culprit = await bisect(remaining, [...alreadyReverted, ...pendingReverts], revertedOut.revertSha ?? tip, true);
          if (!culprit) {
            if (check === smokeProof) return smokeHold(' with every culprit reverted');
            await exemptFlaky(check, `The batch gate's check ${check} failed on ${short(tip)} and still failed with its culprit reverted, while no prefix of the reverted tip failed. The batch gate exempts it; make it deterministic.`);
          }
          continue;
        }
        if ('retry' in revertedOut) return { outcome: 'retry', tip, reason: revertedOut.retry };
        const revertedAll = [...pendingReverts, culprit], revertedSet = new Set(revertedAll.map(entry => entry.sha));
        record.merges = pushBounded(record.merges.filter(merge => !revertedSet.has(merge.sha)), revertedAll.map(entry => ({ sha: entry.sha, item: entry.item.key, reverted: true })), revertRateWindow);
        record.reverts = pushBounded(record.reverts, revertedAll.map(entry => ({ item: entry.item.key, at: at() })), 50);
        record.attempt = { ...record.attempt, recuts: record.attempt.recuts + 1 };
        // GY-5071: the revert verdict also names base breaks already filed for this batch.
        const reported = [...new Set([...(revertedOut.knownRed ?? []), ...knownRed])];
        return { outcome: 'reverted', tip, check, culprit: revertedAll.map(entry => entry.item.key).join(', '), revertSha: revertedOut.revertSha, ...(fallback ? { fallback } : {}), ...(reported.length ? { knownRed: reported } : {}) };
      }
    }
    // Publish before the record names the commit verified: a mid-flight checkpoint writes the shared record, so readers never see a verified commit the ref does not yet carry.
    await noteFailure(record, 'verified-ref', async () => { await ports.publish?.(tip); record.published = tip; });
    const reverted = revertedShas(record);
    record.merges = pushBounded(record.merges, landings.filter(landing => landing.item && !reverted.has(landing.sha) && !record.merges.some(merge => merge.sha === landing.sha))
      .map(landing => ({ sha: landing.sha, item: landing.item!.key, reverted: false })), revertRateWindow);
    record.verifiedRuns = pushBounded(record.verifiedRuns, [{ ms: ports.now() - Date.parse(record.inFlight!.startedAt) - (record.inFlight!.waitedMs ?? 0), at: at() }], gateRunsWindow);
    record.swept ??= verified; // the first verified commit after an upgrade sweeps from its predecessor
    record.verified = tip; record.verifiedAt = at(); record.attempt = { recuts: 0, timeouts: 0 };
    record.results = Object.fromEntries(Object.entries(record.results).filter(([commit]) => commit === tip));
    if (ports.codeSize) await noteFailure(record, 'code-size', async () => {
      const reading = await ports.codeSize!(tip);
      if (reading) record.codeSize = recordCodeSize(record.codeSize, { day: record.verifiedAt!.slice(0, 10), commit: tip, ...reading });
    });
    return { outcome: 'verified', tip, checks, flakes, knownRed, ...(knownFlaky.length ? { knownFlaky } : {}), ...(smokeOff ? { smokeOff: true } : {}) };
  } catch (error) {
    if (error instanceof SwitchTip) { record.inFlight = null; return gateFlight(ports, record, keepInFlight, error.tip, visitedTips); }
    if (error instanceof BisectCapped) {
      const lines: string[] = [];
      for (const check of error.checks) {
        if (check !== smokeProof) await exemptFlaky(check, `The batch gate's check ${check} failed on ${short(tip)} and still failed on newest main (${short(error.latest)}) twice without naming a culprit. The batch gate recorded it as flaky and ended the bisect.`);
        lines.push(bisectCapLine(check, check === smokeProof ? null : record.filed?.[`flake:${check}`]?.item ?? null));
      }
      const reason = lines.join(' ');
      record.held = { tip: error.latest, reason, at: at() };
      return { outcome: 'held', tip: error.latest, reason };
    }
    // GY-5284: a run on a kept culprit ran no batch of its own, so it keeps none to adopt: the next run starts with the revert again.
    if (error instanceof TrialHeatError && error.files.length && !named) {
      const rerunChecks = [...new Set(error.files.map(file => `test:${file}`))];
      record.inFlight = { tip, startedAt: at(), files, ...(smokeOff ? { smokeOff: true } : {}), ...(mainKey in finished ? { checks, results: finished } : { checks: rerunChecks, results: {} }) };
      keepInFlight();
    }
    if (error instanceof EnvironmentFault || (error instanceof TrialHeatError && error.files.length)) return { outcome: 'retry', tip, reason: error.message };
    if (!(error instanceof GateTimeout) && !(error instanceof TrialTimeoutError)) throw error;
    record.attempt = { ...record.attempt, timeouts: record.attempt.timeouts + 1 };
    // GY-5284: a timeout while reverting keeps that culprit for the next run; one anywhere else names none.
    if (reverting) record.culprit = reverting; else delete record.culprit;
    return { outcome: 'timeout', tip, boundMs: bound };
  }
}

/** A host's 1-minute load average sampled when a diagnostics check fails (GY-5101). */
export interface HostLoad { host: string; cores: number | null; load: number | null }

/** The host's load from `machines`, or this machine's own reading when `host` is local/absent (GY-5101). */
export function hostLoadFor(host: string | undefined, machines: readonly FlakeBurstMachine[] | undefined, fallback?: { cores?: number | null; load?: number | null }): HostLoad {
  const local = !host || host === 'local';
  const match = local
    ? machines?.find(machine => machine.local)
    : machines?.find(machine => machine.host === host || machineName(machine.host) === machineName(host));
  if (match) return { host: machineName(match.host), cores: match.cores ?? (local ? cpus().length : null), load: match.busy ?? (local ? (loadavg()[0] ?? 0) : null) };
  if (local) return { host: hostname(), cores: cpus().length, load: loadavg()[0] ?? 0 };
  return { host: machineName(host), cores: fallback?.cores ?? null, load: fallback?.load ?? null };
}

/** `since`: a post-verify sweep, running the tests the change from that commit affects and the catalog; without it, the daily full run. */
export type DiagnosePort = (commit: string, since?: string) => Promise<{ failed: string[]; passed?: string[]; catalogMs: number; shards?: CatalogShard[]; previewCases?: PreviewCaseRun[]; onboarding?: OnboardingRun; details?: Record<string, string>; outputs?: Record<string, string[]>; loads?: Record<string, HostLoad> }>;

/** Runs the daily full run, else the post-verify sweep of a newly verified commit, and files failures without blocking the gate. */
export async function runDiagnostics(ports: Pick<GatePorts, 'now' | 'file' | 'faultDedup' | 'open'> & Partial<Pick<GatePorts, 'run' | 'machines' | 'seen' | 'fetch'>> & { diagnose: DiagnosePort }, record: GateRecord, paused = false): Promise<string[] | null> {
  const verified = record.verified;
  if (!verified) return null;
  // GY-5165: paused schedules hold the daily full run; a verified commit's sweep still runs.
  const daily = !paused && (!record.diagnosticsAt || ports.now() - Date.parse(record.diagnosticsAt) >= diagnosticsIntervalMs);
  const since = !daily && record.swept && record.swept !== verified ? record.swept : null;
  if (!daily && !since) return null;
  const started = ports.now();
  const { failed: firstFailed, passed = [], catalogMs, shards, previewCases = [], onboarding, details: found = {}, outputs = {}, loads: firstLoads = {} } = await ports.diagnose(verified, ...since ? [since] : []);
  const elapsed = ports.now() - started, at = iso(ports.now()), defaultFirstLoad = hostLoadFor(undefined, ports.machines?.());
  // GY-5101: a failing test or case reruns once, as the batch gate's do; only a second failure is filed, with each case's host and load in both runs.
  // GY-5325: the rerun is on newest main, so a case a later merge fixed is not filed; one that passes on the same commit is a flake.
  const rerun = ports.run ? firstFailed.filter(check => /^(test|e2e):/.test(check)) : [];
  const newest = rerun.length && ports.fetch ? (await ports.fetch().catch(() => verified)).toLowerCase() : verified;
  let rerunCompleted = true;
  if (ports.seen?.loads) for (const check of rerun) delete ports.seen.loads[check];
  const again = rerun.length ? await ports.run!(newest, rerun, [], gateLimitMs, undefined, undefined, true).catch(() => { rerunCompleted = false; return rerun; }) : [];
  const defaultRerunLoad = rerun.length && rerunCompleted ? hostLoadFor(undefined, ports.machines?.()) : null;
  const cleared = rerun.filter(check => !again.includes(check)), checks = firstFailed.filter(check => !cleared.includes(check));
  const flaked = newest === verified ? cleared : [];
  record.flakes = pushBounded(record.flakes, flaked.map(check => ({ file: check.startsWith('test:') ? check.slice(5) : check, tip: verified, at, assertion: found[check]?.slice(0, trialAssertionBound) ?? null })), 200);
  const fmtLoad = (reading: HostLoad, withCores = true) =>
    reading.load === null ? 'unknown' : `${reading.load.toFixed(1)}${withCores && reading.cores !== null ? ` on ${reading.cores} cores` : ''}`;
  const loadFor = (check: string) => {
    const first = firstLoads[check] ?? defaultFirstLoad;
    if (!rerunCompleted) return ` It failed on ${first.host} at load ${fmtLoad(first)} during the first run; the rerun did not complete.`;
    const second = ports.seen?.loads?.[check] ?? defaultRerunLoad!;
    return first.host === second.host
      ? ` It failed on ${first.host} at load ${fmtLoad(first)} during the first run and ${fmtLoad(second, false)} during the rerun.`
      : ` It failed on ${first.host} at load ${fmtLoad(first)} during the first run and on ${second.host} at load ${fmtLoad(second)} during the rerun.`;
  };
  const loadLine = (hit: readonly string[]) => rerun.length && hit.every(check => rerun.includes(check))
    ? [...new Set(hit.map(loadFor))].join('') : '';
  const slowOnboarding = onboarding && onboardingFailure(onboarding), details = slowOnboarding ? { ...found, [onboardingCheck]: slowOnboarding } : found;
  const failed = [...new Set([...checks, ...previewCases.filter(run => run.verdict !== 'passed').map(run => `e2e:${run.case}`), ...(slowOnboarding ? [onboardingCheck] : [])])];
  // A sweep adds its failures to the daily run's; the daily run replaces them all.
  record.diagnosticFailures = { ...since ? record.diagnosticFailures : {}, ...Object.fromEntries(failed.map(check => [check, { commit: verified, detail: details[check]?.slice(0, trialAssertionBound) ?? null, at }])) };
  // GY-5289: a check this run, or the batch gate that verified this commit, passed on it is no longer failing.
  const gated = record.lastOutcome?.outcome === 'verified' && record.lastOutcome.tip === verified ? Object.entries(record.lastOutcome.cases ?? {}).filter(([, verdict]) => verdict === 'pass').map(([id]) => `e2e:${id}`) : [];
  for (const check of [...passed, ...gated, ...cleared]) if (!failed.includes(check)) delete record.diagnosticFailures[check];
  record.swept = verified;
  // A failing E2E case is one of the main journeys: one that fails again on its rerun wakes the Lead.
  record.journeysRed = checks.filter(check => check.startsWith('e2e:') && again.includes(check)).map(check => ({ check, commit: verified }));
  if (!since && record.notes?.length) record.notes = record.notes.filter(note => !isDiagnosticNote(note));
  const formatOutput = (check: string) => outputs[check]?.length ? `\n\nThe last lines of its output:\n\n\`\`\`\n${outputs[check]!.join('\n').slice(-12_000)}\n\`\`\`` : '';
  const detailOf = (check: string) => record.diagnosticFailures![check]!.detail;
  const context = since ? `The post-verify sweep of the verified commit ${verified}` : `The scheduled full run against the verified commit ${verified}`;
  await fileWithHostCauses(ports, record, () => at, failed, check => [detailOf(check) ?? '', ...(outputs[check] ?? [])].join('\n'), context,
    rest => {
      const { groups, rest: individual } = partitionChecks(rest, check => { const step = sharedBuildStep(detailOf(check)); return step ? { key: step, value: step } : null; }, 2);
      // GY-5101: cases failing on the same assertion share one item.
      const { groups: shared, rest: alone } = partitionChecks(individual, check => detailOf(check) ? { key: detailOf(check)!, value: detailOf(check)! } : null, 2);
      return alone.map(check => checkFailure('diagnostic', check, `${context} failed ${check}${detailOf(check) ? `: ${detailOf(check)}` : ''}. It never blocks a gate or a merge; fix it at its cause.${loadLine([check])}${formatOutput(check)}`)).concat(groups.map(({ value: step, checks: hit }) => ({
          key: sharedBuildKey(step), title: `Diagnostic failure on main: ${step} (${hit.length} cases)`,
          description: `${context} failed at ${step}, stopping ${hit.length} cases: ${hit.join(', ')}.${detailOf(hit[0]!) ? ` ${detailOf(hit[0]!)}.` : ''} It never blocks a gate or a merge; fix it at its cause.${loadLine(hit)}${formatOutput(hit[0]!)}`,
        })), shared.map(({ value: assertion, checks: hit }) => {
          const key = sharedAssertionKey(assertion);
          for (const check of hit) if (record.diagnosticFailures?.[check]) record.diagnosticFailures[check]!.filedKey = key;
          return {
            key, title: `Diagnostic failure on main: ${hit.length} cases fail one assertion`,
            description: `${context} failed ${hit.length} cases on one assertion: ${hit.join(', ')}: ${assertion}. It never blocks a gate or a merge; fix it at its cause.${loadLine(hit)}${formatOutput(hit[0]!)}`,
          };
        }));
    },
    hit => `${detailOf(hit[0]!) ? ` First failure: ${detailOf(hit[0]!)}.` : ''}${loadLine(hit)}${formatOutput(hit[0]!)}`,
  );
  if (since) return failed;
  record.catalogMs = checks.length ? Math.max(catalogMs, elapsed) : catalogMs;
  record.diagnosticsAt = at;
  record.diagnosticsRun = { at, outcome: failed.length ? 'failed' : 'passed', reason: failed.length ? `${failed.length} failing: ${failed.join(', ')}`.slice(0, 500) : null, ...(shards?.length ? { shards } : {}) };
  if (previewCases.length) record.previewCases = Object.fromEntries(previewCases.map(run => [run.case, run]));
  if (onboarding) record.onboarding = onboarding;
  return failed;
}

/** Reverted items over merged items in the last 20 merges. */
export function revertRate(record: Pick<GateRecord, 'merges'> | null) {
  const merges = (record?.merges ?? []).slice(-revertRateWindow), reverted = merges.filter(merge => merge.reverted).length;
  return { reverted, merges: merges.length, rate: merges.length ? reverted / merges.length : 0 };
}

/** What master status shows of the gate; GY-4960: `gateSmoke` is the install's setting, shown with who last changed it and when, and the earlier changes. */
export function gateSummary(record: GateRecord | null, gateSmoke?: { enabled: boolean; by: string; at: string; history?: { enabled: boolean; by: string; at: string }[] }) {
  if (!record) return null;
  const rate = revertRate(record);
  return {
    smoke: { on: gateSmoke?.enabled !== false, ...(gateSmoke ? { by: gateSmoke.by, at: gateSmoke.at, ...(gateSmoke.history?.length ? { history: gateSmoke.history } : {}) } : {}) },
    verified: record.verified ? short(record.verified) : null, verifiedAt: record.verifiedAt,
    inFlight: gateInFlightSummary(record.inFlight),
    lastOutcome: record.lastOutcome ? { ...record.lastOutcome, tip: record.lastOutcome.tip ? short(record.lastOutcome.tip) : null } : null,
    held: record.held, revertRate: `${rate.reverted}/${rate.merges}`, diagnosticsAt: record.diagnosticsAt, diagnostics: record.diagnosticsRun ?? null, catalogMs: record.catalogMs,
    previewCases: Object.values(record.previewCases ?? {}).map(run => ({ ...run, commit: short(run.commit) })),
    onboarding: record.onboarding ? {
      minutes: record.onboarding.minutes, result: record.onboarding.result, at: record.onboarding.at, commit: short(record.onboarding.commit), handFixes: record.onboarding.handFixes,
      ...(record.onboarding.realBuilder ? { realBuilder: { minutes: record.onboarding.realBuilder.minutes, result: record.onboarding.realBuilder.result, at: record.onboarding.realBuilder.at, failedStep: record.onboarding.realBuilder.handFixes[0] ?? null } } : {}),
    } : null,
    diagnosticFailures: Object.entries(record.diagnosticFailures ?? {}).map(([check, failure]) => {
      const cause = failure.detail ? hostCause(failure.detail) : null, step = sharedBuildStep(failure.detail);
      return { check, ...failure, item: record.filed?.[`diagnostic:${check}`]?.item ?? (step ? record.filed?.[sharedBuildKey(step)]?.item ?? null : null) ?? (failure.detail ? record.filed?.[sharedAssertionKey(failure.detail)]?.item ?? null : null) ?? (cause ? record.filed?.[`host-cause:${cause.key}`]?.item ?? null : null) };
    }),
    notes: record.notes ?? [],
    knownFlaky: Object.entries(record.flaky ?? {}).map(([item, failures]) => ({ item, check: failures.at(-1)!.check, failures: failures.length, lastTip: short(failures.at(-1)!.tip) })),
  };
}

/** The causes that wake the master: a held batch, and a revert rate above 1 in 5. */
export function gateCauses(record: GateRecord | null): { key: string; detail: string }[] {
  if (!record) return [];
  const rate = revertRate(record);
  return [
    ...(record.held ? [{ key: 'batch-gate', detail: `Batch gate held: ${record.held.reason}` }] : []),
    ...(rate.rate > revertRateLimit ? [{ key: 'revert-rate', detail: `Revert rate ${rate.reverted}/${rate.merges} over the last ${revertRateWindow} merges is above 1 in 5` }] : []),
    ...(record.journeysRed ?? []).filter(red => red.commit === record.verified).map(red => ({ key: `journey:${red.check}`, detail: `Main journey ${red.check} fails on the verified commit ${short(red.commit)}, again on its rerun: decide whether to roll back` })),
  ];
}

/** The commit the deploy watch serves for `owner`: the verified one, or null when no gate record matches. */
export function servedVerified(file: string, owner: string | null): string | null {
  const record = readGateRecord(file);
  return record && owner && record.repository?.toLowerCase() === owner.toLowerCase() ? record.verified : null;
}
