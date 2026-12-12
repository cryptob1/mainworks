// Request/reply transport to the equipped host loop. Restarting the HTTP server
// drops its outstanding requests; workers retry, never reuse an unrecorded result.
import { randomUUID } from 'node:crypto';
import { z } from 'zod';
import { demand, type Principal, type Work } from '../model.js';
import { Refusal } from '../model/refusal.js';
import type { Services } from './routes.js';
import type { WorkerVerificationResult } from '../cli/worker-verification.js';
import { workerVerificationTimeoutMs, type WorkerVerificationInput } from '../merge-writer/worker-verification.js';
import type { BuilderTrialResult, WorkerCheckResult } from '../merge-writer/worker-check.js';

export interface WorkerVerificationJob {
  id: string; host: string; branch: string; work: Work; input: WorkerVerificationInput; baseBranch: string;
}
interface Pending {
  job: WorkerVerificationJob; executor?: string; runHost?: string; requestedAt: number;
  /** GY-5794: settles when a machine starts the run; the time limit counts from then, never from the queue. */
  started: Promise<void>; start: () => void;
  /** The host's launcher lines so far (GY-3332): what the waiting worker's `verify` prints. */
  lines: string[];
  /** GY-3525: what every caller asking for this same verification awaits. */
  identity: string; result: Promise<WorkerVerificationResult | WorkerCheckResult | BuilderTrialResult>;
  resolve: (result: WorkerVerificationResult | WorkerCheckResult | BuilderTrialResult) => void; reject: (error: Error) => void;
}
const queues = new WeakMap<Services, Map<string, Pending>>();
function queue(services: Services) {
  let pending = queues.get(services);
  if (!pending) { pending = new Map(); queues.set(services, pending); }
  return pending;
}
/** How long a request waits for its verification once a machine starts it; a field so a test can shorten it. */
export const verificationQueue = { waitMs: workerVerificationTimeoutMs };
/** GY-3525: a repeated request for the same work, lease epoch, head and inputs joins the pending one; changed inputs run their own.
 * A caller whose time runs out leaves the running verification in place for its repeat to join. */
const canonical = (value: unknown): unknown => Array.isArray(value) ? value.map(canonical)
  : value && typeof value === 'object' ? Object.fromEntries(Object.keys(value as object).sort().map(key => [key, canonical((value as Record<string, unknown>)[key])])) : value;
const identityOf = (job: Omit<WorkerVerificationJob, 'id'>) => JSON.stringify(canonical(
  [job.work.id, job.work.criteria, job.host, job.branch, job.baseBranch, { ...job.input, preserves: job.input.preserves?.length ? job.input.preserves : undefined }]));
export async function dispatchWorkerVerification<Result extends WorkerVerificationResult | WorkerCheckResult | BuilderTrialResult = WorkerVerificationResult>(services: Services, job: Omit<WorkerVerificationJob, 'id'>): Promise<Result> {
  const pending = queue(services);
  // GY-5835: a request for a newer head under the same item and lease epoch supersedes any older head still queued or running.
  for (const [id, candidate] of pending) {
    if (candidate.job.work.id === job.work.id && candidate.job.input.epoch === job.input.epoch && candidate.job.input.head !== job.input.head) {
      pending.delete(id);
      candidate.reject(new Refusal(`Verification superseded by ${job.input.head}`, 409));
    }
  }
  const identity = identityOf(job);
  let entry = [...pending.values()].find(candidate => candidate.identity === identity);
  if (!entry) {
    const id = randomUUID();
    let resolve!: Pending['resolve'], reject!: Pending['reject'], start!: () => void;
    const started = new Promise<void>(yes => { start = yes; });
    const result = new Promise<WorkerVerificationResult | WorkerCheckResult | BuilderTrialResult>((yes, no) => { resolve = yes; reject = no; });
    result.catch(() => undefined); // Every caller may have given up before it settles.
    entry = { job: { ...job, id }, requestedAt: Date.now(), lines: [], identity, result, resolve, reject, started, start };
    pending.set(id, entry);
  }
  const joined = entry;
  let timer: NodeJS.Timeout | undefined, done = false;
  const timeout = new Promise<never>((_, reject) => void joined.started.then(() => {
    if (!done) timer = setTimeout(() => reject(new Refusal('Host worker verification timed out', 504)), verificationQueue.waitMs);
  }));
  try { return await Promise.race([joined.result, timeout]) as Result; } finally { done = true; clearTimeout(timer!); }
}
/** A new loop rejects only its predecessor's assigned requests; queued work stays queued. */
export function restartWorkerVerifications(services: Services, actor: Principal, body: unknown) {
  demand(actor.role === 'coordinator', 'Only the host coordinator restarts worker verification', 403);
  const { host } = z.object({ host: z.string().min(1) }).strict().parse(body);
  let interrupted = 0;
  for (const [id, pending] of queue(services)) {
    if (pending.job.host !== host || pending.executor !== actor.id) continue;
    queue(services).delete(id);
    pending.reject(new Refusal(`Verification interrupted by coordinator restart; retry verify for ${pending.job.work.key} with the same head ${pending.job.input.head} and lease epoch ${pending.job.input.epoch}`, 409));
    interrupted++;
  }
  return { interrupted };
}

/** Explicit diagnostic fields only: never expose the job's work document or credentials. */
export function pendingWorkerVerifications(services: Services, actor: Principal, visible: { id: string }[], now = Date.now()) {
  if (!['coordinator', 'operator-agent', 'admin'].includes(actor.role)) return [];
  const ids = new Set(visible.map(work => work.id));
  return [...queue(services).values()].filter(pending => ids.has(pending.job.work.id)).map(pending => ({
    key: pending.job.work.key, head: pending.job.input.head, epoch: pending.job.input.epoch,
    host: pending.runHost ?? pending.job.host, executor: pending.executor ?? null,
    requestedAt: new Date(pending.requestedAt).toISOString(), ageSeconds: Math.max(0, (now - pending.requestedAt) / 1000),
    state: pending.executor ? 'running' : 'queued', progress: [...pending.lines],
  }));
}
export function takeWorkerVerifications(services: Services, actor: Principal, body: unknown) {
  demand(actor.role === 'coordinator', 'Only the host coordinator runs worker verification', 403);
  const { host } = z.object({ host: z.string().min(1) }).strict().parse(body);
  const jobs: WorkerVerificationJob[] = [];
  for (const pending of queue(services).values()) {
    if (pending.job.host !== host || pending.executor) continue;
    pending.executor = actor.id;
    // GY-5794: a Builder trial check starts when its build machine does (its host report); every other run starts here.
    if (pending.job.input.mode !== 'trial') pending.start();
    jobs.push(pending.job);
  }
  return jobs;
}
export function finishWorkerVerification(services: Services, actor: Principal, body: unknown) {
  demand(actor.role === 'coordinator', 'Only the host coordinator returns worker verification', 403);
  const input = z.object({ id: z.string().uuid(), result: z.custom<WorkerVerificationResult | WorkerCheckResult | BuilderTrialResult>().optional(), error: z.string().optional() }).strict().parse(body);
  const pending = queue(services).get(input.id);
  demand(pending && pending.executor === actor.id, 'No verification assigned to this coordinator', 409);
  demand(!!input.result !== !!input.error, 'Return a result or a runner error', 400);
  queue(services).delete(input.id);
  // The runner's own words (a refusal, a failing rerun) reach the worker, never a bare 500.
  if (input.error) pending!.reject(new Refusal(input.error, 422));
  else pending!.resolve(input.result!);
  return { accepted: true };
}
/** GY-3332 / GY-5187: one launcher line or execution host update from the coordinator running a verification. */
export function progressWorkerVerification(services: Services, actor: Principal, body: unknown) {
  demand(actor.role === 'coordinator', 'Only the host coordinator reports worker verification', 403);
  const input = z.object({ id: z.string().uuid(), line: z.string().max(2000).optional(), host: z.string().min(1).max(200).optional() }).strict()
    .refine(value => value.line !== undefined || value.host !== undefined, 'Report a progress line or host').parse(body);
  const pending = queue(services).get(input.id);
  demand(pending && pending.executor === actor.id, 'No verification assigned to this coordinator', 409);
  if (input.line !== undefined && pending!.lines.length < 100) pending!.lines.push(input.line);
  if (input.host !== undefined) { pending!.runHost = input.host; pending!.start(); }
  return { accepted: true };
}
/** The verifications pending for work item `id`, oldest first: their launcher lines, and (GY-5029) what each session waits on. */
export function workerVerificationLines(services: Services, actor: Principal, id: string) {
  demand(actor.role === 'worker', 'Only an implementation worker reads its verification progress', 403);
  const pending = [...queue(services).values()].filter(entry => entry.job.work.id === id || entry.job.work.key === id);
  return {
    lines: pending.flatMap(entry => entry.lines),
    waiting: pending.map(({ job: { input }, executor }) => ({ epoch: input.epoch, mode: input.mode, ...(input.check ? { check: input.check } : {}), state: executor ? 'running' : 'queued' })),
  };
}
