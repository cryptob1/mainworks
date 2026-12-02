import { useState } from 'react';
import type { Work } from '../../src/model';
import { stageLabel } from '../../src/model/plain-stage';
import { EmptyState, PageHeader, PageSection } from '../components/page-layout';
import { parsePlan, planGoals, planSteps, stageTask, type Plan } from '../plan';
import type { Dashboard } from './dashboard';

const example = `# Ops Assistant

## Stage 0: Foundations
**Why:** Every later stage reads through this layer.
**Simplest approach:** Reuse the existing database helpers.
**Done when:**
- Read-only pool wraps every query in BEGIN READ ONLY

## Stage 1: Explainer
**Why:** The owner sees what blocks each order.
**Simplest approach:** One endpoint over the read-only pool.
**Done when:**
- The blockers endpoint lists every blocker`;

/** What a pasted plan files: one numbered task per stage, what each runs after, and every problem in one line. */
export function PlanPreview({ plan }: { plan: Plan }) {
  return <div data-plan-preview>
    <h3>{plan.goal || 'No goal yet'}</h3>
    <ol className="plan-chain">
      {plan.stages.map((stage, index) => <li key={index} data-preview-stage>
        <span className="plan-step-number" aria-hidden>{index + 1}</span>
        <span className="plan-step-body"><strong>{stage.title}</strong>
          <span className="muted"> · {stage.after.length ? `after ${stage.after.map(i => i + 1).join(', ')}` : 'starts at once'} · {stage.done.length} {stage.done.length === 1 ? 'check' : 'checks'}</span>
        </span>
      </li>)}
    </ol>
    {plan.problems.map(problem => <p key={problem} role="alert" className="amber">{problem}</p>)}
  </div>;
}

/** One plan's tasks in landing order: what each is doing, and what it still waits on. */
export function PlanChain({ work, goal, now, open }: { work: readonly Work[]; goal: string; now: number; open(id: string): void }) {
  const steps = planSteps(work, goal), merged = steps.filter(({ item }) => item.stage === 'done').length;
  return <PageSection title={goal} count={`${merged} of ${steps.length} merged`} label={`Plan ${goal}`}>
    <ol className="plan-chain" data-plan={goal}>
      {steps.map(({ item, step, waitsOn }) => <li key={item.id} data-plan-step={item.key} data-waiting={waitsOn.length ? 'yes' : 'no'}>
        <span className="plan-step-number" aria-hidden>{step}</span>
        <span className="plan-step-body">
          <button type="button" className="text-button" onClick={() => open(item.id)}><strong>{item.title}</strong></button>
          <span className="muted"> {item.key} · {item.stage === 'done' ? 'Merged' : stageLabel(item, now)}</span>
          {waitsOn.length > 0 && <span className="plan-waits"> · waits on {waitsOn.map(dep => dep.key).join(', ')}</span>}
        </span>
      </li>)}
    </ol>
  </PageSection>;
}

/**
 * Plans (admin): paste a plan, check how it splits into tasks and in what order they run, and file
 * them in one step; then follow each plan as one chain. Each stage waits on the one before it unless
 * it says otherwise, so the master and builders never start a stage before what it builds on.
 */
export default function PlansPage({ work, api, refresh, sessionEpoch, setSelected, observedAt }: Pick<Dashboard, 'work' | 'api' | 'refresh' | 'sessionEpoch' | 'setSelected' | 'observedAt'>) {
  const [text, setText] = useState('');
  const [busy, setBusy] = useState(false);
  const [result, setResult] = useState<{ ok: boolean; line: string } | null>(null);
  const plan = parsePlan(text), goals = planGoals(work);
  const file = async () => {
    const epoch = sessionEpoch.current; setBusy(true); setResult(null);
    const filed: { id: string; key: string }[] = [];
    try {
      for (const stage of plan.stages) {
        const created = await api('work', stageTask(plan, stage, stage.after.map(index => filed[index]!.id)));
        filed.push({ id: created.id, key: created.key });
      }
      setResult({ ok: true, line: `Filed ${filed.length} tasks: ${filed.map(task => task.key).join(' → ')}. The master writes their checks and releases each when the one before it merges.` });
      setText('');
    } catch (e) {
      const stopped = plan.stages[filed.length]?.title ?? 'a stage';
      setResult({ ok: false, line: `${filed.length ? `Filed ${filed.map(task => task.key).join(', ')}; s` : 'S'}topped at "${stopped}": ${(e as Error).message}` });
    } finally {
      setBusy(false);
      if (epoch === sessionEpoch.current) await refresh(epoch).catch(() => {});
    }
  };
  const ready = !!text.trim() && !plan.problems.length && plan.stages.length > 0;
  return <>
    <PageHeader title="Plans" fact={goals.length ? `${goals.length} ${goals.length === 1 ? 'plan' : 'plans'}` : 'No plans yet'}/>
    <PageSection title="New plan">
      <label>Paste the plan<textarea value={text} onChange={e => { setText(e.currentTarget.value); setResult(null); }} rows={12} placeholder={example} data-plan-input/></label>
      <p className="muted">A "# Goal" line, then one "## Stage" per task. Each stage waits on the one before it; write "Depends on: none" for one that can run at once.</p>
      {text.trim() && <PlanPreview plan={plan}/>}
      {result && <p role={result.ok ? 'status' : 'alert'} className={result.ok ? undefined : 'amber'}>{result.line}</p>}
      <button type="button" disabled={busy || !ready} onClick={() => void file()} data-file-plan>
        {busy ? 'Filing…' : `File ${plan.stages.length || ''} ${plan.stages.length === 1 ? 'task' : 'tasks'}`.replace('  ', ' ')}
      </button>
    </PageSection>
    {goals.length ? goals.map(goal => <PlanChain key={goal} work={work} goal={goal} now={observedAt} open={setSelected}/>)
      : <EmptyState title="No plans yet.">File a plan above to see its stages here in the order they run.</EmptyState>}
  </>;
}
