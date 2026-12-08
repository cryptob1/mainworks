import './work.css';
import { useEffect, useState, type ReactNode } from 'react';
import { isClosed, type Work } from '../../src/model';
import { mergedAt, releasedAt, timedGroups, type BoardItem, type Group } from '../groups';
import { releaseView } from '../../src/model/release';
import { assignment } from '../../src/model/assignment';
import { formatDuration } from '../../src/model/duration';
import { CandidatePr, CandidateSha } from '../candidate';
import TaskKey from '../components/task-key';
import { stepHeld } from '../../src/model/pr-steps';
import { Agent, BuildLine, failedTrial } from '../fun';
import Term from '../components/term';
import { workState } from '../../src/model/work-state';
import { reworkCapHeld } from '../../src/model/rework-ground';
import { toneLabel, workTone, workTones, type WorkTone } from '../work-tone';
import { goalName } from '../../src/model/project-memory';
import { EmptyState } from '../components/page-layout';
import type { Dashboard } from './dashboard';
import { plainDuration } from '../../src/pipeline-speed';
import { flowStations, percent, reworkCauses } from '../../src/flow-numbers';
import type { FlowReport } from '../../src/server/flow';

/** GY-3600 / GY-4652: the Work list's filters, each a query parameter (`?filter=blocked`). */
export const workFilters = ['in-flight', 'blocked', 'up-next', 'shipped-today'] as const;
export type WorkFilter = typeof workFilters[number];
const filterLabel: Record<WorkFilter, string> = { 'in-flight': 'In flight', blocked: 'Blocked', 'up-next': 'Up next', 'shipped-today': 'Shipped today' };
const inFilter: Record<WorkFilter, (row: Row) => boolean> = {
  'in-flight': row => row.group === 'needs-you' || row.group === 'blocked' || row.group === 'moving' || row.blocked,
  blocked: row => row.blocked,
  'up-next': row => row.group === 'up-next' && !row.blocked,
  'shipped-today': row => row.group === 'shipped' && row.today,
};
/** Each filter chip's count in the colour of the state it gathers. */
const filterTone: Record<WorkFilter, WorkTone> = { 'in-flight': 'building', blocked: 'blocked', 'up-next': 'backlog', 'shipped-today': 'shipped' };
/** Blocked first within a goal, then by how close to live. */
const order: Record<Group, number> = { blocked: 0, 'needs-you': 1, moving: 2, 'up-next': 3, backlog: 4, shipped: 5 };
const rowOrder = (row: Row) => row.blocked ? 0 : order[row.group === 'blocked' ? 'moving' : row.group];

interface Row { item: Work; group: Group; entry?: BoardItem; today: boolean; state: string; blocked: boolean; tone: WorkTone; clock: ReturnType<typeof stepHeld> | null }

const minutes = (from: number, now: number) => formatDuration((now - from) / 60000);

/** The Builder by its friendly name (the account id on hover) and the runtime it ran on; a dash before anyone claims it. */
function Builder({ item, now }: { item: Work; now: number }) {
  const { owner } = assignment(item, now);
  if (!owner) return <>—</>;
  const named = item.lastAssignment?.owner === owner ? item.lastAssignment : undefined;
  return <>{named?.displayName ? <span className="agent" data-agent={owner} title={owner}>{named.displayName}</span> : <Agent id={owner}/>}{named?.runtime ? ` · ${named.runtime}` : ''}</>;
}

/** GY-3559: a long list shows 50 rows; each press of Show more adds 50. */
const pageSize = 50;
function Paged({ total, children }: { total: number; children(limit: number): ReactNode }) {
  const [limit, setLimit] = useState(pageSize);
  return <>{children(limit)}{total > limit && <button type="button" className="show-more" onClick={() => setLimit(limit + pageSize)}>Show {Math.min(pageSize, total - limit)} more</button>}</>;
}

function median(values: number[]): number | null {
  if (!values.length) return null;
  const sorted = [...values].sort((a, b) => a - b), middle = Math.floor(sorted.length / 2);
  return sorted.length % 2 ? sorted[middle] : (sorted[middle - 1] + sorted[middle]) / 2;
}

/**
 * GY-3624: one line under the header with attempts an hour and first-pass yield over the last 24
 * hours, whose fold opens each station's wait and the rework causes; a station whose slowest tenth
 * passes an hour is one warning line naming it and its oldest item.
 */
/** GY-3677: the flow numbers from GET /api/flow, read once a minute; /api/status no longer carries them. */
function Flow({ api }: { api: Dashboard['api'] }) {
  const [flow, setFlow] = useState<FlowReport | null>(null);
  useEffect(() => {
    let active = true;
    const read = () => api('flow').then(value => { if (active) setFlow(value); }, () => {});
    read(); const timer = setInterval(read, 60_000);
    return () => { active = false; clearInterval(timer); };
  }, []);
  return <FlowLine flow={flow}/>;
}

/** GY-4955: the flow numbers behind one Flow details disclosure under the list; the header keeps only its one fact. */
export function FlowLine({ flow }: { flow?: FlowReport | null }) {
  const day = flow?.['24h'];
  if (!day) return null;
  const cap = (text: string) => text[0].toUpperCase() + text.slice(1);
  return <details className="flow-details" data-flow-details><summary>Flow details</summary><div className="flow-fold">
    <p className="flow-line">Last 24 hours: <span data-flow-attempts>{day.attemptsPerHour.toFixed(1)} attempts an hour</span> · <span data-flow-yield>{percent(day.firstPassYield)} first pass</span> · <span className="muted" data-flow-age>as of {flow!.ageSeconds} s ago</span></p>
    {flow?.attention && <p className="flow-line flow-attention" data-flow-attention>{flow.attention.text}</p>}
    <table className="sessions-table compact-table flow-table" aria-label="Wait at each station, last 24 hours">
      <thead><tr><th scope="col">Station</th><th scope="col">Median</th><th scope="col">Slowest tenth</th><th scope="col">Oldest</th></tr></thead>
      <tbody>{flowStations.map(station => { const at = day.stations[station]; return <tr key={station} data-station={station}>
        <th scope="row">{cap(station)}</th><td data-label="Median">{at ? plainDuration(at.median) : '—'}</td><td data-label="Slowest tenth">{at ? plainDuration(at.p90) : '—'}</td><td data-label="Oldest">{at ? `${at.oldest.key} · ${plainDuration(at.oldest.minutes)}` : '—'}</td></tr>; })}</tbody>
    </table>
    <table className="sessions-table compact-table flow-table" aria-label="Sent back, last 24 hours">
      <thead><tr><th scope="col">Sent back by</th><th scope="col">Times</th></tr></thead>
      <tbody>{reworkCauses.map(cause => <tr key={cause} data-cause={cause}><th scope="row">{cap(cause)}</th><td data-label="Times">{day.rework[cause]}</td></tr>)}</tbody>
    </table>
    {day.reviewReasons?.length ? <p className="muted" data-review-reasons>Review reasons: {day.reviewReasons.map(reason => `${cap(reason.label)} ${reason.count}`).join(' · ')}</p> : null}
    {day.endings?.length ? <p className="muted" data-flow-endings>Stopped without a merge or rework: {day.endings.slice(0, 3).map(ending => `${cap(ending.reason)} ${ending.count}`).join(' · ')}</p> : null}
    {day.flakyChecks?.length ? <p className="muted" data-flaky-checks>Flaky checks: {day.flakyChecks.map(flaky => `${flaky.check} ${flaky.count}`).join(' · ')}</p> : null}
    {day.trialFailures?.length ? <p className="muted" data-trial-failures>Failing checks: {day.trialFailures.map(failing => `${failing.check} ${failing.count}`).join(' · ')}</p> : null}
    {flow!.onboarding?.map(line => <p key={line.repository} className="muted" data-flow-onboarding>{line.repository}: {line.waiting ? `no merge yet, waiting ${plainDuration(line.minutes)}` : `${plainDuration(line.minutes)} from connection to first merge · ${line.firstRealMinutes == null ? 'no real item merged yet' : `${plainDuration(line.firstRealMinutes)} to first real item`}`}</p>)}
    <p className="muted">Flaky trials {percent(day.flakyRate)} of {day.trials}. Merges reverted {percent(day.revertRate)}.</p>
  </div></details>;
}

/** GY-4763: the dense table behind compact Bet/Goal filter chips; it holds the chip state, so `WorkList` itself stays hook-free for direct unit tests. */
function GoalFiltered({ rows, goals, progress, resetKey, renderTable, empty }: {
  rows: Row[];
  goals: string[];
  progress(goal: string): { shipped: number; total: number };
  resetKey: string;
  renderTable(list: Row[]): ReactNode;
  empty: ReactNode;
}) {
  const [goalFilter, setGoalFilter] = useState<string | null>(null), [showDone, setShowDone] = useState(false);
  const activeGoal = goalFilter && goals.includes(goalFilter) ? goalFilter : null;
  const shown = activeGoal ? rows.filter(({ item }) => item.goal && goalName(item.goal) === activeGoal) : rows;
  // Goals still in progress come first; fully shipped ones wait behind one Done chip.
  const finished = (goal: string) => { const { shipped, total } = progress(goal); return total > 0 && shipped === total; };
  const done = goals.filter(finished);
  const chip = (goal: string) => {
    const { shipped, total } = progress(goal);
    const active = activeGoal === goal;
    return <button type="button" key={goal} className={active ? 'chip goal-chip active' : 'chip goal-chip'} aria-pressed={active} data-goal-filter={goal} onClick={() => setGoalFilter(active ? null : goal)}>
      {goal} <span className="count">{shipped}/{total}</span>
    </button>;
  };
  return <>
    {goals.length > 0 && <div role="group" aria-label="Filter by goal" className="goal-filters">
      {goals.filter(goal => !finished(goal)).map(chip)}
      {done.length > 0 && <button type="button" className="chip goal-chip" aria-expanded={showDone || done.includes(activeGoal ?? '')} data-goal-done onClick={() => setShowDone(!showDone)}>Done <span className="count">{done.length}</span></button>}
      {(showDone || done.includes(activeGoal ?? '')) && done.map(chip)}
    </div>}
    {shown.length > 0 ? <Paged key={`${resetKey}:${activeGoal ?? ''}`} total={shown.length}>{limit => <section className="panel work-table-panel">{renderTable(shown.slice(0, limit))}</section>}</Paged> : empty}
  </>;
}

/**
 * Work (GY-3600, GY-4763): one dense filterable table of real tasks with Needs you pinned on top, compact Bet filter
 * chips and inline tags, omitting the PR column in control-plane mode. The groups are the board's (`GET /api/board`),
 * never derived here; a task's goal is its own `goal` field. Historical rows load when the list opens; `WorkList`, the
 * table itself, is hook-free, so unit tests call it directly.
 */
export default function WorkPage(props: Dashboard) {
  const { work: openWork, counts: totals, query, observedAt, filter, api } = props;
  const [closed, setClosed] = useState<Work[]>([]), [closedError, setClosedError] = useState('');
  const work = [...openWork, ...closed.filter(w => !openWork.some(o => o.id === w.id))];
  const dayStart = new Date(Number.isNaN(observedAt) ? Date.now() : observedAt).setHours(0, 0, 0, 0);
  useEffect(() => {
    if (!totals || (filter && filter !== 'shipped-today' && !query.trim())) { setClosed([]); return; }
    let active = true;
    const after = query.trim() ? '' : `&after=${encodeURIComponent(new Date(dayStart).toISOString())}`;
    void api(`work-snapshot?view=closed${after}`).then(result => { if (active) { setClosed(result.work); setClosedError(''); } }, () => { if (active) setClosedError('Could not load shipped tasks. Reload to try again.'); });
    return () => { active = false; };
  }, [api, filter, query, dayStart, totals?.delivered, totals?.closed]);
  return <WorkList {...props} work={work} closedError={closedError}/>;
}

export function WorkList({ work, counts: totals, board, status, query, setQuery, setSelected, setCreating, setView, observedAt, filter, setFilter, api, closedError = '' }: Dashboard & { closedError?: string }) {
  const now = Number.isNaN(observedAt) ? Date.now() : observedAt;
  const release = releaseView(status);
  const byId = new Map(work.map(item => [item.id, item]));
  const today = new Date(now).setHours(0, 0, 0, 0);
  const delivered = work.filter(item => item.stage === 'done' && !isClosed(item) && !!(item.delivery?.mergedAt ?? item.observation?.mergedAt));
  // GY-3452: shipped means live: the live commit contains it (status `live`), else the release was observed serving it.
  const liveWaiting = typeof status?.live?.commit === 'string' && Array.isArray(status.live.waiting) ? new Set<string>(status.live.waiting) : null;
  const makeRow = (item: Work, group: Group, today: boolean, entry?: BoardItem): Row => {
    const live = group === 'shipped' && (liveWaiting ? !liveWaiting.has(item.key) : releasedAt(item, release) !== null);
    const { blocked, label } = workState(item, group, now, { live, queued: Boolean(entry?.queue) });
    // Moving and blocked rows carry their step's clock, overdue past the one threshold (GY-108); a head queued for its merge is never overdue for that wait, and a Lead's hold is a deliberate wait.
    const clock = timedGroups.has(group) && !(item.hold && !blocked) ? { ...stepHeld(item, now, null, release), ...(entry?.queue || label === 'Queued for testing' ? { overdue: false } : {}) } : null;
    const tone = workTone(label, { blocked, reworkCap: reworkCapHeld(item), overdue: Boolean(clock?.overdue), held: Boolean(item.hold) && !blocked });
    return { item, group, entry, today, state: label, blocked, tone, clock };
  };
  const rows: Row[] = [
    ...(board ? Object.values(board.groups).flat() : []).flatMap(entry => byId.has(entry.id) ? [makeRow(byId.get(entry.id)!, entry.group as Group, false, entry)] : []),
    ...delivered.sort((a, b) => mergedAt(b) - mergedAt(a)).map(item => makeRow(item, 'shipped', mergedAt(item) >= today)),
  ];
  const counts = Object.fromEntries(workFilters.map(name => [name, rows.filter(row => inFilter[name](row)).length])) as Record<WorkFilter, number>;
  if (totals) counts['shipped-today'] = totals.mergedToday;
  const needle = query.trim().toLowerCase().replace(/^#/, '');
  const pr = (item: Work) => item.candidate?.pr ?? item.submission?.pr;
  // GY-4955: a commit matches by its first four or more characters: the head under test, the observed merge or the recorded delivery.
  const commits = (item: Work) => [item.candidate?.sha, item.observation?.mergeSha, item.delivery?.mergeSha].flatMap(sha => typeof sha === 'string' ? [sha.toLowerCase()] : []);
  const shown = needle
    ? rows.filter(({ item }) => `${item.key} ${item.title} ${item.goal ? goalName(item.goal) : ''}`.toLowerCase().includes(needle) || String(pr(item) ?? '') === needle || (/^[0-9a-f]{4,40}$/.test(needle) && commits(item).some(sha => sha.startsWith(needle))))
    : rows.filter(row => filter ? inFilter[filter](row) : row.group !== 'shipped' || row.today);
  const goalsOf = (list: Row[]) => [...new Set(list.flatMap(({ item }) => item.goal ? [goalName(item.goal)] : []))].sort((a, b) => a.localeCompare(b));
  const goals = goalsOf(shown);

  // The header line: merges an hour over the last 6 hours and the median review-to-live time of the last day's releases; the filter chips carry the counts, shown once (GY-3987).
  const merges = (totals?.merged6h ?? delivered.filter(item => now - mergedAt(item) <= 6 * 3_600_000).length) / 6;
  const reviewToLive = totals ? totals.reviewToLive : median(delivered.flatMap(item => {
    const live = releasedAt(item, release), started = Date.parse(item.pipeline?.submittedAt ?? item.candidate?.createdAt ?? '');
    return live !== null && now - live <= 24 * 3_600_000 && Number.isFinite(started) && live >= started ? [live - started] : [];
  }));
  const header = `${merges.toFixed(1)} merges/hour (6h) · ${reviewToLive === null ? 'nothing live (24h)' : `${formatDuration(reviewToLive / 60000)} median review to live`}`;

  const needs = board?.groups['needs-you'] ?? [];
  // GY-3593: the caretaker's newest lines that need the owner, in one notice under the Needs you strip.
  const caretaker: string[] = status?.caretaker?.needsOwner ?? [];
  const ordered = [...shown].sort((a, b) => rowOrder(a) - rowOrder(b));
  const progress = (goal: string) => { const all = work.filter(item => item.goal && goalName(item.goal) === goal && !isClosed(item)); return totals?.goals[goal] ?? { shipped: all.filter(item => item.stage === 'done').length, total: all.length }; };
  // GY-4763 AC-2: the merge writer opens no pull request, so an installation whose control plane has observed a
  // candidate itself has no PR column, whatever the rows on screen hold; pull-request items keep theirs.
  const showPr = !work.some(item => item.observation?.source === 'control-plane');
  // GY-4955 (docs/design/factory-ui): one line per item — key and goal, the title, Builder and revision small under it; a status of at most three words and its age on the right.
  // GY-4955 (docs/design/factory-ui): each row reads as one card — key and goal, the title, and Builder with revision under it; a status of at most three words and its age on the right. The card needs no header row, so the table's header is not drawn.
  const table = (list: Row[]) => <><h2>Tasks</h2><table className={`sessions-table work-table${showPr ? '' : ' no-pr'}`}>
    <thead><tr><th scope="col">State</th><th scope="col">Task</th><th scope="col">Now</th><th scope="col">Builder</th>{showPr && <th scope="col"><Term term="pull request" focusable={false}>PR</Term></th>}</tr></thead>
    <tbody>{list.map(row => {
      const { item, group, entry, state, blocked, tone, clock: held } = row;
      const since = group === 'shipped' ? mergedAt(item)
        : item.hold && item.heldAt && Number.isFinite(Date.parse(item.heldAt)) ? Date.parse(item.heldAt)
        : Date.parse(entry?.since ?? item.stageEnteredAt);
      const age = held ? <span className={held.overdue ? 'status-age overdue' : 'status-age'} title={held.label}>{held.text}</span> : minutes(since, now);
      // Without a PR column the revision is the change's commit, beside the Builder (GY-4949).
      const commit = !showPr && (item.candidate ? <CandidatePr repository={status?.repository} candidate={item.candidate} workKey={item.key} observation={item.observation as never}/>
        : item.delivery?.mergeSha ? <CandidateSha repository={status?.repository} sha={item.delivery.mergeSha} workKey={item.key}/> : 'No commit');
      return <tr key={item.id} onClick={() => setSelected(item.id)} data-row={item.key} data-stuck={blocked} className={`task-row group-${group}${failedTrial(item) ? ' glitch' : ''}${item.mergeLedger?.state === 'pushed' && item.candidate ? ' trial' : ''}`} data-tone={tone} data-stage={item.stage}>
        <td className={`status-pill tone-${tone}`} data-status-tone={tone} data-col="state">{state}</td>
        <td data-col="task"><small className="row-top"><TaskKey itemKey={item.key}/> · {item.goal ? <span className="goal-tag" data-goal-tag={goalName(item.goal)} title={goalName(item.goal)}>{goalName(item.goal)}</span> : 'No goal'}{item.horizon && item.horizon !== 'now' && <> · <span data-horizon={item.horizon} title="Not started until moved to now">{item.horizon === 'next' ? 'Next' : 'Later'}</span></>}</small>
          <a className="card-open" href={`#${item.key}`} title={item.title} aria-label={`${item.title} — open ${item.key}`} onClick={event => { event.preventDefault(); event.stopPropagation(); setSelected(item.id); }}>{item.title}</a></td>
        <td data-col="now">{age}</td>
        <td data-col="builder"><Builder item={item} now={now}/>{commit && <> · {commit}</>}</td>
        {showPr && <td data-col="pr">{item.candidate ? <CandidatePr repository={status?.repository} candidate={item.candidate} workKey={item.key} observation={item.observation as never}/> : item.delivery?.mergeSha ? <CandidateSha repository={status?.repository} sha={item.delivery.mergeSha} workKey={item.key}/> : '—'}</td>}
      </tr>; })}
    </tbody>
  </table></>;

  const admin = status?.actor?.role === 'admin';
  return <div className="work-console">
    <div className="page-heading"><div><h1>Work</h1><p className="page-fact" data-work-header>{board ? header : 'Reading the board…'}</p><BuildLine/></div>
      <div className="page-actions"><button type="button" className="compact-btn" disabled={!admin} title={admin ? undefined : 'Only the owner can create work'} onClick={() => setCreating(true)}>＋ New work item</button></div></div>
    <div role="group" aria-label="Filter work" className="work-filters">{workFilters.map(name => <button type="button" key={name} className={`${filter === name ? 'chip active' : 'chip'} tone-${filterTone[name]}`} aria-pressed={filter === name} data-filter={name} onClick={() => setFilter(filter === name ? null : name)}>
      {filterLabel[name]} <span className="count">{counts[name]}</span>
    </button>)}<button type="button" className={filter ? 'chip' : 'chip active'} aria-pressed={!filter} data-filter="all" onClick={() => setFilter(null)}>All</button></div>
    <p className="status-legend" data-status-legend aria-label="Status colours">{workTones.map(tone => <span key={tone} className={`tone-${tone}`}>{toneLabel[tone]}</span>)}</p>
    <div className="search work-search"><input type="search" aria-label="Search work" placeholder="Search title, key or commit" value={query} onChange={event => setQuery(event.target.value)}/></div>
    {closedError && <p role="alert">{closedError}</p>}
    <GoalFiltered
      rows={ordered}
      goals={goals}
      progress={progress}
      resetKey={`${filter}:${needle}`}
      renderTable={table}
      empty={work.length === 0 && !(totals?.delivered || totals?.closed) ? <EmptyState title="The yard is quiet. File a goal and wake the crew." action={admin && <button type="button" onClick={() => setCreating(true)}>Create the first task</button>}>Create a task, say what must be true when it is done, and an agent will pick it up.</EmptyState>
        : <p className="muted">{needle ? 'No task matches.' : 'Nothing here right now; clear a filter to see other tasks.'}</p>}
    />
    <Flow api={api}/>
    <button type="button" className="row work-link" data-human-requests onClick={() => setView('needs-you')}><span>Human requests</span><span>{needs.length ? `${needs.length} waiting` : 'Inbox and history'} ›</span></button>
    {caretaker.length > 0 && <ul className="caretaker-lines" aria-label="The caretaker needs you" data-caretaker>{caretaker.map(line => <li key={line}>{line}</li>)}</ul>}
  </div>;
}
