// Private operator timing diagnostics for the candidate gate: which step accounts for the trial's
// long wait. Reuses the trial's own `onTiming` step measurements and its `onWait` queue/wait
// measurements first; anything the trial did not measure stays `unknown`, never a guess. Local
// observability only, never merge evidence, and no command, prompt, raw log, endpoint, path or
// credential ever reaches a report line.
/** One step measurement the trial already reports: its label and how long it took. */
export interface GateTimingStep { step: string; durationMs: number }

/** Everything the gate knows about one trial's time, with each unmeasured part left undefined. */
export interface GateTimings {
  steps: GateTimingStep[];
  /** Direct gate elapsed time, including verdict handling and cleanup, even before dispatch. */
  elapsedMs?: number;
  /** Wall time the gate measured for its own checkout and pre-trial setup, before dispatch. */
  setupMs?: number;
  /** Wall time the gate measured around the whole trial call. */
  wallMs?: number;
  /** The trial's own recorded duration, when its verdict carried one. */
  trialMs?: number;
  /** Per-case E2E times from the verdict; a case the trial did not time stays untimed here, and only whether it ran on another machine is kept — never which one. */
  e2eCases?: { durationMs?: number; host?: string }[];
  /** Wall time the gate measured for its own cleanup, failure or not. */
  cleanupMs?: number;
}

/** A collector for the trial's `onTiming` and `onWait`, keeping only finite, non-negative measurements. */
export function gateTimingCollector() {
  const steps: GateTimingStep[] = [];
  return {
    steps,
    onTiming: (step: string, durationMs: number) => { if (Number.isFinite(durationMs) && durationMs >= 0) steps.push({ step, durationMs }); },
  };
}

const unknown = 'unknown';
const valid = (ms: unknown): ms is number => typeof ms === 'number' && Number.isFinite(ms) && ms >= 0;
const seconds = (ms: number | undefined) => valid(ms) ? `${Math.round(ms / 100) / 10}s` : unknown;
const namedMax = 4;
const trailingHost = / on [A-Za-z0-9][A-Za-z0-9._-]{0,62}$/;
const isRemote = (step: string) => !step.startsWith('waiting for') && trailingHost.test(step);
const dropHost = (step: string) => step.replace(trailingHost, ' on remote').replace(/ on this machine$/, '');
// Check names and launcher details can contain arbitrary text. Emit only fixed vocabulary
// and a bounded shard ordinal, including when an unrecognized step is the longest.
const sanitize = (step: string) => {
  if (/^image pull skipped on [A-Za-z0-9._-]{1,63} \(busy\)$/.test(step)) return 'image pull skipped on remote (busy)';
  const label = step.replace(/ on remote$/, '');
  const suffix = label === step ? '' : ' on remote';
  if (/^(?:checkout|install|install: repository image|trial image build|scan|selection|build|build: reused|tests|tests: proof runner|tests: e2e|tests: shard [1-9]\d{0,5})$/.test(label)) return label + suffix;
  if (label.startsWith('tests:')) return 'tests: check' + suffix;
  if (label.startsWith('services:')) return 'services' + suffix;
  return 'other (detail withheld)' + suffix;
};
const safeWaitDetails = new Set(['slots busy', 'merge trials go first']);
const sanitizeWait = (step: string) => {
  for (const prefix of ['waiting for a trial container', 'waiting for a free build machine', 'waiting for base build', 'waiting for a trial slot']) {
    if (step === prefix) return prefix;
    if (!step.startsWith(prefix + ':')) continue;
    const detail = step.slice(prefix.length + 1).trim();
    return `${prefix}: ${safeWaitDetails.has(detail) ? detail : '(detail withheld)'}`;
  }
  return 'waiting (detail withheld)';
};

type Category = 'setup' | 'image' | 'selection' | 'build' | 'shard' | 'e2e-remote' | 'e2e-lane' | 'tests' | 'queue' | 'placement' | 'other';
/** The trial's fixed step vocabulary, most specific first. `placement` names hosts, so it stays counted, never named. */
const categoryOf = (step: string): Category =>
  /^waiting for/.test(step) ? 'queue'
    : /^placement/.test(step) ? 'placement'
    : /^(?:install: repository image|trial image build|image\b)/.test(step) ? 'image'
    : /^checkout/.test(step) ? 'setup'
    : /^install/.test(step) ? 'setup'
    : /^selection/.test(step) ? 'selection'
    : /^build/.test(step) ? 'build'
    : /^tests: shard \d+( |$)/.test(step) ? 'shard'
    : /^tests: e2e remote(?: |$)/.test(step) ? 'e2e-remote'
    : /^tests: e2e/.test(step) ? 'e2e-lane'
    : /^tests:/.test(step) ? 'tests'
    : 'other';

/** One named aggregate per distinct measured label — local and remote steps alike, a remote one marked `(remote)`. */
function namedSteps(steps: GateTimingStep[]): string {
  const totals = new Map<string, { ms: number; count: number; remote: boolean }>();
  for (const { step, durationMs } of steps) {
    if (durationMs <= 0) continue;
    const label = categoryOf(step) === 'queue' ? sanitizeWait(dropHost(step)) : sanitize(dropHost(step)), entry = totals.get(label) ?? { ms: 0, count: 0, remote: false };
    totals.set(label, { ms: entry.ms + durationMs, count: entry.count + 1, remote: entry.remote || isRemote(step) });
  }
  const named = [...totals].sort((a, b) => b[1].ms - a[1].ms).slice(0, namedMax)
    .map(([label, { ms, count, remote }]) => `${label}${remote ? ' (remote)' : ''} ${seconds(ms)}${count > 1 ? ` (${count}×)` : ''}`);
  const left = totals.size - named.length;
  return named.length ? named.join(', ') + (left > 0 ? `, ${left} more` : '') : unknown;
}

const shardLine = (steps: GateTimingStep[], remote: boolean): string => {
  const shards = steps.filter(step => categoryOf(step.step) === 'shard' && step.durationMs > 0 && isRemote(step.step) === remote);
  if (!shards.length) return 'none measured';
  const sum = shards.reduce((total, shard) => total + shard.durationMs, 0);
  // Name the slowest shard itself, its host alias dropped, so a deliberately slow shard is identifiable in the report line.
  const slowest = shards.reduce((a, b) => b.durationMs > a.durationMs ? b : a);
  return `${shards.length} shard${shards.length === 1 ? '' : 's'} sum ${seconds(sum)}, slowest ${sanitize(dropHost(slowest.step))} ${seconds(slowest.durationMs)}${isRemote(slowest.step) ? ' (remote)' : ''}`;
};

/** Per-case E2E time: how many cases the trial timed, their sum and slowest, split by where they ran; untimed cases stay unknown. */
function timedE2e(e2eCases: readonly { durationMs?: number; host?: string }[] | undefined): string {
  if (!e2eCases?.length) return `e2e ${unknown}`;
  const timed = e2eCases.filter((entry): entry is { durationMs: number; host?: string } => valid(entry?.durationMs));
  const count = `e2e cases ${timed.length} of ${e2eCases.length} timed`;
  if (!timed.length) return `${count}, ${unknown}`;
  const remote = timed.filter(entry => !!entry.host), local = timed.filter(entry => !entry.host);
  const sum = (entries: typeof timed) => seconds(entries.reduce((total, entry) => total + entry.durationMs, 0));
  const slowest = (entries: typeof timed) => seconds(entries.reduce((max, entry) => Math.max(max, entry.durationMs), 0));
  const side = (entries: typeof timed) => entries.length ? `${entries.length}, sum ${sum(entries)}, slowest ${slowest(entries)}` : unknown;
  // The slowest case is named only by its one-based ordinal in the ordered required proof list the gate supplies, never by a returned label.
  let top = -1;
  e2eCases.forEach((entry, index) => { const ms = entry?.durationMs; if (valid(ms) && (top < 0 || ms > (e2eCases[top]!.durationMs as number))) top = index; });
  const slowestCase = e2eCases[top]!;
  return `${count}, sum ${sum(timed)}, slowest case #${top + 1} ${seconds(slowestCase.durationMs)}${slowestCase.host ? ' (remote case)' : ''}`
    + (remote.length ? ` (remote ${remote.length}, sum ${sum(remote)})` : '')
    + `; local ${side(local)}; remote ${side(remote)}`;
}

/** Queue/wait apart from execution, split by where the trial waited: waits naming a build machine queue for a remote worker, the rest wait here. */
const queueIsRemote = (step: string) => /^waiting for a free build machine(?:$|:)/.test(step);
function queueLines(steps: GateTimingStep[]): string[] {
  const waits = steps.filter(step => categoryOf(step.step) === 'queue');
  const local = waits.filter(step => !queueIsRemote(step.step)), remote = waits.filter(step => queueIsRemote(step.step));
  return [`timings: queue/wait local: ${namedSteps(local)}`, `timings: queue/wait remote: ${namedSteps(remote)}`];
}

/** The coordinator's own remote E2E labels (src/merge-writer/remote-shards.ts trialE2eOnHosts and trial.ts): fixed words and lane ordinals only. */
const remoteE2eStep = /^tests: e2e remote (?:(selection|groups|wall|cleanup)|lane ([1-9]\d{0,3})(?: (preparation|execution)( failed)?| (failed)| missing ([1-9]\d{0,5}))?)$/;
type RemoteLane = { preparation?: number; execution?: number; span?: number; preparationFailed: number; executionFailed: number; failed: number; missing: number };
/** One line for remote E2E: selection and group preparation, the lanes' parallel wall time apart from their sum, each phase's sum and slowest lane, failed and unobserved phases, missing records, the unknown remote wait and cleanup. Null when nothing was measured. */
function remoteE2eLine(steps: readonly GateTimingStep[]): string | null {
  const stages = new Map<string, number>(), lanes = new Map<number, RemoteLane>();
  for (const { step, durationMs } of steps) {
    const match = typeof step === 'string' && valid(durationMs) ? remoteE2eStep.exec(step) : null;
    if (!match) continue;
    if (match[1]) { stages.set(match[1], (stages.get(match[1]) ?? 0) + durationMs); continue; }
    const ordinal = Number(match[2]), lane = lanes.get(ordinal) ?? { preparationFailed: 0, executionFailed: 0, failed: 0, missing: 0 };
    lanes.set(ordinal, lane);
    if (match[3] === 'preparation') { lane.preparation = (lane.preparation ?? 0) + durationMs; if (match[4]) lane.preparationFailed++; }
    else if (match[3] === 'execution') { lane.execution = (lane.execution ?? 0) + durationMs; if (match[4]) lane.executionFailed++; }
    else if (match[6]) lane.missing += Number(match[6]);
    else { lane.span = (lane.span ?? 0) + durationMs; if (match[5]) lane.failed++; }
  }
  if (!stages.size && !lanes.size) return null;
  const entries = [...lanes].sort((a, b) => a[0] - b[0]);
  const totals = entries.flatMap(([, lane]) => lane.preparation === undefined && lane.execution === undefined && lane.span === undefined ? [] : [(lane.preparation ?? 0) + (lane.execution ?? 0) + (lane.span ?? 0)]);
  const plural = (count: number, word: string) => `${count} ${word}${count === 1 ? '' : 's'}`;
  const phase = (key: 'preparation' | 'execution') => {
    const timed = entries.filter(([, lane]) => lane[key] !== undefined);
    if (!timed.length) return `${key} ${unknown}`;
    const slowest = timed.reduce((a, b) => (b[1][key] as number) > (a[1][key] as number) ? b : a);
    const failed = timed.reduce((sum, [, lane]) => sum + (key === 'preparation' ? lane.preparationFailed : lane.executionFailed), 0);
    return `${key} sum ${seconds(timed.reduce((sum, [, lane]) => sum + (lane[key] as number), 0))}, slowest lane ${slowest[0]} ${seconds(slowest[1][key])}${failed ? `, ${failed} failed` : ''}`;
  };
  const unphased = entries.filter(([, lane]) => lane.span !== undefined), failed = unphased.reduce((sum, [, lane]) => sum + lane.failed, 0);
  const missing = entries.reduce((sum, [, lane]) => sum + lane.missing, 0);
  return `timings: remote e2e selection ${seconds(stages.get('selection'))}, groups ${seconds(stages.get('groups'))}; ${plural(totals.length, 'lane')} wall ${seconds(stages.get('wall'))}`
    + ` over lane sum ${totals.length ? seconds(totals.reduce((sum, ms) => sum + ms, 0)) : unknown} (lanes overlap; the sum is not elapsed time); ${phase('preparation')}; ${phase('execution')}`
    + (unphased.length ? `; phases unknown on ${plural(unphased.length, 'lane')}${failed ? `, ${failed} failed` : ''}` : '')
    + `; missing or failed records ${missing}; remote wait ${unknown}; cleanup ${seconds(stages.get('cleanup'))}`;
}

/**
 * A few bounded lines for the private operator log: total elapsed (gate setup kept apart), each
 * stage's share with local and remote workers distinguished, queue/wait time apart from execution
 * time, the longest step, and the trial's step-time sum beside the wall clock, so overlapping work
 * stays visible as overlap, never folded into one number. Success and failure report alike;
 * unmeasured is unknown.
 */
export function timingReport(timings: GateTimings): string[] {
  const lines: string[] = [];
  // One gate-total figure: setup before dispatch, the wall time around the trial, and cleanup, success or failure. Unmeasured parts stay unknown.
  const parts = [['setup', timings.setupMs], ['wall', timings.wallMs], ['cleanup', timings.cleanupMs]] as const;
  const subtotal = parts.every(([, ms]) => valid(ms)) ? parts.reduce((sum, [, ms]) => sum + (ms as number), 0) : undefined;
  const total = timings.elapsedMs ?? subtotal;
  const separator = total === subtotal ? ' = ' : ', ';
  lines.push(`timings: total ${seconds(total)}${separator}setup ${seconds(timings.setupMs)}`
    + ` + wall ${seconds(timings.wallMs)} + cleanup ${seconds(timings.cleanupMs)}, trial ${seconds(timings.trialMs)}`);
  const steps = timings.steps.filter(step => typeof step.step === 'string' && valid(step.durationMs));
  const measured = steps.filter(step => step.durationMs > 0), remote = remoteE2eLine(steps);
  if (!measured.length) {
    lines.push(`timings: no step measurements; ${timedE2e(timings.e2eCases)}`);
    if (remote) lines.push(remote);
    return lines;
  }
  const byCategory = (category: Category) => measured.filter(step => categoryOf(step.step) === category);
  for (const [label, category] of [['setup', 'setup'], ['image', 'image'], ['selection', 'selection'], ['build', 'build']] as const)
    lines.push(`timings: ${label}: ${namedSteps(byCategory(category))}`);
  lines.push(`timings: shards local ${shardLine(measured, false)}; remote ${shardLine(measured, true)}`);
  lines.push(...queueLines(measured));
  lines.push(`timings: e2e lane ${namedSteps(byCategory('e2e-lane'))}; ${timedE2e(timings.e2eCases)}`);
  lines.push(remote ?? `timings: remote e2e none measured; remote wait ${unknown}`);
  const tests = [...byCategory('tests'), ...byCategory('other')];
  if (tests.length) lines.push(`timings: other steps ${tests.length}, longest ${seconds(tests.reduce((max, step) => Math.max(max, step.durationMs), 0))}`);
  const placement = byCategory('placement');
  if (placement.length) lines.push(`timings: placement steps ${placement.length} (host detail withheld)`);
  // Remote E2E measurements lie inside the e2e lane's own step, so they stay out of the longest step and the step sum.
  const execution = measured.filter(step => categoryOf(step.step) !== 'e2e-remote');
  if (!execution.length) lines.push(`timings: longest step ${unknown}`);
  else {
    const slowest = execution.reduce((a, b) => b.durationMs > a.durationMs ? b : a);
    const kind = categoryOf(slowest.step);
    const slowestLabel = kind === 'placement' ? 'placement (host detail withheld)' : kind === 'queue' ? sanitizeWait(dropHost(slowest.step)) : sanitize(dropHost(slowest.step));
    lines.push(`timings: longest step ${slowestLabel} ${seconds(slowest.durationMs)}${isRemote(slowest.step) ? ' (remote)' : ''}`);
  }
  const sum = execution.reduce((total, step) => total + step.durationMs, 0);
  lines.push(`timings: step times sum ${seconds(sum)} over wall ${seconds(timings.wallMs)} (steps may overlap; their sum is not elapsed time)`);
  return lines;
}
