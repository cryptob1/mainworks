import { useEffect, useState } from 'react';
import type { Work } from '../../src/model';
import type { TrialTimings } from '../../src/model/task-evidence';
import { plainDuration } from '../../src/pipeline-speed';
import { formatAge } from '../../src/model/duration';
import { taskFlow, type DeployRecord, type FlowState } from '../task-flow';
import { LiveTimer } from './away-summary';
import { activityLabel } from '../item-page';

/**
 * GY-3599: the evidence the Task page shows beside the item itself — where its time went, stage by
 * stage, its merge trial's checks and failing output, and its changed files with each file's diff.
 */
export interface TaskTimings { releasedAt: string | null; /** The install's checkout a submitted head lives in. */ checkout: string; trial: TrialTimings | null }
export interface ChangedFile { path: string; additions: number; deletions: number }
type Api = (path: string) => Promise<any>;

/** One read of an item's evidence path, again whenever the item changes; null until it answers or when it cannot. */
export function useEvidence<T>(api: Api, path: string | null, key: unknown): T | null {
  const [value, setValue] = useState<T | null>(null);
  useEffect(() => { let live = true; if (path) api(path).then(next => { if (live) setValue(next); }, () => { if (live) setValue(null); }); return () => { live = false; }; }, [path, key]);
  return value;
}

/** "20 s", "14 min", "1 h 5 min". */
const shortDuration = (ms: number) => ms < 60_000 ? `${Math.round(ms / 1000)} s` : plainDuration(ms / 60_000);

const flowMarks: Record<FlowState, string> = { done: '✓', running: '●', failed: '✗', waiting: '○', skipped: '–', unknown: '?' };
const flowWords: Record<FlowState, string> = { done: 'done', running: 'running', failed: 'failed', waiting: 'not reached yet', skipped: 'not part of this delivery', unknown: 'no record here' };
/**
 * The task's flow (web/task-flow.ts): each step of the pipeline it runs, joined by arrows, with its
 * state and this task's time in it — a live clock on the running one — the total beside the median,
 * the trial's counts and slowest file under Checks, and the rework loop back to the Builder, marked
 * when it was taken.
 */
export function PipelineRow({ item, timings, deploys, median, now }: { item: Work; timings: TaskTimings | null; deploys?: DeployRecord | null; median: number | null; now: number }) {
  const { steps, totalMs, merged, rework } = taskFlow(item, timings, deploys, now), head = item.candidate?.sha, trial = head && timings?.trial?.head === head ? timings.trial : null;
  const counts = [...(trial?.groups ?? []).map(group => `${group.name} ${group.passed}/${group.total}`), ...(trial?.slowest ? [`slowest: ${trial.slowest.file} ${shortDuration(trial.slowest.durationMs)}`] : [])];
  return <section className="task-pipeline" aria-label="Flow">
    {totalMs !== null && <p className="muted" data-pipeline-total>This task {plainDuration(totalMs / 60_000)}{merged ? '' : ' so far'}{median === null ? '' : ` · median ${plainDuration(median)}`}</p>}
    <ol>{steps.map(step => <li key={step.id} className={`stage-${step.state}`} data-stage={step.id} data-state={step.state} title={`${step.label}: ${flowWords[step.state]}`}>
      <strong><span aria-hidden="true">{flowMarks[step.state]}</span> {step.label}</strong>
      {step.since !== null ? <LiveTimer since={step.since} now={now}/> : step.ms !== null ? <span className="stage-time">{plainDuration(step.ms / 60_000)}</span>
        : step.state !== 'done' && <span className="stage-time">{flowWords[step.state]}</span>}
      {step.id === 'checks' && trial && counts.length > 0 && <span className="stage-note">{trial.soFar ? 'So far: ' : ''}{counts.join(' · ')}</span>}
    </li>)}</ol>
    <p className={`flow-rework${rework.taken ? ' taken' : ''}`} data-rework={rework.taken ? 'taken' : 'not-taken'}><span className="flow-loop" aria-hidden="true"/>
      <span>↺ {rework.label}{rework.rounds > 0 ? ` · taken ${rework.rounds} ${rework.rounds === 1 ? 'time' : 'times'}` : rework.taken ? ' · taken now' : ''}</span></p>
  </section>;
}

const marks = { passed: '✓', failed: '×', running: '●' } as const;
/** The merge trial's checks, each with its result and time, and the output of the one that failed, or of a running trial so far. */
export function Checks({ trial, output }: { trial: TrialTimings | null; output: string | null }) {
  return <section className="task-checks" aria-label="Checks">
    {trial?.steps.length ? <ul>{trial.steps.map((step, index) => <li key={index} className={`check-${step.result}`} data-check={step.step}>
      <span aria-hidden="true">{marks[step.result]}</span><span className="check-name">{step.step.replace(/^e2e:/, 'E2E case ')}</span><span className="check-result">{step.result}</span><span className="check-time">{shortDuration(step.durationMs)}</span></li>)}</ul>
      : <p className="muted">No test merge has run on this change yet.</p>}
    {output && <pre className="run-log" aria-label="Test output">{output}</pre>}
    {!output && trial?.steps.at(-1)?.result === 'running' && <p className="muted">No test output yet: it shows as each group of tests ends.</p>}
  </section>;
}

/** The changed files with their line counts; a file's diff is read and shown when it is opened. */
export function ChangedFiles({ item, files, api }: { item: Pick<Work, 'id'>; files: ChangedFile[] | null; api: Api }) {
  const [open, setOpen] = useState<Record<string, string | null>>({});
  const toggle = (path: string) => {
    if (path in open) return setOpen(({ [path]: _closed, ...rest }) => rest);
    setOpen(shown => ({ ...shown, [path]: null }));
    void api(`work/${encodeURIComponent(item.id)}/diff?path=${encodeURIComponent(path)}`).then(body => String(body.diff ?? ''), (error: Error) => error.message)
      .then(diff => setOpen(shown => path in shown ? { ...shown, [path]: diff || 'No text diff: a binary file, or only its mode changed.' } : shown));
  };
  return <section className="task-diff" aria-label="Changed files">
    {!files?.length ? files && <p className="muted">No change submitted yet.</p>
      : files.map(file => <div key={file.path} data-file={file.path}>
        <button type="button" className="diff-file" aria-expanded={file.path in open} onClick={() => toggle(file.path)}><span className="diff-path">{file.path}</span><span className="diff-add">+{file.additions}</span><span className="diff-del">−{file.deletions}</span></button>
        {file.path in open && <pre className="run-log diff-text">{open[file.path] === null ? 'Reading the diff…' : open[file.path]!.split('\n').map((line, index) => <span key={index} className={line.startsWith('+') ? 'diff-add' : line.startsWith('-') ? 'diff-del' : line.startsWith('@@') ? 'muted' : undefined}>{line}{'\n'}</span>)}</pre>}
      </div>)}
  </section>;
}

/** The commands the Lead decides a task with (src/engine/commands), as the ledger records them. */
const decisions = new Set(['create', 'ready', 'hold', 'unblock', 'rework', 'requirements', 'priority', 'message', 'resolve', 'window', 'rereview', 'work.closed']);
type Event = { seq: number | string; kind: string; actor: string; created_at: string; payload?: { details?: { reason?: string; text?: string } } };
/** The Lead's decisions on this task, newest first: what it decided, why in its own words, and when. */
export function LeadDecisions({ events, now }: { events: Event[]; now: number }) {
  const made = events.filter(event => /master/.test(event.actor) && decisions.has(event.kind));
  if (!made.length) return <p className="muted">The Lead has made no decision on this task yet.</p>;
  return <ul className="lead-decisions">{made.map(event => { const said = event.payload?.details?.reason ?? event.payload?.details?.text;
    return <li key={event.seq} data-decision={event.kind}><strong>{activityLabel(event.kind)}</strong>{said ? <span>{said}</span> : null}<small className="muted">{formatAge(event.created_at, now)} ago</small></li>; })}</ul>;
}
