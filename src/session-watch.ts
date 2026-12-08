import { legacyPrefix } from '../bin/legacy-names.mjs';
// Concern: `mainworks watch`'s worker supervision — the systemd scope a session runs in, process-tree
// signalling, lease renewal through control-plane restarts, the headless run log and surrender.
import { execFileSync, spawn } from 'node:child_process';
import { randomUUID } from 'node:crypto';
import { appendFileSync, closeSync, fstatSync, openSync, readdirSync, readFileSync, readSync, statSync } from 'node:fs';
import { basename, dirname, join } from 'node:path';
import type { Readable } from 'node:stream';
import { setTimeout as delay } from 'node:timers/promises';
import { submittedEpochCode, unknownWorkCode } from './model/refusal.js';
import { quotaExhaustedEnding } from './model/capacity.js';
import { maskSecrets } from './redaction.js';
import { reservedCpuPrefix, reservedCpuProperties } from './reserved-cpus.js';
import { quotaTestConcurrency, sessionNice, sessionScopeProperties } from './session-share.js';
import { setting } from './setting.js';
import { detectHeadlessExhaustion, detectLoggedOut, isLoginUnavailableMessage } from './master/runtime-prompt.js';

interface Renewal { lease: { epoch: number; expiresAt: string } | null; updatedAt: string }

export interface Containment {
  command: string;
  args: string[];
  unit?: string;
  signal: (signal: NodeJS.Signals) => void;
  empty: () => boolean;
}

export function systemdContainment(command: string, args: string[], run: typeof execFileSync = execFileSync, properties = sessionScopeProperties()): Containment {
  run('systemctl', ['--user', 'show-environment'], { stdio: 'ignore' });
  const unit = `mainworks-watch-${process.pid}-${randomUUID()}.scope`;
  // GY-5059: the session's test runs (node --test through `npm test`, vitest) use no more workers than its CPUQuota allows.
  const quota = /^CPUQuota=(\d+)%$/.exec(properties.find(word => word.startsWith('CPUQuota=')) ?? '')?.[1], workers = quota ? quotaTestConcurrency(Number(quota)) : null;
  const testBudget = workers ? ['env', `VITEST_MAX_WORKERS=${workers}`, `PLAYWRIGHT_WORKERS=${workers}`] : [];
  return {
    command: 'systemd-run', unit,
    args: ['--user', '--scope', '--quiet', `--unit=${unit}`, ...properties, ...reservedCpuProperties(), '--', ...reservedCpuPrefix(), ...testBudget, 'nice', '-n', String(sessionNice), command, ...args],
    signal: signal => { run('systemctl', ['--user', 'kill', '--kill-whom=all', `--signal=${signal}`, unit], { stdio: 'ignore' }); },
    empty: () => {
      const query = ['--user', 'show', '--property=LoadState', '--property=ActiveState', unit];
      const unloaded = (output: unknown) => String(output ?? '').split(/\r?\n/).some(line => line.trim() === 'LoadState=not-found');
      try {
        const out = String(run('systemctl', query, { encoding: 'utf8', stdio: ['ignore', 'pipe', 'pipe'] }));
        if (unloaded(out)) return true;
        const state = out.split(/\r?\n/).find(line => line.startsWith('ActiveState='))?.slice('ActiveState='.length);
        return state === 'inactive' || state === 'failed';
      } catch (error) {
        if (unloaded((error as { stdout?: unknown }).stdout)) return true;
        throw error;
      }
    },
  };
}

export type ProcessRecord = { ppid: number; identity: string };

export function captureTrackedRoot(rootPid: number, supervisedPids: Map<number, string>, root: ProcessRecord | null) {
  if (root) supervisedPids.set(rootPid, root.identity);
}

function procStatFields(stat: string): string[] | null {
  const end = stat.lastIndexOf(') ');
  return end < 0 ? null : stat.slice(end + 2).trim().split(/\s+/);
}

export function linuxProcessRecord(stat: string): ProcessRecord | null {
  const fields = procStatFields(stat);
  if (!fields) return null;
  const ppid = Number(fields[1]), starttime = fields[19];
  return Number.isSafeInteger(ppid) && ppid >= 0 && /^\d+$/.test(starttime ?? '') ? { ppid, identity: starttime } : null;
}

/** macOS has no /proc: one `ps` read of every process's parent, cumulative CPU and start time (the identity). */
export function psRows(text: string): Map<number, ProcessRecord & { cpuMs: number }> {
  const rows = new Map<number, ProcessRecord & { cpuMs: number }>();
  for (const line of text.split('\n')) {
    const match = /^\s*(\d+)\s+(\d+)\s+(\S+)\s+(.+?)\s*$/.exec(line);
    if (!match) continue;
    // cputime is [[dd-]hh:]mm:ss.cc
    const [days, clock] = match[3]!.includes('-') ? match[3]!.split('-') : ['0', match[3]!];
    const seconds = clock!.split(':').reduce((sum, part) => sum * 60 + Number(part), 0) + Number(days) * 86_400;
    rows.set(Number(match[1]), { ppid: Number(match[2]), identity: match[4]!, cpuMs: Number.isFinite(seconds) ? seconds * 1000 : 0 });
  }
  return rows;
}
const darwinProcesses = () => { try { return psRows(execFileSync('/bin/ps', ['-axo', 'pid=,ppid=,cputime=,lstart='], { encoding: 'utf8', stdio: ['ignore', 'pipe', 'ignore'], timeout: 10_000 })); } catch { return new Map<number, ProcessRecord & { cpuMs: number }>(); } };

function readProcTable<T>(parse: (stat: string) => T | null): Map<number, T> {
  const rows = new Map<number, T>();
  if (process.platform !== 'linux') return rows;
  try {
    for (const name of readdirSync('/proc')) {
      if (!/^\d+$/.test(name)) continue;
      try {
        const row = parse(readFileSync(`/proc/${name}/stat`, 'utf8'));
        if (row) rows.set(Number(name), row);
      } catch {}
    }
  } catch {}
  return rows;
}

const processRecord = (pid: number): ProcessRecord | null => {
  if (process.platform === 'darwin') return darwinProcesses().get(pid) ?? null;
  try { return linuxProcessRecord(readFileSync(`/proc/${pid}/stat`, 'utf8')); }
  catch { return null; }
};

export function signalTrackedProcesses(rootPid: number, supervisedPids: Map<number, string>, rows: Map<number, ProcessRecord>, signal: NodeJS.Signals, kill: (pid: number, signal: NodeJS.Signals) => void = process.kill) {
  const pending = [...supervisedPids.keys()];
  while (pending.length) {
    const parent = pending.shift()!;
    if (rows.get(parent)?.identity !== supervisedPids.get(parent)) {
      supervisedPids.delete(parent);
      continue;
    }
    for (const [pid, record] of rows) if (record.ppid === parent && !supervisedPids.has(pid)) {
      supervisedPids.set(pid, record.identity); pending.push(pid);
    }
  }
  for (const [pid, identity] of [...supervisedPids].reverse()) {
    if (rows.get(pid)?.identity !== identity) { supervisedPids.delete(pid); continue; }
    try { kill(pid, signal); } catch {}
  }
}

export interface SupervisedSession {
  /** Records the cause on the assignment and releases the lease. */
  surrender?: (cause: string) => Promise<void>;
  /** What the session still waits on from the host (GY-5029), or null when it waits on nothing. */
  waitingOn?: () => Promise<string | null>;
}

const processAlive = (pid: number) => { try { process.kill(pid, 0); return true; } catch (error) { return (error as { code?: string }).code === 'EPERM'; } };
const fileSize = (file: string) => { try { return statSync(file).size; } catch { return 0; } };
const errorText = (error: unknown, max = 300) => (error instanceof Error ? error.message : String(error)).slice(0, max);
const retryWait = (attempt: number, remainingMs: number, retryMs = 1000, retryMaxMs = 10_000) => Math.min(retryMs * 2 ** attempt, retryMaxMs, remainingMs);

async function postAssignment(url: string, token: string, path: string, body: unknown) {
  const response = await fetch(`${url.replace(/\/+$/, '')}/api/${path}`, { method: 'POST', headers: { Authorization: `Bearer ${token}`, 'Content-Type': 'application/json', 'Idempotency-Key': randomUUID() }, body: JSON.stringify(body), signal: AbortSignal.timeout(15_000) });
  const text = await response.text();
  if (!response.ok) throw Object.assign(new Error(`${path} refused: ${text.slice(0, 200)}`), { status: response.status, confirmedRefusal: response.status < 500 && ![408, 429].includes(response.status) });
}

/** Releases the lease with a cause when the supervised session ends early. */
export function assignmentSurrender(epoch: number, argv: string[] = process.argv, env: NodeJS.ProcessEnv = process.env, post = postAssignment) {
  const assignment = watchAssignment(argv);
  const url = setting('URL', env), token = setting('TOKEN', env);
  if (!assignment || Number(assignment.epoch) !== epoch || !url || !token) return undefined;
  return async (cause: string) => {
    const body = { epoch, cause: `Watch supervisor ended attempt ${epoch}: ${cause}`.slice(0, 2000) };
    await throughRestart(() => post(url, token, `work/${assignment.key}/release`, body), performance.now() + controlPlaneRestartWindowMs);
  };
}

/**
 * GY-5029: the host verification this attempt's session waits on, read from the control plane. `check trial` and
 * `complete` hold their request open until a build machine runs the head (up to 55 minutes) and print nothing meanwhile.
 */
export function assignmentWaiting(epoch: number, argv: string[] = process.argv, env: NodeJS.ProcessEnv = process.env) {
  const assignment = watchAssignment(argv);
  const url = setting('URL', env), token = setting('TOKEN', env);
  if (!assignment || Number(assignment.epoch) !== epoch || !url || !token) return undefined;
  return async () => {
    const response = await fetch(`${url.replace(/\/+$/, '')}/api/work/${assignment.key}/worker-verification`, { headers: { Authorization: `Bearer ${token}` }, signal: AbortSignal.timeout(15_000) });
    if (!response.ok) return null;
    const { waiting = [] } = await response.json() as { waiting?: { epoch: number; mode: string; check?: string; state: string }[] };
    const wait = waiting.find(entry => entry.epoch === epoch);
    return wait ? `its ${wait.mode === 'trial' ? 'check trial' : wait.mode === 'check' ? `check ${wait.check}` : 'host verification'} (${wait.state})` : null;
  };
}

/** How long a supervised session may show no activity before its attempt ends (GY-3961, GY-4017). */
export const sessionIdleMs = 30 * 60_000;
/** CPU a session's processes must use between two looks to count as working (GY-4017). */
export const sessionCpuActiveMs = 50;

/** CPU milliseconds used so far by the session rooted at PID. */
export function sessionCpuMs(pid: number | undefined): number {
  if (pid && process.platform === 'darwin') {
    const rows = darwinProcesses();
    let total = 0;
    const pending = [pid];
    while (pending.length) {
      const parent = pending.pop()!;
      total += rows.get(parent)?.cpuMs ?? 0;
      for (const [child, row] of rows) if (row.ppid === parent) pending.push(child);
    }
    return total;
  }
  if (!pid || process.platform !== 'linux') return 0;
  try {
    const group = readFileSync(`/proc/${pid}/cgroup`, 'utf8').split('\n').find(line => line.startsWith('0::'))?.slice(3);
    if (group && /^mainworks-.*\.scope$/.test(basename(group))) {
      const usage = Number(/^usage_usec (\d+)$/m.exec(readFileSync(`/sys/fs/cgroup${group}/cpu.stat`, 'utf8'))?.[1]);
      const own = readFileSync('/proc/self/cgroup', 'utf8').includes(`0::${group}\n`) ? process.cpuUsage() : { user: 0, system: 0 };
      if (Number.isFinite(usage)) return (usage - own.user - own.system) / 1000;
    }
  } catch { /* no scope to read: count the process tree */ }
  const rows = readProcTable(stat => {
    const fields = procStatFields(stat);
    return fields ? { ppid: Number(fields[1]), ticks: fields.slice(11, 15).reduce((sum, field) => sum + Number(field), 0) } : null;
  });
  let ticks = 0;
  const pending = [pid];
  while (pending.length) {
    const parent = pending.pop()!;
    ticks += rows.get(parent)?.ticks ?? 0;
    for (const [child, row] of rows) if (row.ppid === parent) pending.push(child);
  }
  return ticks * 10;
}

/** The newest mtime under DIRECTORY, skipping .git and node_modules. */
export function newestChange(directory: string): number {
  let newest = 0;
  const walk = (path: string) => {
    let entries;
    try { entries = readdirSync(path, { withFileTypes: true }); newest = Math.max(newest, statSync(path).mtimeMs); } catch { return; }
    for (const entry of entries) {
      if (entry.name === '.git' || entry.name === 'node_modules') continue;
      const child = join(path, entry.name);
      if (entry.isDirectory()) walk(child);
      else try { newest = Math.max(newest, statSync(child).mtimeMs); } catch {}
    }
  };
  walk(directory);
  return newest;
}

/** Whether a session showed log, CPU or worktree activity since the last look (GY-4017). */
export function sessionActivity(log: string, worktree: string, pid: () => number | undefined) {
  let last = { log: fileSize(log), cpu: sessionCpuMs(pid()), tree: newestChange(worktree) };
  return () => {
    const next = { log: fileSize(log), cpu: sessionCpuMs(pid()), tree: last.tree };
    const active = next.log !== last.log || next.cpu - last.cpu >= sessionCpuActiveMs || (next.tree = newestChange(worktree)) !== last.tree;
    last = next;
    return active;
  };
}

/** How long before the lease's own expiry a supervisor stops retrying a failed renewal (GY-274). */
export const renewalSafetyMarginMs = 15_000;
/** How long a builder keeps retrying renewal when the control plane is unreachable (GY-3785). */
export const renewalUnreachableRetryMs = 5 * 60_000;
/** How long a supervisor retries startup control-plane calls through a restart (GY-1506). */
export const controlPlaneRestartWindowMs = 90_000;

function errorPayload(error: object): Record<string, unknown> | null {
  const body = (error as { body?: unknown }).body;
  if (body && typeof body === 'object') return body as Record<string, unknown>;
  if (!(error instanceof Error)) return null;
  try { const parsed = JSON.parse(error.message); return parsed && typeof parsed === 'object' ? parsed : null; } catch { return null; }
}

/** Whether a failed renewal is a connection error, timeout, unanswered race or 5xx (control plane unreachable or restarting). */
export function unreachableRenewalFailure(error: unknown): boolean {
  if (!error || typeof error !== 'object' || definiteRenewalRefusal(error)) return false;
  const { status, unanswered, code, name } = error as { status?: unknown; unanswered?: unknown; code?: unknown; name?: unknown };
  // GY-5083: hung renewals (AbortSignal timeout / attempt-bound unanswered) are the same outage as fetch failed.
  if (unanswered === true) return true;
  if (typeof status === 'number') return status >= 500;
  if (typeof code === 'string' && /^ECONN(RESET|REFUSED|ABORTED)|^ETIMEDOUT$|^EPIPE$|^E(HOST|NET)UNREACH$|^EAI_AGAIN$/.test(code)) return true;
  if (name === 'TimeoutError' || name === 'AbortError') return true;
  if (error instanceof TypeError || error instanceof SyntaxError) return true;
  return error instanceof Error && /Control plane unreachable|fetch failed|ECONNREFUSED|ECONNRESET|socket hang up|aborted due to timeout|operation was aborted/i.test(error.message);
}

/** Whether a failed renewal is a definite server refusal (409, unknown-work 404, or definite flag). */
export function definiteRenewalRefusal(error: unknown) {
  if (!error || typeof error !== 'object') return false;
  const { confirmedRefusal, status, definite } = error as { confirmedRefusal?: unknown; status?: unknown; definite?: unknown };
  if (definite === true) return true;
  if (status === 404) return confirmedRefusal === true && errorPayload(error)?.code === unknownWorkCode;
  if (typeof status === 'number') return status === 409;
  return confirmedRefusal === true;
}

/** Whether a definite renewal refusal says this epoch's lease ended when its submission landed (GY-4532). */
export function submittedRenewalRefusal(error: unknown): boolean {
  if (!definiteRenewalRefusal(error)) return false;
  const payload = errorPayload(error as object);
  if (payload?.code === submittedEpochCode) return true;
  const text = typeof payload?.error === 'string' ? payload.error : error instanceof Error ? error.message : '';
  return text.includes('ended when') && text.includes('was submitted');
}

/** Remaining server-recorded renewal fault grace in ms, or null for any other failure (GY-558). */
export function renewalGraceMs(error: unknown): number | null {
  if (!error || typeof error !== 'object') return null;
  const grace = ((error as { renewalFault?: { graceUntil?: string; now?: string } }).renewalFault ?? errorPayload(error)?.renewalFault) as { graceUntil?: string; now?: string } | undefined;
  const ms = Date.parse(grace?.graceUntil ?? '') - Date.parse(grace?.now ?? '');
  return Number.isFinite(ms) && ms > 0 ? ms : null;
}

/** Whether a failed control-plane call is transient and retried through a restart (GY-1506). */
export function transientControlPlaneFailure(error: unknown) {
  if (!error || typeof error !== 'object') return false;
  const { confirmedRefusal, definite, status } = error as { confirmedRefusal?: unknown; definite?: unknown; status?: unknown };
  if (definite === true || confirmedRefusal === true) return false;
  if (typeof status === 'number') return status !== 409 && status >= 400;
  return error instanceof TypeError || error instanceof SyntaxError || ['TimeoutError', 'AbortError'].includes((error as Error).name);
}

/** Retry one control-plane call with backoff until `until` passes on transient failures (GY-1506). */
export async function throughRestart<T>(call: () => Promise<T>, until: number, options: { retryMs?: number; retryMaxMs?: number } = {}): Promise<T> {
  for (let attempt = 0; ; attempt++) {
    try { return await call(); }
    catch (error) {
      const wait = retryWait(attempt, until - performance.now(), options.retryMs, options.retryMaxMs);
      if (!transientControlPlaneFailure(error) || wait <= 0) throw error;
      console.error(`Mainworks control plane is unavailable (${errorText(error)}); retrying in ${Math.round(wait)} ms.`);
      await delay(wait);
    }
  }
}

type ControlPlaneApi = (path: string, data?: unknown, requestId?: string) => Promise<any>;

/** Wraps `api` so each call retries through a restart while keeping one idempotency key (GY-1506). */
export function restartTolerantApi(api: ControlPlaneApi, until: () => number, options: { retryMs?: number; retryMaxMs?: number } = {}): ControlPlaneApi {
  return (path, data, requestId = setting('REQUEST_ID') ?? randomUUID()) => throughRestart(() => api(path, data, requestId), until(), options);
}

/** The setup line `watch` prints before its first control-plane call (GY-1033). */
export const setupLine = (subject: string, epoch: number) => `mainworks: starting supervision of ${subject} epoch ${epoch}`;

const supervisorSignals = ['SIGTERM', 'SIGINT', 'SIGHUP'] as const;

// The deadline uses elapsed local time and server-reported duration, not synchronized clocks.
export async function supervise(command: string, args: string[], epoch: number, renew: () => Promise<Renewal>, options: { intervalMs?: number; graceMs?: number; safetyMarginMs?: number; retryMs?: number; retryMaxMs?: number; startupWindowMs?: number; attemptBoundMs?: number; unreachableRetryMs?: number; detached?: boolean; containment?: Containment; platform?: NodeJS.Platform; session?: SupervisedSession;
  log?: string; worktree?: string; cliMark?: string;
  clock?: { now: () => number; setTimeout: (fn: () => void, ms?: number) => unknown; clearTimeout: (id: unknown) => void; setInterval: (fn: () => void, ms?: number) => unknown; clearInterval: (id: unknown) => void } } = {}) {
  const clock = options.clock ?? { now: () => performance.now(), setTimeout, clearTimeout: clearTimeout as (id: unknown) => void, setInterval, clearInterval: clearInterval as (id: unknown) => void };
  const sleep = (ms: number) => options.clock ? new Promise<void>(resolve => { clock.setTimeout(resolve, ms); }) : delay(ms);
  let deadline = 0, granted = 0, attempts = 0, unreachableUntil = 0, unreachableReason: string | null = null;

  /** One sequenced renewal attempt: a superseded beat never moves the deadline. */
  const heartbeatAttempt = async () => {
    const seq = ++attempts;
    const started = clock.now();
    const result = await renew();
    if (seq !== attempts) throw Object.assign(new Error('Superseded lease renewal'), { superseded: true });
    const duration = Date.parse(result.lease?.expiresAt ?? '') - Date.parse(result.updatedAt);
    if (result.lease?.epoch !== epoch || !Number.isFinite(duration) || duration <= 0) throw Object.assign(new Error('Invalid lease renewal'), { definite: true });
    deadline = started + duration; granted = duration; unreachableUntil = 0; unreachableReason = null;
    if (deadline <= clock.now()) throw Object.assign(new Error('Lease expired during renewal'), { definite: true });
  };

  const margin = () => Math.min(options.safetyMarginMs ?? renewalSafetyMarginMs, granted / 4);
  const retryMs = options.retryMs ?? 1000, retryMaxMs = options.retryMaxMs ?? 10_000;
  const unreachableRetryMs = options.unreachableRetryMs ?? renewalUnreachableRetryMs;
  const effectiveDeadline = () => Math.max(deadline, unreachableUntil);
  const unanswered = () => Object.assign(new Error('Lease renewal went unanswered past its attempt bound'), { name: 'TimeoutError', unanswered: true });

  await throughRestart(heartbeatAttempt, clock.now() + (options.startupWindowMs ?? controlPlaneRestartWindowMs), { retryMs, retryMaxMs });

  const env = { ...process.env };
  for (const key of [`${legacyPrefix}_PRINCIPALS`, 'MAINWORKS_PRINCIPALS', 'DATABASE_URL', 'GITHUB_PRIVATE_KEY', 'GITHUB_PRIVATE_KEY_FILE', 'GITHUB_WEBHOOK_SECRET']) delete env[key];
  // GY-5069: only the agent the supervisor starts marks its Mainworks calls; the supervisor's own startup calls carry no mark.
  if (options.cliMark) env.MAINWORKS_CLI_MARK = options.cliMark;
  const platform = options.platform ?? process.platform;
  const detached = options.detached ?? platform !== 'win32';
  if (!detached && platform !== 'linux' && !options.containment) throw new Error(`Foreground worker supervision requires durable containment and is not supported on ${platform}`);
  const containment = options.containment ?? (!detached && platform === 'linux' ? systemdContainment(command, args) : undefined);
  const surrender = options.session?.surrender ?? assignmentSurrender(epoch);
  const waitingOn = options.session?.waitingOn ?? assignmentWaiting(epoch);

  return new Promise<number>((resolve, reject) => {
    let child: ReturnType<typeof spawn> | undefined;
    let stopping = false, pending = false, prelaunchInterrupted = false, finished = false, scopeSeen = false, restarting = false;
    const supervisedPids = new Map<number, string>();
    let expiry: unknown, timer: unknown, ending: Promise<void> | undefined;
    // How far the run log has been read for a fatal runtime error (GY-4702).
    let scanned = 0;

    const finish = (error: unknown, code?: number) => {
      if (finished) return;
      finished = true;
      for (const sig of supervisorSignals) process.off(sig, interrupted);
      void Promise.resolve(ending).then(() => { if (error) reject(error); else resolve(code!); });
    };

    const signalGroup = (signal: NodeJS.Signals) => {
      if (!child?.pid) return;
      if (containment) { try { containment.signal(signal); return; } catch { /* fall back to the process group */ } }
      if (detached && platform !== 'win32') { try { process.kill(-child.pid, signal); } catch {} return; }
      if (platform === 'win32') { try { child.kill(signal); } catch {} return; }
      signalTrackedProcesses(child.pid, supervisedPids, process.platform === 'darwin' ? darwinProcesses() : readProcTable(linuxProcessRecord), signal);
    };

    const stop = (code: number) => {
      if (stopping) return;
      stopping = true; clock.clearInterval(timer); clock.clearTimeout(expiry);
      signalGroup('SIGTERM');
      const groupGone = () => { if (!detached || platform === 'win32' || containment || !child?.pid) return false; try { process.kill(-child.pid, 0); return false; } catch { return true; } };
      if (groupGone()) { finish(null, code); return; }
      const poll = clock.setInterval(() => { if (groupGone()) { clock.clearInterval(poll); clock.clearTimeout(kill); finish(null, code); } }, 50);
      const kill = clock.setTimeout(() => { clock.clearInterval(poll); signalGroup('SIGKILL'); finish(null, code); }, options.graceMs ?? 5000);
    };

    const armDeadline = () => {
      clock.clearTimeout(expiry);
      expiry = clock.setTimeout(() => {
        // GY-5083: a lease that ran out after unreachable renewals ends with that cause, not a silent stop.
        if (unreachableReason) void surrenderOrphaned(`the control plane was unreachable (${unreachableReason})`);
        else stop(1);
      }, Math.max(0, effectiveDeadline() - clock.now()));
    };

    const surrenderAssignment = async (cause: string) => {
      if (!surrender) return;
      try { await surrender(cause); }
      catch (error) { console.error(`Mainworks could not release the lease after the worker session ended: ${error instanceof Error ? error.message : String(error)}`); }
    };

    const endAttempt = (cause: string, code: number) => {
      if (!stopping && !ending) ending = surrenderAssignment(cause);
      stop(code);
    };

    const surrenderOrphaned = async (cause: string) => {
      if (stopping || ending) return;
      ending = surrenderAssignment(cause);
      clock.clearInterval(timer);
      console.error(`Mainworks worker supervision is ending the attempt: ${cause}. Releasing the lease and stopping.`);
      await ending;
      stop(1);
    };

    const interrupted = (signal: NodeJS.Signals) => {
      if (!child) { prelaunchInterrupted = true; return; }
      endAttempt(`the supervisor received ${signal}`, 1);
    };

    const orphaned = (): string | null => {
      if (!child?.pid || restarting) return null;
      if (!processAlive(child.pid)) return `the agent process (pid ${child.pid}) has exited`;
      if (containment) {
        let empty: boolean | null = null;
        try { empty = containment.empty(); } catch { empty = null; }
        if (empty === false) scopeSeen = true;
        else if (empty === true && scopeSeen) return 'the worker containment scope holds no process, so the agent has exited';
      }
      return null;
    };

    async function renewWithRetry(): Promise<'renewed' | 'submitted' | 'refused' | 'lapsing' | 'stopped' | { orphaned: string } | { unreachable: string }> {
      for (let attempt = 0; ; attempt++) {
        if (attempt === 0 && effectiveDeadline() <= clock.now()) {
          return unreachableReason ? { unreachable: unreachableReason } : 'lapsing';
        }
        const started = clock.now();
        const attemptBound = options.attemptBoundMs ?? margin();
        const bound = Math.max(1, Math.min(attemptBound, effectiveDeadline() - started));
        let unansweredTimer: unknown;
        const beat = heartbeatAttempt(); beat.catch(() => {});
        try {
          await (Number.isFinite(attemptBound) ? Promise.race([beat, new Promise<never>((_, reject) => { unansweredTimer = clock.setTimeout(() => reject(unanswered()), bound); })]) : beat);
          return 'renewed';
        } catch (error) {
          const reason = errorText(error);
          if (submittedRenewalRefusal(error)) return 'submitted';
          if (definiteRenewalRefusal(error)) { console.error(`Mainworks refused the lease renewal: ${reason}`); return 'refused'; }
          if ((error as { unanswered?: boolean }).unanswered === true) attempts++;
          if (unreachableRenewalFailure(error) && unreachableRetryMs > 0) {
            unreachableReason = reason;
            if (unreachableUntil === 0) {
              unreachableUntil = started + unreachableRetryMs;
              if (!stopping) armDeadline();
            }
          }
          const grace = renewalGraceMs(error);
          if (grace !== null && started + grace > deadline) {
            deadline = started + grace;
            if (!stopping) armDeadline();
            console.error(`Mainworks recorded the failed renewal server-side; the lease is kept for ${Math.round(grace / 1000)}s more while renewal is retried.`);
          }
          const wait = retryWait(attempt, Math.max(deadline - margin(), unreachableUntil) - clock.now(), retryMs, retryMaxMs);
          if (wait <= 0) {
            console.error(`Mainworks lease renewal is still failing (${reason}); retries stop and the worker stops if the lease expires.`);
            return unreachableReason ? { unreachable: unreachableReason } : 'lapsing';
          }
          console.error(`Mainworks lease renewal failed transiently (${reason}); retrying in ${Math.round(wait)} ms with ${Math.round((effectiveDeadline() - clock.now()) / 1000)}s left.`);
          await sleep(wait);
          if (stopping) return 'stopped';
          const cause = orphaned();
          if (cause) return { orphaned: cause };
        } finally { clock.clearTimeout(unansweredTimer); }
      }
    }

    for (const sig of supervisorSignals) process.on(sig, interrupted);
    void (async () => {
      try {
        if (prelaunchInterrupted) { finish(null, 1); return; }
        let fresh = options.log ? freshCommand(options.log) : null, reborrowed = false;
        const launch = (file: string, words: string[]) => {
          const started = file === containment?.command ? [file, ...words] : [...reservedCpuPrefix(), ...(platform === 'linux' ? ['nice', '-n', String(sessionNice)] : []), file, ...words];
          const logStart = scanned = options.log ? fileSize(options.log) : 0, launchedAt = Date.now();
          child = spawn(started[0]!, started.slice(1), { stdio: options.log ? ['inherit', 'pipe', 'pipe'] : 'inherit', detached, env });
          if (options.log) for (const stream of ['stdout', 'stderr'] as const) runLogLines(child[stream]!, stream, options.log);
          child.on('error', error => { console.error(error.message); stop(1); });
          child.on('exit', async (code, signal) => {
            const exited = child!;
            // The run log's last lines land once the pipes close. A failed run is then read for its runtime's own
            // limit notice (GY-5065): three Builders that ended in under a minute on cursor's weekly-limit message
            // were each ended as a process exit and charged a launch failure, though the loop read the notice.
            if (code && options.log && !stopping) {
              restarting = true;
              await new Promise(done => { exited.once('close', done); setTimeout(done, 1000).unref(); });
              restarting = false;
            }
            if (code && fresh && options.log && !stopping && unresumable(stderrSince(options.log, logStart))) {
              const [next, ...rest] = fresh; fresh = null;
              appendRunLogLine(options.log, 'stderr', 'mainworks: the earlier conversation could not be resumed; starting a fresh session with the usual prompt');
              launch(next!, rest);
              return;
            }
            const spent = code && options.log && !stopping && limitNotice(options.log);
            const why = code && options.log && !stopping && !spent ? exitCause(options.log, logStart) : null;
            // GY-5232: a sign-in that expired mid-run (Claude's borrowed OAuth token) is started once more under the same
            // lease; the start borrows the login afresh, with the refresh the lease holder handed back, and the work goes on.
            // One refused within its first seconds is a launch failure that dispatch moves to another account (GY-5072).
            if (why?.signedOut && !reborrowed && Date.now() - launchedAt >= midRunMs) {
              reborrowed = true;
              appendRunLogLine(options.log!, 'stderr', `mainworks: ${why.line}; starting the session again so it borrows the login afresh`);
              launch(file, words);
              return;
            }
            // GY-5232: the ending names what the run printed last as its cause, so the flow's endings split by cause.
            endAttempt(spent ? quotaExhaustedEnding : `the agent process exited (${signal ?? `code ${code}`}) while its lease was live${why ? `: ${why.line}` : ''}`, code ?? 1);
          });
        };
        launch(containment?.command ?? command, containment?.args ?? args);
        if (containment && !detached && platform === 'linux' && child?.pid) {
          captureTrackedRoot(child.pid, supervisedPids, processRecord(child.pid));
        }
        const active = options.log ? sessionActivity(options.log, options.worktree ?? process.cwd(), () => child?.pid) : undefined;
        let activeAt = clock.now();
        timer = clock.setInterval(async () => {
          if (pending || stopping) return;
          pending = true;
          try {
            const cause = orphaned();
            if (cause) { await surrenderOrphaned(cause); return; }
            // GY-4702: a runtime that logged a fatal error and stopped working ends now, not after the idle limit.
            const fatal = options.log && !restarting ? fatalRuntimeError(options.log, scanned) : null;
            if (fatal) {
              scanned = fatal.end;
              if (fatal.line) {
                appendRunLogLine(options.log!, 'stderr', `mainworks: the runtime reported a fatal error: ${fatal.line}; ending the session`);
                await surrenderOrphaned(`the runtime reported a fatal error: ${fatal.line}`);
                return;
              }
            }
            if (active) {
              if (active()) activeAt = clock.now();
              else if (clock.now() - activeAt >= sessionIdleMs) {
                // GY-5029: a session silent only because it waits on its host verification is not stalled; it goes on.
                const waiting = await waitingOn?.().catch(() => null);
                if (!waiting) { await surrenderOrphaned(`the session wrote no output, used no CPU and changed no file for ${Math.round(sessionIdleMs / 60_000)} minutes`); return; }
                activeAt = clock.now();
                appendRunLogLine(options.log!, 'stderr', `mainworks: quiet for ${Math.round(sessionIdleMs / 60_000)} minutes while waiting on ${waiting}; the session goes on`);
              }
            }
            const renewal = await renewWithRetry();
            if (typeof renewal === 'object' && 'orphaned' in renewal) await surrenderOrphaned(renewal.orphaned);
            else if (typeof renewal === 'object' && 'unreachable' in renewal) await surrenderOrphaned(`the control plane was unreachable (${renewal.unreachable})`);
            else if (renewal === 'renewed') { if (!stopping) armDeadline(); }
            else if (renewal === 'submitted') stop(0);
            else if (renewal === 'refused') throw new Error('refused');
          } catch { console.error('Mainworks lease cannot be renewed. Stopping worker.'); stop(1); }
          finally { pending = false; }
        }, options.intervalMs ?? Math.min(25_000, granted / 3));
        armDeadline();
      } catch (error) { finish(error); }
    })();
  });
}

/** GY-5232: how long a run works before a sign-in failure counts as mid-run rather than at launch. */
const midRunMs = 10_000;
const resumeFailure = /thread\/resume failed|no rollout found for thread id|no conversation found/i;
const unresumable = (output: string) => resumeFailure.test(output);
/**
 * GY-5065: whether a failed run's log ends with its runtime's own provider limit notice, judged as the loop
 * judges a stopped session — the last of what the runtime printed, against its runtime's notices, and the
 * message of a JSON error event (OpenCode's provider.quota line is longer than a banner, GY-5124) — so
 * the attempt ends as the provider's doing (the loop holds the account and keeps the notice), never as the agent's exit.
 * An unreadable log reads as no notice: it never holds back the release.
 */
function limitNotice(log: string): boolean {
  try {
    const end = fileSize(log), from = Math.max(0, end - 16_384);
    const printed = end > from ? logSince(log, from).split('\n').flatMap(line => {
      try { const entry = JSON.parse(line); return typeof entry.text === 'string' ? [String(entry.text)] : []; } catch { return []; }
    }).join('\n').slice(-4000) : '';
    return !!printed && !!detectHeadlessExhaustion(printed, setting('HERDR_AGENT_KIND') ?? null, Date.now(), false);
  } catch { return false; }
}
/**
 * GY-5232: why a failed run stopped, from its stderr and the runtime's own error events after byte FROM: the login
 * home's refusal, the runtime's sign-in failure (Claude reports it as an error result), or else its last error line.
 */
function exitCause(log: string, from: number): { line: string; signedOut: boolean } | null {
  try {
    const lines = logSince(log, Math.max(from, fileSize(log) - 16_384)).split('\n').flatMap(row => {
      let entry: any, event: any = null;
      try { entry = JSON.parse(row); } catch { return []; }
      const text = String(entry?.text ?? '');
      try { event = JSON.parse(text); } catch { return entry?.stream === 'stderr' ? [text.trim()] : []; }
      if (event?.is_error && typeof event.result === 'string') return [event.result.trim()];
      const error = event?.type === 'error' ? event.error?.data?.message ?? event.error?.message ?? event.message : null;
      return typeof error === 'string' ? [error.trim()] : [];
    }).filter(Boolean).slice(-40);
    const named = (line: string, signedOut: boolean) => ({ line: maskSecrets(line).slice(0, 300), signedOut });
    const login = lines.findLast(line => isLoginUnavailableMessage(line));
    if (login) return named(login, false);
    const signedOut = lines.findLast(line => detectLoggedOut(line));
    if (signedOut) return named(signedOut, true);
    const error = lines.findLast(line => /\b(?:error|failed|refused|denied|cannot|could not|invalid|not found|required)\b/i.test(line) && !/^at\s/.test(line));
    return error ? named(error, false) : null;
  } catch { return null; }
}
/** The first fatal runtime error the run log's stderr reports after byte FROM, and where the log ends. */
function fatalRuntimeError(log: string, from: number): { line: string | null; end: number } {
  const end = fileSize(log);
  const line = end > from ? stderrSince(log, from).split('\n').find(text => resumeFailure.test(text)) : undefined;
  return { line: line?.trim().slice(0, 500) ?? null, end };
}
function freshCommand(log: string): string[] | null {
  try { const words = JSON.parse(readFileSync(join(dirname(log), 'fresh.json'), 'utf8')); return Array.isArray(words) && words.length && words.every(word => typeof word === 'string') ? words : null; }
  catch { return null; }
}
const logSince = (log: string, from: number) => {
  const fd = openSync(log, 'r');
  try { const buffer = Buffer.alloc(Math.max(0, fstatSync(fd).size - from)); return buffer.subarray(0, readSync(fd, buffer, 0, buffer.length, from)).toString('utf8'); }
  finally { closeSync(fd); }
};
const stderrSince = (log: string, from: number) => logSince(log, from).split('\n').flatMap(line => {
  try { const entry = JSON.parse(line); return entry.stream === 'stderr' ? [String(entry.text)] : []; } catch { return []; }
}).join('\n');
const appendRunLogLine = (file: string, stream: 'stdout' | 'stderr', text: string) => { try { appendFileSync(file, `${JSON.stringify({ at: new Date().toISOString(), stream, text: maskSecrets(text) })}\n`, { mode: 0o600 }); } catch { /* a full disk never stops the agent */ } };

/** Appends each line STREAM prints to FILE as `{at, stream, text}`, credentials masked. */
export function runLogLines(output: Readable, stream: 'stdout' | 'stderr', file: string) {
  let pending = '';
  const write = (text: string) => appendRunLogLine(file, stream, text);
  output.setEncoding('utf8');
  output.on('data', (chunk: string) => { const lines = (pending + chunk).split('\n'); pending = lines.pop()!; lines.forEach(write); });
  output.on('end', () => { if (pending) write(pending); });
}

/** The assignment named on a supervisor's `watch KEY EPOCH -- command` argv. */
export function watchAssignment(argv: string[]): { key: string; epoch: string } | null {
  const index = argv.indexOf('watch');
  if (index < 0) return null;
  const [key, epoch, separator] = argv.slice(index + 1, index + 4);
  return /^[A-Za-z][A-Za-z0-9]*-\d+$/.test(key ?? '') && /^\d+$/.test(epoch ?? '') && separator === '--' ? { key, epoch } : null;
}
