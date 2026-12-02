import type { Work } from '../src/model';

/**
 * A plan the owner pastes: `# Goal`, then one `## Stage` per task with optional `**Why:**`,
 * `**Simplest approach:**`, `**Depends on:**` and a `**Done when:**` list. Each stage waits on the
 * one before it unless it names its own (`Stage 0, Stage 2`) or `none`, so independent stages run at once.
 */
export interface PlanStage { title: string; why: string; simplest: string; done: string[]; after: number[] }
export interface Plan { goal: string; stages: PlanStage[]; problems: string[] }

const field = (line: string, names: string) => new RegExp(`^\\s*(?:\\*\\*)?(?:${names})\\s*:?(?:\\*\\*)?\\s*:?\\s*(.*)$`, 'i').exec(line)?.[1]?.trim();

export function parsePlan(text: string): Plan {
  const lines = text.replace(/\r/g, '').split('\n');
  let goal = '';
  const stages: (PlanStage & { depends: string | null })[] = [];
  let inDone = false;
  for (const raw of lines) {
    const line = raw.trimEnd();
    const heading = /^(#{1,3})\s+(.+)$/.exec(line);
    if (heading) {
      if (heading[1] === '#' && !goal) goal = heading[2]!.trim();
      else stages.push({ title: heading[2]!.trim(), why: '', simplest: '', done: [], after: [], depends: null });
      inDone = false;
      continue;
    }
    const stage = stages.at(-1);
    if (!stage) { if (!goal && line.trim()) goal = line.replace(/^[*_\s]+|[*_\s]+$/g, ''); continue; }
    const why = field(line, 'why'), simplest = field(line, 'simplest approach|simplest|approach'), depends = field(line, 'depends on|after');
    const done = field(line, 'done when|acceptance criteria|criteria');
    if (why !== undefined) { stage.why = why; inDone = false; }
    else if (simplest !== undefined) { stage.simplest = simplest; inDone = false; }
    else if (depends !== undefined) { stage.depends = depends; inDone = false; }
    else if (done !== undefined) { inDone = true; if (done) stage.done.push(done); }
    else if (inDone && /^\s*[-*]\s+/.test(line)) stage.done.push(line.replace(/^\s*[-*]\s+/, '').trim());
  }
  const problems: string[] = [];
  if (!goal) problems.push('Start the plan with a "# Goal" line.');
  if (!stages.length) problems.push('Add at least one "## Stage" heading.');
  const named = (word: string) => {
    const number = /(\d+)/.exec(word)?.[1];
    const byTitle = stages.findIndex(stage => stage.title.toLowerCase().includes(word.toLowerCase()));
    if (byTitle >= 0) return byTitle;
    // "Stage 0" counts from the first stage's own number, so plans numbered from 0 or 1 both work.
    const first = Number(/(\d+)/.exec(stages[0]?.title ?? '')?.[1] ?? 1);
    return number === undefined ? -1 : Number(number) - first;
  };
  const result = stages.map(({ depends, ...stage }, index) => {
    const words = depends === null || /^(none|no|-)$/i.test(depends) ? [] : depends.split(/[,;]|\band\b/).map(word => word.trim()).filter(Boolean);
    const named_ = words.map(word => ({ word, target: named(word) }));
    for (const { word, target } of named_) {
      if (target < 0 || target >= index) problems.push(`${stage.title}: "Depends on" must name an earlier stage ("${word}" is not one).`);
    }
    const after = depends === null ? (index ? [index - 1] : []) : named_.map(({ target }) => target);
    if (stage.title.length > 200) problems.push(`${stage.title.slice(0, 40)}…: the title is over 200 characters.`);
    for (const [name, value] of [['Why', stage.why], ['Simplest approach', stage.simplest]] as const) {
      if (!value) problems.push(`${stage.title}: add a "**${name}:**" line; every task needs one.`);
      else if (value.length > 300) problems.push(`${stage.title}: "${name}" is over 300 characters; keep it to one sentence.`);
    }
    return { ...stage, after: after.filter(target => target >= 0 && target < index) };
  });
  return { goal: goal.slice(0, 120), stages: result, problems };
}

/** What a stage is filed as: the goal groups it, its "Done when" list is the brief the master writes criteria from. */
export const stageTask = (plan: Plan, stage: PlanStage, dependencies: string[]) => ({
  title: stage.title,
  goal: plan.goal,
  ...(stage.why ? { why: stage.why } : {}),
  ...(stage.simplest ? { simplest: stage.simplest } : {}),
  description: stage.done.length ? `Done when:\n${stage.done.map(line => `- ${line}`).join('\n')}` : '',
  dependencies,
});

export interface PlanStep { item: Work; step: number; waitsOn: Work[] }
/**
 * A goal's tasks in the order they can land: a task comes after everything it depends on, ties by
 * key; `waitsOn` names what it still waits for (an unfinished dependency).
 */
export function planSteps(work: readonly Work[], goal: string): PlanStep[] {
  const tasks = work.filter(item => item.goal === goal && !(item.stage === 'done' && item.closure && !item.observation?.merged));
  const byId = new Map(work.map(item => [item.id, item]));
  const number = (item: Work) => Number(/\d+$/.exec(item.key)?.[0] ?? 0);
  const placed: Work[] = [], left = [...tasks].sort((a, b) => number(a) - number(b));
  while (left.length) {
    const next = left.findIndex(item => item.dependencies.every(id => !left.some(other => other.id === id)));
    placed.push(...left.splice(next < 0 ? 0 : next, 1));
  }
  return placed.map((item, index) => ({ item, step: index + 1, waitsOn: item.dependencies.map(id => byId.get(id)).filter((dep): dep is Work => !!dep && dep.stage !== 'done') }));
}

/** Goals whose tasks are chained, newest first: the plans. */
export const planGoals = (work: readonly Work[]) =>
  [...new Set([...work].sort((a, b) => b.createdAt.localeCompare(a.createdAt))
    .filter(item => item.goal && work.some(other => other.goal === item.goal && other.dependencies.length))
    .map(item => item.goal!))];
