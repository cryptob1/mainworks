import type { Work } from '../src/model';
import type { TrialTimings } from '../src/model/task-evidence';
import { trialFailedGround } from '../src/model/rework-ground';
import { changesRequested } from '../src/model/pr-steps';

/**
 * The task's flow: the fixed pipeline every task runs — Builder, Review, Checks (the merge trial),
 * then, under pull-request delivery, its PR, Staging and the staging e2e run — and Done, with the
 * rework loop back to the Builder. Every state is read from what the item and the latest deploy
 * record already carry; a step nothing records is not reached yet, or has no record here.
 */
export type FlowState = 'done' | 'running' | 'failed' | 'waiting' | 'skipped' | 'unknown';
export type FlowStepId = 'builder' | 'review' | 'checks' | 'pr' | 'staging' | 'e2e' | 'done';
export interface FlowStep { id: FlowStepId; label: string; state: FlowState; /** Time spent in the step, when both ends are known. */ ms: number | null; /** When a running step began (epoch ms): its live clock. */ since: number | null }
export interface Flow { steps: FlowStep[]; /** Release to merge, or so far. */ totalMs: number | null; merged: boolean; rework: { label: string; rounds: number; taken: boolean } }
/** The task's timings as the evidence route answers them. */
export interface FlowTimings { releasedAt: string | null; trial: TrialTimings | null }
/** The latest verified commit's deploy record (status `deploys`): the run logs, its one problem and the changes it carries. */
export interface DeployRecord { items?: string[]; runs: { tail: string[] }[]; problem: string | null }

const time = (value: string | null | undefined) => { const at = Date.parse(value ?? ''); return Number.isFinite(at) ? at : null; };
/** A staging e2e rework item names the change it fixes: "Fix staging e2e for GY-12 (round 1): …". */
const feature = (item: Work) => /^Fix staging e2e for (GY-\d+)/.exec(item.title)?.[1] ?? item.key;

const logLines = (deploys: DeployRecord) => [...deploys.runs.flatMap(run => run.tail), deploys.problem ?? ''];
/** Whether this install delivers by pull request, as its latest deploy record shows. */
const byPullRequest = (deploys: DeployRecord | null | undefined) => !!deploys
  && logLines(deploys).some(line => /: pull request (opened|updated)|: on \S+ at [0-9a-f]+|Staging e2e|Nothing new to deliver|reworks GY-\d+, which has no pull request/.test(line));
/** PR, Staging and e2e as the deploy record shows them under pull-request delivery; null when nothing records them for this task. */
function delivery(item: Work, deploys: DeployRecord | null | undefined): { pr: FlowState; staging: FlowState; e2e: FlowState; reworked: boolean } | null {
  if (!deploys || !byPullRequest(deploys)) return null;
  const lines = logLines(deploys), key = feature(item);
  const mine = (pattern: RegExp) => lines.some(line => line.startsWith(`${key}: `) && pattern.test(line));
  if (!deploys.items?.includes(item.key) && !mine(/./)) return null;
  const problem = deploys.problem ?? '';
  const conflict = problem.startsWith(`${item.key} does not apply cleanly`);
  const pr: FlowState = mine(/pull request (opened|updated)|: on /) ? 'done' : conflict && !problem.includes('its pull request is open') ? 'failed' : 'waiting';
  const staging: FlowState = mine(/: on /) ? 'done' : pr === 'done' && (conflict || /^The staging deploy .* failed|^No \S+ run started/.test(problem)) ? 'failed' : 'waiting';
  const e2e: FlowState = staging !== 'done' ? 'waiting' : lines.some(line => line.startsWith('Staging e2e passed')) ? 'done'
    : lines.some(line => /^Staging e2e (failed|could not run)/.test(line)) ? 'failed' : 'waiting';
  return { pr, staging, e2e, reworked: e2e === 'failed' && problem.includes(`${key}: staging e2e failed; rework`) };
}

export function taskFlow(item: Work, timings: FlowTimings | null, deploys: DeployRecord | null | undefined, now: number): Flow {
  const head = item.candidate?.sha, trial = head && timings?.trial?.head === head ? timings.trial : null;
  const merged = time(item.delivery?.mergedAt ?? item.observation?.mergedAt);
  // Sent back, the task is the Builder's again: nothing after its hand-in counts until it hands in anew.
  const submitted = item.submission && !item.reworkRequested ? time(item.pipeline?.resubmittedAt ?? item.pipeline?.submittedAt) : null;
  const approved = submitted === null ? null : !item.policy.review ? submitted : time(item.observation?.reviews?.findLast(review => review.sha === head && review.state === 'APPROVED')?.submittedAt);
  const trialFailed = submitted !== null && (!!trialFailedGround(item) || !!trial?.steps.some(step => step.result === 'failed'));
  const released = time(timings?.releasedAt) ?? time(item.pipeline?.attempts[0]?.claimedAt);
  // Each pre-merge step's start and end: Builder from release to hand-in, Review to approval, Checks to the merge.
  const marks = [released, submitted, approved, merged];
  const current = merged !== null ? 3 : marks.findLastIndex(mark => mark !== null);
  const pre = (['builder', 'review', 'checks'] as const).map((id, index): FlowStep => {
    const from = marks[index], to = marks[index + 1] ?? null, open = index === current;
    const failed = open && (id === 'review' ? changesRequested(item) : id === 'checks' && trialFailed);
    const running = open && !failed && (id !== 'builder' || !!item.lease);
    const ms = id === 'checks' && trial && (trialFailed || to !== null) ? trial.durationMs : from !== null && to !== null ? to - from : null;
    return { id, label: id === 'builder' ? 'Builder' : id === 'review' ? 'Review' : 'Checks', state: index < current ? 'done' : failed ? 'failed' : running ? 'running' : 'waiting',
      ms: ms === null ? null : Math.max(0, ms), since: running ? from : null };
  });
  // Review is not part of a task whose policy asks for none.
  if (!item.policy.review) pre[1] = { ...pre[1]!, state: 'skipped', ms: null };
  const shipped = delivery(item, deploys);
  // Pull request, Staging and Staging tests are steps only where the project delivers by pull request.
  const viaPr = byPullRequest(deploys);
  const post: FlowStep[] = !viaPr ? [] : ([['pr', 'Pull request'], ['staging', 'Staging'], ['e2e', 'Staging tests']] as const)
    .map(([id, label]) => ({ id, label, state: merged === null ? 'waiting' : shipped?.[id] ?? 'unknown', ms: null, since: null }));
  // Done is the merge to the base, and under pull-request delivery the staging e2e passing too, where it is recorded.
  const lastDone = merged !== null && (!shipped || shipped.e2e === 'done');
  const done: FlowStep = { id: 'done', label: 'Done', state: lastDone ? 'done' : 'waiting', ms: null, since: null };
  const rounds = item.pipeline?.reworkRounds ?? 0;
  const triggers = ['changes requested', 'checks failed', ...(viaPr ? ['staging tests failed'] : [])];
  return {
    steps: [...pre, ...post, done], merged: merged !== null,
    totalMs: released === null ? null : Math.max(0, (merged ?? now) - released),
    rework: { label: `${triggers.join(' · ')} → back to Builder`, rounds, taken: rounds > 0 || item.reworkRequested || !!shipped?.reworked },
  };
}
