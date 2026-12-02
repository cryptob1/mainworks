import { z } from 'zod';
import { deliveryModes, deploymentAdapters } from '../model/delivery-policy.js';
import { projectDeliveryShape } from './project-applications.js';
import { applicationProblems } from '../model/project-applications.js';
/** One classified check: its name, the command that runs it when one is known, and why it sits where it does. */
export const gateCheckSchema = z.object({
  check: z.string().trim().min(1).max(100),
  command: z.string().max(500).nullable(),
  source: z.enum(['script', 'workflow', 'framework']),
  paths: z.array(z.string().min(1)).optional(),
  selection: z.object({
    command: z.string().min(1),
    pattern: z.string().min(1),
    durations: z.string().min(1).optional(),
  }).strict().optional(),
  /** GY-3209: Compose services the trial starts beside the check, one project, reached at GRAPHYARD_SERVICE_<SERVICE>_HOST and _PORT. */
  services: z.array(z.object({
    file: z.string().trim().min(1).max(300),
    service: z.string().trim().min(1).max(100),
    port: z.number().int().min(1).max(65535),
  }).strict()).min(1).max(8).refine(services => new Set(services.map(entry => entry.file)).size === 1, 'every service of a check comes from one Compose file').optional(),
  reason: z.string().max(300),
}).strict();

export const mergeGateSchema = z.object({
  /** Required on every pull request: build, typecheck, lint and fast unit checks only. */
  preMerge: z.array(gateCheckSchema).max(20),
  /** Run once per release candidate against its pinned SHA, never as a pull-request requirement. */
  perCandidate: z.array(gateCheckSchema).max(20),
}).strict();

const branchName = z.string().trim().min(1).max(200).regex(/^[A-Za-z0-9._\/-]+$/, 'a branch name');
/**
 * Pull-request delivery: each verified change becomes a pull request against `target`, the same
 * change goes onto the staging branch, and once its deploy is done the e2e run decides: green is
 * commented on the PR (a person merges it), red files a rework item for the builder, which updates
 * the same PR and staging and runs again, up to `maxRounds` (pull-request-delivery.ts).
 */
export const pullRequestDeliverySchema = z.object({
  /** The branch each PR targets: main or master. */
  target: branchName.default('main'),
  staging: z.object({
    branch: branchName,
    url: z.string().url(),
    /** The GitHub Actions workflow file that deploys the staging branch; its run for the pushed commit is awaited. */
    workflow: z.string().trim().min(1).max(200).nullable().default(null),
    /** Without a workflow, how long a deploy takes. */
    waitSeconds: z.number().int().min(0).max(3600).default(180),
  }).strict(),
  /** The e2e command, run from the staging tip with BASE_URL set to the staging URL; null runs the repository's `uat` cases. */
  e2e: z.string().trim().min(1).max(1000).nullable().default(null),
  maxRounds: z.number().int().min(1).max(10).default(3),
}).strict();

export const deliveryFlows = ['merge', 'pull-request'] as const;
export type DeliveryFlow = (typeof deliveryFlows)[number];
/** The flow a committed delivery block ships by: its `flow`, else `pull-request` where it has PR settings, else `merge`. */
export const deliveryFlow = (delivery: { flow?: DeliveryFlow; pullRequests?: unknown } | null | undefined): DeliveryFlow =>
  delivery?.flow ?? (delivery?.pullRequests ? 'pull-request' : 'merge');

const cron = z.string().trim().regex(/^\S+(?: \S+){4}$/, 'candidateSchedule is a five-field cron expression, or null for on-demand candidates only');

export const deliveryPolicySchema = z.object({
  mode: z.enum(deliveryModes),
  mergeGate: mergeGateSchema,
  /** When the candidate workflow cuts main's tip; null cuts on demand (workflow_dispatch) only. */
  candidateSchedule: cron.nullable(),
  // The retired Railway adapter (GY-3204): Railway deploys from git on its own, so a committed
  // `adapter: "railway"` reads as the command adapter and a committed `project` is ignored.
  deploy: z.preprocess(deploy => {
    if (!deploy || typeof deploy !== 'object') return deploy;
    const { project: _, ...rest } = deploy as Record<string, unknown>;
    return rest.adapter === 'railway' ? { ...rest, adapter: 'command' } : rest;
  }, z.object({
    adapter: z.enum(deploymentAdapters),
    /** Command adapter only: the command that deploys $GRAPHYARD_CANDIDATE_SHA to UAT, and to production. Never guessed. */
    uat: z.string().trim().min(1).max(1000).nullable().default(null),
    production: z.string().trim().min(1).max(1000).nullable().default(null),
  }).strict()),
  /**
   * How a verified change ships. `merge` (the default, Mainworks' original flow): straight onto the
   * base branch. `pull-request`: a PR to the target, the change on staging, the staging e2e run, and
   * red reworked on the same PR (the `pullRequests` settings). A file with `pullRequests` and no
   * `flow` reads as `pull-request`, as before the flag existed.
   */
  flow: z.enum(deliveryFlows).optional(),
  pullRequests: pullRequestDeliverySchema.optional(),
  ...projectDeliveryShape,
}).strict().superRefine((policy, context) => {
  if (policy.flow === 'pull-request' && !policy.pullRequests) context.addIssue({ code: 'custom', path: ['pullRequests'], message: 'flow "pull-request" needs delivery.pullRequests: the staging branch and URL at least' });
  for (const message of applicationProblems(policy)) context.addIssue({ code: 'custom', path: ['cases'], message });
});
